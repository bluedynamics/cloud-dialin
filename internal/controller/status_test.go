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
	"maps"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/controller"
)

// startStatus runs Members with the clock now (time.Now when nil), and a
// GatewayReconciler and a SitesReconciler that use it and the manager's
// event recorder, for ns. It returns the manager's cached client and a func
// that stops the manager.
func startStatus(t *testing.T, ns string, now func() time.Time) (client.Client, func()) {
	t.Helper()
	var cached client.Client
	stop := startManager(t, ns, func(mgr ctrl.Manager) error {
		cs, err := kubernetes.NewForConfig(mgr.GetConfig())
		if err != nil {
			return err
		}
		members := &controller.Members{Client: mgr.GetClient(), Clientset: cs, Now: now}
		if err := mgr.Add(members); err != nil {
			return err
		}
		cached = mgr.GetClient()
		recorder := mgr.GetEventRecorder("cloud-dialin")
		if err := (&controller.GatewayReconciler{
			Client:   mgr.GetClient(),
			Reader:   mgr.GetAPIReader(),
			Scheme:   mgr.GetScheme(),
			Image:    testImage,
			Members:  members,
			Recorder: recorder,
		}).SetupWithManager(mgr); err != nil {
			return err
		}
		return (&controller.SitesReconciler{
			Client:   mgr.GetClient(),
			Scheme:   mgr.GetScheme(),
			Members:  members,
			Recorder: recorder,
		}).SetupWithManager(mgr)
	})
	return cached, stop
}

// saveState saves state as the address state of gateway main's address addr,
// as a gateway pod does.
func saveState(t *testing.T, ns, addr string, state addrstate.State) {
	t.Helper()
	cs, err := kubernetes.NewForConfig(env.Config)
	require.NoError(t, err)
	store := &addrstate.ConfigMapStore{
		Client: cs, Namespace: ns, Gateway: "main", Name: addrstate.ConfigMapName("main", netip.MustParseAddr(addr)),
	}
	require.NoError(t, store.Save(t.Context(), state))
}

// connected is the setup connectAcme made.
type connected struct {
	ns        string
	node      string
	lease     string
	handshake time.Time
	stop      func() // stops the manager
}

// connectAcme creates a namespace and runs startStatus for it, with gateway
// main with node n1 in zone a at 203.0.113.11, site acme with the peers
// 10.33.0.5 and 10.33.0.6, n1's member Lease, and n1's address state in which
// n1 holds 10.33.0.5, with http and alt passing. The test keeps the Lease
// alive by renewing it.
func connectAcme(t *testing.T) connected {
	t.Helper()
	ns := newNamespace(t)
	cached, stop := startStatus(t, ns, nil)
	n1 := createNode(t, ns, "n1", gatewayNode(ns, "a"), map[string]string{addressAnno: "203.0.113.11"})
	waitCached(t, cached, n1)
	create(t, memberGateway(ns))
	site := newSite(ns, "acme", 5)
	site.Spec.Peers = append(site.Spec.Peers, v1alpha1.SitePeer{PublicKey: peerKey(6), Address: "10.33.0.6"})
	create(t, site)
	lease := memberLease(ns, n1.Name, "gw-n1")
	create(t, lease)
	// The API stores times at the second.
	handshake := time.Now().UTC().Truncate(time.Second)
	saveState(t, ns, "203.0.113.11", addrstate.State{Node: n1.Name, Peers: []addrstate.PeerState{{
		PublicKey: peerKey(5), Endpoint: "198.51.100.5:40000", LastHandshake: handshake,
		Site: "acme", Held: true, Ports: map[string]bool{"http": true, "alt": true},
	}}})
	return connected{ns: ns, node: n1.Name, lease: lease.Name, handshake: handshake, stop: stop}
}

// waitConnected renews n1's Lease until acme is ready with 10.33.0.5
// connected.
func (s connected) waitConnected(t *testing.T) {
	t.Helper()
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		site := siteOf(c, s.ns, "acme")
		siteCondition(c, site, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable)
		if assert.Len(c, site.Status.Peers, 2) {
			assert.Equal(c, v1alpha1.PeerConnected, site.Status.Peers[0].State)
		}
	})
}

