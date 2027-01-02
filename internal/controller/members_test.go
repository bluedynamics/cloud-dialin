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

package controller_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/controller"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/k8stest"
	"github.com/bluedynamics/cloud-dialin/internal/member"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
)

// leaseDuration is the member Lease duration of the gateways and Leases of
// the member tests: the shortest the renew interval's floor of 1 s allows.
const leaseDuration = 3 * time.Second

// startMembers runs Members and a GatewayReconciler that uses it for ns, and
// returns the manager's cached client.
func startMembers(t *testing.T, ns string) client.Client {
	t.Helper()
	var cached client.Client
	startManager(t, ns, func(mgr ctrl.Manager) error {
		cs, err := kubernetes.NewForConfig(mgr.GetConfig())
		if err != nil {
			return err
		}
		members := &controller.Members{Client: mgr.GetClient(), Clientset: cs}
		if err := mgr.Add(members); err != nil {
			return err
		}
		cached = mgr.GetClient()
		return (&controller.GatewayReconciler{
			Client:  mgr.GetClient(),
			Reader:  mgr.GetAPIReader(),
			Scheme:  mgr.GetScheme(),
			Image:   testImage,
			Members: members,
		}).SetupWithManager(mgr)
	})
	return cached
}

// waitCached waits until the manager's cache holds node, so the controller
// counts it among the gateway's nodes from its first pass on.
func waitCached(t *testing.T, cached client.Client, node *corev1.Node) {
	t.Helper()
	eventually(t, func(c *assert.CollectT) {
		assert.NoError(c, cached.Get(context.Background(), client.ObjectKeyFromObject(node), &corev1.Node{}))
	})
}

// memberGateway is newGateway with a member Lease of leaseDuration, renewed
// every second.
func memberGateway(ns string) *v1alpha1.DialinGateway {
	gw := newGateway(ns, nextNodePort())
	gw.Spec.MemberLease = v1alpha1.MemberLeaseSpec{
		Duration:      &metav1.Duration{Duration: leaseDuration},
		RenewInterval: &metav1.Duration{Duration: time.Second},
	}
	return gw
}

// memberLease is the member Lease of gateway main on node, as a pod start
// with identity holder writes it, with a duration of leaseDuration.
func memberLease(ns, node, holder string) *coordinationv1.Lease {
	return &coordinationv1.Lease{
		Namespace: ns, Name: member.LeaseName("main", node),
		Labels: map[string]string{
			"dialin.bluedynamics.eu/gateway": "main",
			"app.kubernetes.io/managed-by":   "cloud-dialin",
		},
		Annotations: map[string]string{member.AnnotationNode: node},
		Spec: coordinationv1.LeaseSpec{
			HolderIdentity:       new(holder),
			LeaseDurationSeconds: new(int32(leaseDuration / time.Second)),
			RenewTime:            new(metav1.NewMicroTime(time.Now())),
		},
	}
}

// renewLease sets the Lease's renewTime to now, as its pod does.
func renewLease(c assert.TestingT, ns, name string) {
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"renewTime": metav1.NewMicroTime(time.Now())}})
	if !assert.NoError(c, err) {
		return
	}
	assert.NoError(c, env.Client.Patch(context.Background(), &coordinationv1.Lease{Namespace: ns, Name: name},
		client.RawPatch(types.MergePatchType, patch)))
}

// testSlice is the slice that pod start pod on node writes for site at
// gateway main.
func testSlice(ns, site, node, pod string) *discoveryv1.EndpointSlice {
	return gatewaySlice(ns, "main", site, node, pod)
}

func gatewaySlice(ns, gateway, site, node, pod string) *discoveryv1.EndpointSlice {
	return epslices.Build(epslices.Desired{
		Site: site, ServiceName: site, Ports: []sites.Port{{Name: "http", GatewayPort: 20000}}, Ready: true,
	}, epslices.Options{
		Namespace: ns, Gateway: gateway, Node: node, Identity: pod, PodIP: netip.MustParseAddr("10.244.0.10"),
	})
}

// wireGuardSlice is the slice of the WireGuard Service that the pod of gateway
// main on node writes.
func wireGuardSlice(ns, node string) *discoveryv1.EndpointSlice {
	return epslices.BuildGateway(epslices.Options{
		Namespace: ns, Gateway: "main", Node: node, PodIP: netip.MustParseAddr("10.244.0.10"), GatewayPort: 51820,
	})
}

// exists reports whether the API server has the object.
func exists(ns, name string, obj client.Object) bool {
	return env.Client.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, obj) == nil
}

// memberUp returns the value of dialin_gateway_member_up for gateway main in
// ns and node, and whether that series exists.
func memberUp(c assert.TestingT, ns, node string) (float64, bool) {
	for _, p := range memberUpSeries(c, ns) {
		if p.node == node {
			return p.value, true
		}
	}
	return 0, false
}

type memberUpPoint struct {
	node  string
	value float64
}

// memberUpSeries returns the series of dialin_gateway_member_up in ns.
func memberUpSeries(c assert.TestingT, ns string) []memberUpPoint {
	families, err := metrics.Registry.Gather()
	assert.NoError(c, err)
	var out []memberUpPoint
	for _, f := range families {
		if f.GetName() != "dialin_gateway_member_up" {
			continue
		}
		for _, m := range f.GetMetric() {
			series := map[string]string{}
			for _, l := range m.GetLabel() {
				series[l.GetName()] = l.GetValue()
			}
			if series["namespace"] == ns {
				out = append(out, memberUpPoint{node: series["node"], value: m.GetGauge().GetValue()})
			}
		}
	}
	return out
}

// endpointReady returns the ready flag of node's entry in the gateway's
// status, and whether the entry exists.
func endpointReady(c assert.TestingT, ns, node string) (bool, bool) {
	for _, ep := range gatewayOf(c, ns).Status.Endpoints {
		if ep.Node == node {
			return ep.Ready, true
		}
	}
	return false, false
}

