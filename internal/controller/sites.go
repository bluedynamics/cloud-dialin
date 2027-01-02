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
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/ports"
	"github.com/bluedynamics/cloud-dialin/internal/render"
	dialinsource "github.com/bluedynamics/cloud-dialin/internal/source"
	"github.com/bluedynamics/cloud-dialin/internal/status"
	"github.com/bluedynamics/cloud-dialin/internal/validate"
)

// SitesReconciler reconciles all sites of one gateway per request; requests are keyed by
// the gateway's namespace and name, also when the gateway does not exist. It accepts or
// rejects each site, allocates the gateway ports of the accepted sites' ports (C31),
// creates their Services, and writes the sites' status with its Events and metrics.
type SitesReconciler struct {
	Client   client.Client
	Scheme   *runtime.Scheme
	Members  MemberView           // nil: no member counts as alive; see memberAlive
	Recorder events.EventRecorder // nil: no Events

	// allocations per gateway, seeded at the gateway's first reconcile from the sites'
	// status.ports and, for ports missing there, from the slices labelled with the site.
	// mu guards the map, as reconciles of different gateways run at the same time. The
	// memory relies on leader election: one controller allocates at a time.
	mu          sync.Mutex
	allocations map[types.NamespacedName]ports.Allocation

	metrics siteMetrics
}

// Owner references with blockOwnerDeletion need update on the owner's finalizers.
// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialingateways,verbs=get;list;watch
// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialinsites,verbs=get;list;watch
// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialinsites/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialinsites/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// SetupWithManager registers the reconciler with mgr. It watches the
// gateways, the sites, the Services, the gateway pods' EndpointSlices and
// address states, and the gateways' NetworkPolicies, and maps each to its
// gateway. When Members also has memberChanges, it hears of a gateway's
// first member pass and of each member that turns alive or dead from there;
// the gateway's status, whose endpoints' ready flags the GatewayReconciler
// writes from the same MemberView, brings the changes as well.
func (r *SitesReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr)
	if mc, ok := r.Members.(memberChanges); ok {
		b = b.WatchesRawSource(source.Channel(mc.Changes(), &handler.EnqueueRequestForObject{}))
	}
	return b.
		For(&v1alpha1.DialinGateway{}).
		// The handlers map an update's old and new object, so a site that
		// moves to another gateway frees its ports at the old one.
		Watches(&v1alpha1.DialinSite{}, handler.EnqueueRequestsFromMapFunc(gatewayOfSite),
			builder.WithPredicates(servedChanged)).
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(r.gatewaysOfService)).
		Watches(&discoveryv1.EndpointSlice{}, handler.EnqueueRequestsFromMapFunc(gatewayOfSlice),
			builder.WithPredicates(predicate.NewPredicateFuncs(isGatewaySlice))).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(gatewayOfState),
			builder.WithPredicates(predicate.NewPredicateFuncs(isGatewayState))).
		Owns(&networkingv1.NetworkPolicy{}).
		Named("dialinsite").
		Complete(r)
}

// servedChanged lets a site's update through only when dialinsource.ServedChanged
// says the pods' view of it changed or its spec did. The peers' status writes
// come at every rekey and would otherwise reconcile the gateway each time;
// the controller itself writes them.
var servedChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		old, okOld := e.ObjectOld.(*v1alpha1.DialinSite)
		site, okNew := e.ObjectNew.(*v1alpha1.DialinSite)
		return !okOld || !okNew || dialinsource.ServedChanged(old, site)
	},
}

func gatewayOfSite(_ context.Context, obj client.Object) []reconcile.Request {
	site, ok := obj.(*v1alpha1.DialinSite)
	if !ok {
		return nil
	}
	return []reconcile.Request{{Namespace: site.Namespace, Name: site.Spec.GatewayRef.Name}}
}

// gatewaysOfService returns the gateways of the sites whose Service name is
// the Service's: their own Service changed, or a foreign one that blocked
// them changed or went away.
func (r *SitesReconciler) gatewaysOfService(ctx context.Context, svc client.Object) []reconcile.Request {
	var list v1alpha1.DialinSiteList
	if err := r.Client.List(ctx, &list, client.InNamespace(svc.GetNamespace())); err != nil {
		logf.FromContext(ctx).Error(err, "list sites for a Service", "namespace", svc.GetNamespace(), "service", svc.GetName())
		return nil
	}
	var reqs []reconcile.Request
	for i := range list.Items {
		if validate.ServiceName(&list.Items[i]) == svc.GetName() {
			reqs = append(reqs, gatewayOfSite(ctx, &list.Items[i])...)
		}
	}
	return reqs
}