// waitServerDown stops renewing n1's Lease and waits until acme reports the
// gateway unavailable.
func (s connected) waitServerDown(t *testing.T) {
	t.Helper()
	eventuallyWithin(t, leaseDuration+5*time.Second, func(c *assert.CollectT) {
		siteCondition(c, siteOf(c, s.ns, "acme"), v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGatewayUnavailable)
	})
}

// siteCondition asserts that site has the condition of type typ with status
// and reason, for its current generation, and returns it.
func siteCondition(c assert.TestingT, site *v1alpha1.DialinSite, typ string, status metav1.ConditionStatus, reason string) *metav1.Condition {
	cond := meta.FindStatusCondition(site.Status.Conditions, typ)
	if !assert.NotNilf(c, cond, "site %s: %s in %v", site.Name, typ, site.Status.Conditions) {
		return nil
	}
	assert.Equal(c, status, cond.Status, typ)
	assert.Equal(c, reason, cond.Reason, typ)
	assert.Equal(c, site.Generation, cond.ObservedGeneration, typ)
	return cond
}

// peerIs asserts the state, node, zone and last handshake of p.
func peerIs(c assert.TestingT, p v1alpha1.SitePeerStatus, key, address, state, node, zone string, handshake time.Time) {
	assert.Equal(c, []string{key, address, state, node, zone}, []string{p.PublicKey, p.Address, p.State, p.Node, p.Zone})
	if handshake.IsZero() {
		assert.Nil(c, p.LastHandshake, address)
	} else if assert.NotNil(c, p.LastHandshake, address) {
		assert.True(c, handshake.Equal(p.LastHandshake.Time), "%s: last handshake %v, want %v", address, p.LastHandshake, handshake)
	}
}

func TestSiteStatusFollowsTheState(t *testing.T) {
	s := connectAcme(t)
	// A state under an address n1 no longer has, as after an address
	// change, does not count.
	saveState(t, s.ns, "203.0.113.99", addrstate.State{Node: s.node, Peers: []addrstate.PeerState{{
		PublicKey: peerKey(6), LastHandshake: s.handshake, Site: "acme", Held: true, Ports: map[string]bool{"http": true},
	}}})
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		site := siteOf(c, s.ns, "acme")
		acceptance(c, site, metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		ready := siteCondition(c, site, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable)
		degraded := siteCondition(c, site, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonPeerMissing)
		siteCondition(c, site, v1alpha1.ConditionZoneRedundant, metav1.ConditionFalse, v1alpha1.ReasonSingleZone)
		if ready != nil && degraded != nil {
			assert.Contains(c, ready.Message, "10.33.0.5")
			assert.Contains(c, ready.Message, "http, alt")
			assert.Contains(c, degraded.Message, "10.33.0.6")
		}
		assert.EqualValues(c, 1, site.Status.ReadyPeers)
		assert.EqualValues(c, 1, site.Status.Zones)
		assert.Equal(c, "acme", site.Status.ServiceName)
		assert.Equal(c, []v1alpha1.SitePortStatus{
			{Name: "http", GatewayPort: 20000, Reachable: true},
			{Name: "alt", GatewayPort: 20001, Reachable: true},
		}, site.Status.Ports)
		if assert.Len(c, site.Status.Peers, 2) {
			peerIs(c, site.Status.Peers[0], peerKey(5), "10.33.0.5", v1alpha1.PeerConnected, s.node, "a", s.handshake)
			peerIs(c, site.Status.Peers[1], peerKey(6), "10.33.0.6", v1alpha1.PeerNoHandshake, "", "", time.Time{})
		}
		gw := gatewayOf(c, s.ns)
		condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonServing)
		condition(c, gw, v1alpha1.ConditionDegraded, metav1.ConditionFalse, v1alpha1.ReasonAsExpected)
		assert.EqualValues(c, 1, gw.Status.Sites)
	})

	// The pod saves a failing port; nothing else changes.
	saveState(t, s.ns, "203.0.113.11", addrstate.State{Node: s.node, Peers: []addrstate.PeerState{{
		PublicKey: peerKey(5), LastHandshake: s.handshake, Site: "acme", Held: true,
		Ports: map[string]bool{"http": true, "alt": false},
	}}})
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		site := siteOf(c, s.ns, "acme")
		ready := siteCondition(c, site, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonPortUnreachable)
		if ready != nil {
			assert.Contains(c, ready.Message, "port alt unreachable through the connected peer 10.33.0.5 on "+s.node)
		}
		assert.Equal(c, []v1alpha1.SitePortStatus{
			{Name: "http", GatewayPort: 20000, Reachable: true},
			{Name: "alt", GatewayPort: 20001},
		}, site.Status.Ports)
	})

	// The state still says n1 holds 10.33.0.5, but n1's member is dead. With
	// no member alive, 10.33.0.6 has no server either.
	eventuallyWithin(t, leaseDuration+5*time.Second, func(c *assert.CollectT) {
		site := siteOf(c, s.ns, "acme")
		ready := siteCondition(c, site, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGatewayUnavailable)
		if ready != nil {
			assert.Contains(c, ready.Message, "10.33.0.5 with its server "+s.node+" down")
			assert.Contains(c, ready.Message, "10.33.0.6 with no gateway server up")
		}
		siteCondition(c, site, v1alpha1.ConditionDegraded, metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected)
		assert.Zero(c, site.Status.ReadyPeers)
		assert.Zero(c, site.Status.Zones)
		assert.Equal(c, []v1alpha1.SitePortStatus{
			{Name: "http", GatewayPort: 20000}, {Name: "alt", GatewayPort: 20001},
		}, site.Status.Ports)
		if assert.Len(c, site.Status.Peers, 2) {
			peerIs(c, site.Status.Peers[0], peerKey(5), "10.33.0.5", v1alpha1.PeerServerDown, s.node, "a", s.handshake)
			peerIs(c, site.Status.Peers[1], peerKey(6), "10.33.0.6", v1alpha1.PeerServerDown, "", "", time.Time{})
		}
		gw := gatewayOf(c, s.ns)
		condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoMemberAlive)
		degraded := condition(c, gw, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonMemberDown)
		if degraded != nil {
			assert.Contains(c, degraded.Message, "the members on nodes "+s.node+" are down")
		}
	})
}

