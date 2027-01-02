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

package gateway_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	discoveryclient "k8s.io/client-go/kubernetes/typed/discovery/v1"
	k8stesting "k8s.io/client-go/testing"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/member"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

const (
	// A slice is named by the start that wrote it (C45), here the test pod's.
	acmeSlice  = "acme." + podName
	otherSlice = "other." + podName
	// gatewaySlice is the slice of the WireGuard Service of a pod on
	// workerNode: it is named by the node.
	gatewaySlice = "main-wireguard." + workerNode
	// sitePoll is how often the site tests look at the API and the status.
	sitePoll = 50 * time.Millisecond
)

// getSlice returns the EndpointSlice name from the fake API server.
func getSlice(client *fake.Clientset, name string) (*discoveryv1.EndpointSlice, error) {
	return client.DiscoveryV1().EndpointSlices(namespace).Get(context.Background(), name, metav1.GetOptions{})
}

// sliceReady reports whether the slice exists and its endpoint is ready.
func sliceReady(client *fake.Clientset, name string) bool {
	s, err := getSlice(client, name)
	if err != nil || len(s.Endpoints) != 1 {
		return false
	}
	ready := s.Endpoints[0].Conditions.Ready
	return ready != nil && *ready
}

// sliceGone reports whether the API server has no slice name.
func sliceGone(client *fake.Clientset, name string) bool {
	_, err := getSlice(client, name)
	return apierrors.IsNotFound(err)
}

// seedSlice creates the slice of site for node, with the endpoint ip, as the
// gateway pod named pod there would have written it.
func seedSlice(t *testing.T, client *fake.Clientset, site, node, pod, ip string) {
	t.Helper()
	s := epslices.Build(
		epslices.Desired{Site: site, ServiceName: site, Ready: true,
			Ports: []sites.Port{{Name: "http", GatewayPort: 20001, TargetPort: 8080}}},
		epslices.Options{Namespace: namespace, Gateway: gatewayName, Node: node, Identity: pod, PodIP: netip.MustParseAddr(ip)})
	_, err := client.DiscoveryV1().EndpointSlices(namespace).Create(t.Context(), s, metav1.CreateOptions{})
	require.NoError(t, err)
}

// seedGatewaySlice creates the slice of the WireGuard Service for node, with
// the endpoint ip, as the gateway pod named pod there would have written it,
// and returns it.
func seedGatewaySlice(t *testing.T, client *fake.Clientset, node, pod, ip string) *discoveryv1.EndpointSlice {
	t.Helper()
	s := epslices.BuildGateway(epslices.Options{
		Namespace: namespace, Gateway: gatewayName, Node: node, Identity: pod, PodIP: netip.MustParseAddr(ip),
		GatewayPort: int32(gwSource.Port()),
	})
	s.UID = "node-slice-uid"
	_, err := client.DiscoveryV1().EndpointSlices(namespace).Create(t.Context(), s, metav1.CreateOptions{})
	require.NoError(t, err)
	return s
}