// gw-old's slices go once its Lease expired, all of them; the slice of the
// pod start that came after it stays.
func TestDeadMembersSlicesGoAndTheNewPodsStay(t *testing.T) {
	ns := newNamespace(t)
	cached := startMembers(t, ns)
	node := createNode(t, ns, "a", gatewayNode(ns, ""), nil)
	waitCached(t, cached, node)
	create(t, memberGateway(ns))
	oldSlices := []*discoveryv1.EndpointSlice{
		testSlice(ns, "acme", node.Name, "gw-old"),
		testSlice(ns, "other", node.Name, "gw-old"),
		testSlice(ns, "third", node.Name, "gw-old"),
	}
	newSlice := testSlice(ns, "fourth", node.Name, "gw-new")
	for _, s := range append(oldSlices, newSlice) {
		create(t, s)
	}

	created := time.Now()
	create(t, memberLease(ns, node.Name, "gw-old"))
	eventuallyWithin(t, leaseDuration+3*time.Second, func(c *assert.CollectT) {
		for _, s := range oldSlices {
			absent(c, ns, s.Name, &discoveryv1.EndpointSlice{})
		}
	})
	assert.GreaterOrEqual(t, time.Since(created), leaseDuration, "dead only after the Lease's duration")
	require.Never(t, func() bool { return !exists(ns, newSlice.Name, &discoveryv1.EndpointSlice{}) },
		3*time.Second, 50*time.Millisecond, "the slice of the new pod start stays")
}

func TestLeaseOfARemovedNodeIsDeleted(t *testing.T) {
	ns := newNamespace(t)
	cached := startMembers(t, ns)
	leaving := createNode(t, ns, "a", gatewayNode(ns, ""), nil)
	staying := createNode(t, ns, "b", gatewayNode(ns, ""), nil)
	waitCached(t, cached, leaving)
	waitCached(t, cached, staying)
	create(t, memberGateway(ns))
	leavingLease := memberLease(ns, leaving.Name, "gw-a")
	stayingLease := memberLease(ns, staying.Name, "gw-b")
	create(t, leavingLease)
	create(t, stayingLease)
	updateNode(t, leaving.Name, func(n *corev1.Node) { delete(n.Labels, selectorLabel) })

	// While its pod renews it, the Lease of the node that left stays; the
	// Lease of the staying node expires meanwhile.
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, ns, leavingLease.Name)
		up, ok := memberUp(c, ns, staying.Name)
		assert.True(c, ok)
		assert.Zero(c, up, "the staying node's member is dead")
		_, ok = memberUp(c, ns, leaving.Name)
		assert.False(c, ok, "the series of a node that left the gateway goes")
	})

	lastRenewal := time.Now()
	renewLease(t, ns, leavingLease.Name)
	eventuallyWithin(t, leaseDuration+3*time.Second, func(c *assert.CollectT) {
		absent(c, ns, leavingLease.Name, &coordinationv1.Lease{})
	})
	assert.GreaterOrEqual(t, time.Since(lastRenewal), leaseDuration, "deleted only once expired")
	get(t, ns, stayingLease.Name, &coordinationv1.Lease{})
}

func TestStateOfAGoneAddressIsDeleted(t *testing.T) {
	ns := newNamespace(t)
	cached := startMembers(t, ns)
	cs, err := kubernetes.NewForConfig(env.Config)
	require.NoError(t, err)
	node := createNode(t, ns, "a", gatewayNode(ns, ""), nil, "203.0.113.1")
	other := createNode(t, ns, "b", nil, nil, "203.0.113.7")
	waitCached(t, cached, node)
	waitCached(t, cached, other)

	save := func(addr, recorded string) string {
		store := &addrstate.ConfigMapStore{
			Client: cs, Namespace: ns, Gateway: "main", Name: addrstate.ConfigMapName("main", netip.MustParseAddr(addr)),
		}
		require.NoError(t, store.Save(t.Context(), addrstate.State{Node: recorded}))
		return store.Name
	}
	served := save("203.0.113.1", node.Name)
	moved := save("203.0.113.8", node.Name)       // the node still serves the gateway
	gone := save("203.0.113.9", ns+"-gone")       // no such node
	unselected := save("203.0.113.7", other.Name) // the node does not match the gateway
	unreadable := &corev1.ConfigMap{
		Namespace: ns, Name: addrstate.ConfigMapName("main", netip.MustParseAddr("203.0.113.6")),
		Labels: map[string]string{"dialin.bluedynamics.eu/gateway": "main", "app.kubernetes.io/managed-by": "cloud-dialin"},
		Data:   map[string]string{"state.json": "{"},
	}
	create(t, unreadable)
	foreign := &corev1.ConfigMap{ // the gateway's labels, but no address state
		Namespace: ns, Name: "main-a",
		Labels: map[string]string{"dialin.bluedynamics.eu/gateway": "main", "app.kubernetes.io/managed-by": "cloud-dialin"},
	}
	create(t, foreign)

	create(t, memberGateway(ns))
	eventually(t, func(c *assert.CollectT) {
		for _, name := range []string{gone, unselected, unreadable.Name} {
			absent(c, ns, name, &corev1.ConfigMap{})
		}
	})
	require.Never(t, func() bool {
		for _, name := range []string{served, moved, foreign.Name} {
			if !exists(ns, name, &corev1.ConfigMap{}) {
				return true
			}
		}
		return false
	}, time.Second, 50*time.Millisecond)
}

// A slice whose node is no gateway node and has no live member goes, also
// when no Lease names its pod: the pod died before its Lease was written.
func TestSlicesOfAGoneNodeAreDeleted(t *testing.T) {
	ns := newNamespace(t)
	cached := startMembers(t, ns)
	node := createNode(t, ns, "a", gatewayNode(ns, ""), nil)
	unselected := createNode(t, ns, "b", nil, nil)
	waitCached(t, cached, node)
	waitCached(t, cached, unselected)
	leaving := memberLease(ns, ns+"-leaving", "gw-leaving")
	leaving.Spec.LeaseDurationSeconds = new(int32(3600)) // alive throughout the test
	create(t, leaving)

	kept := []*discoveryv1.EndpointSlice{
		testSlice(ns, "acme", node.Name, "gw-a"),
		testSlice(ns, "acme", ns+"-leaving", "gw-leaving"),
		gatewaySlice(ns, "second", "third", ns+"-gone", "gw-second"),
	}
	deleted := []*discoveryv1.EndpointSlice{
		testSlice(ns, "acme", ns+"-gone", "gw-gone"),
		testSlice(ns, "other", ns+"-gone", "gw-gone"),
		testSlice(ns, "acme", unselected.Name, "gw-b"),
	}
	for _, s := range append(kept, deleted...) {
		create(t, s)
	}

	create(t, memberGateway(ns))
	eventually(t, func(c *assert.CollectT) {
		for _, s := range deleted {
			absent(c, ns, s.Name, &discoveryv1.EndpointSlice{})
		}
	})
	require.Never(t, func() bool {
		for _, s := range kept {
			if !exists(ns, s.Name, &discoveryv1.EndpointSlice{}) {
				return true
			}
		}
		return false
	}, time.Second, 50*time.Millisecond)
}