// The gateway is Ready while a member is alive. Degraded reports the members
// that are down, also when none is alive, after the reasons of the nodes
// themselves.
func TestGatewayFollowsItsMembers(t *testing.T) {
	ns := newNamespace(t)
	cached := startMembers(t, ns)
	n1 := createNode(t, ns, "n1", gatewayNode(ns, "a"), map[string]string{addressAnno: "203.0.113.11"})
	n2 := createNode(t, ns, "n2", gatewayNode(ns, "b"), map[string]string{addressAnno: "203.0.113.12"})
	waitCached(t, cached, n1)
	waitCached(t, cached, n2)
	create(t, memberGateway(ns))
	lease1, lease2 := memberLease(ns, n1.Name, "gw-n1"), memberLease(ns, n2.Name, "gw-n2")
	create(t, lease1)
	create(t, lease2)

	eventually(t, func(c *assert.CollectT) {
		renewLease(c, ns, lease1.Name)
		renewLease(c, ns, lease2.Name)
		gw := gatewayOf(c, ns)
		ready := condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonServing)
		if ready != nil {
			assert.Contains(c, ready.Message, n1.Name)
			assert.Contains(c, ready.Message, n2.Name)
		}
		condition(c, gw, v1alpha1.ConditionDegraded, metav1.ConditionFalse, v1alpha1.ReasonAsExpected)
	})

	eventuallyWithin(t, leaseDuration+5*time.Second, func(c *assert.CollectT) {
		renewLease(c, ns, lease1.Name)
		gw := gatewayOf(c, ns)
		condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonServing)
		degraded := condition(c, gw, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonMemberDown)
		if degraded != nil {
			assert.Contains(c, degraded.Message, n2.Name)
			assert.NotContains(c, degraded.Message, n1.Name)
		}
	})

	updateNode(t, n1.Name, func(n *corev1.Node) { delete(n.Labels, zoneLabel) })
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, ns, lease1.Name)
		degraded := condition(c, gatewayOf(c, ns), v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonZoneLabelMissing)
		if degraded != nil {
			assert.Contains(c, degraded.Message, n1.Name+" lack the zone label")
			assert.Contains(c, degraded.Message, n2.Name+" are down")
		}
	})

	eventuallyWithin(t, leaseDuration+5*time.Second, func(c *assert.CollectT) {
		gw := gatewayOf(c, ns)
		condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoMemberAlive)
		degraded := condition(c, gw, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonZoneLabelMissing)
		if degraded != nil {
			assert.Contains(c, degraded.Message, "the members on nodes "+n1.Name+", "+n2.Name+" are down")
		}
	})
}

