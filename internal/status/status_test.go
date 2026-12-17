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

package status_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/status"
)

const (
	key5 = "key-of-10.33.0.5"
	key6 = "key-of-10.33.0.6"
)

var (
	t0 = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	t1 = t0.Add(time.Minute)
)

// acme is the site acme with the peers 10.33.0.5 and 10.33.0.6 and the
// ports http and alt.
func acme() *v1alpha1.DialinSite {
	return &v1alpha1.DialinSite{
		Name: "acme", Generation: 3,
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: "main"},
			Peers: []v1alpha1.SitePeer{
				{PublicKey: key5, Address: "10.33.0.5"},
				{PublicKey: key6, Address: "10.33.0.6"},
			},
			Ports: []v1alpha1.SitePort{
				{Name: "http", Port: 80, TargetPort: 8080},
				{Name: "alt", Port: 81, TargetPort: 8081},
			},
		},
	}
}

// inputs has the gateway main with the nodes n1 in zone a, n2 in b and n3
// in c, of which the nodes alive are alive.
func inputs(states []addrstate.State, alive ...string) status.Inputs {
	zones := map[string]string{"n1": "a", "n2": "b", "n3": "c"}
	gw := &v1alpha1.DialinGateway{Name: "main"}
	for _, node := range []string{"n1", "n2", "n3"} {
		gw.Status.Endpoints = append(gw.Status.Endpoints, v1alpha1.GatewayEndpoint{Node: node, Zone: zones[node]})
	}
	live := sets.New(alive...)
	return status.Inputs{
		Gateway: gw,
		States:  states,
		Alive:   live.Has,
		Zone:    func(node string) string { return zones[node] },
	}
}

// held is the entry of a peer of acme that a pod holds, with the ports that
// pass through it.
func held(key string, handshake time.Time, ports map[string]bool) addrstate.PeerState {
	return addrstate.PeerState{PublicKey: key, LastHandshake: handshake, Site: "acme", Held: true, Ports: ports}
}

// listed is the entry of a peer of acme that a pod lists without holding it.
func listed(key string, handshake time.Time) addrstate.PeerState {
	return addrstate.PeerState{PublicKey: key, LastHandshake: handshake, Site: "acme"}
}

type peerWant struct {
	state, node, zone string
}

type condWant struct {
	status   metav1.ConditionStatus
	reason   string
	contains []string // substrings of the message
}

