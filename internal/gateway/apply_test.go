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
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

// The third remote of the site tests.
var (
	thirdAddr   = netip.MustParseAddr("10.33.0.7")
	thirdSource = netip.MustParseAddrPort("198.51.100.7:4000")
)

// applyConfig frees the gateway ports of cfg that freePort keeps and applies
// cfg to g.
func applyConfig(t *testing.T, g *gateway.Gateway, cfg sites.Config) {
	t.Helper()
	releaseSitePorts(cfg)
	require.NoError(t, g.Apply(cfg))
}

// cloneConfig copies cfg with its ports and peers, so that the test can
// change the copy.
func cloneConfig(cfg sites.Config) sites.Config {
	out := sites.Config{Sites: slices.Clone(cfg.Sites)}
	for i := range out.Sites {
		out.Sites[i].Ports = slices.Clone(out.Sites[i].Ports)
		out.Sites[i].Peers = slices.Clone(out.Sites[i].Peers)
	}
	return out
}

// echoLoop sends a message through an echo connection every 100 ms and
// expects it back within a second, until it is stopped or an echo fails.
type echoLoop struct {
	stopOnce sync.Once
	stopped  chan struct{}
	done     chan struct{} // closed when the loop ended; echoes, slowest and err are final then
	echoes   int
	slowest  time.Duration
	err      error
}