// setReady gives node the Ready condition status and waits until the
// controller's cache has it, so the first sweep judges the node by it.
func setReady(t *testing.T, cached client.Client, node *corev1.Node, status corev1.ConditionStatus) {
	t.Helper()
	var n corev1.Node
	require.NoError(t, env.Client.Get(t.Context(), client.ObjectKeyFromObject(node), &n))
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}}
	require.NoError(t, env.Client.Status().Update(t.Context(), &n))
	eventually(t, func(c *assert.CollectT) {
		var got corev1.Node
		if assert.NoError(c, cached.Get(context.Background(), client.ObjectKeyFromObject(node), &got)) {
			assert.Equal(c, n.Status.Conditions[0].Status, readyStatus(&got))
		}
	})
}

func readyStatus(n *corev1.Node) corev1.ConditionStatus {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status
		}
	}
	return ""
}

// A gateway node that failed keeps no slices unless its member is alive: a
// pod start that died before its Lease named it leaves slices that no delete
// for a dead holder selects, and no new start on a failed node clears them.
// A node that is ready, or whose Ready condition is unknown to the API, keeps
// its slices: a pod there may be starting.
func TestSlicesOfAFailedNodeAreDeleted(t *testing.T) {
	ns := newNamespace(t)
	cached := startMembers(t, ns)
	failed := createNode(t, ns, "failed", gatewayNode(ns, ""), nil)
	unknown := createNode(t, ns, "unknown", gatewayNode(ns, ""), nil)
	failedAlive := createNode(t, ns, "failed-alive", gatewayNode(ns, ""), nil)
	ready := createNode(t, ns, "ready", gatewayNode(ns, ""), nil)
	unreported := createNode(t, ns, "unreported", gatewayNode(ns, ""), nil)
	setReady(t, cached, failed, corev1.ConditionFalse)
	setReady(t, cached, unknown, corev1.ConditionUnknown)
	setReady(t, cached, failedAlive, corev1.ConditionFalse)
	setReady(t, cached, ready, corev1.ConditionTrue)
	waitCached(t, cached, unreported)
	alive := memberLease(ns, failedAlive.Name, "gw-failed-alive")
	alive.Spec.LeaseDurationSeconds = new(int32(3600)) // alive throughout the test
	create(t, alive)

	deleted := []*discoveryv1.EndpointSlice{
		testSlice(ns, "acme", failed.Name, "gw-failed"),
		testSlice(ns, "other", failed.Name, "gw-failed"),
		testSlice(ns, "acme", unknown.Name, "gw-unknown"),
	}
	kept := []*discoveryv1.EndpointSlice{
		testSlice(ns, "acme", failedAlive.Name, "gw-failed-alive-earlier"),
		testSlice(ns, "acme", ready.Name, "gw-ready"),
		testSlice(ns, "acme", unreported.Name, "gw-unreported"),
	}
	for _, s := range append(kept, deleted...) {
		create(t, s)
	}

	create(t, memberGateway(ns))
	eventually(t, func(c *assert.CollectT) {
		for _, s := range deleted {
			absent(c, ns, s.Name, &discoveryv1.EndpointSlice{})
		}
	})
	require.Never(t, func() bool {
		for _, s := range kept {
			if !exists(ns, s.Name, &discoveryv1.EndpointSlice{}) {
				return true
			}
		}
		return false
	}, time.Second, 50*time.Millisecond)
}

// The slice of the WireGuard Service stays on a node that only failed: its pod
// may still carry tunnels when the node is back, and without the endpoint
// kube-proxy deletes their flows. It goes when the node has left the gateway
// and has no live member. The site slices beside it go in both cases, which
// also shows that the sweep has been at the failed nodes.
func TestWireGuardSliceGoesOnlyWithItsNode(t *testing.T) {
	ns := newNamespace(t)
	cached := startMembers(t, ns)
	failed := createNode(t, ns, "failed", gatewayNode(ns, ""), nil)
	unknown := createNode(t, ns, "unknown", gatewayNode(ns, ""), nil)
	ready := createNode(t, ns, "ready", gatewayNode(ns, ""), nil)
	unselected := createNode(t, ns, "unselected", nil, nil)
	setReady(t, cached, failed, corev1.ConditionFalse)
	setReady(t, cached, unknown, corev1.ConditionUnknown)
	setReady(t, cached, ready, corev1.ConditionTrue)
	setReady(t, cached, unselected, corev1.ConditionTrue)
	leaving := memberLease(ns, ns+"-leaving", "gw-leaving")
	leaving.Spec.LeaseDurationSeconds = new(int32(3600)) // alive throughout the test
	create(t, leaving)

	deleted := []*discoveryv1.EndpointSlice{
		testSlice(ns, "acme", failed.Name, "gw-failed"),
		testSlice(ns, "acme", unknown.Name, "gw-unknown"),
		testSlice(ns, "acme", unselected.Name, "gw-unselected"),
		wireGuardSlice(ns, unselected.Name),
		wireGuardSlice(ns, ns+"-gone"), // the one slice of its node
	}
	kept := []*discoveryv1.EndpointSlice{
		wireGuardSlice(ns, failed.Name),
		wireGuardSlice(ns, unknown.Name),
		wireGuardSlice(ns, ready.Name),
		wireGuardSlice(ns, ns+"-leaving"),
	}
	for _, s := range append(kept, deleted...) {
		create(t, s)
	}

	create(t, memberGateway(ns))
	eventually(t, func(c *assert.CollectT) {
		for _, s := range deleted {
			absent(c, ns, s.Name, &discoveryv1.EndpointSlice{})
		}
	})
	require.Never(t, func() bool {
		for _, s := range kept {
			if !exists(ns, s.Name, &discoveryv1.EndpointSlice{}) {
				return true
			}
		}
		return false
	}, time.Second, 50*time.Millisecond)
}