func TestSite(t *testing.T) {
	both := map[string]bool{"http": true, "alt": true}
	tests := []struct {
		name          string
		in            status.Inputs
		previous      v1alpha1.DialinSiteStatus
		peers         [2]peerWant // 10.33.0.5, 10.33.0.6
		reachable     map[string]bool
		readyPeers    int32
		zones         int32
		held          map[string]int
		ready         condWant
		degraded      condWant
		zoneRedundant condWant
	}{{
		name:       "a peer held by a live member is connected, a peer never seen while a member is alive has no handshake",
		in:         inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{held(key5, t1, both)}}}, "n1"),
		peers:      [2]peerWant{{v1alpha1.PeerConnected, "n1", "a"}, {v1alpha1.PeerNoHandshake, "", ""}},
		reachable:  map[string]bool{"http": true, "alt": true},
		readyPeers: 1, zones: 1,
		held:  map[string]int{key5: 1, key6: 0},
		ready: condWant{metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable, []string{"ports http, alt", "10.33.0.5 on n1"}},
		degraded: condWant{metav1.ConditionTrue, v1alpha1.ReasonPeerMissing,
			[]string{"not connected: 10.33.0.6 without handshake", "connected: 10.33.0.5 on n1"}},
		zoneRedundant: condWant{metav1.ConditionFalse, v1alpha1.ReasonSingleZone, []string{"10.33.0.5 in a"}},
	}, {
		name: "a port that passes through no connected peer is unreachable",
		in: inputs([]addrstate.State{
			{Node: "n1", Peers: []addrstate.PeerState{held(key5, t1, map[string]bool{"http": true, "alt": false})}},
			{Node: "n2", Peers: []addrstate.PeerState{held(key6, t1, map[string]bool{"http": true})}},
		}, "n1", "n2"),
		peers:      [2]peerWant{{v1alpha1.PeerConnected, "n1", "a"}, {v1alpha1.PeerConnected, "n2", "b"}},
		reachable:  map[string]bool{"http": true, "alt": false},
		readyPeers: 2, zones: 2,
		held:  map[string]int{key5: 1, key6: 1},
		ready: condWant{metav1.ConditionFalse, v1alpha1.ReasonPortUnreachable, []string{"port alt", "peers 10.33.0.5 on n1, 10.33.0.6 on n2"}},
		degraded: condWant{metav1.ConditionFalse, v1alpha1.ReasonAllPeersConnected,
			[]string{"10.33.0.5 on n1, 10.33.0.6 on n2"}},
		zoneRedundant: condWant{metav1.ConditionTrue, v1alpha1.ReasonMultipleZones,
			[]string{"zones a, b", "10.33.0.5 in a, 10.33.0.6 in b"}},
	}, {
		name: "a port is reachable through any connected peer",
		in: inputs([]addrstate.State{
			{Node: "n1", Peers: []addrstate.PeerState{held(key5, t1, map[string]bool{"http": true, "alt": false})}},
			{Node: "n2", Peers: []addrstate.PeerState{held(key6, t1, map[string]bool{"http": false, "alt": true})}},
		}, "n1", "n2"),
		peers:      [2]peerWant{{v1alpha1.PeerConnected, "n1", "a"}, {v1alpha1.PeerConnected, "n2", "b"}},
		reachable:  map[string]bool{"http": true, "alt": true},
		readyPeers: 2, zones: 2,
		held: map[string]int{key5: 1, key6: 1},
		ready: condWant{metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable,
			[]string{"ports http, alt", "peers 10.33.0.5 on n1, 10.33.0.6 on n2"}},
		degraded:      condWant{metav1.ConditionFalse, v1alpha1.ReasonAllPeersConnected, []string{"10.33.0.5", "10.33.0.6"}},
		zoneRedundant: condWant{metav1.ConditionTrue, v1alpha1.ReasonMultipleZones, []string{"zones a, b"}},
	}, {
		name: "a peer a live member lists without holding has no handshake on that node, also when previous names another",
		in:   inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{listed(key5, t0)}}}, "n1"),
		previous: v1alpha1.DialinSiteStatus{Peers: []v1alpha1.SitePeerStatus{
			{PublicKey: key5, Address: "10.33.0.5", State: v1alpha1.PeerConnected, Node: "n3"},
		}},
		peers:     [2]peerWant{{v1alpha1.PeerNoHandshake, "n1", "a"}, {v1alpha1.PeerNoHandshake, "", ""}},
		reachable: map[string]bool{"http": false, "alt": false},
		held:      map[string]int{key5: 0, key6: 0},
		ready: condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected,
			[]string{"10.33.0.5 without handshake, its server n1 up", "10.33.0.6 without handshake", "ports http, alt unreachable"}},
		degraded:      condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected, []string{"10.33.0.5", "10.33.0.6"}},
		zoneRedundant: condWant{metav1.ConditionFalse, v1alpha1.ReasonSingleZone, []string{"no peer connected"}},
	}, {
		name: "a peer held in a dead member's state has its server down; with another peer on a live server no peer is connected",
		in: inputs([]addrstate.State{
			{Node: "n1", Peers: []addrstate.PeerState{held(key5, t1, both)}},
			{Node: "n2", Peers: []addrstate.PeerState{listed(key6, t0)}},
		}, "n2"),
		peers:     [2]peerWant{{v1alpha1.PeerServerDown, "n1", "a"}, {v1alpha1.PeerNoHandshake, "n2", "b"}},
		reachable: map[string]bool{"http": false, "alt": false},
		held:      map[string]int{key5: 0, key6: 0},
		ready: condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected,
			[]string{"10.33.0.5 with its server n1 down", "10.33.0.6 without handshake, its server n2 up", "ports http, alt"}},
		degraded:      condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected, []string{"10.33.0.5", "10.33.0.6"}},
		zoneRedundant: condWant{metav1.ConditionFalse, v1alpha1.ReasonSingleZone, []string{"no peer connected"}},
	}, {
		name:      "a server down and a peer never seen while another member is alive: no peer is connected",
		in:        inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{held(key5, t1, both)}}}, "n2"),
		peers:     [2]peerWant{{v1alpha1.PeerServerDown, "n1", "a"}, {v1alpha1.PeerNoHandshake, "", ""}},
		reachable: map[string]bool{"http": false, "alt": false},
		held:      map[string]int{key5: 0, key6: 0},
		ready: condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected,
			[]string{"10.33.0.5 with its server n1 down", "10.33.0.6 without handshake"}},
		degraded:      condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected, []string{"10.33.0.5", "10.33.0.6"}},
		zoneRedundant: condWant{metav1.ConditionFalse, v1alpha1.ReasonSingleZone, []string{"no peer connected"}},
	}, {
		name: "every peer's server down, one known from previous: the gateway is unavailable",
		in:   inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{held(key5, t1, both)}}}, "n3"),
		previous: v1alpha1.DialinSiteStatus{Peers: []v1alpha1.SitePeerStatus{
			{PublicKey: key6, Address: "10.33.0.6", State: v1alpha1.PeerConnected, Node: "n2", LastHandshake: &metav1.Time{Time: t0}},
		}},
		peers:     [2]peerWant{{v1alpha1.PeerServerDown, "n1", "a"}, {v1alpha1.PeerServerDown, "n2", "b"}},
		reachable: map[string]bool{"http": false, "alt": false},
		held:      map[string]int{key5: 0, key6: 0},
		ready: condWant{metav1.ConditionFalse, v1alpha1.ReasonGatewayUnavailable,
			[]string{"10.33.0.5 with its server n1 down", "10.33.0.6 with its server n2 down", "ports http, alt unreachable"}},
		degraded:      condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected, []string{"10.33.0.5", "10.33.0.6"}},
		zoneRedundant: condWant{metav1.ConditionFalse, v1alpha1.ReasonSingleZone, []string{"no peer connected"}},
	}, {
		name:      "no member alive: a peer never seen has no server up and the gateway is unavailable",
		in:        inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{held(key5, t1, both)}}}),
		peers:     [2]peerWant{{v1alpha1.PeerServerDown, "n1", "a"}, {v1alpha1.PeerServerDown, "", ""}},
		reachable: map[string]bool{"http": false, "alt": false},
		held:      map[string]int{key5: 0, key6: 0},
		ready: condWant{metav1.ConditionFalse, v1alpha1.ReasonGatewayUnavailable,
			[]string{"10.33.0.5 with its server n1 down", "10.33.0.6 with no gateway server up"}},
		degraded:      condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected, []string{"10.33.0.5", "10.33.0.6"}},
		zoneRedundant: condWant{metav1.ConditionFalse, v1alpha1.ReasonSingleZone, []string{"no peer connected"}},
	}, {
		name: "a peer held by two live members counts both, not a dead one, and is on the one with the latest handshake",
		in: inputs([]addrstate.State{
			{Node: "n1", Peers: []addrstate.PeerState{held(key5, t0, both)}},
			{Node: "n2", Peers: []addrstate.PeerState{held(key5, t1, both)}},
			{Node: "n3", Peers: []addrstate.PeerState{held(key5, t1.Add(time.Minute), both)}},
		}, "n1", "n2"),
		peers:      [2]peerWant{{v1alpha1.PeerConnected, "n2", "b"}, {v1alpha1.PeerNoHandshake, "", ""}},
		reachable:  map[string]bool{"http": true, "alt": true},
		readyPeers: 1, zones: 1,
		held:          map[string]int{key5: 2, key6: 0},
		ready:         condWant{metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable, []string{"10.33.0.5 on n2"}},
		degraded:      condWant{metav1.ConditionTrue, v1alpha1.ReasonPeerMissing, []string{"10.33.0.6"}},
		zoneRedundant: condWant{metav1.ConditionFalse, v1alpha1.ReasonSingleZone, []string{"10.33.0.5 in b"}},
	}, {
		name: "an entry of another site with the peer's key is not the peer",
		in: inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{
			{PublicKey: key5, LastHandshake: t1, Site: "other", Held: true, Ports: both},
		}}}, "n1"),
		peers:     [2]peerWant{{v1alpha1.PeerNoHandshake, "", ""}, {v1alpha1.PeerNoHandshake, "", ""}},
		reachable: map[string]bool{"http": false, "alt": false},
		held:      map[string]int{key5: 0, key6: 0},
		ready: condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected,
			[]string{"10.33.0.5 without handshake", "10.33.0.6 without handshake"}},
		degraded:      condWant{metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected, []string{"10.33.0.5", "10.33.0.6"}},
		zoneRedundant: condWant{metav1.ConditionFalse, v1alpha1.ReasonSingleZone, []string{"no peer connected"}},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := status.Site(acme(), tt.previous, tt.in)

			require.Len(t, r.Status.Peers, 2)
			for i, want := range tt.peers {
				p := r.Status.Peers[i]
				assert.Equal(t, acme().Spec.Peers[i].PublicKey, p.PublicKey)
				assert.Equal(t, acme().Spec.Peers[i].Address, p.Address)
				assert.Equal(t, want, peerWant{p.State, p.Node, p.Zone}, p.Address)
			}
			reachable := map[string]bool{}
			for _, p := range r.Status.Ports {
				reachable[p.Name] = p.Reachable
				assert.Zero(t, p.GatewayPort, "the controller sets the gateway port")
			}
			assert.Equal(t, tt.reachable, reachable)
			assert.Equal(t, tt.readyPeers, r.Status.ReadyPeers)
			assert.Equal(t, tt.zones, r.Status.Zones)
			assert.Equal(t, tt.held, r.HeldPods)
			assert.Empty(t, r.Status.ServiceName)
			assert.Nil(t, meta.FindStatusCondition(r.Status.Conditions, v1alpha1.ConditionAccepted))
			assertCondition(t, r.Status.Conditions, v1alpha1.ConditionReady, tt.ready)
			assertCondition(t, r.Status.Conditions, v1alpha1.ConditionDegraded, tt.degraded)
			assertCondition(t, r.Status.Conditions, v1alpha1.ConditionZoneRedundant, tt.zoneRedundant)
		})
	}
}