// startEchoLoop starts an echoLoop on c, which the test's end stops.
func startEchoLoop(t *testing.T, c net.Conn) *echoLoop {
	t.Helper()
	l := &echoLoop{stopped: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(l.done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			started := time.Now()
			if err := echo(c, fmt.Sprintf("echo %d", l.echoes)); err != nil {
				l.err = fmt.Errorf("echo %d: %w", l.echoes, err)
				return
			}
			l.echoes++
			l.slowest = max(l.slowest, time.Since(started))
			select {
			case <-l.stopped:
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(l.halt)
	return l
}

func (l *echoLoop) halt() {
	l.stopOnce.Do(func() { close(l.stopped) })
	<-l.done
}

// stop ends the loop and requires that every echo came back.
func (l *echoLoop) stop(t *testing.T) {
	t.Helper()
	l.halt()
	require.NoError(t, l.err, "the connection failed after %d echoes", l.echoes)
	t.Logf("%d echoes, the slowest took %v", l.echoes, l.slowest)
}

// echo sends msg through c and expects it back within a second.
func echo(c net.Conn, msg string) error {
	if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	if _, err := io.WriteString(c, msg); err != nil {
		return err
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(c, got); err != nil {
		return err
	}
	if string(got) != msg {
		return fmt.Errorf("got %q back", got)
	}
	return nil
}

// requireClosedWithin requires that the peer of c closes it within d.
func requireClosedWithin(t *testing.T, c net.Conn, d time.Duration, msg string) {
	t.Helper()
	require.NoError(t, c.SetReadDeadline(time.Now().Add(d)))
	_, err := c.Read(make([]byte, 1))
	require.Error(t, err, msg)
	var ne net.Error
	require.False(t, errors.As(err, &ne) && ne.Timeout(), msg)
}

// requireRefused requires that a connection to addr is refused.
func requireRefused(t *testing.T, addr net.Addr, msg string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err == nil {
		_ = c.Close()
	}
	require.ErrorIs(t, err, syscall.ECONNREFUSED, msg)
}

// devicePeer returns the device's state of pub, and whether the device has it.
func devicePeer(t *testing.T, g *gateway.Gateway, pub wgdev.Key) (wgdev.PeerStats, bool) {
	t.Helper()
	peers, err := g.DevicePeers()
	require.NoError(t, err)
	for _, p := range peers {
		if p.PublicKey == pub {
			return p, true
		}
	}
	return wgdev.PeerStats{}, false
}

// devicePeerKeys returns the public keys the device has.
func devicePeerKeys(t *testing.T, g *gateway.Gateway) []wgdev.Key {
	t.Helper()
	peers, err := g.DevicePeers()
	require.NoError(t, err)
	keys := make([]wgdev.Key, 0, len(peers))
	for _, p := range peers {
		keys = append(keys, p.PublicKey)
	}
	return keys
}

// statusPeers returns the site and public key of every peer in the status.
func statusPeers(st gateway.Status) []string {
	out := make([]string, 0, len(st.Peers))
	for _, p := range st.Peers {
		out = append(out, p.Site+"/"+p.PublicKey)
	}
	return out
}

// removals returns the "let go of peer" records of pub with reason removed.
func removals(t *testing.T, logs *logBuffer, pub wgdev.Key) int {
	t.Helper()
	n := 0
	for _, rec := range logs.records(t, "let go of peer") {
		if rec["peer"] == pub.String() && rec["reason"] == "removed" {
			n++
		}
	}
	return n
}

func TestApplyAddsASite(t *testing.T) {
	b, acme := newAcmeBed(t)
	g := serveAcme(t, b, acme)
	echoes := startEchoLoop(t, dialProxy(t, g.g.ProxyAddr("acme", "http")))
	toAcme := b.net.Sent(gwSource, acme.source)
	fromAcme := b.net.Sent(acme.source, gwSource)

	other := b.addSite(t, "other", thirdAddr, thirdSource, sitePort(t, "http", 8080))
	applied := time.Now()
	applyConfig(t, g.g, b.sites)
	b.startRemote(t, other).ServeEcho(t, 8080)
	require.Eventually(t, func() bool { return sliceReady(b.client, otherSlice) }, 15*time.Second, sitePoll,
		"the slice of other never turned ready")
	t.Logf("the slice of other was ready %v after the Apply", time.Since(applied))
	roundTrip(t, dialProxy(t, g.g.ProxyAddr("other", "http")), "hello through other")

	echoes.stop(t)
	assert.Equal(t, toAcme.Initiation, b.net.Sent(gwSource, acme.source).Initiation,
		"the gateway started a handshake with acme's remote")
	assert.Equal(t, fromAcme.Initiation, b.net.Sent(acme.source, gwSource).Initiation,
		"acme's remote started a new handshake")
	assert.True(t, sliceReady(b.client, acmeSlice))
	assert.Equal(t, []string{"acme/" + acme.pub().String(), "other/" + other.pub().String()}, statusPeers(g.status()))
}

// Review Focus 2: removing a site interrupts nothing of another site.
func TestApplyRemovesASite(t *testing.T) {
	b := newSiteBed(t)
	acme := b.addSite(t, "acme", remoteAddr, acmeSource, sitePort(t, "http", 8080))
	other := b.addSite(t, "other", otherAddr, otherSource, sitePort(t, "http", 8080))
	logs := &logBuffer{}
	opts := b.options(&memStore{})
	opts.Logger = logs.jsonLogger()
	g := run(t, opts)
	b.startRemote(t, acme).ServeEcho(t, 8080)
	b.startRemote(t, other).ServeEcho(t, 8080)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) && sliceReady(b.client, otherSlice) },
		15*time.Second, sitePoll, "the slices of acme and other were never ready at once")
	acmeAddr := g.g.ProxyAddr("acme", "http")
	acmeConn := dialProxy(t, acmeAddr)
	roundTrip(t, acmeConn, "hello acme")
	echoes := startEchoLoop(t, dialProxy(t, g.g.ProxyAddr("other", "http")))
	fromOther := b.net.Sent(otherSource, gwSource)
	require.True(t, g.status().Peers[0].Held, "acme's peer is not held; its release proves nothing")

	applied := time.Now()
	applyConfig(t, g.g, sites.Config{Sites: b.sites.Sites[1:]})
	requireClosedWithin(t, acmeConn, time.Until(applied.Add(2*time.Second)),
		"acme's connection was still open 2 s after the Apply")
	require.Eventually(t, func() bool { return sliceGone(b.client, acmeSlice) },
		time.Until(applied.Add(3*time.Second)), sitePoll, "acme's slice was still there 3 s after the Apply")
	requireRefused(t, acmeAddr, "acme's port took a connection after the Apply")
	assert.Nil(t, g.g.ProxyAddr("acme", "http"))
	// The tracker forgets a removed peer, so its Released counter is gone;
	// the release shows in the log, which SetPeers writes before OnRelease.
	assert.Equal(t, 1, removals(t, logs, acme.pub()), "acme's held peer was not released as removed")
	assert.NotContains(t, devicePeerKeys(t, g.g), acme.pub(), "the device still has acme's peer")
	assert.Equal(t, []string{"other/" + other.pub().String()}, statusPeers(g.status()))
	_, ok := portReachable(t, g.g.Collector(), map[string]string{"site": "acme"})
	assert.False(t, ok, "the metrics still report acme")
	_, ok = portReachable(t, g.g.Collector(), map[string]string{"site": "other"})
	assert.True(t, ok, "the metrics no longer report other")

	echoes.stop(t)
	assert.True(t, sliceReady(b.client, otherSlice))
	assert.Zero(t, removals(t, logs, other.pub()))
	assert.Equal(t, fromOther.Initiation, b.net.Sent(otherSource, gwSource).Initiation,
		"other's remote started a new handshake")
}

func TestApplyChangesPorts(t *testing.T) {
	b, acme := newAcmeBed(t)
	g := run(t, b.options(&memStore{}))
	remote := b.startRemote(t, acme)
	remote.ServeEcho(t, 8080)
	remote.ServeEcho(t, 8081)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) }, 15*time.Second, sitePoll,
		"the slice of acme never turned ready")

	withAlt := cloneConfig(b.sites)
	withAlt.Sites[0].Ports = append(withAlt.Sites[0].Ports, sitePort(t, "alt", 8081))
	actions := len(b.client.Actions())
	applyConfig(t, g.g, withAlt)
	altAddr := g.g.ProxyAddr("acme", "alt")
	require.NotNil(t, altAddr, "alt does not listen")
	require.Eventually(t, func() bool {
		return slices.Equal(g.status().Peers[0].Ports,
			[]gateway.PortStatus{{Name: "http", OK: true}, {Name: "alt", OK: true}})
	}, 3*time.Second, sitePoll, "alt's probes never passed")
	// R25: alt is probed before the slice lists it, so acme's slice stays
	// ready while it gains the port.
	require.Eventually(t, func() bool {
		s, err := getSlice(b.client, acmeSlice)
		return err == nil && len(s.Ports) == 2
	}, 3*time.Second, sitePoll, "acme's slice never listed alt")
	requireReadyWrites(t, b.client, acmeSlice, actions)
	echoes := startEchoLoop(t, dialProxy(t, altAddr))

	oldHTTP := g.g.ProxyAddr("acme", "http")
	moved := cloneConfig(withAlt)
	moved.Sites[0].Ports[0].GatewayPort = freePort(t)
	applyConfig(t, g.g, moved)
	requireRefused(t, oldHTTP, "http's old gateway port took a connection")
	newHTTP := g.g.ProxyAddr("acme", "http")
	require.NotNil(t, newHTTP)
	assert.Equal(t, int(moved.Sites[0].Ports[0].GatewayPort), newHTTP.(*net.TCPAddr).Port)
	roundTrip(t, dialProxy(t, newHTTP), "hello on http's new gateway port")
	require.Eventually(t, func() bool {
		s, err := getSlice(b.client, acmeSlice)
		if err != nil || !sliceReady(b.client, acmeSlice) || len(s.Ports) != 2 {
			return false
		}
		return *s.Ports[0].Port == int32(moved.Sites[0].Ports[0].GatewayPort) && *s.Ports[1].Name == "alt"
	}, 3*time.Second, sitePoll, "acme's slice does not list the changed ports")

	echoes.stop(t)
	assert.Equal(t, altAddr, g.g.ProxyAddr("acme", "alt"))
}