func TestEndpointReadyFollowsTheLease(t *testing.T) {
	ns := newNamespace(t)
	startMembers(t, ns)
	node := createNode(t, ns, "a", gatewayNode(ns, ""), nil)
	create(t, memberGateway(ns))
	lease := memberLease(ns, node.Name, "gw-a")
	create(t, lease)

	alive := func(c *assert.CollectT) {
		renewLease(c, ns, lease.Name)
		ready, ok := endpointReady(c, ns, node.Name)
		assert.True(c, ok)
		assert.True(c, ready, "endpoint ready")
		up, ok := memberUp(c, ns, node.Name)
		assert.True(c, ok)
		assert.Equal(c, 1.0, up)
	}
	eventually(t, alive)

	lastRenewal := time.Now()
	renewLease(t, ns, lease.Name)
	eventuallyWithin(t, leaseDuration+3*time.Second, func(c *assert.CollectT) {
		ready, ok := endpointReady(c, ns, node.Name)
		assert.True(c, ok)
		assert.False(c, ready, "endpoint ready")
		up, ok := memberUp(c, ns, node.Name)
		assert.True(c, ok)
		assert.Zero(c, up)
	})
	assert.GreaterOrEqual(t, time.Since(lastRenewal), leaseDuration, "dead only after the Lease's duration")

	eventually(t, alive)

	require.NoError(t, env.Client.Delete(t.Context(), gatewayOf(t, ns)))
	eventually(t, func(c *assert.CollectT) {
		assert.Empty(c, memberUpSeries(c, ns), "the series of a deleted gateway go")
	})
}

// testClock is a clock that moves only when told to.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// The controller judges a read at the time it took before listing the Leases,
// so a slow list cannot make a Lease renewed in time look expired (carry-over
// item 18). The clock moves only while the Leases are listed: list 1 is
// instant, lists 2 to 5 take 2 s each, list 6 takes 1 s and list 7 2 s. So
// pass 7 starts 9 s after pass 1, within the duration of 10 s, and its list
// answers 11 s after pass 1; list 8 finds the Lease renewed.
func TestMembersTakeTheTimeBeforeListingTheLeases(t *testing.T) {
	const ns = "members-unit"
	gw := newGateway(ns, 0)
	gw.Spec.MemberLease = v1alpha1.MemberLeaseSpec{
		Duration:      &metav1.Duration{Duration: 10 * time.Second},
		RenewInterval: &metav1.Duration{Duration: time.Second},
	}
	node := &corev1.Node{Name: "worker-a", Labels: gatewayNode(ns, "")}
	cached := crfake.NewClientBuilder().WithScheme(env.Scheme).WithObjects(gw, node).Build()

	lease := memberLease(ns, node.Name, "gw-old")
	lease.Spec.LeaseDurationSeconds = new(int32(10))
	slice := testSlice(ns, "acme", node.Name, "gw-old")
	cs := k8sfake.NewSimpleClientset(lease, slice)
	k8stest.AddSliceDeleteCollection(cs)

	clk := &testClock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	listTakes := []time.Duration{0, 2 * time.Second, 2 * time.Second, 2 * time.Second, 2 * time.Second,
		time.Second, 2 * time.Second}
	leases := coordinationv1.SchemeGroupVersion.WithResource("leases")
	var lists atomic.Int32
	cs.PrependReactor("list", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		n := int(lists.Add(1))
		if n <= len(listTakes) {
			clk.Advance(listTakes[n-1])
		}
		if n == len(listTakes)+1 {
			renewed := lease.DeepCopy()
			renewed.Spec.RenewTime = new(metav1.NewMicroTime(clk.Now()))
			if err := cs.Tracker().Update(leases, renewed, ns); err != nil {
				return true, nil, err
			}
		}
		return false, nil, nil
	})

	m := &controller.Members{Client: cached, Clientset: cs, Now: clk.Now}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()
	// A pass every second of the renew interval's floor.
	require.Eventually(t, func() bool { return lists.Load() > int32(len(listTakes))+2 }, 30*time.Second, 10*time.Millisecond)
	assert.True(t, m.Alive(ns, "main", node.Name))
	cancel()
	require.NoError(t, <-done)
	assert.False(t, m.Alive(ns, "main", node.Name), "nothing is alive once Members stopped")
	assert.Empty(t, memberUpSeries(t, ns), "no series once Members stopped")

	_, err := cs.Tracker().Get(discoveryv1.SchemeGroupVersion.WithResource("endpointslices"), ns, slice.Name)
	require.NoError(t, err, "the slice of a live member stays")
	for _, a := range cs.Actions() {
		assert.False(t, a.Matches("delete-collection", "endpointslices"), "%v", a)
	}
}

// Members observes a gateway once a pass has judged its Leases, and then
// sends the gateway on every Changes channel, also when no member is alive
// and so none turned alive or dead. A gateway whose worker stops is no
// longer observed.
func TestMembersReportTheFirstPass(t *testing.T) {
	const ns = "members-first-pass"
	gw := newGateway(ns, 0)
	node := &corev1.Node{Name: "worker-a", Labels: gatewayNode(ns, "")}
	cached := crfake.NewClientBuilder().WithScheme(env.Scheme).WithObjects(gw, node).Build()
	cs := k8sfake.NewSimpleClientset()
	k8stest.AddSliceDeleteCollection(cs)
	listing, release := make(chan struct{}, 1), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	cs.PrependReactor("list", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		select {
		case listing <- struct{}{}:
		default:
		}
		<-release
		return false, nil, nil
	})

	m := &controller.Members{Client: cached, Clientset: cs}
	first, second := m.Changes(), m.Changes()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()
	t.Cleanup(func() {
		releaseOnce()
		cancel()
		assert.NoError(t, <-done)
	})

	select {
	case <-listing:
	case <-time.After(5 * time.Second):
		t.Fatal("Members did not list the Leases")
	}
	assert.False(t, m.Observed(ns, "main"), "not observed while the first pass lists the Leases")
	assert.Empty(t, first)
	assert.Empty(t, second)

	releaseOnce()
	for i, ch := range []<-chan event.GenericEvent{first, second} {
		select {
		case e := <-ch:
			assert.Equal(t, types.NamespacedName{Namespace: ns, Name: "main"}, client.ObjectKeyFromObject(e.Object), "channel %d", i)
		case <-time.After(5 * time.Second):
			t.Fatalf("channel %d: no event after the first pass", i)
		}
	}
	assert.True(t, m.Observed(ns, "main"))
	assert.False(t, m.Alive(ns, "main", node.Name), "no Lease, no member alive")

	require.NoError(t, cached.Delete(ctx, gw))
	require.Eventually(t, func() bool { return !m.Observed(ns, "main") }, 5*time.Second, 10*time.Millisecond,
		"not observed once the gateway's worker stopped")
}