func assertCondition(t *testing.T, conditions []metav1.Condition, typ string, want condWant) {
	t.Helper()
	c := meta.FindStatusCondition(conditions, typ)
	require.NotNil(t, c, typ)
	assert.Equal(t, want.status, c.Status, typ)
	assert.Equal(t, want.reason, c.Reason, typ)
	assert.EqualValues(t, 3, c.ObservedGeneration, typ)
	for _, s := range want.contains {
		assert.Contains(t, c.Message, s, typ)
	}
}

// The status takes the time of a handshake from the state that holds the
// peer, else from the state that lists it, else from previous, at the
// second, as the API stores it.
func TestSiteLastHandshake(t *testing.T) {
	precise := t1.Add(400 * time.Millisecond)
	r := status.Site(acme(), v1alpha1.DialinSiteStatus{Peers: []v1alpha1.SitePeerStatus{
		{PublicKey: key6, Address: "10.33.0.6", Node: "n2", LastHandshake: &metav1.Time{Time: t0}},
	}}, inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{held(key5, precise, nil)}}}, "n1"))

	require.NotNil(t, r.Status.Peers[0].LastHandshake)
	assert.True(t, t1.Equal(r.Status.Peers[0].LastHandshake.Time), "%v", r.Status.Peers[0].LastHandshake)
	require.NotNil(t, r.Status.Peers[1].LastHandshake)
	assert.True(t, t0.Equal(r.Status.Peers[1].LastHandshake.Time), "%v", r.Status.Peers[1].LastHandshake)

	r = status.Site(acme(), v1alpha1.DialinSiteStatus{},
		inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{listed(key5, time.Time{})}}}, "n1"))
	assert.Nil(t, r.Status.Peers[0].LastHandshake, "a peer never handshook has no time")
}