// requireReadyWrites requires that the fake API server saw at least one
// write of the slice name from its action number from on, and that each of
// them is ready.
func requireReadyWrites(t *testing.T, client *fake.Clientset, name string, from int) {
	t.Helper()
	writes := sliceWritesFrom(client, name, from)
	require.NotEmpty(t, writes, "no write of %s", name)
	for i, s := range writes {
		ready := s.Endpoints[0].Conditions.Ready
		assert.True(t, ready != nil && *ready, "write %d of %d of %s is not ready", i+1, len(writes), name)
	}
}

// Removing a port keeps the site's slice ready for the port that stays.
func TestApplyRemovesAPort(t *testing.T) {
	b, acme := newAcmeBed(t)
	b.sites.Sites[0].Ports = append(b.sites.Sites[0].Ports, sitePort(t, "alt", 8081))
	g := run(t, b.options(&memStore{}))
	remote := b.startRemote(t, acme)
	remote.ServeEcho(t, 8080)
	remote.ServeEcho(t, 8081)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) }, 15*time.Second, sitePoll,
		"the slice of acme never turned ready")
	altAddr := g.g.ProxyAddr("acme", "alt")
	echoes := startEchoLoop(t, dialProxy(t, g.g.ProxyAddr("acme", "http")))

	removed := cloneConfig(b.sites)
	removed.Sites[0].Ports = removed.Sites[0].Ports[:1]
	actions := len(b.client.Actions())
	applyConfig(t, g.g, removed)
	requireRefused(t, altAddr, "alt took a connection after the Apply")
	require.Eventually(t, func() bool {
		s, err := getSlice(b.client, acmeSlice)
		return err == nil && len(s.Ports) == 1 && *s.Ports[0].Name == "http"
	}, 3*time.Second, sitePoll, "acme's slice still lists alt")
	requireReadyWrites(t, b.client, acmeSlice, actions)
	echoes.stop(t)
}