func gatewayOfSlice(_ context.Context, slice client.Object) []reconcile.Request {
	return []reconcile.Request{{Namespace: slice.GetNamespace(), Name: slice.GetLabels()[epslices.LabelGateway]}}
}

func isGatewaySlice(slice client.Object) bool {
	l := slice.GetLabels()
	return l[discoveryv1.LabelManagedBy] == epslices.ManagedBy && l[epslices.LabelGateway] != ""
}

func gatewayOfState(_ context.Context, cm client.Object) []reconcile.Request {
	return []reconcile.Request{{Namespace: cm.GetNamespace(), Name: cm.GetLabels()[epslices.LabelGateway]}}
}

func isGatewayState(cm client.Object) bool {
	l := cm.GetLabels()
	return l[managedByKey] == managedByName && l[epslices.LabelGateway] != "" && isStateConfigMap(l[epslices.LabelGateway], cm.GetName())
}

// Reconcile handles all sites of one gateway:
//  1. It lists the gateway's sites and orders them with validate.Older.
//  2. A missing gateway gives every site Accepted=False (GatewayNotFound), a
//     gateway that fails validate.Gateway GatewayInvalid.
//  3. It accepts each site in that order. A site needs a valid spec
//     (InvalidSpec), no conflict with a site accepted before it (Conflict),
//     and no Service of its name that it does not own (ServiceNameConflict).
//  4. It allocates the ports of the accepted sites; a site with a port left
//     without one is not accepted (PortRangeExhausted).
//  5. It creates or updates each accepted site's Service and records the
//     Service's name and the gateway ports in the site's status.
//  6. It deletes each Service a site controls but neither its spec nor its
//     status names, as after a change of spec.service.name once the new
//     Service exists and status.serviceName says so (C48).
//  7. It applies the gateway's callers' NetworkPolicy for the accepted
//     sites, or deletes it when spec.networkPolicy.enabled is false.
//  8. It computes each accepted site's status from the gateway pods'
//     address states with status.Site, gives each other site Ready=False
//     (NotAccepted), and exports the site metrics.
//  9. It writes each site's status that changed, and emits an Event for
//     each condition the write changed.
//
// Steps 7 and 8 come right after step 5. A gateway that is missing or
// invalid leaves the policy as it is.
//
// A site that loses acceptance keeps its allocation and the Service it
// names; only a deleted site or a removed port frees an allocation.
func (r *SitesReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ctx = logf.IntoContext(ctx, logf.FromContext(ctx).WithValues("gateway", req.Name, "namespace", req.Namespace))
	sites, err := r.sitesOf(ctx, req.NamespacedName)
	if err != nil {
		return ctrl.Result{}, err
	}
	befores := make([]*v1alpha1.DialinSite, len(sites))
	for i, site := range sites {
		befores[i] = site.DeepCopy()
	}
	// A failed step leaves the statuses it already decided to be written.
	err = r.reconcile(ctx, req.NamespacedName, sites)
	err = errors.Join(err, r.deleteUnnamedServices(ctx, req.Namespace, sites))
	conflicts, writeErr := r.writeStatuses(ctx, befores, sites)
	err = errors.Join(err, writeErr)
	if err == nil && conflicts > 0 {
		return ctrl.Result{RequeueAfter: statusConflictRetry}, nil
	}
	return ctrl.Result{}, err
}

// sitesOf returns the sites of the gateway key, ordered with validate.Older.
func (r *SitesReconciler) sitesOf(ctx context.Context, key types.NamespacedName) ([]*v1alpha1.DialinSite, error) {
	var list v1alpha1.DialinSiteList
	if err := r.Client.List(ctx, &list, client.InNamespace(key.Namespace)); err != nil {
		return nil, fmt.Errorf("list sites: %w", err)
	}
	var sites []*v1alpha1.DialinSite
	for i := range list.Items {
		if list.Items[i].Spec.GatewayRef.Name == key.Name {
			sites = append(sites, &list.Items[i])
		}
	}
	slices.SortFunc(sites, func(a, b *v1alpha1.DialinSite) int {
		switch {
		case validate.Older(a, b):
			return -1
		case validate.Older(b, a):
			return 1
		}
		return 0
	})
	return sites, nil
}

