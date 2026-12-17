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

package gateway

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/takeover"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// SaveDue exports saveDue.
var SaveDue = saveDue

// PassingPorts exports passingPorts.
var PassingPorts = passingPorts

// SetSaveHold sets how long after Run's start a gateway saves no address
// state when its load failed; 180 s by default. Call it before Run.
func (g *Gateway) SetSaveHold(d time.Duration) {
	g.saveHold = d
}

// SetHandshakeSaveInterval sets the shortest time between two saves that
// change only handshake times for the rest of t, and restores 30 s when t
// ends. Call it before the first Run of t.
func SetHandshakeSaveInterval(t testing.TB, d time.Duration) {
	t.Helper()
	handshakeSaveInterval = d
	t.Cleanup(func() { handshakeSaveInterval = defaultHandshakeSaveInterval })
}

// ListedUntil lists the peers of st as Run does at now and returns the end
// of each listed peer's takeover window.
func (g *Gateway) ListedUntil(st addrstate.State, now time.Time) []time.Time {
	listed := g.listPeers(st, g.config(), now)
	until := make([]time.Time, len(listed))
	for i, l := range listed {
		until[i] = l.until
	}
	return until
}

// RecoveryProbe returns the takeover's probe as Run builds it for one
// takeover, with dial and read in place of the device's DialContext and Peers.
func RecoveryProbe(dial func(context.Context, netip.AddrPort) (net.Conn, error),
	read func() ([]wgdev.PeerStats, error), keys map[netip.Addr]wgdev.Key, since time.Time) takeover.ProbeFunc {
	return recoveryProbe(dial, newHandshakeCache(read), keys, since)
}

// ApplyUnvalidated applies cfg to the running gateway as Apply does, but
// without validating it, so that a test can hand the proxy a configuration
// it fails on. Call it only while Run serves.
func (g *Gateway) ApplyUnvalidated(cfg sites.Config) error {
	g.applyMu.Lock()
	defer g.applyMu.Unlock()
	return g.applyRunning(cloneSites(cfg))
}

// DevicePeers returns the peers of the open device; an error outside Run.
func (g *Gateway) DevicePeers() ([]wgdev.PeerStats, error) {
	g.devMu.RLock()
	defer g.devMu.RUnlock()
	if g.dev == nil {
		return nil, errors.New("no open device")
	}
	return g.dev.Peers()
}

// LockDeviceForReading takes the read lock of the device, as a status read
// holds it while the device answers, and returns the function that releases it.
func (g *Gateway) LockDeviceForReading() (unlock func()) {
	g.devMu.RLock()
	return g.devMu.RUnlock
}

// Usable reports whether the proxy's selector, built from tracker and prober
// as Run builds it, lets the proxy use the peer on the port.
func Usable(tracker *hold.Tracker, prober *probe.Prober, pub wgdev.Key, port string) bool {
	return selector{tracker: tracker, prober: prober}.Usable(pub, port)
}