// Renaming a port keeps the site's slice ready: until the renamed port has
// passed its first probe, here for as long as its probe at a second peer
// hangs, the slices judge the site by its old ports.
func TestApplyRenamesAPort(t *testing.T) {
	b := newSiteBed(t)
	a := b.addSite(t, "acme", remoteAddr, acmeSource, sitePort(t, "http", 8080), sitePort(t, "alt", 8081))
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	second := siteRemote{key: key, addr: otherAddr, source: otherSource}
	b.sites.Sites[0].Peers = append(b.sites.Sites[0].Peers, sites.Peer{PublicKey: second.pub(), Address: second.addr})
	opts := b.options(&memStore{})
	// The probe at the second peer hangs this long, over a slice interval.
	opts.ProbeTimeout = 2 * time.Second
	g := run(t, opts)
	for _, r := range []siteRemote{a, second} {
		remote := b.startRemote(t, r)
		remote.ServeEcho(t, 8080)
		remote.ServeEcho(t, 8081)
	}
	require.Eventually(t, func() bool {
		st := g.status()
		return sliceReady(b.client, acmeSlice) && st.Peers[0].Held && st.Peers[1].Held
	}, 15*time.Second, sitePoll, "acme was never ready with both peers held")

	// The second remote answers no more, so the first probe of the renamed
	// port there hangs for ProbeTimeout.
	b.net.Drop(second.source, gwSource, true)
	renamed := cloneConfig(b.sites)
	renamed.Sites[0].Ports[1].Name = "web"
	actions := len(b.client.Actions())
	applied := time.Now()
	applyConfig(t, g.g, renamed)
	took := time.Since(applied)
	t.Logf("Apply took %v", took)
	require.Greater(t, took, time.Second, "Apply did not wait over a slice interval; the test proves nothing")
	require.Eventually(t, func() bool {
		s, err := getSlice(b.client, acmeSlice)
		return err == nil && len(s.Ports) == 2 && *s.Ports[1].Name == "web"
	}, 3*time.Second, sitePoll, "acme's slice does not list web")
	requireReadyWrites(t, b.client, acmeSlice, actions)
	roundTrip(t, dialProxy(t, g.g.ProxyAddr("acme", "web")), "hello on web")
}