// A member that died stays dead when the gateway's Lease duration changes:
// the worker keeps its observer and gives it the new duration, instead of a
// new observer that sees every Lease for the first time and so counts it
// alive for one duration (carry-over item 41).
func TestDeadMemberStaysDeadAcrossADurationChange(t *testing.T) {
	const ns = "members-duration"
	gw := newGateway(ns, 0)
	gw.Spec.MemberLease = v1alpha1.MemberLeaseSpec{
		Duration:      &metav1.Duration{Duration: 10 * time.Second},
		RenewInterval: &metav1.Duration{Duration: time.Second},
	}
	node := &corev1.Node{Name: "worker-a", Labels: gatewayNode(ns, "")}
	gw.Status.Endpoints = []v1alpha1.GatewayEndpoint{{Node: node.Name, Ready: true}}
	// Without a status subresource, an Update writes the status as well.
	cached := crfake.NewClientBuilder().WithScheme(env.Scheme).WithObjects(gw, node).Build()
	lease := memberLease(ns, node.Name, "gw-a")
	lease.Spec.LeaseDurationSeconds = new(int32(10))
	cs := k8sfake.NewSimpleClientset(lease)
	k8stest.AddSliceDeleteCollection(cs)
	var lists atomic.Int32
	cs.PrependReactor("list", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		lists.Add(1)
		return false, nil, nil
	})
	clk := &testClock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}

	m := &controller.Members{Client: cached, Clientset: cs, Now: clk.Now}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	// pass waits until the worker has done a pass that started after the
	// call: a pass lists the Leases once, so the second list from now ends
	// such a pass.
	pass := func(msg string) {
		t.Helper()
		target := lists.Load() + 2
		require.Eventually(t, func() bool { return lists.Load() >= target }, 10*time.Second, 10*time.Millisecond, msg)
	}

	pass("the first pass")
	assert.True(t, m.Alive(ns, "main", node.Name), "carried as ready: alive at first sight")
	// Steps below half the duration: a longer one would be a lapse, after
	// which every count starts again.
	for _, step := range []time.Duration{4 * time.Second, 4 * time.Second, 2 * time.Second} {
		clk.Advance(step)
		pass("a pass after a step of the clock")
	}
	assert.False(t, m.Alive(ns, "main", node.Name), "dead after the Lease's duration")

	// The GatewayReconciler writes what Members judged, then the duration
	// changes.
	require.NoError(t, cached.Get(ctx, client.ObjectKeyFromObject(gw), gw))
	gw.Status.Endpoints[0].Ready = false
	gw.Spec.MemberLease.Duration = &metav1.Duration{Duration: 20 * time.Second}
	require.NoError(t, cached.Update(ctx, gw))
	clk.Advance(2 * time.Second)
	pass("a pass with the new duration")
	assert.False(t, m.Alive(ns, "main", node.Name), "still dead after the duration changed")
	_, err := cs.Tracker().Get(coordinationv1.SchemeGroupVersion.WithResource("leases"), ns, lease.Name)
	require.NoError(t, err, "the Lease of a gateway node stays")
}

// timerDuration is the member Lease duration of the timer tests. The clock
// jumps in them stay below half of it, so no jump counts as a lapse (every
// count would start again), and a Lease expires after two jumps of that size.
const timerDuration = 600 * time.Second

// timerFixture is gateway main with one node, worker-1, on the controller's
// cached client, and a clientset that carries out DeleteCollection on slices.
func timerFixture(ns string) (client.Client, *k8sfake.Clientset, *testClock) {
	gw := newGateway(ns, 0)
	gw.Spec.MemberLease = v1alpha1.MemberLeaseSpec{
		Duration:      &metav1.Duration{Duration: timerDuration},
		RenewInterval: &metav1.Duration{Duration: time.Second},
	}
	node := &corev1.Node{Name: "worker-1", Labels: gatewayNode(ns, "")}
	cached := crfake.NewClientBuilder().WithScheme(env.Scheme).WithObjects(gw, node).Build()
	cs := k8sfake.NewSimpleClientset()
	k8stest.AddSliceDeleteCollection(cs)
	return cached, cs, &testClock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
}

// startTimers runs Members with clk and returns a function that waits until
// pass n is complete. The clock moves only while the Leases are listed: jumps[n-1]
// is applied in list n, after pass n took its time, so pass n+1 is the first
// to see it; with it, pass n+1 happens jumps[0]+...+jumps[n-1] after pass 1.
// atListing(n) runs first in list n: pass n-1 is complete then.
func startTimers(t *testing.T, cached client.Client, cs *k8sfake.Clientset, clk *testClock,
	jumps []time.Duration, atListing func(n int)) (passDone func(n int)) {
	t.Helper()
	return startTimersIn(t, context.Background(), cached, cs, clk, jumps, atListing)
}

// startTimersIn is startTimers with the context the worker logs through.
func startTimersIn(t *testing.T, parent context.Context, cached client.Client, cs *k8sfake.Clientset, clk *testClock,
	jumps []time.Duration, atListing func(n int)) (passDone func(n int)) {
	t.Helper()
	var lists atomic.Int32
	cs.PrependReactor("list", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		n := int(lists.Add(1))
		if atListing != nil {
			atListing(n)
		}
		if n <= len(jumps) {
			clk.Advance(jumps[n-1])
		}
		return false, nil, nil
	})
	m := &controller.Members{Client: cached, Clientset: cs, Now: clk.Now}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	// A pass every second of the renew interval's floor: list n+1 starts
	// once pass n is complete.
	return func(n int) {
		t.Helper()
		require.Eventually(t, func() bool { return lists.Load() > int32(n) }, time.Duration(n+5)*time.Second, 10*time.Millisecond)
	}
}

// snapshots is a list of counts, taken at the start of list n of the Leases:
// what pass n-1 left.
type snapshots struct {
	mu sync.Mutex
	at map[int]int
}