// reconcile does steps 2 to 5 of Reconcile on sites and leaves their status
// in them.
func (r *SitesReconciler) reconcile(ctx context.Context, key types.NamespacedName, sites []*v1alpha1.DialinSite) error {
	var gw v1alpha1.DialinGateway
	err := r.Client.Get(ctx, key, &gw)
	if apierrors.IsNotFound(err) {
		// The sites' status keeps their allocation, so a gateway that comes
		// back seeds it again.
		r.forget(key)
		rejectAll(sites, v1alpha1.ReasonGatewayNotFound, fmt.Sprintf("gateway %q not found", key.Name))
		r.observe(key, nil, nil, sites)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read gateway: %w", err)
	}
	if errs := validate.Gateway(&gw); len(errs) > 0 {
		rejectAll(sites, v1alpha1.ReasonGatewayInvalid, fmt.Sprintf("gateway %q is invalid: %v", key.Name, errs.ToAggregate()))
		r.observe(key, nil, nil, sites)
		return nil
	}
	candidates, err := r.accept(ctx, &gw, sites)
	if err != nil {
		return err
	}
	served, alloc, err := r.allocate(ctx, &gw, sites, candidates)
	if err != nil {
		return err
	}
	err = errors.Join(r.serve(ctx, served, alloc), r.callersPolicy(ctx, &gw, served, alloc))
	states, stateErr := r.states(ctx, &gw)
	if stateErr != nil {
		return errors.Join(err, stateErr)
	}
	r.observe(key, &gw, states, sites)
	return err
}

// states returns the gateway pods' address states, read from the ConfigMaps
// the gateway's status.endpoints name, so a state left under an old address
// no longer counts. A state that cannot be parsed is left out.
func (r *SitesReconciler) states(ctx context.Context, gw *v1alpha1.DialinGateway) ([]addrstate.State, error) {
	var list corev1.ConfigMapList
	if err := r.Client.List(ctx, &list, client.InNamespace(gw.Namespace),
		client.MatchingLabels{epslices.LabelGateway: gw.Name, managedByKey: managedByName}); err != nil {
		return nil, fmt.Errorf("list address states: %w", err)
	}
	wanted := sets.New(stateConfigMaps(gw, gw.Status.Endpoints)...)
	var states []addrstate.State
	for i := range list.Items {
		if !wanted.Has(list.Items[i].Name) {
			continue
		}
		state, err := addrstate.FromConfigMap(&list.Items[i])
		if err != nil {
			logf.FromContext(ctx).Error(err, "leaving out an address state", "configMap", list.Items[i].Name)
			continue
		}
		states = append(states, state)
	}
	return states, nil
}

// observe does step 8 for the sites of gateway key; gw is nil when it is
// missing or invalid, and then no site is accepted.
func (r *SitesReconciler) observe(key types.NamespacedName, gw *v1alpha1.DialinGateway,
	states []addrstate.State, sites []*v1alpha1.DialinSite) {
	var in status.Inputs
	if gw != nil {
		zones := make(map[string]string, len(gw.Status.Endpoints))
		for _, ep := range gw.Status.Endpoints {
			zones[ep.Node] = ep.Zone
		}
		in = status.Inputs{
			Gateway: gw,
			States:  states,
			Alive:   memberAlive(r.Members, gw),
			Zone:    func(node string) string { return zones[node] },
		}
	}
	held := map[string]map[string]int{} // site name → peer public key → live members holding it
	for _, site := range sites {
		if gw == nil || !meta.IsStatusConditionTrue(site.Status.Conditions, v1alpha1.ConditionAccepted) {
			status.SetNotAccepted(site)
			continue
		}
		result := status.Site(site, site.Status, in)
		status.SetSite(site, result)
		held[site.Name] = result.HeldPods
	}
	r.metrics.export(key, sites, held)
}