// A site that is not accepted is not Ready and has none of the state of an
// accepted site; the gateway counts only accepted sites.
func TestNotAcceptedSiteIsNotReady(t *testing.T) {
	s := connectAcme(t)
	s.waitConnected(t)
	create(t, newSite(s.ns, "other", 5)) // acme's key and address

	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		other := siteOf(c, s.ns, "other")
		acceptance(c, other, metav1.ConditionFalse, v1alpha1.ReasonConflict)
		ready := siteCondition(c, other, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotAccepted)
		if ready != nil {
			assert.Contains(c, ready.Message, v1alpha1.ReasonConflict)
		}
		assert.Len(c, other.Status.Conditions, 2, "Accepted and Ready only")
		assert.Empty(c, other.Status.Peers)
		assert.Zero(c, other.Status.ReadyPeers)
		assert.Zero(c, other.Status.Zones)
		assert.EqualValues(c, 1, gatewayOf(c, s.ns).Status.Sites)
	})

	// The gateway counts the sites as their acceptance changes and as they
	// go. The member stays alive, so only the sites make the gateway
	// reconcile.
	sitesAre := func(want int32) {
		t.Helper()
		eventually(t, func(c *assert.CollectT) {
			renewLease(c, s.ns, s.lease)
			assert.Equal(c, want, gatewayOf(c, s.ns).Status.Sites)
		})
	}
	deleteSite(t, s.ns, "other")
	updateSite(t, s.ns, "acme", func(site *v1alpha1.DialinSite) { site.Spec.Peers[1].Address = "10.34.0.6" })
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		acceptance(c, siteOf(c, s.ns, "acme"), metav1.ConditionFalse, v1alpha1.ReasonInvalidSpec)
	})
	sitesAre(0)
	updateSite(t, s.ns, "acme", func(site *v1alpha1.DialinSite) { site.Spec.Peers[1].Address = "10.33.0.6" })
	sitesAre(1)
	deleteSite(t, s.ns, "acme")
	sitesAre(0)
}

// A not accepted site keeps a Service name while its Service exists, and
// loses it once the controller deleted the Service after a rename.
func TestServiceNameGoesWithTheService(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "a", 5))
	waitAccepted(t, ns, "a", map[string]int32{"http": 20000, "alt": 20001})
	create(t, newSite(ns, "b", 6))
	waitAccepted(t, ns, "b", map[string]int32{"http": 20002, "alt": 20003})

	updateSite(t, ns, "a", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.6" })
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "b")
		acceptance(c, site, metav1.ConditionFalse, v1alpha1.ReasonConflict)
		siteCondition(c, site, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNotAccepted)
	})
	assert.Equal(t, "b", siteOf(t, ns, "b").Status.ServiceName, "b's Service stays")
	get(t, ns, "b", &corev1.Service{})

	create(t, &corev1.Service{
		Namespace: ns, Name: "taken",
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
	})
	updateSite(t, ns, "a", func(s *v1alpha1.DialinSite) { s.Spec.Service.Name = "taken" })
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "a")
		acceptance(c, site, metav1.ConditionFalse, v1alpha1.ReasonServiceNameConflict)
		assert.Equal(c, "a", site.Status.ServiceName, "the status keeps the Service the site served through")
	})
	// A rejected rename leaves a's Service in place (C48).
	get(t, ns, "a", &corev1.Service{})
}