func (s *snapshots) take(n, count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at == nil {
		s.at = map[int]int{}
	}
	s.at[n] = count
}

// afterPasses returns the counts after pass 1, 2, ... last.
func (s *snapshots) afterPasses(last int) []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int, 0, last)
	for p := 1; p <= last; p++ {
		out = append(out, s.at[p+1])
	}
	return out
}

// A member that stays dead has its slices deleted once more every minute, in
// case its pod wrote one meanwhile. The member's Lease expires at pass 3; the
// passes then come 30, 59, 60, 119 and 120 s after the delete, and each
// delete is one DeleteCollection that selects the gateway and the pod start.
func TestDeadMemberSlicesAreDeletedAgainEveryMinute(t *testing.T) {
	const ns = "members-redelete"
	cached, cs, clk := timerFixture(ns)
	lease := memberLease(ns, "worker-1", "gw-old")
	lease.Spec.LeaseDurationSeconds = new(int32(timerDuration / time.Second))
	slice := testSlice(ns, "acme", "worker-1", "gw-old")
	newer := testSlice(ns, "other", "worker-1", "gw-new")
	otherGateway := gatewaySlice(ns, "second", "third", "worker-1", "gw-old")
	for _, obj := range []runtime.Object{lease, slice, newer, otherGateway} {
		require.NoError(t, cs.Tracker().Add(obj))
	}

	var mu sync.Mutex
	var selectors []labels.Selector
	cs.PrependReactor("delete-collection", "endpointslices", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		selectors = append(selectors, a.(k8stesting.DeleteCollectionAction).GetListRestrictions().Labels)
		return false, nil, nil
	})
	var deletes snapshots
	jumps := []time.Duration{300, 300, 30, 29, 1, 59, 1}
	for i := range jumps {
		jumps[i] *= time.Second
	}
	passDone := startTimers(t, cached, cs, clk, jumps, func(n int) {
		mu.Lock()
		defer mu.Unlock()
		deletes.take(n, len(selectors))
	})

	passDone(8)
	assert.Equal(t, []int{0, 0, 1, 1, 1, 2, 2, 3}, deletes.afterPasses(8),
		"deletes after each pass: at death, none at +30 s and +59 s, one at +60 s, none at +119 s, one at +120 s")
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, selectors)
	for _, sel := range selectors {
		assert.True(t, sel.Matches(labels.Set(slice.Labels)), "selects gateway main and pod gw-old: %s", sel)
		assert.False(t, sel.Matches(labels.Set(newer.Labels)), "not the pod start gw-new: %s", sel)
		assert.False(t, sel.Matches(labels.Set(otherGateway.Labels)), "not another gateway's slice: %s", sel)
	}
}

// A container that restarted in place renewed its node's Lease and died
// before it deleted the slices of the start before it; then the node failed.
// The Lease names the new start, so the delete for the dead holder misses the
// earlier start's slice. The first sweep after the Lease turned dead removes
// it. The Lease is renewed at pass 1 and expires at pass 3, 600 s later; the
// sweep at pass 2 still sees the member alive.
func TestSweepRemovesAnEarlierStartsSliceOfAFailedNode(t *testing.T) {
	const ns = "members-failed-node"
	cached, cs, clk := timerFixture(ns)
	var node corev1.Node
	require.NoError(t, cached.Get(context.Background(), types.NamespacedName{Name: "worker-1"}, &node))
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}
	require.NoError(t, cached.Status().Update(context.Background(), &node))
	lease := memberLease(ns, "worker-1", "gw-new")
	lease.Spec.LeaseDurationSeconds = new(int32(timerDuration / time.Second))
	lease.Spec.RenewTime = new(metav1.NewMicroTime(clk.Now()))
	earlier := testSlice(ns, "acme", "worker-1", "gw-earlier")
	for _, obj := range []runtime.Object{lease, earlier} {
		require.NoError(t, cs.Tracker().Add(obj))
	}

	var present snapshots
	passDone := startTimers(t, cached, cs, clk, []time.Duration{300 * time.Second, 300 * time.Second}, func(n int) {
		_, err := cs.Tracker().Get(discoveryv1.SchemeGroupVersion.WithResource("endpointslices"), ns, earlier.Name)
		if err == nil {
			present.take(n, 1)
		} else {
			present.take(n, 0)
		}
	})

	passDone(3)
	assert.Equal(t, []int{1, 1, 0}, present.afterPasses(3),
		"the earlier start's slice after each pass: kept while the member is alive, gone once it is dead")
}

// The sweep of orphaned slices and address states runs at the first pass and
// then once every minute, however often the passes come. The sweep lists the
// gateway's slices, so those lists are counted.
func TestSweepRunsEveryMinute(t *testing.T) {
	const ns = "members-sweep"
	cached, cs, clk := timerFixture(ns)
	var mu sync.Mutex
	sweeps := 0
	cs.PrependReactor("list", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		sweeps++
		return false, nil, nil
	})
	var counts snapshots
	// Passes at 0, 30, 59, 60, 119 and 120 s.
	jumps := []time.Duration{30, 29, 1, 59, 1}
	for i := range jumps {
		jumps[i] *= time.Second
	}
	passDone := startTimers(t, cached, cs, clk, jumps, func(n int) {
		mu.Lock()
		defer mu.Unlock()
		counts.take(n, sweeps)
	})

	passDone(6)
	assert.Equal(t, []int{1, 1, 1, 2, 2, 3}, counts.afterPasses(6),
		"sweeps after each pass: at the first, none up to +59 s, one at +60 s, none at +119 s, one at +120 s")
}

