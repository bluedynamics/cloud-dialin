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

package hold

import (
	"net/netip"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// The initiation gate: the device's bind asks MayInitiate before a handshake
// initiation leaves (wgdev.Config.MayInitiate).
//
// CanSend stops the pod's own probes and connections, but not the device:
// 15 s after a data packet went unanswered, wireguard-go starts a handshake
// by itself and repeats it every 5 s, while the pod still holds the peer. A
// remote that moved to another pod and kept its listen port would answer and
// be pulled back. So an initiation may leave only for the endpoint the
// restart takeover expects, or for a peer whose transport data the tracker
// saw within InitiationWindow, 12 s, on its own clock. The tracker sees a
// packet at most one poll late and judges at polls, so an initiation can pass
// until InitiationWindow plus two poll intervals, 14 s, after the last
// packet: the device's own handshake at 15 s is refused, while the rekey of a
// working session, whose probes bring transport data every 5 s, passes.

// expectation is an endpoint the restart takeover sends a handshake
// initiation to, before the peer has sent this pod anything.
type expectation struct {
	endpoint netip.AddrPort
	until    time.Time // on the wall clock, Options.Now
}

// ExpectTakeover lets handshake initiations leave for endpoint until the
// wall clock reaches until, or until a poll sees transport data from the
// peer, whichever comes first; from then on only the endpoint the device
// reports counts. A later call for the same peer replaces this one. A peer
// the tracker was not given is ignored.
func (t *Tracker) ExpectTakeover(pub wgdev.Key, endpoint netip.AddrPort, until time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ps, ok := t.byKey[pub]; ok {
		ps.expect = expectation{endpoint: unmap(endpoint), until: until}
	}
}

// MayInitiate reports whether a handshake initiation may leave for dst: dst
// is the endpoint the device reported at the last poll for a peer whose
// transport data the tracker saw within InitiationWindow, or an endpoint an
// ExpectTakeover still allows. An IPv4-mapped address counts as its IPv4
// address. MayInitiate runs on the device's send path: it takes the state
// lock for reading only and never waits for a poll or the device.
func (t *Tracker) MayInitiate(dst netip.AddrPort) bool {
	dst = unmap(dst)
	if !dst.IsValid() {
		return false
	}
	now := t.opts.Now()
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, ps := range t.peers {
		if ps.endpointAddr == dst && ps.sawTransport && t.clock-ps.lastTransport <= t.opts.InitiationWindow {
			return true
		}
		if ps.expect.endpoint == dst && now.Before(ps.expect.until) {
			return true
		}
	}
	return false
}

// parseEndpoint parses an endpoint the device reports, unmapped; the zero
// AddrPort, which allows nothing, when there is none or it does not parse.
func parseEndpoint(s string) netip.AddrPort {
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		return netip.AddrPort{}
	}
	return unmap(ap)
}

// unmap turns an IPv4-mapped IPv6 address into its IPv4 address, so that
// both forms compare equal.
func unmap(ap netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}