// R24: a peer whose key moves to another site with the same address keeps
// its device peer and its session; only its connections through the old
// site end.
func TestApplyMovesAPeerToAnotherSite(t *testing.T) {
	b := newSiteBed(t)
	a := b.addSite(t, "acme", remoteAddr, acmeSource, sitePort(t, "http", 8080))
	// acme keeps a silent peer, so it stays a site after the move.
	silent := newPublicKey(t)
	b.sites.Sites[0].Peers = append(b.sites.Sites[0].Peers, sites.Peer{PublicKey: silent, Address: otherAddr})
	// other's port has another target port, so it passes only once A is
	// probed for other.
	c := b.addSite(t, "other", thirdAddr, thirdSource, sitePort(t, "http", 8081)) // never started
	logs := &logBuffer{}
	opts := b.options(&memStore{})
	opts.Logger = logs.jsonLogger()
	g := run(t, opts)
	remote := b.startRemote(t, a)
	remote.ServeEcho(t, 8080)
	remote.ServeEcho(t, 8081)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) }, 15*time.Second, sitePoll,
		"the slice of acme never turned ready")
	acmeConn := dialProxy(t, g.g.ProxyAddr("acme", "http"))
	roundTrip(t, acmeConn, "hello through acme")
	before, ok := devicePeer(t, g.g, a.pub())
	require.True(t, ok)
	toA := b.net.Sent(gwSource, a.source)

	cfg := cloneConfig(b.sites)
	cfg.Sites[0].Peers = cfg.Sites[0].Peers[1:]
	cfg.Sites[1].Peers = append(cfg.Sites[1].Peers, sites.Peer{PublicKey: a.pub(), Address: a.addr})
	applied := time.Now()
	applyConfig(t, g.g, cfg)

	requireClosedWithin(t, acmeConn, time.Until(applied.Add(2*time.Second)),
		"the connection through acme to A outlived the move")
	require.Eventually(t, func() bool { return sliceGone(b.client, acmeSlice) },
		time.Until(applied.Add(3*time.Second)), sitePoll, "acme's slice outlived the move of its only connected peer")
	require.Eventually(t, func() bool { return sliceReady(b.client, otherSlice) }, 15*time.Second, sitePoll,
		"A never served other")
	t.Logf("the slice of other was ready %v after the Apply", time.Since(applied))
	roundTrip(t, dialProxy(t, g.g.ProxyAddr("other", "http")), "hello through other")

	p, ok := devicePeer(t, g.g, a.pub())
	require.True(t, ok, "the device lost A's key")
	assert.Equal(t, before.LastHandshake, p.LastHandshake, "A's session did not survive the move")
	assert.Equal(t, before.Endpoint, p.Endpoint)
	assert.Equal(t, toA.Initiation, b.net.Sent(gwSource, a.source).Initiation, "the gateway started a handshake")
	assert.Zero(t, removals(t, logs, a.pub()), "the pod let go of A")
	st := g.status()
	assert.Equal(t, []string{"acme/" + silent.String(), "other/" + c.pub().String(), "other/" + a.pub().String()},
		statusPeers(st))
	assert.True(t, st.Peers[2].Held, "A is not held at other")
}

