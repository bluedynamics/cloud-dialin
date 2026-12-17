/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/member"
	"github.com/bluedynamics/cloud-dialin/internal/render"
	"github.com/bluedynamics/cloud-dialin/internal/validate"
)

const (
	// gatewayPollInterval is how often Members reads the gateways from the
	// cache to start and stop their workers.
	gatewayPollInterval = time.Second
	// sweepInterval is the time after which the slices of a member that is
	// still dead are deleted once more, in case its pod wrote one meanwhile,
	// and the time between two sweeps of a gateway's slices and address
	// states.
	sweepInterval = 60 * time.Second
	// changesBuffer is the capacity of each Changes channel.
	changesBuffer = 64
	// The API's defaults of memberLease, for gateways read without them.
	defaultLeaseDuration = 10 * time.Second
	defaultRenewInterval = 2 * time.Second

	// The labels the gateway pods put on their Leases and address states.
	gatewayLabel  = "dialin.bluedynamics.eu/gateway"
	managedByKey  = "app.kubernetes.io/managed-by"
	managedByName = "cloud-dialin"

	// The label names of the controller's metrics.
	labelNamespace = "namespace"
	labelGateway   = "gateway"
)

// memberUp is 1 for a member the controller judges alive and 0 for one it
// judges dead, with one series per node of each gateway.
var memberUp = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "dialin_gateway_member_up",
	Help: "Whether the gateway's member on the node is alive (1) or dead (0), judged from its member Lease.",
}, []string{labelNamespace, labelGateway, "node"})

func init() {
	metrics.Registry.MustRegister(memberUp)
}

// Members is a manager.Runnable that needs leader election. Per gateway it
// lists the member Leases every memberLease.renewInterval and judges them with
// a member.Observer on the controller's clock. It deletes a newly dead
// member's slices with epslices.DeletePod (the Lease's holder), and again
// every 60 s while the member stays dead. It deletes the expired Leases of
// nodes that left the gateway, and every 60 s the address-state ConfigMaps
// no gateway node has any more (C34) and the slices of nodes that are no
// gateway nodes. It sends the gateway's key on Changes after the first pass
// and whenever a member turns alive or dead, and exports
// dialin_gateway_member_up.
//
// The gateway pods judge the members as well and delete dead members' slices
// on their own: the controller may sit in a failed zone.
type Members struct {
	Client    client.Client        // the manager's cache, for gateways and Nodes
	Clientset kubernetes.Interface // for Leases, ConfigMaps and EndpointSlices
	Now       func() time.Time     // the clock that judges; time.Now when nil

	mu          sync.Mutex
	alive       map[types.NamespacedName]sets.Set[string] // per gateway, the nodes whose member is alive
	subscribers []chan event.GenericEvent                 // the Changes channels
}

var (
	_ MemberView        = (*Members)(nil)
	_ memberChanges     = (*Members)(nil)
	_ memberObservation = (*Members)(nil)
)

// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialingateways,verbs=list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=list;watch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=list;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=list;delete
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=list;deletecollection

// NeedLeaderElection makes the manager run Members on the leader only.
func (m *Members) NeedLeaderElection() bool { return true }

// Changes returns a channel of its own to each caller, on which Members
// sends a GenericEvent naming a gateway after the gateway's first pass and
// whenever one of its members turns alive or dead. Members never waits on a
// channel: a gateway whose event finds one full is sent on all of them again
// at its next pass, once for all changes since.
func (m *Members) Changes() <-chan event.GenericEvent {
	ch := make(chan event.GenericEvent, changesBuffer)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subscribers = append(m.subscribers, ch)
	return ch
}

// Alive reports whether the member of the gateway on node was alive at the
// gateway's last pass. Nothing is alive while Members does not run.
func (m *Members) Alive(namespace, gateway, node string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.alive[types.NamespacedName{Namespace: namespace, Name: gateway}].Has(node)
}

