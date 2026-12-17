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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// acmeWithAlt is a bed with acme's ports http (8080) and alt (8081) and its
// remote.
func acmeWithAlt(t *testing.T) (*siteBed, siteRemote) {
	t.Helper()
	b := newSiteBed(t)
	return b, b.addSite(t, "acme", remoteAddr, acmeSource, sitePort(t, "http", 8080), sitePort(t, "alt", 8081))
}

func TestStateRecordsSiteHeldAndPorts(t *testing.T) {
	b, acme := acmeWithAlt(t)
	store := &memStore{}
	run(t, b.options(store))
	r := b.startRemote(t, acme)
	r.ServeEcho(t, 8080)
	r.ServeEcho(t, 8081)

	want := addrstate.PeerState{
		PublicKey: acme.pub().String(), Site: "acme", Held: true,
		Ports: map[string]bool{"http": true, "alt": true},
	}
	require.Eventually(t, func() bool {
		p := store.current().Peers
		return len(p) == 1 && p[0].Site == want.Site && p[0].Held && assert.ObjectsAreEqual(want.Ports, p[0].Ports)
	}, 15*time.Second, sitePoll, "the state never showed acme held with both ports passing: %+v", store.current())
	assert.Equal(t, want.PublicKey, store.current().Peers[0].PublicKey)
}

func TestPortFailureIsSavedAtTheNextCheck(t *testing.T) {
	b, acme := acmeWithAlt(t)
	store := &memStore{}
	opts := b.options(store)
	run(t, opts)
	r := b.startRemote(t, acme)
	r.ServeEcho(t, 8080)
	stopAlt := r.ServeEchoUntilStopped(t, 8081)

	require.Eventually(t, func() bool {
		p := store.current().Peers
		return len(p) == 1 && p[0].Ports["http"] && p[0].Ports["alt"]
	}, 15*time.Second, sitePoll, "alt never passed: %+v", store.current())

	stopAlt()
	// Two probe rounds to see the failure, the probe's threshold, then the
	// next state check.
	within := 2*opts.ProbeInterval + 6*time.Second
	require.Eventually(t, func() bool {
		p := store.current().Peers
		return len(p) == 1 && p[0].Held && p[0].Ports["http"] && !p[0].Ports["alt"]
	}, within, sitePoll, "alt: false never saved: %+v", store.current())
}

func TestListedPeerIsNotHeld(t *testing.T) {
	tb := newTestbed(t)
	// The remote never sends; its window, last handshake plus 180 s, ends 10 s from now.
	state := tb.pendingState(time.Now().Add(-170 * time.Second))
	// What the predecessor's pod knew describes that pod, not this one.
	state.Peers[0].Held = true
	state.Peers[0].Ports = map[string]bool{"http": true}
	store := &memStore{state: state}
	opts := tb.options(store)
	opts.TakeoverDeadline = time.Second
	run(t, opts)

	require.Eventually(t, func() bool { return len(store.savedStates()) > 0 }, 5*time.Second, poll,
		"no save after the takeover ended")
	first := store.savedStates()[0].state
	require.Len(t, first.Peers, 1)
	assert.Equal(t, tb.remotePub().String(), first.Peers[0].PublicKey)
	assert.Equal(t, "acme", first.Peers[0].Site)
	assert.False(t, first.Peers[0].Held)
	assert.Nil(t, first.Peers[0].Ports)

	require.Eventually(t, func() bool { return len(store.current().Peers) == 0 }, 15*time.Second, poll,
		"the listed peer stayed after its window closed")
	for _, sv := range store.savedStates() {
		for _, p := range sv.state.Peers {
			assert.False(t, p.Held, "never held in this run")
		}
	}
}

func TestPassingPortsLaterResultWins(t *testing.T) {
	pub := newPublicKey(t)
	cfg := sites.Config{Sites: []sites.Site{{
		Name: "acme", Ports: []sites.Port{{Name: "http"}, {Name: "alt"}, {Name: "new"}},
		Peers: []sites.Peer{{PublicKey: pub}},
	}}}
	res := func(port string, probed, passing bool) probe.Result {
		return probe.Result{Site: "acme", Port: port, Peer: pub, Probed: probed, Passing: passing}
	}
	got := gateway.PassingPorts(cfg, []probe.Result{
		res("http", true, true), res("http", true, false), // re-targeted: the later fails
		res("alt", true, false), res("alt", true, true), // the later passes
		res("new", false, true), // not probed yet
	})
	assert.Equal(t, map[wgdev.Key]map[string]bool{pub: {"http": false, "alt": true, "new": false}}, got)
}

func TestSaveDueOnSiteHeldOrPorts(t *testing.T) {
	now := time.Now()
	handshake := now.Add(-time.Minute)
	pub := newPublicKey(t).String()
	peer := func(mod func(*addrstate.PeerState)) addrstate.State {
		p := addrstate.PeerState{
			PublicKey: pub, Endpoint: "192.0.2.10:4000", LastHandshake: handshake,
			Site: "acme", Held: true, Ports: map[string]bool{"http": true, "alt": true},
		}
		mod(&p)
		return addrstate.State{Node: nodeName, Peers: []addrstate.PeerState{p}}
	}
	saved := peer(func(*addrstate.PeerState) {})
	for _, c := range []struct {
		name string
		mod  func(*addrstate.PeerState)
		want bool
	}{
		{"nothing changed", func(*addrstate.PeerState) {}, false},
		{"another site", func(p *addrstate.PeerState) { p.Site = "other" }, true},
		{"not held", func(p *addrstate.PeerState) { p.Held = false }, true},
		{"a port fails", func(p *addrstate.PeerState) { p.Ports = map[string]bool{"http": true, "alt": false} }, true},
		{"a port less", func(p *addrstate.PeerState) { p.Ports = map[string]bool{"http": true} }, true},
		{"no ports", func(p *addrstate.PeerState) { p.Ports = nil }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, gateway.SaveDue(saved, peer(c.mod), now, now))
		})
	}
}