// A peer whose address changes is removed from the device and added again,
// in R23's order: its session drops, and its remote has to start a
// handshake again.
func TestApplyChangesAPeersAddress(t *testing.T) {
	b, acme := newAcmeBed(t)
	logs := &logBuffer{}
	opts := b.options(&memStore{})
	opts.Logger = logs.jsonLogger()
	g := run(t, opts)
	remote := b.startRemote(t, acme)
	remote.ServeEcho(t, 8080)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) }, 15*time.Second, sitePoll,
		"the slice of acme never turned ready")
	acmeConn := dialProxy(t, g.g.ProxyAddr("acme", "http"))
	roundTrip(t, acmeConn, "hello through acme")
	toA := b.net.Sent(gwSource, acme.source)

	cfg := cloneConfig(b.sites)
	cfg.Sites[0].Peers[0].Address = thirdAddr
	applied := time.Now()
	applyConfig(t, g.g, cfg)

	p, ok := devicePeer(t, g.g, acme.pub())
	require.True(t, ok, "the device lost A's key")
	assert.True(t, p.LastHandshake.IsZero(), "A's session survived the change of its address")
	assert.Empty(t, p.Endpoint)
	assert.Equal(t, 1, removals(t, logs, acme.pub()), "A was not released as removed")
	requireClosedWithin(t, acmeConn, time.Until(applied.Add(2*time.Second)),
		"the connection to A's old address outlived the change")
	require.Eventually(t, func() bool { return sliceGone(b.client, acmeSlice) },
		time.Until(applied.Add(3*time.Second)), sitePoll, "acme's slice outlived the session of its only peer")

	// The remote notices the dropped session only once its own data goes
	// unanswered for 15 s, or at its rekey after 120 s; its keepalives do
	// not tell. A remote set up again with its new address, as the test
	// does, starts a handshake at once.
	remote.Close()
	moved := acme
	moved.addr = thirdAddr
	b.startRemote(t, moved).ServeEcho(t, 8080)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) }, 15*time.Second, sitePoll,
		"A never served acme at its new address")
	roundTrip(t, dialProxy(t, g.g.ProxyAddr("acme", "http")), "hello to the new address")
	p, ok = devicePeer(t, g.g, acme.pub())
	require.True(t, ok)
	assert.True(t, p.LastHandshake.After(applied), "no new handshake with A after the change")
	assert.Equal(t, toA.Initiation, b.net.Sent(gwSource, acme.source).Initiation, "the gateway started a handshake")
}

// R26: after a failed proxy.SetConfig the gateway serves what the proxy
// serves, the old configuration without the ports the proxy closed, until a
// later Apply succeeds.
func TestFailedApplyServesWhatTheProxyServes(t *testing.T) {
	b, acme := newAcmeBed(t)
	b.sites.Sites[0].Ports = append(b.sites.Sites[0].Ports, sitePort(t, "alt", 8081))
	g := run(t, b.options(&memStore{}))
	remote := b.startRemote(t, acme)
	remote.ServeEcho(t, 8080)
	remote.ServeEcho(t, 8081)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) }, 15*time.Second, sitePoll,
		"the slice of acme never turned ready")
	httpGW, alt := b.sites.Sites[0].Ports[0].GatewayPort, b.sites.Sites[0].Ports[1]

	// Two new ports ask for http's gateway port, so the proxy's second open
	// fails after it closed http. Apply would reject the configuration; the
	// test hands it over unvalidated.
	failing := cloneConfig(b.sites)
	failing.Sites[0].Ports = []sites.Port{
		{Name: "web", GatewayPort: httpGW, TargetPort: 8080},
		{Name: "web2", GatewayPort: httpGW, TargetPort: 8080},
		alt,
	}
	require.ErrorContains(t, g.g.ApplyUnvalidated(failing), `port "web2"`)
	assert.Nil(t, g.g.ProxyAddr("acme", "http"))
	assert.Nil(t, g.g.ProxyAddr("acme", "web"))
	require.Eventually(t, func() bool {
		s, err := getSlice(b.client, acmeSlice)
		return err == nil && len(s.Ports) == 1 && *s.Ports[0].Name == "alt" && sliceReady(b.client, acmeSlice)
	}, 3*time.Second, sitePoll, "acme's slice still lists the closed port")
	assert.Equal(t, []gateway.PortStatus{{Name: "alt", OK: true}}, g.status().Peers[0].Ports)
	_, ok := portReachable(t, g.g.Collector(), map[string]string{"site": "acme", "port": "http"})
	assert.False(t, ok, "the metrics still report the closed port")
	roundTrip(t, dialProxy(t, g.g.ProxyAddr("acme", "alt")), "alt still serves")

	full := cloneConfig(b.sites)
	full.Sites[0].Ports[0].Name = "web"
	applyConfig(t, g.g, full)
	require.Eventually(t, func() bool {
		s, err := getSlice(b.client, acmeSlice)
		return err == nil && len(s.Ports) == 2 && *s.Ports[0].Name == "web" &&
			*s.Ports[0].Port == int32(httpGW) && sliceReady(b.client, acmeSlice)
	}, 3*time.Second, sitePoll, "acme's slice does not list the full configuration")
	roundTrip(t, dialProxy(t, g.g.ProxyAddr("acme", "web")), "web serves")
	assert.Equal(t, []gateway.PortStatus{{Name: "web", OK: true}, {Name: "alt", OK: true}}, g.status().Peers[0].Ports)
}