// Observed reports whether a pass of the gateway's worker has judged its
// members. Before that, Alive knows nothing of them; a worker that stops
// takes what it judged with it.
func (m *Members) Observed(namespace, gateway string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.alive[types.NamespacedName{Namespace: namespace, Name: gateway}]
	return ok
}

func (m *Members) now() time.Time {
	if m.Now == nil {
		return time.Now()
	}
	return m.Now()
}

// runningWorker is the handle Start keeps of a gateway's worker.
type runningWorker struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (w runningWorker) stop() {
	w.cancel()
	<-w.done
}

// Start runs until ctx ends. Every gatewayPollInterval it starts a worker for
// each gateway in the cache that is to be watched, and stops the workers of
// the others. It returns once every worker has stopped.
func (m *Members) Start(ctx context.Context) error {
	ctx = logf.IntoContext(ctx, logf.FromContext(ctx).WithName("members"))
	workers := map[types.NamespacedName]runningWorker{}
	defer func() {
		for _, w := range workers {
			w.cancel()
		}
		for _, w := range workers {
			<-w.done
		}
	}()
	tick := time.NewTicker(gatewayPollInterval)
	defer tick.Stop()
	for {
		watched, err := m.watchedGateways(ctx)
		if err != nil {
			logError(ctx, err, "list the gateways")
		} else {
			for key, w := range workers {
				if !watched.Has(key) {
					w.stop()
					delete(workers, key)
				}
			}
			for key := range watched {
				if _, ok := workers[key]; !ok {
					workers[key] = m.startWorker(ctx, key)
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// watchedGateways returns the keys of the gateways in the cache that are
// neither being deleted nor invalid. A deleted gateway's Leases, address
// states and slices go with it through their owner references. An invalid
// gateway can exist only from before the webhook; its pods' own Membership
// still deletes the slices of its dead members.
func (m *Members) watchedGateways(ctx context.Context) (sets.Set[types.NamespacedName], error) {
	var list v1alpha1.DialinGatewayList
	if err := m.Client.List(ctx, &list); err != nil {
		return nil, err
	}
	keys := sets.New[types.NamespacedName]()
	for i := range list.Items {
		gw := &list.Items[i]
		if gw.DeletionTimestamp.IsZero() && len(validate.Gateway(gw)) == 0 {
			keys.Insert(client.ObjectKeyFromObject(gw))
		}
	}
	return keys, nil
}

func (m *Members) startWorker(ctx context.Context, key types.NamespacedName) runningWorker {
	ctx, cancel := context.WithCancel(ctx)
	ctx = logf.IntoContext(ctx, logf.FromContext(ctx).WithValues("gateway", key.Name, "namespace", key.Namespace))
	w := &worker{members: m, key: key, deleted: map[member.Member]time.Time{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer m.forget(key)
		w.run(ctx)
	}()
	return runningWorker{cancel: cancel, done: done}
}

// publish records the gateway's alive nodes and reports whether they changed.
// The first pass counts as a change: until then the reconcilers know nothing
// of the members, and they are to run again with what it judged.
func (m *Members) publish(key types.NamespacedName, alive sets.Set[string]) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.alive == nil {
		m.alive = map[types.NamespacedName]sets.Set[string]{}
	}
	before, observed := m.alive[key]
	m.alive[key] = alive
	return !observed || !before.Equal(alive)
}

// forget drops what Members knows and exports of the gateway.
func (m *Members) forget(key types.NamespacedName) {
	m.mu.Lock()
	delete(m.alive, key)
	m.mu.Unlock()
	memberUp.DeletePartialMatch(prometheus.Labels{labelNamespace: key.Namespace, labelGateway: key.Name})
}

// worker does the passes of one gateway. Only its own goroutine uses it.
type worker struct {
	members *Members
	key     types.NamespacedName

	observer  *member.Observer
	deleted   map[member.Member]time.Time // dead member → its last slice delete
	lastSweep time.Time                   // zero before the first sweep
	series    sets.Set[string]            // the nodes with a member_up series
	pending   bool                        // a change waits to be sent on Changes
}

// run does a pass every renewInterval until ctx ends.
func (w *worker) run(ctx context.Context) {
	for {
		start := time.Now()
		interval := w.pass(ctx)
		w.notify()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(start.Add(interval))):
		}
	}
}

// pass reads the gateway, its nodes and its Leases once and acts on what the
// observer judges. It returns the time until the next pass.
func (w *worker) pass(ctx context.Context) time.Duration {
	var gw v1alpha1.DialinGateway
	if err := w.members.Client.Get(ctx, w.key, &gw); err != nil {
		if !apierrors.IsNotFound(err) {
			logError(ctx, err, "read the gateway")
		}
		// A gateway that is gone stops its worker at the next poll.
		return gatewayPollInterval
	}
	interval := orDefault(gw.Spec.MemberLease.RenewInterval, defaultRenewInterval)
	duration := orDefault(gw.Spec.MemberLease.Duration, defaultLeaseDuration)
	if w.observer == nil {
		w.observer = member.NewObserver(duration)
	} else {
		w.observer.SetDuration(duration)
	}
	var nodes corev1.NodeList
	if err := w.members.Client.List(ctx, &nodes, client.MatchingLabels(gw.Spec.NodeSelector)); err != nil {
		logError(ctx, err, "list the gateway's nodes")
		return interval
	}
	// The time is taken before the list: a slow list must not make a Lease
	// renewed in time look expired.
	now := w.members.now()
	leases, err := w.members.Clientset.CoordinationV1().Leases(gw.Namespace).List(ctx, memberObjects(gw.Name))
	if err != nil {
		logError(ctx, err, "list the member Leases")
		return interval
	}
	w.observer.Observe(now, leases.Items)

	current := sets.New[string]()
	for i := range nodes.Items {
		current.Insert(nodes.Items[i].Name)
	}
	w.export(current, sets.New(nodesWithReady(gw.Status.Endpoints, true)...))
	dead := w.observer.Dead()
	w.deleteDeadSlices(ctx, &gw, dead, now)
	w.deleteExpiredLeases(ctx, &gw, current, leases.Items, dead)
	if w.lastSweep.IsZero() || now.Sub(w.lastSweep) >= sweepInterval {
		// A node whose member is alive counts as a gateway node: the cache
		// may not have its labels yet, and its pod writes slices and state.
		w.sweep(ctx, &gw, nodes.Items, current.Union(w.aliveNodes(leases.Items)), now)
	}
	return interval
}

// sweep deletes the slices and address states of the gateway that belong to
// no gateway node. After a failure it sweeps again at the next pass.
func (w *worker) sweep(ctx context.Context, gw *v1alpha1.DialinGateway, nodes []corev1.Node,
	gatewayNodes sets.Set[string], now time.Time) {
	err := errors.Join(w.sweepSlices(ctx, gw, gatewayNodes), w.sweepStates(ctx, gw, nodes, gatewayNodes))
	if err != nil {
		logError(ctx, err, "sweep the slices and address states of gone nodes")
		return
	}
	w.lastSweep = now
}

// export sets the member_up series of the current nodes, removes those of
// nodes that left, and publishes the alive nodes. carriedReady are the nodes
// the gateway's stored status carries as ready: right after the observer's
// counts start, with the worker or after a lapse, a node it carries as not
// ready counts as alive only once its Lease has changed, so that a member
// that died before does not show alive for one duration (carry-over item
// 41). Slice deletes and sweeps judge by the observer alone.
func (w *worker) export(current, carriedReady sets.Set[string]) {
	alive := sets.New[string]()
	for node := range current {
		up := 0.0
		if w.observer.AliveAsCarried(node, carriedReady.Has(node)) {
			up = 1
			alive.Insert(node)
		}
		memberUp.WithLabelValues(w.key.Namespace, w.key.Name, node).Set(up)
	}
	for node := range w.series.Difference(current) {
		memberUp.DeleteLabelValues(w.key.Namespace, w.key.Name, node)
	}
	w.series = current
	if w.members.publish(w.key, alive) {
		w.pending = true
	}
}

// notify sends the gateway's key on Changes when a change waits.
func (w *worker) notify() {
	if w.pending {
		w.pending = !w.members.send(w.key)
	}
}

// send sends key on every Changes channel that has room, without waiting,
// and reports whether all had.
func (m *Members) send(key types.NamespacedName) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := true
	for _, ch := range m.subscribers {
		select {
		case ch <- event.GenericEvent{Object: &v1alpha1.DialinGateway{Namespace: key.Namespace, Name: key.Name}}:
		default:
			all = false
		}
	}
	return all
}

// deleteDeadSlices deletes the slices of each member that turned dead, and of
// each member still dead whose last delete is sweepInterval back. A failed
// delete is tried again at the next pass.
func (w *worker) deleteDeadSlices(ctx context.Context, gw *v1alpha1.DialinGateway, dead []member.Member, now time.Time) {
	o := epslices.Options{Client: w.members.Clientset, Namespace: gw.Namespace, Gateway: gw.Name}
	deleted := make(map[member.Member]time.Time, len(dead))
	for _, mem := range dead {
		if last, ok := w.deleted[mem]; ok && now.Sub(last) < sweepInterval {
			deleted[mem] = last
			continue
		}
		if err := epslices.DeletePod(ctx, o, mem.Holder); err != nil {
			logError(ctx, err, "delete the slices of a dead member", "node", mem.Node, "holder", mem.Holder)
			continue
		}
		logf.FromContext(ctx).Info("deleted the slices of a dead member", "node", mem.Node, "holder", mem.Holder)
		deleted[mem] = now
	}
	w.deleted = deleted
}

// deleteExpiredLeases deletes each expired Lease that belongs to no current
// gateway node: its node is gone or no longer matches the nodeSelector. The
// delete carries the Lease's resourceVersion, so a Lease renewed meanwhile
// stays.
func (w *worker) deleteExpiredLeases(ctx context.Context, gw *v1alpha1.DialinGateway, current sets.Set[string],
	leases []coordinationv1.Lease, dead []member.Member) {
	names := sets.New[string]()
	for node := range current {
		names.Insert(member.LeaseName(gw.Name, node))
	}
	expired := sets.New(dead...)
	for i := range leases {
		lease := &leases[i]
		mem := member.Member{Node: lease.Annotations[member.AnnotationNode], Holder: holderOf(lease)}
		if names.Has(lease.Name) || !expired.Has(mem) {
			continue
		}
		err := w.members.Clientset.CoordinationV1().Leases(lease.Namespace).Delete(ctx, lease.Name,
			preconditions(lease.UID, lease.ResourceVersion))
		switch {
		case err == nil:
			logf.FromContext(ctx).Info("deleted the expired Lease of a node that left the gateway", "node", mem.Node, "lease", lease.Name)
		case apierrors.IsNotFound(err) || apierrors.IsConflict(err): // gone or renewed meanwhile
		default:
			logError(ctx, err, "delete an expired member Lease", "node", mem.Node, "lease", lease.Name)
		}
	}
}

// aliveNodes returns the nodes that a Lease of a live member names.
func (w *worker) aliveNodes(leases []coordinationv1.Lease) sets.Set[string] {
	alive := sets.New[string]()
	for i := range leases {
		if node := leases[i].Annotations[member.AnnotationNode]; node != "" && w.observer.Alive(node) {
			alive.Insert(node)
		}
	}
	return alive
}

// sweepSlices deletes the gateway's slices whose node label matches no
// gateway node, with one call per node label value. Such slices are left
// when a pod died before its holder reached a Lease and no new pod comes to
// its node to delete them.
func (w *worker) sweepSlices(ctx context.Context, gw *v1alpha1.DialinGateway, gatewayNodes sets.Set[string]) error {
	keep := sets.New[string]()
	for node := range gatewayNodes {
		keep.Insert(epslices.LabelValue(node))
	}
	api := w.members.Clientset.DiscoveryV1().EndpointSlices(gw.Namespace)
	selector := labels.Set{epslices.LabelGateway: gw.Name, discoveryv1.LabelManagedBy: epslices.ManagedBy}
	list, err := api.List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return err
	}
	gone := sets.New[string]()
	for i := range list.Items {
		if value, ok := list.Items[i].Labels[epslices.LabelNode]; ok && !keep.Has(value) {
			gone.Insert(value)
		}
	}
	var errs []error
	for _, value := range sets.List(gone) {
		nodeSelector := labels.Merge(selector, labels.Set{epslices.LabelNode: value})
		if err := api.DeleteCollection(ctx, metav1.DeleteOptions{},
			metav1.ListOptions{LabelSelector: nodeSelector.String()}); err != nil {
			errs = append(errs, err)
			continue
		}
		logf.FromContext(ctx).Info("deleted the slices of a node that is no gateway node", "node", value)
	}
	return errors.Join(errs...)
}

// sweepStates deletes each address-state ConfigMap of the gateway that no
// gateway node has, by its address or, behind a LoadBalancer, by its name,
// and whose recorded node is no gateway node (C34). A state that cannot be
// read records no node.
func (w *worker) sweepStates(ctx context.Context, gw *v1alpha1.DialinGateway, nodes []corev1.Node,
	gatewayNodes sets.Set[string]) error {
	wanted := sets.New(stateConfigMaps(gw, render.Endpoints(gw, nodes, nil))...)
	api := w.members.Clientset.CoreV1().ConfigMaps(gw.Namespace)
	list, err := api.List(ctx, memberObjects(gw.Name))
	if err != nil {
		return err
	}
	var errs []error
	for i := range list.Items {
		cm := &list.Items[i]
		if wanted.Has(cm.Name) || !isStateConfigMap(gw.Name, cm.Name) {
			continue
		}
		store := &addrstate.ConfigMapStore{Client: w.members.Clientset, Namespace: cm.Namespace, Gateway: gw.Name, Name: cm.Name}
		state, err := store.Load(ctx)
		if err != nil && !errors.Is(err, addrstate.ErrInvalidState) {
			errs = append(errs, err)
			continue
		}
		if gatewayNodes.Has(state.Node) {
			continue
		}
		err = api.Delete(ctx, cm.Name, preconditions(cm.UID, cm.ResourceVersion))
		switch {
		case err == nil:
			logf.FromContext(ctx).Info("deleted the address state no gateway node has", "configMap", cm.Name, "node", state.Node)
		case apierrors.IsNotFound(err) || apierrors.IsConflict(err): // gone or saved meanwhile
		default:
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// isStateConfigMap reports whether name is one of addrstate's names for
// gateway: by address or by node.
func isStateConfigMap(gateway, name string) bool {
	return strings.HasPrefix(name, gateway+"-addr-") || strings.HasPrefix(name, gateway+"-node-")
}

// memberObjects selects what the gateway's pods write with their labels:
// member Leases and address states.
func memberObjects(gateway string) metav1.ListOptions {
	return metav1.ListOptions{LabelSelector: labels.Set{gatewayLabel: gateway, managedByKey: managedByName}.String()}
}

func holderOf(lease *coordinationv1.Lease) string {
	if lease.Spec.HolderIdentity == nil {
		return ""
	}
	return *lease.Spec.HolderIdentity
}

// preconditions makes a delete apply only to the object as it was read.
func preconditions(uid types.UID, resourceVersion string) metav1.DeleteOptions {
	return metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &resourceVersion}}
}

// logError logs err unless ctx has ended: then the calls in flight fail
// because Members stops.
func logError(ctx context.Context, err error, msg string, keysAndValues ...any) {
	if ctx.Err() == nil {
		logf.FromContext(ctx).Error(err, msg, keysAndValues...)
	}
}

func orDefault(d *metav1.Duration, def time.Duration) time.Duration {
	if d == nil {
		return def
	}
	return d.Duration
}