// callersPolicy does step 7. It never takes over or deletes a policy of the
// name that the gateway does not control.
func (r *SitesReconciler) callersPolicy(ctx context.Context, gw *v1alpha1.DialinGateway,
	served []*v1alpha1.DialinSite, alloc ports.Allocation) error {
	name := render.CallersPolicyName(gw.Name)
	var existing networkingv1.NetworkPolicy
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: name}, &existing)
	found := err == nil
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("read NetworkPolicy %s: %w", name, err)
	}
	if found && !metav1.IsControlledBy(&existing, gw) {
		logf.FromContext(ctx).Info("a NetworkPolicy the gateway does not control has the name of its callers' policy; leaving it as it is",
			"name", name)
		if !policyEnabled(gw) {
			return nil
		}
		return fmt.Errorf("NetworkPolicy %s exists and is not controlled by gateway %s", name, gw.Name)
	}
	if !policyEnabled(gw) {
		if !found {
			return nil
		}
		// The precondition spares a policy of the same name created since.
		err := r.Client.Delete(ctx, &existing, client.Preconditions{UID: &existing.UID})
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("delete NetworkPolicy %s: %w", name, err)
		}
		logf.FromContext(ctx).Info("deleted the callers' NetworkPolicy; spec.networkPolicy.enabled is false", "name", name)
		return nil
	}

	sites := make([]render.SitePorts, 0, len(served))
	for _, site := range served {
		sp := render.SitePorts{Site: site}
		for _, p := range site.Spec.Ports {
			sp.GatewayPorts = append(sp.GatewayPorts, alloc[ports.Key{Site: site.Name, Port: p.Name}])
		}
		sites = append(sites, sp)
	}
	want := render.CallersPolicy(gw, sites)
	pol := &networkingv1.NetworkPolicy{}
	return applier{client: r.Client, scheme: r.Scheme}.apply(ctx, gw, want, pol, func() { pol.Spec = want.Spec })
}

// policyEnabled tells whether spec.networkPolicy.enabled is true; the API
// server defaults it to true.
func policyEnabled(gw *v1alpha1.DialinGateway) bool {
	return gw.Spec.NetworkPolicy.Enabled == nil || *gw.Spec.NetworkPolicy.Enabled
}

// accept does step 3: it returns the sites that pass it, in order, and sets
// Accepted=False on the others.
func (r *SitesReconciler) accept(ctx context.Context, gw *v1alpha1.DialinGateway,
	sites []*v1alpha1.DialinSite) ([]*v1alpha1.DialinSite, error) {
	var candidates []*v1alpha1.DialinSite
	var accepted []v1alpha1.DialinSite // as validate.Conflicts takes them
	for _, site := range sites {
		if errs := validate.Site(site, gw); len(errs) > 0 {
			setAccepted(site, metav1.ConditionFalse, v1alpha1.ReasonInvalidSpec, errs.ToAggregate().Error())
			continue
		}
		if errs := validate.Conflicts(site, accepted); len(errs) > 0 {
			setAccepted(site, metav1.ConditionFalse, v1alpha1.ReasonConflict, errs.ToAggregate().Error())
			continue
		}
		foreign, err := r.foreignService(ctx, site)
		if err != nil {
			return nil, err
		}
		if foreign {
			setAccepted(site, metav1.ConditionFalse, v1alpha1.ReasonServiceNameConflict,
				fmt.Sprintf("Service %s exists and is not owned by the site", validate.ServiceName(site)))
			continue
		}
		candidates = append(candidates, site)
		accepted = append(accepted, *site)
	}
	return candidates, nil
}

// foreignService tells whether a Service with the site's Service name exists
// that the site does not control.
func (r *SitesReconciler) foreignService(ctx context.Context, site *v1alpha1.DialinSite) (bool, error) {
	var svc corev1.Service
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: site.Namespace, Name: validate.ServiceName(site)}, &svc)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read Service %s: %w", validate.ServiceName(site), err)
	}
	return !metav1.IsControlledBy(&svc, site), nil
}