func TestApplyBeforeRun(t *testing.T) {
	b, acme := newAcmeBed(t)
	store := &memStore{}
	opts := b.options(store)
	opts.LoadAttemptTimeout = time.Second
	g := newGateway(t, opts)

	// Before Run, Apply replaces the configuration Run starts with.
	otherKey := newPublicKey(t)
	first := sites.Config{Sites: []sites.Site{{
		Name: "other", ServiceName: "other", Ports: []sites.Port{sitePort(t, "http", 8080)},
		Peers: []sites.Peer{{PublicKey: otherKey, Address: otherAddr}},
	}}}
	applyConfig(t, g, first)
	assert.Equal(t, []string{"other/" + otherKey.String()}, statusPeers(g.Status()))

	// So does an Apply while Run still loads the address state.
	store.blockNextLoads(1)
	r := runGateway(t, g)
	require.Eventually(t, func() bool { return store.loadCount() > 0 }, time.Second, poll, "Run did not load")
	last := cloneConfig(b.sites)
	last.Sites = append(last.Sites, sites.Site{
		Name: "third", ServiceName: "third", Ports: []sites.Port{sitePort(t, "http", 8080)},
		Peers: []sites.Peer{{PublicKey: newPublicKey(t), Address: thirdAddr}},
	})
	applyConfig(t, g, last)
	require.Nil(t, g.ProxyAddr("acme", "http"), "Run built its parts before the Apply; the test proves nothing")

	r.waitReady(t, 3*time.Second)
	assert.Equal(t, []string{"acme/" + acme.pub().String(), "third/" + last.Sites[1].Peers[0].PublicKey.String()},
		statusPeers(g.Status()))
	assert.NotNil(t, g.ProxyAddr("acme", "http"))
	assert.NotNil(t, g.ProxyAddr("third", "http"))
	assert.Nil(t, g.ProxyAddr("other", "http"))
	assert.ElementsMatch(t, []wgdev.Key{acme.pub(), last.Sites[1].Peers[0].PublicKey}, devicePeerKeys(t, g))
}

func TestApplyRejectsInvalid(t *testing.T) {
	b, acme := newAcmeBed(t)
	g := run(t, b.options(&memStore{}))
	require.Eventually(t, func() bool { return g.g.ProxyAddr("acme", "http") != nil }, time.Second, poll,
		"the site ports did not open")
	addr := g.g.ProxyAddr("acme", "http")

	cfg := cloneConfig(b.sites)
	cfg.Sites = append(cfg.Sites, sites.Site{
		Name: "other", ServiceName: "other", Ports: []sites.Port{sitePort(t, "http", 8080)},
		Peers: []sites.Peer{{PublicKey: newPublicKey(t), Address: acme.addr}},
	})
	releaseSitePorts(cfg)
	err := g.g.Apply(cfg)
	require.ErrorContains(t, err, "is used twice")
	assert.Equal(t, []string{"acme/" + acme.pub().String()}, statusPeers(g.status()))
	assert.Equal(t, addr, g.g.ProxyAddr("acme", "http"))
	assert.Nil(t, g.g.ProxyAddr("other", "http"))
	assert.Equal(t, []wgdev.Key{acme.pub()}, devicePeerKeys(t, g.g))
}