// A Changes subscriber that does not read never holds the controller up: its
// full channel makes the send give up, and the gateway's key goes out at a
// later pass, without a further change, once there is room.
func TestSendNeverBlocks(t *testing.T) {
	const ns = "members-send"
	const fillers = 64 // the capacity of a Changes channel
	cached, cs, clk := timerFixture(ns)
	// main joins once the fillers have filled the channel.
	require.NoError(t, cached.Delete(t.Context(), &v1alpha1.DialinGateway{Namespace: ns, Name: "main"}))
	for i := range fillers {
		gw := newGateway(ns, 0)
		gw.Name = fmt.Sprintf("filler-%02d", i)
		require.NoError(t, cached.Create(t.Context(), gw))
	}
	var mainLists atomic.Int32
	cs.PrependReactor("list", "leases", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if name, ok := a.(k8stesting.ListAction).GetListRestrictions().Labels.RequiresExactMatch(epslices.LabelGateway); ok && name == "main" {
			mainLists.Add(1)
		}
		return false, nil, nil
	})
	m := &controller.Members{Client: cached, Clientset: cs, Now: clk.Now}
	ch := m.Changes()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	// Each filler's first pass sends its key and fills the channel.
	require.Eventually(t, func() bool { return len(ch) == fillers }, 10*time.Second, 10*time.Millisecond)

	main := newGateway(ns, 0)
	require.NoError(t, cached.Create(t.Context(), main))
	require.Eventually(t, func() bool { return m.Observed(ns, "main") }, 10*time.Second, 10*time.Millisecond,
		"the first pass of main publishes its change")
	// Pass 2 lists the Leases after pass 1 and its send are done.
	require.Eventually(t, func() bool { return mainLists.Load() >= 2 }, 3*time.Second, 10*time.Millisecond,
		"the pass returns although the subscriber's channel is full")
	assert.Len(t, ch, fillers, "the full channel took nothing more")

	<-ch // the subscriber takes one value
	var got []string
	require.Eventually(t, func() bool {
		for {
			select {
			case e := <-ch:
				got = append(got, e.Object.GetName())
			default:
				return slices.Contains(got, "main")
			}
		}
	}, 5*time.Second, 10*time.Millisecond, "main's key is sent at a later pass, with no further change")
}

// An expired Lease of a node that left the gateway is deleted with the UID and
// resourceVersion it was read with. The fake does not check preconditions, so
// a reactor does what the API server does: a Lease that is renewed between the
// list and the delete answers Conflict and stays.
func TestExpiredLeaseIsDeletedWithItsUIDAndVersion(t *testing.T) {
	const ns = "members-lease-delete"
	cached, cs, clk := timerFixture(ns)
	leases := coordinationv1.SchemeGroupVersion.WithResource("leases")
	var left [2]*coordinationv1.Lease
	for i, node := range []string{"worker-left-a", "worker-left-b"} {
		lease := memberLease(ns, node, "gw-"+node)
		lease.UID = types.UID("uid-" + node)
		lease.ResourceVersion = "10"
		lease.Spec.LeaseDurationSeconds = new(int32(timerDuration / time.Second))
		require.NoError(t, cs.Tracker().Add(lease))
		left[i] = lease
	}
	renewedMeanwhile := left[1].Name

	var mu sync.Mutex
	var deletes []k8stesting.DeleteActionImpl
	cs.PrependReactor("delete", "leases", func(a k8stesting.Action) (bool, runtime.Object, error) {
		del := a.(k8stesting.DeleteActionImpl)
		mu.Lock()
		deletes = append(deletes, del)
		mu.Unlock()
		// The tracker, not cs: the fake holds its lock while a reactor runs.
		obj, err := cs.Tracker().Get(leases, ns, del.Name)
		if err != nil {
			return true, nil, err
		}
		current := obj.(*coordinationv1.Lease).DeepCopy()
		if del.Name == renewedMeanwhile && current.ResourceVersion == "10" {
			current.Spec.RenewTime = new(metav1.NewMicroTime(clk.Now()))
			current.ResourceVersion = "11"
			if err := cs.Tracker().Update(leases, current, ns); err != nil {
				return true, nil, err
			}
		}
		pre := del.DeleteOptions.Preconditions
		if pre == nil || *pre.UID != current.UID || *pre.ResourceVersion != current.ResourceVersion {
			return true, nil, apierrors.NewConflict(leases.GroupResource(), del.Name, errors.New("precondition failed"))
		}
		return true, nil, cs.Tracker().Delete(leases, ns, del.Name)
	})

	// The Leases expire at pass 3; pass 5 finds the renewed one alive.
	jumps := []time.Duration{300 * time.Second, 300 * time.Second, 30 * time.Second, 30 * time.Second}
	passDone := startTimers(t, cached, cs, clk, jumps, nil)
	passDone(5)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, deletes, 2, "one delete for each expired Lease, none after the renewal")
	for i, del := range deletes {
		assert.Equal(t, left[i].Name, del.Name)
		require.NotNil(t, del.DeleteOptions.Preconditions)
		assert.Equal(t, left[i].UID, *del.DeleteOptions.Preconditions.UID)
		assert.Equal(t, "10", *del.DeleteOptions.Preconditions.ResourceVersion)
	}
	_, err := cs.Tracker().Get(leases, ns, left[0].Name)
	assert.True(t, apierrors.IsNotFound(err), "the expired Lease is gone")
	kept, err := cs.Tracker().Get(leases, ns, renewedMeanwhile)
	require.NoError(t, err, "the Lease renewed between the list and the delete stays")
	assert.Equal(t, "11", kept.(*coordinationv1.Lease).ResourceVersion)
}

// A sweep that fails waits 5 s, then 10, 20 and 40 s, and 60 s from then on;
// a sweep that succeeds is followed by the next one 60 s later. The slice
// list fails until list 10 of the Leases; the passes come at 0, 3, 5, 10, 15,
// 25, 35, 55, 75, 100, 135, 160 and 195 s, so each sweep time (0, 5, 15, 35,
// 75, 135 and 195 s) is a pass and a pass between two of them would see an
// early sweep. Each lists the slices once: 7 lists, where a sweep at every
// pass makes 13.
func TestFailedSweepBacksOff(t *testing.T) {
	const ns = "members-backoff"
	cached, cs, clk := timerFixture(ns)
	var mu sync.Mutex
	sweeps := 0
	var healed atomic.Bool
	cs.PrependReactor("list", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		sweeps++
		if !healed.Load() {
			return true, nil, errors.New("the list fails")
		}
		return false, nil, nil
	})
	var counts snapshots
	jumps := []time.Duration{3, 2, 5, 5, 10, 10, 20, 20, 25, 35, 25, 35}
	for i := range jumps {
		jumps[i] *= time.Second
	}
	passDone := startTimers(t, cached, cs, clk, jumps, func(n int) {
		if n == 10 {
			healed.Store(true)
		}
		mu.Lock()
		defer mu.Unlock()
		counts.take(n, sweeps)
	})

	passDone(14)
	assert.Equal(t, []int{1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7}, counts.afterPasses(13),
		"sweeps after each pass: at 0, 5, 15, 35 and 75 s (failing), at 135 s (it succeeds), at 195 s")
}