// allocate does step 4: it allocates the ports of the candidates, keeps the
// gateway's new allocation and returns it with the candidates whose ports
// all have one. The others get Accepted=False.
func (r *SitesReconciler) allocate(ctx context.Context, gw *v1alpha1.DialinGateway, sites,
	candidates []*v1alpha1.DialinSite) ([]*v1alpha1.DialinSite, ports.Allocation, error) {
	key := client.ObjectKeyFromObject(gw)
	current, fromSlices, err := r.allocation(ctx, key, sites)
	if err != nil {
		return nil, nil, err
	}
	var want []ports.Key
	for _, site := range candidates {
		want = append(want, keysOf(site)...)
	}
	// The API server fills in both ends of the range.
	portRange := ports.Range{From: *gw.Spec.ForwardPortRange.From, To: *gw.Spec.ForwardPortRange.To}
	alloc, unserved := ports.Allocate(portRange, current, want, fromSlices)
	r.store(key, alloc)
	for k, port := range alloc {
		if _, had := current[k]; !had {
			logf.FromContext(ctx).Info("allocated a gateway port", "site", k.Site, "port", k.Port, "gatewayPort", port)
		}
	}

	missing := map[string][]string{} // site name → its ports without a gateway port
	for _, k := range unserved {
		missing[k.Site] = append(missing[k.Site], k.Port)
	}
	var served []*v1alpha1.DialinSite
	for _, site := range candidates {
		if names, ok := missing[site.Name]; ok {
			setAccepted(site, metav1.ConditionFalse, v1alpha1.ReasonPortRangeExhausted,
				fmt.Sprintf("forwardPortRange %d-%d of gateway %q has no free port for the ports %s",
					portRange.From, portRange.To, gw.Name, strings.Join(names, ", ")))
			continue
		}
		served = append(served, site)
	}
	return served, alloc, nil
}

// allocation returns the gateway's allocation without the ports of deleted
// sites and removed ports. At the gateway's first reconcile it seeds the
// allocation from the sites' status.ports, and also returns the ports the
// gateway's slices carry, by site and port name, for the ports missing there.
func (r *SitesReconciler) allocation(ctx context.Context, key types.NamespacedName,
	sites []*v1alpha1.DialinSite) (current, fromSlices ports.Allocation, err error) {
	exists := sets.New[ports.Key]()
	for _, site := range sites {
		exists.Insert(keysOf(site)...)
	}
	current, ok := r.stored(key)
	if !ok {
		current = seed(sites, exists)
		if fromSlices, err = r.slicePorts(ctx, key); err != nil {
			return nil, nil, err
		}
	}
	maps.DeleteFunc(current, func(k ports.Key, _ int32) bool { return !exists.Has(k) })
	return current, fromSlices, nil
}

// seed returns the allocation the sites' status.ports record for the ports
// in exists. A gateway port recorded twice, as after a site moved between
// gateways, stays with the older site.
func seed(sites []*v1alpha1.DialinSite, exists sets.Set[ports.Key]) ports.Allocation {
	alloc := ports.Allocation{}
	used := sets.New[int32]()
	for _, site := range sites {
		for _, p := range site.Status.Ports {
			k := ports.Key{Site: site.Name, Port: p.Name}
			if exists.Has(k) && !used.Has(p.GatewayPort) {
				alloc[k] = p.GatewayPort
				used.Insert(p.GatewayPort)
			}
		}
	}
	return alloc
}

// slicePorts returns the gateway ports the gateway's slices carry, by the
// slice's site label and the port's name. A slice without that label is a
// pod's slice of the WireGuard Service and carries none.
func (r *SitesReconciler) slicePorts(ctx context.Context, key types.NamespacedName) (ports.Allocation, error) {
	var list discoveryv1.EndpointSliceList
	if err := r.Client.List(ctx, &list, client.InNamespace(key.Namespace), client.MatchingLabels{
		discoveryv1.LabelManagedBy: epslices.ManagedBy,
		epslices.LabelGateway:      key.Name,
	}); err != nil {
		return nil, fmt.Errorf("list EndpointSlices: %w", err)
	}
	out := ports.Allocation{}
	for _, slice := range list.Items {
		site, ok := slice.Labels[epslices.LabelSite]
		if !ok {
			continue
		}
		for _, p := range slice.Ports {
			if p.Name != nil && p.Port != nil {
				out[ports.Key{Site: site, Port: *p.Name}] = *p.Port
			}
		}
	}
	return out, nil
}