func TestApplyAfterRun(t *testing.T) {
	b, _ := newAcmeBed(t)
	g := run(t, b.options(&memStore{}))
	require.Eventually(t, func() bool { return g.g.ProxyAddr("acme", "http") != nil }, time.Second, poll,
		"the site ports did not open")
	g.stop(t)

	require.ErrorIs(t, g.g.Apply(b.sites), gateway.ErrStopped)
}

// A listed peer that Apply removes no longer counts for the takeover, so a
// restart is ready once the listed peers that stay have recovered.
func TestRemovedListedPeerDoesNotDelayReadiness(t *testing.T) {
	b := newSiteBed(t)
	a := b.addSite(t, "acme", remoteAddr, acmeSource, sitePort(t, "http", 8080))
	silent := b.addSite(t, "other", otherAddr, otherSource, sitePort(t, "http", 8080)) // never started
	store := &memStore{}
	g1 := run(t, b.options(store))
	b.startRemote(t, a).ServeEcho(t, 8080)
	require.Eventually(t, func() bool {
		p := store.current().Peers
		return len(p) == 1 && p[0].Endpoint == a.source.String()
	}, wgtest.SessionTimeout, poll, "the store never held A")
	g1.stop(t)

	// The previous pod held B too; its remote stays silent from now on.
	st := store.current()
	st.Peers = append(st.Peers, addrstate.PeerState{
		PublicKey: silent.pub().String(), Endpoint: silent.source.String(), LastHandshake: time.Now().Add(-10 * time.Second),
	})
	logs := &logBuffer{}
	store2 := &memStore{state: st}
	opts := b.options(store2)
	opts.Logger = logs.jsonLogger()
	started := time.Now()
	g2 := run(t, opts)
	require.Eventually(t, func() bool { return g2.status().Takeover.Listed == 2 }, time.Second, poll)

	time.Sleep(time.Until(started.Add(time.Second)))
	applyConfig(t, g2.g, sites.Config{Sites: b.sites.Sites[:1]})
	require.Eventually(t, func() bool {
		for _, p := range g2.status().Takeover.Peers {
			if p.PublicKey == a.pub().String() && p.Recovered {
				return true
			}
		}
		return false
	}, wgtest.SessionTimeout, 5*time.Millisecond, "the takeover did not recover A")
	recovered := time.Now()
	g2.waitReady(t, 3*time.Second)
	t.Logf("ready %v after A's recovery was seen, %v after the start",
		time.Since(recovered), time.Since(started))
	// setReady unlocks before it logs, so the status can turn ready first.
	require.Eventually(t, func() bool { return strings.Contains(logs.String(), `"msg":"gateway ready"`) },
		time.Second, poll, "the gateway did not log that it is ready")
	assert.Equal(t, "listed peers recovered", logs.records(t, "gateway ready")[0]["reason"])
	assert.Equal(t, []string{"acme/" + a.pub().String()}, statusPeers(g2.status()))
	// B's window is open and it never recovered, but it is no longer
	// configured: the address state leaves it out.
	require.Eventually(t, func() bool { return len(store2.savedStates()) > 0 }, 3*loopInterval, poll,
		"no save after the takeover ended")
	for _, s := range store2.savedStates() {
		require.Len(t, s.state.Peers, 1, "a save lists the removed peer B")
		assert.Equal(t, a.pub().String(), s.state.Peers[0].PublicKey)
	}
}