// watchSlice records the events of the slice name until the test ends. The
// function it returns gives the events so far. They begin with an ADDED one
// for the slice as it is now; a slice that was absent for a moment has a
// DELETED one.
func watchSlice(t *testing.T, client *fake.Clientset, name string) (events func() []watch.EventType) {
	t.Helper()
	w, err := client.DiscoveryV1().EndpointSlices(namespace).Watch(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)
	var mu sync.Mutex
	seen := []watch.EventType{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range w.ResultChan() {
			if s, ok := ev.Object.(*discoveryv1.EndpointSlice); ok && s.Name == name {
				mu.Lock()
				seen = append(seen, ev.Type)
				mu.Unlock()
			}
		}
	}()
	t.Cleanup(func() {
		w.Stop()
		<-done
	})
	return func() []watch.EventType {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// createLease creates the member Lease of node, held by the pod holder and
// renewed at renew, with a duration of 2 s.
func createLease(t *testing.T, client *fake.Clientset, node, holder string, renew time.Time) {
	t.Helper()
	seconds := int32(2)
	renewTime := metav1.NewMicroTime(renew)
	_, err := client.CoordinationV1().Leases(namespace).Create(t.Context(), &coordinationv1.Lease{
		Name:        member.LeaseName(gatewayName, node),
		Namespace:   namespace,
		Labels:      map[string]string{epslices.LabelGateway: gatewayName},
		Annotations: map[string]string{member.AnnotationNode: node},
		Spec: coordinationv1.LeaseSpec{
			HolderIdentity: &holder, LeaseDurationSeconds: &seconds, RenewTime: &renewTime,
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
}

// leaseRenewTime returns the renewTime of the member Lease of node.
func leaseRenewTime(client *fake.Clientset, node string) (time.Time, error) {
	l, err := client.CoordinationV1().Leases(namespace).Get(context.Background(),
		member.LeaseName(gatewayName, node), metav1.GetOptions{})
	if err != nil {
		return time.Time{}, err
	}
	if l.Spec.RenewTime == nil {
		return time.Time{}, errors.New("no renewTime")
	}
	return l.Spec.RenewTime.Time, nil
}

// renewLeases renews the member Leases of nodes every 200 ms while renewing
// is set, until the test ends.
func renewLeases(t *testing.T, client *fake.Clientset, renewing *atomic.Bool, nodes ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			if renewing.Load() {
				for _, node := range nodes {
					// A failed renewal is the next tick's: the outage test
					// stops renewing for its outage anyway.
					_ = renewLease(ctx, client, node)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func renewLease(ctx context.Context, client *fake.Clientset, node string) error {
	leases := client.CoordinationV1().Leases(namespace)
	l, err := leases.Get(ctx, member.LeaseName(gatewayName, node), metav1.GetOptions{})
	if err != nil {
		return err
	}
	now := metav1.NewMicroTime(time.Now())
	l.Spec.RenewTime = &now
	_, err = leases.Update(ctx, l, metav1.UpdateOptions{})
	return err
}

// waitRenewals waits until the renewTime of node's member Lease has changed
// n times since base.
func waitRenewals(t *testing.T, client *fake.Clientset, node string, base time.Time, n int, within time.Duration) {
	t.Helper()
	last, changes := base, 0
	require.Eventually(t, func() bool {
		renew, err := leaseRenewTime(client, node)
		if err != nil {
			return false
		}
		if !renew.Equal(last) {
			last = renew
			changes++
		}
		return changes >= n
	}, within, 20*time.Millisecond, "the member Lease of %s was not renewed %d times", node, n)
}

// leaseFaults fails the fake API server's Lease requests of some verbs
// until a time the test sets.
type leaseFaults struct{ until atomic.Int64 } // UnixNano

// failLeases installs leaseFaults for verbs on client. Install them before
// the gateway runs: the fake's reactor chain has no lock against running
// requests.
func failLeases(client *fake.Clientset, verbs ...string) *leaseFaults {
	f := &leaseFaults{}
	for _, verb := range verbs {
		client.PrependReactor(verb, "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
			if time.Now().UnixNano() < f.until.Load() {
				return true, nil, errors.New("injected Lease failure")
			}
			return false, nil, nil
		})
	}
	return f
}

// failFor fails the requests for d from now on and returns when they heal.
func (f *leaseFaults) failFor(d time.Duration) time.Time {
	healAt := time.Now().Add(d)
	f.until.Store(healAt.UnixNano())
	return healAt
}

// dialProxy connects to the proxy's listener addr.
func dialProxy(t *testing.T, addr net.Addr) net.Conn {
	t.Helper()
	require.NotNil(t, addr, "the proxy listener is not open")
	c, err := net.DialTimeout("tcp", addr.String(), time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// roundTrip sends msg through c and requires it back.
func roundTrip(t *testing.T, c net.Conn, msg string) {
	t.Helper()
	require.NoError(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	_, err := io.WriteString(c, msg)
	require.NoError(t, err)
	got := make([]byte, len(msg))
	_, err = io.ReadFull(c, got)
	require.NoError(t, err)
	require.Equal(t, msg, string(got))
	require.NoError(t, c.SetDeadline(time.Time{}))
}

// closedAtOnce connects to the proxy's listener addr and reports whether the
// proxy closes the connection within 500 ms, far below the 5 s dial
// timeout, without sending anything; otherwise it says why not.
func closedAtOnce(addr net.Addr) (bool, string) {
	c, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err != nil {
		return false, fmt.Sprintf("connect: %v", err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	n, err := c.Read(make([]byte, 1))
	var ne net.Error
	switch {
	case n > 0:
		return false, "the proxy sent data"
	case errors.As(err, &ne) && ne.Timeout():
		return false, "still open after 500 ms"
	case err == nil:
		return false, "a read returned neither data nor an error"
	}
	return true, ""
}

// portReachable returns the value of the gauge dialin_port_reachable from c
// whose labels include want.
func portReachable(t *testing.T, c prometheus.Collector, want map[string]string) (float64, bool) {
	t.Helper()
	reg := prometheus.NewRegistry()
	require.NoError(t, reg.Register(c))
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != "dialin_port_reachable" {
			continue
		}
		for _, m := range f.GetMetric() {
			matched := 0
			for _, l := range m.GetLabel() {
				if v, ok := want[l.GetName()]; ok && v == l.GetValue() {
					matched++
				}
			}
			if matched == len(want) {
				return m.GetGauge().GetValue(), true
			}
		}
	}
	return 0, false
}

func readyzCode(h http.Handler) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return rec.Code
}

func TestServesASiteEndToEnd(t *testing.T) {
	b, acme := newAcmeBed(t)
	g := serveAcme(t, b, acme)

	roundTrip(t, dialProxy(t, g.g.ProxyAddr("acme", "http")), "hello through the tunnel")
	st := g.status()
	require.Len(t, st.Peers, 1)
	p := st.Peers[0]
	assert.Equal(t, "acme", p.Site)
	assert.Equal(t, acme.pub().String(), p.PublicKey)
	assert.True(t, p.Held)
	assert.True(t, p.CanSend)
	assert.Equal(t, []gateway.PortStatus{{Name: "http", OK: true}}, p.Ports)
	_, err := b.client.CoordinationV1().Leases(namespace).Get(t.Context(), "main-member-worker-1", metav1.GetOptions{})
	require.NoError(t, err, "the member Lease")
	v, ok := portReachable(t, g.g.Collector(),
		map[string]string{"gateway": gatewayName, "node": workerNode, "site": "acme", "port": "http"})
	require.True(t, ok, "no dialin_port_reachable for acme/http")
	assert.Equal(t, 1.0, v)
}

// The pod's slices are owned by their sites and its Lease by the gateway
// (C34), so deleting either removes them.
func TestSlicesAndLeaseHaveOwners(t *testing.T) {
	b, acme := newAcmeBed(t)
	opts := b.options(&memStore{})
	opts.Sites.Sites[0].UID = "acme-uid"
	opts.Owner = &metav1.OwnerReference{
		APIVersion: "dialin.bluedynamics.eu/v1alpha1", Kind: "DialinGateway", Name: gatewayName, UID: "gateway-uid",
	}
	serveAcmeWith(t, b, acme, opts)

	slice, err := getSlice(b.client, acmeSlice)
	require.NoError(t, err)
	assert.Equal(t, []metav1.OwnerReference{{
		APIVersion: "dialin.bluedynamics.eu/v1alpha1", Kind: "DialinSite", Name: "acme", UID: "acme-uid",
	}}, slice.OwnerReferences)
	lease, err := b.client.CoordinationV1().Leases(namespace).Get(t.Context(), "main-member-worker-1",
		metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, []metav1.OwnerReference{*opts.Owner}, lease.OwnerReferences)
}

func TestSliceFollowsTheHold(t *testing.T) {
	b, acme := newAcmeBed(t)
	serveAcme(t, b, acme)

	b.net.Drop(gwSource, acme.source, true)
	b.net.Drop(acme.source, gwSource, true)
	require.Eventually(t, func() bool { return sliceGone(b.client, acmeSlice) }, 6*time.Second, sitePoll,
		"the slice outlived the hold")
}

func TestStaleSlicesAreRemovedAtStart(t *testing.T) {
	b, _ := newAcmeBed(t)
	// A crashed predecessor on this node, with another pod IP, left them.
	seedSlice(t, b.client, "ghost", workerNode, "main-gateway-old", "10.244.1.99")
	seedSlice(t, b.client, "acme", workerNode, "main-gateway-old", "10.244.1.99")
	run(t, b.options(&memStore{}))

	require.Eventually(t, func() bool {
		return sliceGone(b.client, "ghost.main-gateway-old") && sliceGone(b.client, "acme.main-gateway-old")
	}, 3*time.Second, sitePoll, "the slices of the crashed predecessor are still there")
}

func TestSlicesReturnAfterALeaseLapse(t *testing.T) {
	b, acme := newAcmeBed(t)
	faults := failLeases(b.client, "update")
	serveAcme(t, b, acme)

	// More than half of the 2 s duration: other pods may have deleted the
	// pod's slices meanwhile, as the test does.
	healAt := faults.failFor(1500 * time.Millisecond)
	require.NoError(t, b.client.DiscoveryV1().EndpointSlices(namespace).Delete(t.Context(), acmeSlice,
		metav1.DeleteOptions{}))
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) },
		time.Until(healAt)+3*time.Second, sitePoll, "the slice did not return after the lapse")
}

func TestDeadMembersSlicesAreDeleted(t *testing.T) {
	b, _ := newAcmeBed(t)
	createLease(t, b.client, "gone", "main-gateway-gone", time.Now())
	createLease(t, b.client, "alive", "main-gateway-alive", time.Now())
	seedSlice(t, b.client, "acme", "gone", "main-gateway-gone", "10.244.2.5")
	seedSlice(t, b.client, "acme", "alive", "main-gateway-alive", "10.244.3.5")
	var renewing atomic.Bool
	renewing.Store(true)
	renewLeases(t, b.client, &renewing, "alive")
	run(t, b.options(&memStore{}))

	require.Eventually(t, func() bool { return sliceGone(b.client, "acme.main-gateway-gone") }, 6*time.Second, sitePoll,
		"the dead member's slice is still there")
	require.Never(t, func() bool { return sliceGone(b.client, "acme.main-gateway-alive") }, 8*time.Second, sitePoll,
		"the slice of a member that renews was deleted")
}

// A dead member's entry in the WireGuard Service stays: a pod whose node was
// away for a while still carries tunnels when it is back, and without its
// endpoint their UDP flows would be deleted. The next start on the node takes
// it over.
func TestDeadMembersCleanupLeavesTheGatewaySlice(t *testing.T) {
	b, _ := newAcmeBed(t)
	createLease(t, b.client, "gone", "main-gateway-gone", time.Now())
	seedSlice(t, b.client, "acme", "gone", "main-gateway-gone", "10.244.2.5")
	seedGatewaySlice(t, b.client, "gone", "main-gateway-gone", "10.244.2.5")
	run(t, b.options(&memStore{}))

	require.Eventually(t, func() bool { return sliceGone(b.client, "acme.main-gateway-gone") }, 6*time.Second, sitePoll,
		"the dead member's slice is still there")
	assert.False(t, sliceGone(b.client, "main-wireguard.gone"))
}

// slowDeletes is a clientset whose DeleteCollection of slices waits delay
// before it reaches the fake API server. A reactor cannot delay it: the fake
// runs its reactors under a lock that every request takes, so the Lease
// renewals would wait as well, which a real API server that answers one
// request slowly does not make them do.
type slowDeletes struct {
	kubernetes.Interface
	delay time.Duration

	mu     sync.Mutex
	starts map[string]time.Time // label selector → start of its first DeleteCollection
}

func newSlowDeletes(client kubernetes.Interface, delay time.Duration) *slowDeletes {
	return &slowDeletes{Interface: client, delay: delay, starts: map[string]time.Time{}}
}

func (c *slowDeletes) DiscoveryV1() discoveryclient.DiscoveryV1Interface {
	return slowDiscovery{DiscoveryV1Interface: c.Interface.DiscoveryV1(), c: c}
}

// started returns the start of the first DeleteCollection whose label
// selector contains requirement.
func (c *slowDeletes) started(requirement string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for sel, at := range c.starts {
		if strings.Contains(sel, requirement) {
			return at, true
		}
	}
	return time.Time{}, false
}

type slowDiscovery struct {
	discoveryclient.DiscoveryV1Interface
	c *slowDeletes
}

func (d slowDiscovery) EndpointSlices(ns string) discoveryclient.EndpointSliceInterface {
	return slowSlices{EndpointSliceInterface: d.DiscoveryV1Interface.EndpointSlices(ns), c: d.c}
}

type slowSlices struct {
	discoveryclient.EndpointSliceInterface
	c *slowDeletes
}

func (s slowSlices) DeleteCollection(ctx context.Context, opts metav1.DeleteOptions, list metav1.ListOptions) error {
	s.c.mu.Lock()
	if _, ok := s.c.starts[list.LabelSelector]; !ok {
		s.c.starts[list.LabelSelector] = time.Now()
	}
	s.c.mu.Unlock()
	select {
	case <-time.After(s.c.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.EndpointSliceInterface.DeleteCollection(ctx, opts, list)
}

// A dead member's slices are deleted off the loop that renews the pod's own
// Lease, so a slow delete does not delay the renewal (Review Focus 4).
func TestDeadMemberDeletesDoNotDelayRenewal(t *testing.T) {
	b, _ := newAcmeBed(t)
	createLease(t, b.client, "gone", "main-gateway-gone", time.Now())
	seedSlice(t, b.client, "acme", "gone", "main-gateway-gone", "10.244.2.5")
	slow := newSlowDeletes(b.client, 3*time.Second)
	opts := b.options(&memStore{})
	opts.Client = slow
	run(t, opts)

	var started time.Time
	require.Eventually(t, func() bool {
		var ok bool
		started, ok = slow.started(epslices.LabelPod + "=main-gateway-gone")
		return ok
	}, 6*time.Second, sitePoll, "the dead member's slices were never deleted")
	last, err := leaseRenewTime(b.client, workerNode)
	require.NoError(t, err)
	lastChange := time.Now()
	require.Never(t, func() bool {
		if renew, err := leaseRenewTime(b.client, workerNode); err == nil && !renew.Equal(last) {
			last, lastChange = renew, time.Now()
		}
		return time.Since(lastChange) > 400*time.Millisecond
	}, time.Until(started.Add(slow.delay-100*time.Millisecond)), 20*time.Millisecond,
		"the own Lease went 400 ms without a renewal while the delete ran")
	require.Eventually(t, func() bool { return sliceGone(b.client, "acme.main-gateway-gone") }, 2*time.Second, sitePoll,
		"the dead member's slice outlived the slow delete")
}

// keepDeleting deletes the slices of pod every 200 ms, as another pod of the
// gateway does for a dead member, until the test ends, and counts the calls
// that succeeded.
func keepDeleting(t *testing.T, client *fake.Clientset, pod string) *atomic.Int64 {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var n atomic.Int64
	o := epslices.Options{Client: client, Namespace: namespace, Gateway: gatewayName}
	go func() {
		defer close(done)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			if epslices.DeletePod(ctx, o, pod) == nil {
				n.Add(1)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return &n
}

// sliceWrites counts the creates and updates of the slice name that the fake
// API server saw.
func sliceWrites(client *fake.Clientset, name string) int {
	return len(sliceWritesFrom(client, name, 0))
}

// sliceWritesFrom returns the slices name that the fake API server saw
// created or updated, from its action number from on.
func sliceWritesFrom(client *fake.Clientset, name string, from int) []*discoveryv1.EndpointSlice {
	var out []*discoveryv1.EndpointSlice
	for _, a := range client.Actions()[from:] {
		w, ok := a.(interface{ GetObject() runtime.Object })
		if !ok || (a.GetVerb() != "create" && a.GetVerb() != "update") {
			continue
		}
		if s, ok := w.GetObject().(*discoveryv1.EndpointSlice); ok && s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

// A pod that restarts on a node has a new name, so the deletes of the other
// pods, which judged its predecessor dead, never hit its fresh slices
// (carry-over item 22, Review Focus 4). It has a new address too, which it
// writes into the node's slice of the WireGuard Service in place.
func TestRestartedPodKeepsItsSlices(t *testing.T) {
	requireRestartKeepsSlices(t, "gw-old", "gw-new", "10.244.1.99", watch.Modified)
}

// A container restarted in place keeps the pod's name, but each start has an
// identity of its own (the name plus a random suffix, see cmd/gateway), so
// the deletes for its previous start never hit the slices of this one. The
// pod keeps its address, at which the remotes reach it from its first moment,
// so the node's slice of the WireGuard Service stays untouched, and with it the
// remotes' flows.
func TestRestartedContainerKeepsItsSlices(t *testing.T) {
	requireRestartKeepsSlices(t, podName+"-1a2b3c", podName+"-4d5e6f", podIP.String())
}

// requireRestartKeepsSlices runs the identity current on worker-1, where
// another pod judged previous dead, and requires that the other pod's
// deletes for previous never touch the slice current writes. previous had the
// address previousIP. wireGuardEvents are what may happen to the node's slice
// of the WireGuard Service, which current finds as previous left it.
func requireRestartKeepsSlices(t *testing.T, previous, current, previousIP string,
	wireGuardEvents ...watch.EventType) {
	t.Helper()
	b, acme := newAcmeBed(t)
	slice := "acme." + current // each start names its slice itself (C45)
	createLease(t, b.client, workerNode, previous, time.Now())
	seedSlice(t, b.client, "acme", workerNode, previous, "10.244.1.99")
	found := seedGatewaySlice(t, b.client, workerNode, previous, previousIP)
	require.Equal(t, gatewaySlice, found.Name)
	events := watchSlice(t, b.client, gatewaySlice)
	// Another pod, on worker-2, judges the member dead before current starts.
	other := member.New(member.Options{
		Client: b.client, Namespace: namespace, Gateway: gatewayName, Node: "worker-2", Identity: "gw-other",
		Duration: 2 * time.Second, Logger: slog.New(slog.DiscardHandler),
	})
	var dead []member.Member
	require.Eventually(t, func() bool {
		_, err := other.Step(context.Background())
		dead = other.Dead()
		return err == nil && len(dead) > 0
	}, 5*time.Second, 200*time.Millisecond, "the other pod never judged the member dead")
	require.Equal(t, []member.Member{{Node: workerNode, Holder: previous}}, dead)

	opts := b.options(&memStore{})
	opts.Identity = current
	run(t, opts)
	b.startRemote(t, acme).ServeEcho(t, 8080)
	// The seeded slice of previous has a name of its own; current's first
	// Sync removes it and writes its own.
	require.Eventually(t, func() bool {
		s, err := getSlice(b.client, slice)
		return err == nil && s.Labels[epslices.LabelPod] == current && sliceReady(b.client, slice)
	}, 15*time.Second, sitePoll, "%s never wrote a ready slice of acme", current)
	require.True(t, sliceGone(b.client, "acme."+previous), "the slice of %s is still there", previous)

	// A pod whose reads lag, or whose delete run is slow, still acts on its
	// judgment while current serves.
	deletes := keepDeleting(t, b.client, dead[0].Holder)
	writes := sliceWrites(b.client, slice)
	require.Never(t, func() bool {
		return sliceGone(b.client, slice) || sliceWrites(b.client, slice) != writes
	}, 10*time.Second, sitePoll, "the slice of %s was deleted or had to be written again", current)
	assert.Equal(t, append([]watch.EventType{watch.Added}, wireGuardEvents...), events(),
		"what happened to the slice of the WireGuard Service")
	kept, err := getSlice(b.client, gatewaySlice)
	require.NoError(t, err)
	assert.Equal(t, []string{podIP.String()}, kept.Endpoints[0].Addresses)
	if len(wireGuardEvents) == 0 {
		assert.Equal(t, found, kept, "the same slice, with its UID")
	}
	assert.Greater(t, deletes.Load(), int64(10), "the other pod's deletes did not run; the test proves nothing")
}

// The pod is ready only once a sync of its slices that started after the
// takeover has succeeded (C21), so a rollout waits until the pod is back in
// its sites' Services.
func TestReadyWaitsForTheFirstSliceSync(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)

	var failing atomic.Bool
	failing.Store(true)
	tb.client.PrependReactor("create", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failing.Load() {
			return true, nil, errors.New("injected create failure")
		}
		return false, nil, nil
	})
	g := newGateway(t, tb.options(store))
	h := g.Handler()
	runGateway(t, g)
	require.Eventually(t, func() bool {
		st := g.Status()
		return st.Takeover.Done && st.Takeover.Recovered == 1
	}, wgtest.SessionTimeout, poll, "the takeover did not recover the peer")
	require.True(t, g.Status().Peers[0].Held, "the pod holds the peer, so it wants a slice for its site")

	require.Never(t, func() bool { return readyzCode(h) != http.StatusServiceUnavailable }, 3*time.Second, poll,
		"ready although the pod's slice could not be written")
	assert.False(t, g.Status().Ready)

	failing.Store(false)
	require.Eventually(t, func() bool { return readyzCode(h) == http.StatusOK }, 2*time.Second, poll,
		"not ready after the slice could be written")
	assert.True(t, g.Status().Ready)
	_, err := getSlice(tb.client, acmeSlice)
	assert.NoError(t, err)
}

// The pod's endpoint in the WireGuard Service is there, and serves, while the
// takeover still waits for a listed peer and the pod is not ready: kube-proxy
// deletes the UDP flows of an endpoint that does not serve, and with them the
// tunnels that are back already.
func TestGatewaySliceIsWrittenBeforeTheTakeoverEnds(t *testing.T) {
	b, acme := newAcmeBed(t)
	// The listed peer's remote never runs, so the takeover waits for it.
	opts := b.options(&memStore{state: addrstate.State{Node: workerNode, Peers: []addrstate.PeerState{{
		PublicKey: acme.pub().String(), Endpoint: acme.source.String(),
		LastHandshake: time.Now().Add(-10 * time.Second),
	}}}})
	opts.Zone = "zone-a"
	opts.Owner = &metav1.OwnerReference{
		APIVersion: "dialin.bluedynamics.eu/v1alpha1", Kind: "DialinGateway", Name: gatewayName, UID: "gateway-uid",
	}
	g := run(t, opts)
	require.Eventually(t, func() bool { return !sliceGone(b.client, gatewaySlice) }, time.Second, poll,
		"no slice of the WireGuard Service")

	require.Equal(t, http.StatusServiceUnavailable, readyzCode(g.g.Handler()))
	tk := g.status().Takeover
	require.Equal(t, 1, tk.Listed)
	require.Zero(t, tk.Recovered)
	require.False(t, tk.Done, "the takeover has ended; the test proves nothing")
	s, err := getSlice(b.client, gatewaySlice)
	require.NoError(t, err)
	assert.Equal(t, []metav1.OwnerReference{*opts.Owner}, s.OwnerReferences)
	assert.Equal(t, []discoveryv1.Endpoint{{
		Addresses: []string{podIP.String()}, NodeName: new(workerNode), Zone: new("zone-a"),
		Conditions: discoveryv1.EndpointConditions{Ready: new(true), Serving: new(true), Terminating: new(false)},
	}}, s.Endpoints)
	assert.Equal(t, []discoveryv1.EndpointPort{{
		Name: new("wireguard"), Port: new(int32(gwSource.Port())), Protocol: new(corev1.ProtocolUDP),
	}}, s.Ports)
}

// dataGate loses the data messages the gateway sends until pass is called,
// and lets its handshakes through: a restarted gateway takes its peer back,
// while every dial through the tunnel stays open.
type dataGate struct {
	conn.Bind
	passing atomic.Bool
	lost    atomic.Int64
}

func (b *dataGate) Send(bufs [][]byte, ep conn.Endpoint) error {
	if b.passing.Load() {
		return b.Bind.Send(bufs, ep)
	}
	kept := slices.DeleteFunc(slices.Clone(bufs), func(m []byte) bool { return m[0] == device.MessageTransportType })
	b.lost.Add(int64(len(bufs) - len(kept)))
	if len(kept) == 0 {
		return nil
	}
	return b.Bind.Send(kept, ep)
}

// A pod whose site has no probe result yet is not ready: its endpoint is not
// ready either, and a rollout that went on would delete the pod on the site's
// other server and leave the site without a ready endpoint.
func TestReadyWaitsForTheFirstProbeResults(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)

	opts := tb.options(store)
	// Far above the test's bounds: neither the dial's timeout nor the end of
	// the wait for the results makes the pod ready.
	opts.ProbeTimeout = 30 * time.Second
	path := &dataGate{Bind: opts.Device.Bind}
	opts.Device.Bind = path
	g := newGateway(t, opts)
	h := g.Handler()
	runGateway(t, g)
	require.Eventually(t, func() bool {
		st := g.Status()
		return st.Takeover.Done && st.Takeover.Recovered == 1
	}, wgtest.SessionTimeout, poll, "the takeover did not recover the peer")
	lost := path.lost.Load()

	require.Never(t, func() bool { return readyzCode(h) != http.StatusServiceUnavailable }, 3*time.Second, poll,
		"ready although the site's first probe has no result")
	require.True(t, g.Status().Peers[0].CanSend)
	require.Greater(t, path.lost.Load(), lost, "no dial after the takeover; the test proves nothing")
	_, err := getSlice(tb.client, acmeSlice)
	require.NoError(t, err, "the pod holds the peer, so its slice is there")
	require.False(t, sliceReady(tb.client, acmeSlice))

	// The dial passes once its netstack sends the SYN again.
	path.passing.Store(true)
	require.Eventually(t, func() bool { return readyzCode(h) == http.StatusOK }, wgtest.SessionTimeout, poll,
		"not ready after the dial passed")
	assert.True(t, sliceReady(tb.client, acmeSlice), "ready before the site's endpoint")
}

// Every site of which the pod holds a peer counts, wherever it stands in the
// configuration: a pod holds many sites, and a rollout that goes on costs each
// one that has no result yet its last ready endpoint.
func TestReadyWaitsForEveryHeldSite(t *testing.T) {
	for name, undecidedLast := range map[string]bool{
		"the site without a result first": false,
		"the site without a result last":  true,
	} {
		t.Run(name, func(t *testing.T) {
			b, acme := newAcmeBed(t)
			other := b.addSite(t, "other", otherAddr, otherSource, sitePort(t, "http", 8080))
			if undecidedLast {
				slices.Reverse(b.sites.Sites)
			}
			// One-way loss: acme's initiations arrive and hold the peer, which
			// gets no session, so acme gets no probe result.
			b.net.Drop(gwSource, acme.source, true)
			// The takeover waits for the other site's peer only.
			opts := b.options(&memStore{state: addrstate.State{Node: workerNode, Peers: []addrstate.PeerState{{
				PublicKey: other.pub().String(), Endpoint: other.source.String(),
				LastHandshake: time.Now().Add(-10 * time.Second),
			}}}})
			opts.PeerIdleTimeout = 8 * time.Second // the remote initiates again every 5 s
			// Far above the test's bounds: the end of the wait for the results
			// does not make the pod ready.
			opts.ProbeTimeout = 30 * time.Second
			g := run(t, opts)
			h := g.g.Handler()
			acmePeer := func() gateway.PeerStatus {
				peers := g.status().Peers
				return peers[slices.IndexFunc(peers, func(p gateway.PeerStatus) bool { return p.Site == "acme" })]
			}
			require.Eventually(t, func() bool { return g.g.ProxyAddr("acme", "http") != nil }, time.Second, poll,
				"the device did not open")
			b.startRemote(t, acme).ServeEcho(t, 8080)
			require.Eventually(t, func() bool { return acmePeer().Held }, 2*time.Second, poll,
				"the remote's initiations did not hold acme's peer")
			require.False(t, g.status().Takeover.Done, "the takeover ended before the pod held acme; the test proves nothing")

			b.startRemote(t, other).ServeEcho(t, 8080)
			require.Eventually(t, func() bool { return g.status().Takeover.Done && sliceReady(b.client, otherSlice) },
				wgtest.SessionTimeout, poll, "the other site has no first probe result")
			require.Never(t, func() bool { return readyzCode(h) != http.StatusServiceUnavailable }, 3*time.Second, poll,
				"ready although acme has no probe result")
			require.True(t, acmePeer().Held, "the pod let go of acme's peer; the test proves nothing")
			_, err := getSlice(b.client, acmeSlice)
			require.NoError(t, err, "the pod holds the peer, so its slice is there")
			require.False(t, sliceReady(b.client, acmeSlice))

			b.net.Drop(gwSource, acme.source, false)
			require.Eventually(t, func() bool { return readyzCode(h) == http.StatusOK }, wgtest.SessionTimeout, poll,
				"not ready after acme's first probe passed")
			assert.True(t, sliceReady(b.client, acmeSlice), "ready before acme's endpoint")
		})
	}
}

// A site whose service is down holds the pod back for its first probe only:
// the refused dial is a result.
func TestReadyDoesNotWaitForAFailingSite(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)

	opts := tb.options(store)
	opts.Sites.Sites[0].Ports[0].TargetPort = probePort + 1 // the remote serves no such port
	// Far above the test's bounds: the end of the wait for the results does
	// not make the pod ready.
	opts.ProbeTimeout = 30 * time.Second
	g := newGateway(t, opts)
	h := g.Handler()
	runGateway(t, g)
	require.Eventually(t, func() bool {
		st := g.Status()
		return st.Takeover.Recovered == 1 && st.Peers[0].Ports[0].Reason == probe.ReasonRefused
	}, wgtest.SessionTimeout, poll, "the first probe was not refused")

	require.Eventually(t, func() bool { return readyzCode(h) == http.StatusOK }, 2*time.Second, poll,
		"not ready after the dial was refused")
	_, err := getSlice(tb.client, acmeSlice)
	require.NoError(t, err)
	assert.False(t, sliceReady(tb.client, acmeSlice), "a site whose service refuses is not ready")
}

// A held peer that never gets a session never gets a probe result: the pod
// waits for it as long as a first result can take, and then turns ready.
func TestReadyAfterTheWaitWithoutASession(t *testing.T) {
	b, acme := newAcmeBed(t)
	// One-way loss: the remote's initiations arrive and hold the peer, and
	// nothing the gateway sends reaches the remote.
	b.net.Drop(gwSource, acme.source, true)
	opts := b.options(&memStore{state: addrstate.State{Node: workerNode, Peers: []addrstate.PeerState{{
		PublicKey: acme.pub().String(), Endpoint: acme.source.String(),
		LastHandshake: time.Now().Add(-10 * time.Second),
	}}}})
	opts.PeerIdleTimeout = 8 * time.Second // the remote initiates again every 5 s
	opts.TakeoverDeadline = 3 * time.Second
	started := time.Now()
	g := run(t, opts)
	require.Eventually(t, func() bool { return g.g.ProxyAddr("acme", "http") != nil }, time.Second, poll,
		"the device did not open")
	b.startRemote(t, acme)
	require.Eventually(t, func() bool { return g.status().Peers[0].Held }, 2*time.Second, poll,
		"the remote's initiations did not hold the peer")
	require.Less(t, time.Since(started), opts.TakeoverDeadline,
		"held only after the takeover allowed readiness; the test proves nothing")

	// Two rounds of the probe loop and the probe timeout.
	waitEnds := started.Add(opts.TakeoverDeadline + 2*time.Second + opts.ProbeTimeout)
	g.waitReady(t, time.Until(waitEnds)+time.Second)
	assert.False(t, time.Now().Before(waitEnds), "ready %v before the wait ended", time.Until(waitEnds))
	p := g.status().Peers[0]
	assert.True(t, p.Held)
	assert.False(t, p.CanSend, "the peer has a session; the test proves nothing")
	assert.False(t, sliceReady(b.client, acmeSlice))
}

// The pod saves the address state once the takeover has ended, also while
// its slice cannot be written and so it is not ready: a site whose slice keeps
// failing must not cost the next restart its takeover. The drain saves the
// state a last time.
func TestStateSavedWhileSlicesFail(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)
	tb.client.PrependReactor("create", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("injected create failure")
	})
	before := len(store.savedStates())

	g2 := run(t, tb.options(store))
	require.Eventually(t, func() bool {
		st := g2.status()
		return st.Takeover.Done && st.Takeover.Recovered == 1
	}, wgtest.SessionTimeout, poll, "the takeover did not recover the peer")
	require.Eventually(t, func() bool { return len(store.savedStates()) > before }, 3*loopInterval, poll,
		"no save within the state interval after the takeover ended")
	require.False(t, g2.status().Ready, "ready although the slice could not be written; the test proves nothing")
	saved := store.savedStates()[before].state
	assert.Equal(t, nodeName, saved.Node)
	require.Len(t, saved.Peers, 1)
	assert.Equal(t, remoteSource, saved.Peers[0].Endpoint)

	cancelled := time.Now()
	g2.stop(t)
	saves := store.savedStates()
	last := saves[len(saves)-1]
	assert.True(t, last.at.After(cancelled), "no save at shutdown")
	require.Len(t, last.state.Peers, 1)
	assert.Equal(t, remoteSource, last.state.Peers[0].Endpoint)
}

func TestAPIOutageDeletesNoOthersSlices(t *testing.T) {
	b, _ := newAcmeBed(t)
	outage := failLeases(b.client, "get", "list", "create", "update")
	createLease(t, b.client, "a", "main-gateway-a", time.Now())
	createLease(t, b.client, "b", "main-gateway-b", time.Now())
	seedSlice(t, b.client, "acme", "a", "main-gateway-a", "10.244.2.5")
	seedSlice(t, b.client, "acme", "b", "main-gateway-b", "10.244.3.5")
	var renewing atomic.Bool
	renewing.Store(true)
	renewLeases(t, b.client, &renewing, "a", "b")
	run(t, b.options(&memStore{}))
	// Two renewals of its own Lease: the gateway has read the others' Leases.
	waitRenewals(t, b.client, workerNode, time.Time{}, 2, 5*time.Second)

	base, err := leaseRenewTime(b.client, workerNode)
	require.NoError(t, err)
	renewing.Store(false)
	healAt := outage.failFor(6 * time.Second)
	// The test renews again only after two renewals of the gateway's own
	// Lease after the outage, so the gateway's first reads afterwards find
	// the others' Leases unchanged since before it.
	waitRenewals(t, b.client, workerNode, base, 2, time.Until(healAt)+3*time.Second)
	renewing.Store(true)

	require.Never(t, func() bool {
		return sliceGone(b.client, "acme.main-gateway-a") || sliceGone(b.client, "acme.main-gateway-b")
	}, 5*time.Second, sitePoll, "the gateway deleted another member's slice after the outage")
}

func TestReleaseEndsOpenConnections(t *testing.T) {
	b, acme := newAcmeBed(t)
	g := serveAcme(t, b, acme)
	addr := g.g.ProxyAddr("acme", "http")
	c := dialProxy(t, addr)
	roundTrip(t, c, "hello")

	b.net.Drop(gwSource, acme.source, true)
	b.net.Drop(acme.source, gwSource, true)
	require.NoError(t, c.SetReadDeadline(time.Now().Add(6*time.Second)))
	_, err := c.Read(make([]byte, 1))
	require.Error(t, err)
	var ne net.Error
	require.False(t, errors.As(err, &ne) && ne.Timeout(), "the connection was still open 6 s after the drop")

	sent := b.net.Sent(gwSource, acme.source)
	require.Never(t, func() bool {
		if ok, why := closedAtOnce(addr); !ok {
			t.Logf("a new connection after the release: %s", why)
			return true
		}
		if now := b.net.Sent(gwSource, acme.source); now != sent {
			t.Logf("sent to the remote at the release %+v, now %+v", sent, now)
			return true
		}
		return false
	}, 7*time.Second, 200*time.Millisecond, "the gateway served or sent to the peer it let go of")
}

func TestNoSessionMeansNoProxying(t *testing.T) {
	b, acme := newAcmeBed(t)
	// One-way loss: the remote's initiations arrive, nothing the gateway
	// sends reaches the remote, so no session ever completes.
	b.net.Drop(gwSource, acme.source, true)
	opts := b.options(&memStore{})
	opts.PeerIdleTimeout = 8 * time.Second
	g := run(t, opts)
	b.startRemote(t, acme).ServeEcho(t, 8080)
	require.Eventually(t, func() bool { return g.status().Peers[0].Held }, wgtest.SessionTimeout, sitePoll,
		"the remote's initiations did not hold the peer")

	addr := g.g.ProxyAddr("acme", "http")
	require.Never(t, func() bool {
		if ok, why := closedAtOnce(addr); !ok {
			t.Logf("a connection without a session: %s", why)
			return true
		}
		return false
	}, 12*time.Second, 200*time.Millisecond, "the proxy served a peer without a session")
	sent := b.net.Sent(gwSource, acme.source)
	assert.Zero(t, sent.Initiation, "sent %+v", sent)
	assert.Zero(t, sent.Transport, "sent %+v", sent)
	assert.False(t, g.status().Peers[0].CanSend)
}

// The proxy uses a peer only while the pod may send to it, also when the
// peer's port passes its probe: the selector asks the tracker, not only the
// prober.
func TestSelectorNeedsCanSend(t *testing.T) {
	pub := newPublicKey(t)
	cfg := sites.Config{Sites: []sites.Site{{
		Name: "acme", ServiceName: "acme",
		Ports: []sites.Port{{Name: "http", GatewayPort: 20001, TargetPort: 8080}},
		Peers: []sites.Peer{{PublicKey: pub, Address: netip.MustParseAddr("10.33.0.5")}},
	}}}
	// A handshake response and one keepalive, from a session older than its
	// lifetime: the peer is held, but the pod may not send to it.
	dev := &statsDevice{stats: []wgdev.PeerStats{{
		PublicKey: pub, RxBytes: 92 + 32, LastHandshake: time.Now().Add(-hold.SessionLifetime - time.Second),
	}}}
	tracker := hold.New([]hold.Peer{{PublicKey: pub, Allowed: netip.MustParsePrefix("10.33.0.5/32")}}, hold.Options{})
	require.NoError(t, tracker.Poll(dev))
	require.True(t, tracker.Held(pub))
	require.False(t, tracker.CanSend(pub))

	prober := probe.New(cfg, pipeDialer{}, sendingHolder{}, probe.Options{Logger: slog.New(slog.DiscardHandler)})
	require.Equal(t, 1, prober.Tick(context.Background()))
	require.Eventually(t, func() bool { return prober.Passing(pub, "http") }, 5*time.Second, time.Millisecond)

	assert.False(t, gateway.Usable(tracker, prober, pub, "http"), "the port passes, but the pod may not send")

	dev.stats[0].LastHandshake = time.Now()
	dev.stats[0].RxBytes += 32
	require.NoError(t, tracker.Poll(dev))
	require.True(t, tracker.CanSend(pub))
	assert.True(t, gateway.Usable(tracker, prober, pub, "http"))
}

// statsDevice is a hold.Device that returns its stats.
type statsDevice struct{ stats []wgdev.PeerStats }

func (d *statsDevice) Peers() ([]wgdev.PeerStats, error)       { return slices.Clone(d.stats), nil }
func (d *statsDevice) ResetPeer(wgdev.Key, netip.Prefix) error { return nil }

// pipeDialer answers every dial with one end of a pipe.
type pipeDialer struct{}

func (pipeDialer) DialContext(context.Context, netip.AddrPort) (net.Conn, error) {
	c, _ := net.Pipe()
	return c, nil
}

// sendingHolder holds every peer and may send to each.
type sendingHolder struct{}

func (sendingHolder) Held(wgdev.Key) bool    { return true }
func (sendingHolder) CanSend(wgdev.Key) bool { return true }

func TestOnePortDownTurnsOnlyThatSiteNotReady(t *testing.T) {
	b := newSiteBed(t)
	acme := b.addSite(t, "acme", remoteAddr, acmeSource, sitePort(t, "http", 8080), sitePort(t, "alt", 8081))
	other := b.addSite(t, "other", otherAddr, otherSource, sitePort(t, "http", 8080))
	g := run(t, b.options(&memStore{}))
	h := g.g.Handler()
	b.startRemote(t, acme).Serve(t, 8080) // nothing listens on 8081
	b.startRemote(t, other).Serve(t, 8080)

	require.Eventually(t, func() bool {
		_, err := getSlice(b.client, acmeSlice)
		if err != nil || sliceReady(b.client, acmeSlice) || !sliceReady(b.client, otherSlice) {
			return false
		}
		st := g.status()
		return readyzCode(h) == http.StatusOK && st.Peers[0].Held && st.Peers[1].Held &&
			st.Peers[0].Ports[1].Reason == "refused"
	}, 15*time.Second, sitePoll, "acme not ready and other ready with both peers held: never at once")
	st := g.status()
	assert.Equal(t, []gateway.PortStatus{{Name: "http", OK: true}, {Name: "alt", Reason: "refused"}},
		st.Peers[0].Ports)
	assert.Equal(t, []gateway.PortStatus{{Name: "http", OK: true}}, st.Peers[1].Ports)
}