// The sweep decides on the address states it listed: it reads none by name.
func TestSweepReadsEachStateOnce(t *testing.T) {
	const ns = "members-states"
	cached, cs, clk := timerFixture(ns)
	state := func(name, node string) *corev1.ConfigMap {
		raw, err := json.Marshal(addrstate.State{Node: node})
		require.NoError(t, err)
		return &corev1.ConfigMap{
			Namespace: ns, Name: name,
			Labels: map[string]string{"dialin.bluedynamics.eu/gateway": "main", "app.kubernetes.io/managed-by": "cloud-dialin"},
			Data:   map[string]string{"state.json": string(raw)},
		}
	}
	name := func(addr string) string { return addrstate.ConfigMapName("main", netip.MustParseAddr(addr)) }
	for _, cm := range []*corev1.ConfigMap{
		state(name("203.0.113.1"), "worker-1"),
		state(name("203.0.113.2"), "worker-1"),
		state(name("203.0.113.3"), "gone-node"),
	} {
		require.NoError(t, cs.Tracker().Add(cm))
	}
	var mu sync.Mutex
	gets, lists := 0, 0
	cs.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		gets++
		return false, nil, nil
	})
	cs.PrependReactor("list", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		lists++
		return false, nil, nil
	})

	passDone := startTimers(t, cached, cs, clk, nil, nil)
	passDone(2)
	mu.Lock()
	listed, read := lists, gets
	mu.Unlock()
	assert.Equal(t, 1, listed, "the sweep lists the address states once")
	assert.Zero(t, read, "and reads none by name")
	remaining, err := cs.CoreV1().ConfigMaps(ns).List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)
	names := make([]string, 0, len(remaining.Items))
	for i := range remaining.Items {
		names = append(names, remaining.Items[i].Name)
	}
	assert.ElementsMatch(t, []string{name("203.0.113.1"), name("203.0.113.2")}, names, "only the gone node's state is deleted")
}

// A member that stays dead has its slices deleted every minute, and each
// delete that fails is tried again at the next pass; the log says it once.
// At verbosity 0: the first delete is one Info line, the delete a minute later
// none, the first failure of a delete one error, the next two failures none,
// and the success after them one Info line.
func TestDeadMemberLogsQuietlyWhileItStaysDead(t *testing.T) {
	const ns = "members-quiet"
	cached, cs, clk := timerFixture(ns)
	lease := memberLease(ns, "worker-1", "gw-old")
	lease.Spec.LeaseDurationSeconds = new(int32(timerDuration / time.Second))
	for _, obj := range []runtime.Object{lease, testSlice(ns, "acme", "worker-1", "gw-old")} {
		require.NoError(t, cs.Tracker().Add(obj))
	}
	var calls atomic.Int32
	cs.PrependReactor("delete-collection", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		if n := calls.Add(1); n >= 3 && n <= 5 {
			return true, nil, errors.New("the delete fails")
		}
		return false, nil, nil
	})
	var mu sync.Mutex
	var lines []string
	logger := funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 0})
	var logged snapshots
	// Passes at 0, 300, 600 (the member is dead), 660, 720, 721, 722 and 723 s.
	jumps := []time.Duration{300, 300, 60, 60, 1, 1, 1}
	for i := range jumps {
		jumps[i] *= time.Second
	}
	passDone := startTimersIn(t, logr.NewContext(t.Context(), logger), cached, cs, clk, jumps, func(n int) {
		mu.Lock()
		defer mu.Unlock()
		logged.take(n, len(lines))
	})

	passDone(9)
	assert.Equal(t, []int{0, 0, 1, 1, 2, 2, 2, 3}, logged.afterPasses(8),
		"lines after each pass: Info at the first delete, an error at the first failure, Info at the first success after it")
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, lines, 3)
	assert.Contains(t, lines[0], "deleted the slices of a dead member")
	assert.Contains(t, lines[1], "delete the slices of a dead member")
	assert.Contains(t, lines[1], "the delete fails")
	assert.Contains(t, lines[2], "deleted the slices of a dead member")
}

// On a gateway node that failed the sweep deletes the site slices only, so its
// log line says so; the slices of a node that left the gateway all go.
func TestSweepLogsWhichSlicesItDeleted(t *testing.T) {
	const ns = "members-sweep-log"
	cached, cs, clk := timerFixture(ns)
	failed := &corev1.Node{}
	require.NoError(t, cached.Get(t.Context(), types.NamespacedName{Name: "worker-1"}, failed))
	failed.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown}}
	require.NoError(t, cached.Status().Update(t.Context(), failed))
	for _, node := range []string{"worker-1", "gone"} {
		for _, slice := range []*discoveryv1.EndpointSlice{testSlice(ns, "acme", node, "gw-"+node), wireGuardSlice(ns, node)} {
			require.NoError(t, cs.Tracker().Add(slice))
		}
	}
	var mu sync.Mutex
	var lines []string
	logger := funcr.New(func(_, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, args)
	}, funcr.Options{})

	startTimersIn(t, logr.NewContext(t.Context(), logger), cached, cs, clk, nil, nil)(1)

	list, err := cs.DiscoveryV1().EndpointSlices(ns).List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	assert.Equal(t, wireGuardSlice(ns, "worker-1").Name, list.Items[0].Name)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], "deleted all slices of a node that left the gateway")
	assert.Contains(t, lines[0], `"node"="gone"`)
	assert.Contains(t, lines[1], "deleted the site slices of a gateway node that failed")
	assert.Contains(t, lines[1], `"node"="worker-1"`)
}

// A slice of an earlier version is named "<service>.<node>". The sweep selects
// by the node label, so it removes such a slice of a node that left too.
func TestSweepRemovesOldNamedSlices(t *testing.T) {
	ns := newNamespace(t)
	cached := startMembers(t, ns)
	node := createNode(t, ns, "a", gatewayNode(ns, ""), nil)
	waitCached(t, cached, node)
	old := testSlice(ns, "acme", ns+"-gone", "gw-gone")
	old.Name = "acme." + ns + "-gone" // the literal old name, on purpose
	create(t, old)

	create(t, memberGateway(ns))
	eventually(t, func(c *assert.CollectT) {
		absent(c, ns, old.Name, &discoveryv1.EndpointSlice{})
	})
}