func TestSetSiteKeepsWhatTheSitesReconcilerOwns(t *testing.T) {
	site := acme()
	accepted := metav1.Condition{Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonAccepted}
	site.Status = v1alpha1.DialinSiteStatus{
		ServiceName: "acme",
		Ports:       []v1alpha1.SitePortStatus{{Name: "http", GatewayPort: 20000}, {Name: "alt", GatewayPort: 20001}},
		Conditions:  []metav1.Condition{accepted},
	}
	in := inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{
		held(key5, t1, map[string]bool{"http": true}),
	}}}, "n1")

	status.SetSite(site, status.Site(site, site.Status, in))

	assert.Equal(t, "acme", site.Status.ServiceName)
	assert.Equal(t, []v1alpha1.SitePortStatus{
		{Name: "http", GatewayPort: 20000, Reachable: true}, {Name: "alt", GatewayPort: 20001},
	}, site.Status.Ports)
	assert.Equal(t, accepted.Reason, meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionAccepted).Reason)
	assert.Len(t, site.Status.Peers, 2)
	assert.EqualValues(t, 1, site.Status.ReadyPeers)
	ready := meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionReady)
	require.NotNil(t, ready)
	assert.Equal(t, v1alpha1.ReasonPortUnreachable, ready.Reason)
	assert.False(t, ready.LastTransitionTime.IsZero())
}

func TestSetNotAccepted(t *testing.T) {
	site := acme()
	in := inputs([]addrstate.State{{Node: "n1", Peers: []addrstate.PeerState{
		held(key5, t1, map[string]bool{"http": true, "alt": true}),
	}}}, "n1")
	site.Status.Ports = []v1alpha1.SitePortStatus{{Name: "http", GatewayPort: 20000}, {Name: "alt", GatewayPort: 20001}}
	status.SetSite(site, status.Site(site, site.Status, in))
	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonConflict, Message: "key used by site other",
	})

	status.SetNotAccepted(site)

	assertCondition(t, site.Status.Conditions, v1alpha1.ConditionReady,
		condWant{metav1.ConditionFalse, v1alpha1.ReasonNotAccepted, []string{v1alpha1.ReasonConflict}})
	assert.Nil(t, meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionDegraded))
	assert.Nil(t, meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionZoneRedundant))
	assert.NotNil(t, meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionAccepted))
	assert.Nil(t, site.Status.Peers)
	assert.Zero(t, site.Status.ReadyPeers)
	assert.Zero(t, site.Status.Zones)
	assert.Equal(t, []v1alpha1.SitePortStatus{{Name: "http", GatewayPort: 20000}, {Name: "alt", GatewayPort: 20001}},
		site.Status.Ports, "the allocation stays, no port is reachable")
}