// serve does step 5 for the sites alloc serves completely: their Services,
// Accepted=True, status.serviceName and status.ports. A site whose Service
// fails keeps its status; the others go on.
func (r *SitesReconciler) serve(ctx context.Context, sites []*v1alpha1.DialinSite, alloc ports.Allocation) error {
	var errs []error
	for _, site := range sites {
		gatewayPorts := make(map[string]int32, len(site.Spec.Ports))
		statusPorts := make([]v1alpha1.SitePortStatus, 0, len(site.Spec.Ports))
		for _, p := range site.Spec.Ports {
			port := alloc[ports.Key{Site: site.Name, Port: p.Name}]
			gatewayPorts[p.Name] = port
			statusPorts = append(statusPorts, v1alpha1.SitePortStatus{Name: p.Name, GatewayPort: port})
		}
		want, svc := render.SiteService(site, gatewayPorts), &corev1.Service{}
		if err := (applier{client: r.Client, scheme: r.Scheme}).apply(ctx, site, want, svc, func() {
			svc.Spec.Type = want.Spec.Type
			svc.Spec.Selector = nil
			svc.Spec.Ports = want.Spec.Ports
		}); err != nil {
			errs = append(errs, fmt.Errorf("site %s: %w", site.Name, err))
			continue
		}
		setAccepted(site, metav1.ConditionTrue, v1alpha1.ReasonAccepted,
			"the site is valid, conflicts with no older site and has a gateway port for every port")
		site.Status.ServiceName = want.Name
		site.Status.Ports = statusPorts
	}
	return errors.Join(errs...)
}

// deleteUnnamedServices does step 6. It deletes only a Service whose
// controller is one of the sites, so a Service of an old name that someone
// else created stays. A Service that the site's status names stays too: a
// renamed site keeps serving through it until step 5 has applied the new
// Service, and a rename that is rejected or fails leaves the site served.
func (r *SitesReconciler) deleteUnnamedServices(ctx context.Context, namespace string, sites []*v1alpha1.DialinSite) error {
	var list corev1.ServiceList
	if err := r.Client.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("list Services: %w", err)
	}
	byUID := make(map[types.UID]*v1alpha1.DialinSite, len(sites))
	for _, site := range sites {
		byUID[site.UID] = site
	}
	var errs []error
	for i := range list.Items {
		svc := &list.Items[i]
		ref := metav1.GetControllerOf(svc)
		if ref == nil {
			continue
		}
		site, ok := byUID[ref.UID]
		if !ok || svc.Name == validate.ServiceName(site) || svc.Name == site.Status.ServiceName {
			continue
		}
		// The precondition spares a Service of the same name created since.
		err := r.Client.Delete(ctx, svc, client.Preconditions{UID: &svc.UID})
		if client.IgnoreNotFound(err) != nil {
			errs = append(errs, fmt.Errorf("delete Service %s of site %s: %w", svc.Name, site.Name, err))
			continue
		}
		logf.FromContext(ctx).Info("deleted a Service the site no longer names", "site", site.Name, "service", svc.Name)
	}
	return errors.Join(errs...)
}

// writeStatuses writes the status of each site whose status differs from
// its copy in befores, so a reconcile that changes nothing writes nothing,
// and emits the Events of the conditions each write changed. It returns the
// number of writes that met a conflict.
func (r *SitesReconciler) writeStatuses(ctx context.Context, befores, sites []*v1alpha1.DialinSite) (conflicts int, err error) {
	var errs []error
	for i, site := range sites {
		if equality.Semantic.DeepEqual(befores[i].Status, site.Status) {
			continue
		}
		written, conflict, err := patchStatus(ctx, r.Client, site, befores[i])
		if conflict {
			conflicts++
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("write status of site %s: %w", site.Name, err))
		}
		if written {
			recordEvents(r.Recorder, site, befores[i].Status.Conditions, site.Status.Conditions)
		}
	}
	return conflicts, errors.Join(errs...)
}

func (r *SitesReconciler) stored(key types.NamespacedName) (ports.Allocation, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	alloc, ok := r.allocations[key]
	return maps.Clone(alloc), ok
}

func (r *SitesReconciler) store(key types.NamespacedName, alloc ports.Allocation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.allocations == nil {
		r.allocations = map[types.NamespacedName]ports.Allocation{}
	}
	r.allocations[key] = alloc
}

func (r *SitesReconciler) forget(key types.NamespacedName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.allocations, key)
}

// keysOf returns the allocation keys of the site's ports, in spec order.
func keysOf(site *v1alpha1.DialinSite) []ports.Key {
	keys := make([]ports.Key, 0, len(site.Spec.Ports))
	for _, p := range site.Spec.Ports {
		keys = append(keys, ports.Key{Site: site.Name, Port: p.Name})
	}
	return keys
}

func rejectAll(sites []*v1alpha1.DialinSite, reason, message string) {
	for _, site := range sites {
		setAccepted(site, metav1.ConditionFalse, reason, message)
	}
}

func setAccepted(site *v1alpha1.DialinSite, accepted metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionAccepted,
		Status:             accepted,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: site.Generation,
	})
}