// eventsAbout returns the Events about the DialinSite or DialinGateway name
// in ns.
func eventsAbout(c assert.TestingT, ns, kind, name string) []eventsv1.Event {
	var list eventsv1.EventList
	if !assert.NoError(c, env.Client.List(context.Background(), &list, client.InNamespace(ns))) {
		return nil
	}
	var out []eventsv1.Event
	for _, e := range list.Items {
		if e.Regarding.Kind == kind && e.Regarding.Name == name {
			out = append(out, e)
		}
	}
	return out
}

type eventKey struct {
	typ, action, reason string
}

// eventCounts counts the Events by type, action and reason; an Event
// repeated as a series counts as often as the series says.
func eventCounts(events []eventsv1.Event) map[eventKey]int32 {
	out := map[eventKey]int32{}
	for _, e := range events {
		n := int32(1)
		if e.Series != nil {
			n = e.Series.Count
		}
		out[eventKey{e.Type, e.Action, e.Reason}] += n
	}
	return out
}

func TestConditionChangesEmitEvents(t *testing.T) {
	s := connectAcme(t)
	s.waitConnected(t)
	var connectedNote string
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		events := eventsAbout(c, s.ns, "DialinSite", "acme")
		counts := eventCounts(events)
		assert.EqualValues(c, 1, counts[eventKey{corev1.EventTypeNormal, v1alpha1.ConditionAccepted, v1alpha1.ReasonAccepted}])
		assert.EqualValues(c, 1, counts[eventKey{corev1.EventTypeNormal, v1alpha1.ConditionReady, v1alpha1.ReasonAllPortsReachable}])
		assert.EqualValues(c, 1, counts[eventKey{corev1.EventTypeWarning, v1alpha1.ConditionDegraded, v1alpha1.ReasonPeerMissing}])
		assert.EqualValues(c, 1, counts[eventKey{corev1.EventTypeWarning, v1alpha1.ConditionZoneRedundant, v1alpha1.ReasonSingleZone}])
		for _, e := range events {
			if e.Reason == v1alpha1.ReasonAllPortsReachable {
				connectedNote = e.Note
			}
		}
		gw := eventCounts(eventsAbout(c, s.ns, "DialinGateway", "main"))
		assert.EqualValues(c, 1, gw[eventKey{corev1.EventTypeNormal, v1alpha1.ConditionKeyReady, v1alpha1.ReasonKeyReady}])
		assert.EqualValues(c, 1, gw[eventKey{corev1.EventTypeNormal, v1alpha1.ConditionReady, v1alpha1.ReasonServing}])
		assert.EqualValues(c, 1, gw[eventKey{corev1.EventTypeNormal, v1alpha1.ConditionDegraded, v1alpha1.ReasonAsExpected}])
	})
	assert.Contains(t, connectedNote, "10.33.0.5 on "+s.node, "the note is the condition's message")

	// A spec change rewrites every condition with the new generation but
	// changes no status or reason, so the reconcile that writes it emits
	// nothing.
	updateSite(t, s.ns, "acme", func(site *v1alpha1.DialinSite) {
		site.Spec.MaxConnections = new(deref(site.Spec.MaxConnections) + 1)
	})
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		siteCondition(c, siteOf(c, s.ns, "acme"), v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable)
	})
	siteBefore := eventCounts(eventsAbout(t, s.ns, "DialinSite", "acme"))
	gatewayBefore := eventCounts(eventsAbout(t, s.ns, "DialinGateway", "main"))

	// The member dies: one Event per changed condition, each once. These
	// Events come seconds after any of the reconcile above.
	s.waitServerDown(t)
	unavailable := eventKey{corev1.EventTypeWarning, v1alpha1.ConditionReady, v1alpha1.ReasonGatewayUnavailable}
	noPeer := eventKey{corev1.EventTypeNormal, v1alpha1.ConditionDegraded, v1alpha1.ReasonNoPeerConnected}
	noMember := eventKey{corev1.EventTypeWarning, v1alpha1.ConditionReady, v1alpha1.ReasonNoMemberAlive}
	memberDown := eventKey{corev1.EventTypeWarning, v1alpha1.ConditionDegraded, v1alpha1.ReasonMemberDown}
	eventually(t, func(c *assert.CollectT) {
		want := maps.Clone(siteBefore)
		want[unavailable]++
		want[noPeer]++
		assert.Equal(c, want, eventCounts(eventsAbout(c, s.ns, "DialinSite", "acme")))
		want = maps.Clone(gatewayBefore)
		want[noMember]++
		want[memberDown]++
		assert.Equal(c, want, eventCounts(eventsAbout(c, s.ns, "DialinGateway", "main")))
	})
}