func TestEvents(t *testing.T) {
	cond := func(typ string, s metav1.ConditionStatus, reason, message string) metav1.Condition {
		return metav1.Condition{Type: typ, Status: s, Reason: reason, Message: message}
	}
	ready := cond(v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable, "all reachable")
	notReady := cond(v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonPortUnreachable, "port alt unreachable")
	degraded := cond(v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonPeerMissing, "10.33.0.6 missing")
	whole := cond(v1alpha1.ConditionDegraded, metav1.ConditionFalse, v1alpha1.ReasonAllPeersConnected, "all connected")
	unready := cond(v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected, "none")

	tests := []struct {
		name          string
		before, after []metav1.Condition
		want          []status.Event
	}{{
		name:  "a new condition in its good state is Normal",
		after: []metav1.Condition{ready, whole},
		want: []status.Event{
			{Type: corev1.EventTypeNormal, Condition: v1alpha1.ConditionReady, Reason: v1alpha1.ReasonAllPortsReachable, Note: "all reachable"},
			{Type: corev1.EventTypeNormal, Condition: v1alpha1.ConditionDegraded, Reason: v1alpha1.ReasonAllPeersConnected, Note: "all connected"},
		},
	}, {
		name:   "a status change to the bad state is a Warning",
		before: []metav1.Condition{ready, whole},
		after:  []metav1.Condition{notReady, degraded},
		want: []status.Event{
			{Type: corev1.EventTypeWarning, Condition: v1alpha1.ConditionReady, Reason: v1alpha1.ReasonPortUnreachable, Note: "port alt unreachable"},
			{Type: corev1.EventTypeWarning, Condition: v1alpha1.ConditionDegraded, Reason: v1alpha1.ReasonPeerMissing, Note: "10.33.0.6 missing"},
		},
	}, {
		name:   "a reason change alone is an Event",
		before: []metav1.Condition{notReady},
		after:  []metav1.Condition{unready},
		want: []status.Event{
			{Type: corev1.EventTypeWarning, Condition: v1alpha1.ConditionReady, Reason: v1alpha1.ReasonNoPeerConnected, Note: "none"},
		},
	}, {
		name:   "a changed message, generation or time alone is none",
		before: []metav1.Condition{ready},
		after: []metav1.Condition{{
			Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonAllPortsReachable,
			Message: "other words", ObservedGeneration: 4, LastTransitionTime: metav1.Now(),
		}},
	}, {
		name:   "a condition that went away is none",
		before: []metav1.Condition{ready, degraded},
		after:  []metav1.Condition{ready},
	}, {
		name: "the good state of Accepted, KeyReady and ZoneRedundant is True",
		after: []metav1.Condition{
			cond(v1alpha1.ConditionAccepted, metav1.ConditionTrue, v1alpha1.ReasonAccepted, ""),
			cond(v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonSecretNotFound, ""),
			cond(v1alpha1.ConditionZoneRedundant, metav1.ConditionFalse, v1alpha1.ReasonSingleZone, ""),
		},
		want: []status.Event{
			{Type: corev1.EventTypeNormal, Condition: v1alpha1.ConditionAccepted, Reason: v1alpha1.ReasonAccepted},
			{Type: corev1.EventTypeWarning, Condition: v1alpha1.ConditionKeyReady, Reason: v1alpha1.ReasonSecretNotFound},
			{Type: corev1.EventTypeWarning, Condition: v1alpha1.ConditionZoneRedundant, Reason: v1alpha1.ReasonSingleZone},
		},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, status.Events(tt.before, tt.after))
		})
	}
}

// An Event's note holds at most 1 kB; a longer message is cut.
func TestEventNoteIsCut(t *testing.T) {
	long := strings.Repeat("10.33.0.5 without handshake, ", 100)
	events := status.Events(nil, []metav1.Condition{{
		Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonNoPeerConnected, Message: long,
	}})
	require.Len(t, events, 1)
	assert.Equal(t, long[:1024], events[0].Note)
}