// reasons returns each condition's status and reason by its type.
func reasons(conditions []metav1.Condition) map[string]string {
	out := make(map[string]string, len(conditions))
	for _, c := range conditions {
		out[c.Type] = string(c.Status) + " " + c.Reason
	}
	return out
}

// warnings counts the Warning Events about gateway main and site acme.
func warnings(c assert.TestingT, ns string) int32 {
	var n int32
	for _, events := range [][]eventsv1.Event{eventsAbout(c, ns, "DialinGateway", "main"), eventsAbout(c, ns, "DialinSite", "acme")} {
		for key, count := range eventCounts(events) {
			if key.typ == corev1.EventTypeWarning {
				n += count
			}
		}
	}
	return n
}

// reconciles returns how often the controllers named name have reconciled
// in this process.
func reconciles(c assert.TestingT, name string) float64 {
	families, err := metrics.Registry.Gather()
	assert.NoError(c, err)
	var n float64
	for _, f := range families {
		if f.GetName() != "controller_runtime_reconcile_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "controller" && l.GetValue() == name {
					n += m.GetCounter().GetValue()
				}
			}
		}
	}
	return n
}

// After a start, as after a leader change, the controller does not know
// which members are alive until Members has judged their Leases once. Until
// then the status stays as it was: no condition changes, no Event, and
// dialin_site_ready stays 1. The first pass makes both reconcilers run
// again, and changes nothing either: n1's member, alive all along, stays
// ready, and n2's member, which died before the restart, stays not ready,
// although the new observer sees its Lease for the first time (carry-over
// item 41).
func TestRestartKeepsTheMemberStatus(t *testing.T) {
	s := connectAcme(t)
	s.waitConnected(t)
	const acme = "gateway=main,site=acme"
	memberDown := eventKey{corev1.EventTypeWarning, v1alpha1.ConditionDegraded, v1alpha1.ReasonMemberDown}
	asExpected := eventKey{corev1.EventTypeNormal, v1alpha1.ConditionDegraded, v1alpha1.ReasonAsExpected}

	// The gateway's start may have had n1's member down until its first
	// renewal: the counts start from here.
	var start map[eventKey]int32
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		condition(c, gatewayOf(c, s.ns), v1alpha1.ConditionDegraded, metav1.ConditionFalse, v1alpha1.ReasonAsExpected)
		start = eventCounts(eventsAbout(c, s.ns, "DialinGateway", "main"))
		assert.NotZero(c, start[asExpected], "the Event of the last change has arrived")
	})

	// n2 joins without a member, then its pod writes a Lease, which it never
	// renews: n2 is down, up for one Lease duration, and down again.
	n2 := createNode(t, s.ns, "n2", gatewayNode(s.ns, "b"), map[string]string{addressAnno: "203.0.113.12"})
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		assert.Equal(c, start[memberDown]+1, eventCounts(eventsAbout(c, s.ns, "DialinGateway", "main"))[memberDown])
	})
	create(t, memberLease(s.ns, n2.Name, "gw-n2"))
	n2Down := func(c assert.TestingT) bool {
		ready, ok := endpointReady(c, s.ns, n2.Name)
		return assert.True(c, ok, "n2's endpoint") && assert.False(c, ready, "n2's endpoint ready")
	}
	var warningsBefore int32
	var gatewayEventsBefore, siteEventsBefore map[eventKey]int32
	eventuallyWithin(t, leaseDuration+10*time.Second, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		gwEvents := eventCounts(eventsAbout(c, s.ns, "DialinGateway", "main"))
		assert.Equal(c, start[asExpected]+1, gwEvents[asExpected], "n2's member came up")
		assert.Equal(c, start[memberDown]+2, gwEvents[memberDown], "n2's member died")
		n2Down(c)
		up, ok := memberUp(c, s.ns, n2.Name)
		assert.True(c, ok)
		assert.Zero(c, up, "n2's member_up")
	})
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		gw := gatewayOf(c, s.ns)
		condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonServing)
		condition(c, gw, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonMemberDown)
		assert.Equal(c, 1.0, series(c, "dialin_site_ready", s.ns)[acme])
		// The Events of the last changes have arrived.
		gwEvents := eventCounts(eventsAbout(c, s.ns, "DialinGateway", "main"))
		assert.EqualValues(c, 1, gwEvents[eventKey{corev1.EventTypeNormal, v1alpha1.ConditionReady, v1alpha1.ReasonServing}])
		siteEvents := eventCounts(eventsAbout(c, s.ns, "DialinSite", "acme"))
		assert.EqualValues(c, 1, siteEvents[eventKey{corev1.EventTypeNormal, v1alpha1.ConditionReady, v1alpha1.ReasonAllPortsReachable}])
		warningsBefore = warnings(c, s.ns)
		gatewayEventsBefore, siteEventsBefore = gwEvents, siteEvents
	})
	gatewayBefore := reasons(gatewayOf(t, s.ns).Status.Conditions)
	siteBefore := reasons(siteOf(t, s.ns, "acme").Status.Conditions)

	// n1's pod renews its Lease all along.
	ctx, cancel := context.WithCancel(context.Background())
	var renewing sync.WaitGroup
	renewing.Go(func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				renewLease(t, s.ns, s.lease)
			}
		}
	})
	t.Cleanup(func() {
		cancel()
		renewing.Wait()
	})

	unchanged := func(c assert.TestingT) bool {
		return assert.Equal(c, gatewayBefore, reasons(gatewayOf(c, s.ns).Status.Conditions), "gateway") &&
			assert.Equal(c, siteBefore, reasons(siteOf(c, s.ns, "acme").Status.Conditions), "site") &&
			assert.Equal(c, 1.0, series(c, "dialin_site_ready", s.ns)[acme], "dialin_site_ready") &&
			assert.Equal(c, warningsBefore, warnings(c, s.ns), "Warning Events") &&
			assert.Equal(c, gatewayEventsBefore, eventCounts(eventsAbout(c, s.ns, "DialinGateway", "main")), "gateway Events") &&
			assert.Equal(c, siteEventsBefore, eventCounts(eventsAbout(c, s.ns, "DialinSite", "acme")), "site Events") &&
			n2Down(c)
	}
	watch := func(d time.Duration, check func() bool) {
		t.Helper()
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if !check() {
				t.FailNow()
			}
		}
	}

	// The new manager's Members holds its first pass until release closes:
	// its clock blocks, and a pass reads the clock before it lists the
	// Leases.
	s.stop()
	gatewayReconciles, siteReconciles := reconciles(t, "dialingateway"), reconciles(t, "dialinsite")
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	startStatus(t, s.ns, func() time.Time {
		<-release
		return time.Now()
	})
	// Registered after the manager's stop, so it runs before it: a blocked
	// pass would keep Members, and so the manager, from stopping.
	t.Cleanup(releaseOnce)

	watch(3*time.Second, func() bool {
		_, passed := memberUp(t, s.ns, s.node)
		return assert.False(t, passed, "Members has not finished a pass") && unchanged(t)
	})
	assert.Greater(t, reconciles(t, "dialingateway"), gatewayReconciles, "the new GatewayReconciler ran")
	assert.Greater(t, reconciles(t, "dialinsite"), siteReconciles, "the new SitesReconciler ran")

	siteReconciles = reconciles(t, "dialinsite")
	releaseOnce()
	eventually(t, func(c *assert.CollectT) {
		up, passed := memberUp(c, s.ns, s.node)
		assert.True(c, passed, "Members has finished a pass")
		assert.Equal(c, 1.0, up)
		up, passed = memberUp(c, s.ns, n2.Name)
		assert.True(c, passed, "n2's member_up")
		assert.Zero(c, up, "n2's member_up")
		assert.Greater(c, reconciles(c, "dialinsite"), siteReconciles, "the SitesReconciler heard of the first pass")
	})
	// Beyond one Lease duration after the first pass, when n2's member is
	// judged dead.
	watch(leaseDuration+2*time.Second, func() bool {
		up, _ := memberUp(t, s.ns, n2.Name)
		return assert.Zero(t, up, "n2's member_up") && unchanged(t)
	})
}

// series returns the series of the gauge name in namespace ns, each keyed by
// its other labels as name=value pairs in label order, joined by ",".
func series(c assert.TestingT, name, ns string) map[string]float64 {
	families, err := metrics.Registry.Gather()
	assert.NoError(c, err)
	out := map[string]float64{}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			var pairs []string
			inNamespace := false
			for _, l := range m.GetLabel() {
				if l.GetName() == "namespace" {
					inNamespace = l.GetValue() == ns
					continue
				}
				pairs = append(pairs, l.GetName()+"="+l.GetValue())
			}
			if inNamespace {
				out[strings.Join(pairs, ",")] = m.GetGauge().GetValue()
			}
		}
	}
	return out
}

func TestControllerMetrics(t *testing.T) {
	s := connectAcme(t)
	const acme = "gateway=main,site=acme"
	cond := func(condition, reason, site string) string {
		return "condition=" + condition + ",gateway=main,reason=" + reason + ",site=" + site
	}
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		assert.Equal(c, map[string]float64{acme: 1}, series(c, "dialin_site_ready", s.ns))
		assert.Equal(c, map[string]float64{acme: 1}, series(c, "dialin_site_zones", s.ns))
		assert.Equal(c, map[string]float64{
			cond(v1alpha1.ConditionAccepted, v1alpha1.ReasonAccepted, "acme"):        1,
			cond(v1alpha1.ConditionReady, v1alpha1.ReasonAllPortsReachable, "acme"):  1,
			cond(v1alpha1.ConditionDegraded, v1alpha1.ReasonPeerMissing, "acme"):     1,
			cond(v1alpha1.ConditionZoneRedundant, v1alpha1.ReasonSingleZone, "acme"): 0,
		}, series(c, "dialin_site_condition", s.ns))
		assert.Equal(c, map[string]float64{
			"gateway=main,peer=10.33.0.5,site=acme": 1,
			"gateway=main,peer=10.33.0.6,site=acme": 0,
		}, series(c, "dialin_peer_held_pods", s.ns))
	})

	// A removed peer's series goes; a condition's series carries its new
	// reason only.
	updateSite(t, s.ns, "acme", func(site *v1alpha1.DialinSite) { site.Spec.Peers = site.Spec.Peers[:1] })
	// A site that is not accepted keeps its series, not ready.
	create(t, newSite(s.ns, "other", 5))
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		assert.Equal(c, map[string]float64{acme: 1, "gateway=main,site=other": 0}, series(c, "dialin_site_ready", s.ns))
		assert.Equal(c, map[string]float64{acme: 1, "gateway=main,site=other": 0}, series(c, "dialin_site_zones", s.ns))
		assert.Equal(c, map[string]float64{
			cond(v1alpha1.ConditionAccepted, v1alpha1.ReasonAccepted, "acme"):          1,
			cond(v1alpha1.ConditionReady, v1alpha1.ReasonAllPortsReachable, "acme"):    1,
			cond(v1alpha1.ConditionDegraded, v1alpha1.ReasonAllPeersConnected, "acme"): 0,
			cond(v1alpha1.ConditionZoneRedundant, v1alpha1.ReasonSingleZone, "acme"):   0,
			cond(v1alpha1.ConditionAccepted, v1alpha1.ReasonConflict, "other"):         0,
			cond(v1alpha1.ConditionReady, v1alpha1.ReasonNotAccepted, "other"):         0,
		}, series(c, "dialin_site_condition", s.ns))
		assert.Equal(c, map[string]float64{"gateway=main,peer=10.33.0.5,site=acme": 1},
			series(c, "dialin_peer_held_pods", s.ns))
	})

	// A deleted site's series go.
	deleteSite(t, s.ns, "acme")
	deleteSite(t, s.ns, "other")
	eventually(t, func(c *assert.CollectT) {
		for _, name := range []string{"dialin_site_ready", "dialin_site_zones", "dialin_site_condition", "dialin_peer_held_pods"} {
			assert.Empty(c, series(c, name, s.ns), name)
		}
	})
}
