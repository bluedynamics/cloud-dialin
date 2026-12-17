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

package metrics

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/proxy"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

var testNow = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

func newKey(t *testing.T) wgdev.Key {
	t.Helper()
	k, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return k.PublicKey()
}

func sources(t *testing.T) Sources {
	t.Helper()
	k5, k6, unknown := newKey(t), newKey(t), newKey(t)
	a5, a6 := netip.MustParseAddr("10.33.0.5"), netip.MustParseAddr("10.33.0.6")
	cfg := sites.Config{Sites: []sites.Site{{
		Name:  "acme",
		Ports: []sites.Port{{Name: "http"}, {Name: "alt"}},
		Peers: []sites.Peer{{PublicKey: k5, Address: a5}, {PublicKey: k6, Address: a6}},
	}}}
	return Sources{
		Gateway: "main",
		Node:    "worker-1",
		Config:  func() sites.Config { return cfg },
		Hold: func() []hold.State {
			return []hold.State{
				{
					PublicKey:       k5,
					Held:            true,
					LastHandshake:   testNow.Add(-20 * time.Second),
					RxBytes:         500,
					TxBytes:         300,
					EndpointChanges: 1,
					Released:        map[string]uint64{"idle": 1},
				},
				{PublicKey: k6},
				{PublicKey: unknown, Held: true, RxBytes: 9},
			}
		},
		Probes: func() []probe.Result {
			return []probe.Result{
				{Site: "acme", Port: "http", Peer: k5, Address: a5, Probed: true, Passing: true, Duration: 12 * time.Millisecond},
				{Site: "acme", Port: "http", Peer: k6, Address: a6},
				{Site: "acme", Port: "alt", Peer: k5, Address: a5, Probed: true, LastReason: "refused", Failures: map[string]uint64{"refused": 2}},
				{Site: "acme", Port: "alt", Peer: k6, Address: a6},
			}
		},
		Proxy: func() []proxy.Stats {
			return []proxy.Stats{{
				Site: "acme", Port: "http",
				Connections: map[string]uint64{"ok": 3, "dial-error": 1},
				Active:      2, BytesToSite: 1000, BytesFromSite: 2000,
			}}
		},
		Takeover:           func() (float64, bool) { return 8.4, true },
		BlockedInitiations: func() uint64 { return 2 },
	}
}

func newTestCollector(s Sources) prometheus.Collector {
	c := NewCollector(s).(*collector)
	c.now = func() time.Time { return testNow }
	return c
}

const expected = `
# HELP dialin_gateway_blocked_initiations_total Handshake initiations the gate blocked.
# TYPE dialin_gateway_blocked_initiations_total counter
dialin_gateway_blocked_initiations_total{gateway="main",node="worker-1"} 2
# HELP dialin_gateway_peers Peers in the configuration.
# TYPE dialin_gateway_peers gauge
dialin_gateway_peers{gateway="main",node="worker-1"} 2
# HELP dialin_gateway_takeover_seconds Seconds from the pod's start until it was ready.
# TYPE dialin_gateway_takeover_seconds gauge
dialin_gateway_takeover_seconds{gateway="main",node="worker-1"} 8.4
# HELP dialin_peer_connected 1 while the pod holds the peer.
# TYPE dialin_peer_connected gauge
dialin_peer_connected{gateway="main",node="worker-1",peer="10.33.0.5",site="acme"} 1
dialin_peer_connected{gateway="main",node="worker-1",peer="10.33.0.6",site="acme"} 0
# HELP dialin_peer_endpoint_changes_total Endpoints of the peer that differed from the one before.
# TYPE dialin_peer_endpoint_changes_total counter
dialin_peer_endpoint_changes_total{gateway="main",node="worker-1",peer="10.33.0.5",site="acme"} 1
dialin_peer_endpoint_changes_total{gateway="main",node="worker-1",peer="10.33.0.6",site="acme"} 0
# HELP dialin_peer_handshake_age_seconds Seconds since the peer's last handshake.
# TYPE dialin_peer_handshake_age_seconds gauge
dialin_peer_handshake_age_seconds{gateway="main",node="worker-1",peer="10.33.0.5",site="acme"} 20
# HELP dialin_peer_released_total Times the pod let go of the peer, by reason.
# TYPE dialin_peer_released_total counter
dialin_peer_released_total{gateway="main",node="worker-1",peer="10.33.0.5",reason="idle",site="acme"} 1
# HELP dialin_peer_transfer_bytes_total Bytes received from (rx) and sent to (tx) the peer. The tx count also includes handshake initiations the gate blocked, because the bind reports them as sent.
# TYPE dialin_peer_transfer_bytes_total counter
dialin_peer_transfer_bytes_total{direction="rx",gateway="main",node="worker-1",peer="10.33.0.5",site="acme"} 500
dialin_peer_transfer_bytes_total{direction="rx",gateway="main",node="worker-1",peer="10.33.0.6",site="acme"} 0
dialin_peer_transfer_bytes_total{direction="tx",gateway="main",node="worker-1",peer="10.33.0.5",site="acme"} 300
dialin_peer_transfer_bytes_total{direction="tx",gateway="main",node="worker-1",peer="10.33.0.6",site="acme"} 0
# HELP dialin_port_probe_duration_seconds Duration of the last successful probe.
# TYPE dialin_port_probe_duration_seconds gauge
dialin_port_probe_duration_seconds{gateway="main",node="worker-1",peer="10.33.0.5",port="http",site="acme"} 0.012
# HELP dialin_port_probe_failures_total Failed probes, by reason.
# TYPE dialin_port_probe_failures_total counter
dialin_port_probe_failures_total{gateway="main",node="worker-1",peer="10.33.0.5",port="alt",reason="refused",site="acme"} 2
# HELP dialin_port_probe_success 1 when the last probe succeeded, 0 when it failed; only while the peer is probed.
# TYPE dialin_port_probe_success gauge
dialin_port_probe_success{gateway="main",node="worker-1",peer="10.33.0.5",port="alt",site="acme"} 0
dialin_port_probe_success{gateway="main",node="worker-1",peer="10.33.0.5",port="http",site="acme"} 1
# HELP dialin_port_reachable 1 when some held peer passes the probe on the port.
# TYPE dialin_port_reachable gauge
dialin_port_reachable{gateway="main",node="worker-1",port="alt",site="acme"} 0
dialin_port_reachable{gateway="main",node="worker-1",port="http",site="acme"} 1
# HELP dialin_proxy_active_connections Connections that are dialing or spliced.
# TYPE dialin_proxy_active_connections gauge
dialin_proxy_active_connections{gateway="main",node="worker-1",port="http",site="acme"} 2
# HELP dialin_proxy_bytes_total Bytes spliced to the site (to-site) and from it (from-site).
# TYPE dialin_proxy_bytes_total counter
dialin_proxy_bytes_total{direction="from-site",gateway="main",node="worker-1",port="http",site="acme"} 2000
dialin_proxy_bytes_total{direction="to-site",gateway="main",node="worker-1",port="http",site="acme"} 1000
# HELP dialin_proxy_connections_total Ended connections, by result. A connection aborted while it was dialing counts as dial-error.
# TYPE dialin_proxy_connections_total counter
dialin_proxy_connections_total{gateway="main",node="worker-1",port="http",result="dial-error",site="acme"} 1
dialin_proxy_connections_total{gateway="main",node="worker-1",port="http",result="ok",site="acme"} 3
`

func TestNames(t *testing.T) {
	assert.Equal(t, []string{
		"dialin_gateway_blocked_initiations_total",
		"dialin_gateway_peers",
		"dialin_gateway_takeover_seconds",
		"dialin_peer_connected",
		"dialin_peer_endpoint_changes_total",
		"dialin_peer_handshake_age_seconds",
		"dialin_peer_released_total",
		"dialin_peer_transfer_bytes_total",
		"dialin_port_probe_duration_seconds",
		"dialin_port_probe_failures_total",
		"dialin_port_probe_success",
		"dialin_port_reachable",
		"dialin_proxy_active_connections",
		"dialin_proxy_bytes_total",
		"dialin_proxy_connections_total",
	}, Names())
}

func TestNoPeerDetail(t *testing.T) {
	s := sources(t)
	s.NoPeerDetail = true
	c := wrap(newTestCollector(s))
	for _, name := range []string{
		"dialin_port_probe_success",
		"dialin_port_probe_failures_total",
		"dialin_port_probe_duration_seconds",
		"dialin_peer_connected",
		"dialin_peer_handshake_age_seconds",
		"dialin_peer_transfer_bytes_total",
		"dialin_peer_endpoint_changes_total",
		"dialin_peer_released_total",
	} {
		n, err := testutil.GatherAndCount(c, name)
		require.NoError(t, err)
		assert.Zero(t, n, name)
	}
	for name, want := range map[string]int{
		"dialin_port_reachable":           2,
		"dialin_proxy_active_connections": 1,
		"dialin_proxy_bytes_total":        2,
		"dialin_proxy_connections_total":  2,
		"dialin_gateway_peers":            1,
	} {
		n, err := testutil.GatherAndCount(c, name)
		require.NoError(t, err)
		assert.Equal(t, want, n, name)
	}
}

func TestHandshakeAgeNeverNegative(t *testing.T) {
	s := sources(t)
	k := s.Config().Sites[0].Peers[0].PublicKey
	s.Hold = func() []hold.State {
		return []hold.State{{PublicKey: k, LastHandshake: testNow.Add(5 * time.Second)}}
	}
	err := testutil.CollectAndCompare(newTestCollector(s), strings.NewReader(`
# HELP dialin_peer_handshake_age_seconds Seconds since the peer's last handshake.
# TYPE dialin_peer_handshake_age_seconds gauge
dialin_peer_handshake_age_seconds{gateway="main",node="worker-1",peer="10.33.0.5",site="acme"} 0
`), "dialin_peer_handshake_age_seconds")
	require.NoError(t, err)
}

func TestNilSources(t *testing.T) {
	s := Sources{Gateway: "main", Node: "worker-1"}
	c := wrap(newTestCollector(s))
	require.NotPanics(t, func() { _, _ = c.Gather() })
	mfs, err := c.Gather()
	require.NoError(t, err)
	require.Len(t, mfs, 1)
	assert.Equal(t, "dialin_gateway_peers", mfs[0].GetName())
}

func TestCollect(t *testing.T) {
	require.NoError(t, testutil.CollectAndCompare(newTestCollector(sources(t)), strings.NewReader(expected)))
}

func TestDescribeCoversNames(t *testing.T) {
	ch := make(chan *prometheus.Desc, 32)
	newTestCollector(sources(t)).Describe(ch)
	close(ch)
	var n int
	for range ch {
		n++
	}
	assert.Equal(t, len(Names()), n)
}

func TestLint(t *testing.T) {
	problems, err := testutil.CollectAndLint(newTestCollector(sources(t)))
	require.NoError(t, err)
	assert.Empty(t, problems)
}

func TestCollectWithoutGate(t *testing.T) {
	s := sources(t)
	s.BlockedInitiations = nil
	c := newTestCollector(s)
	assert.NotPanics(t, func() {
		n, err := testutil.GatherAndCount(wrap(c), "dialin_gateway_blocked_initiations_total")
		require.NoError(t, err)
		assert.Zero(t, n)
	})
}

func TestCollectOmitsUnavailableSeries(t *testing.T) {
	s := sources(t)
	s.Takeover = func() (float64, bool) { return 3, false }
	s.Hold = func() []hold.State { return nil }
	s.Probes = func() []probe.Result { return nil }
	s.Proxy = func() []proxy.Stats { return nil }
	c := wrap(newTestCollector(s))
	for _, name := range []string{
		"dialin_gateway_takeover_seconds",
		"dialin_peer_connected",
		"dialin_port_probe_success",
		"dialin_proxy_active_connections",
	} {
		n, err := testutil.GatherAndCount(c, name)
		require.NoError(t, err)
		assert.Zero(t, n, name)
	}
	n, err := testutil.GatherAndCount(c, "dialin_port_reachable")
	require.NoError(t, err)
	assert.Equal(t, 2, n, "one series per configured port, 0 included")
}

func TestDefaultClockAndNilTakeover(t *testing.T) {
	s := sources(t)
	s.Takeover = nil
	s.Hold = func() []hold.State {
		return []hold.State{{PublicKey: s.Config().Sites[0].Peers[0].PublicKey, LastHandshake: time.Now().Add(-time.Minute)}}
	}
	c := wrap(NewCollector(s))
	n, err := testutil.GatherAndCount(c, "dialin_peer_handshake_age_seconds")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	n, err = testutil.GatherAndCount(c, "dialin_gateway_takeover_seconds")
	require.NoError(t, err)
	assert.Zero(t, n)
}

func wrap(c prometheus.Collector) prometheus.Gatherer {
	r := prometheus.NewPedanticRegistry()
	r.MustRegister(c)
	return r
}

func TestCollectorFollowsConfig(t *testing.T) {
	cfg := sites.Config{Sites: []sites.Site{{Name: "acme", Ports: []sites.Port{{Name: "http"}}}}}
	c := newTestCollector(Sources{Gateway: "main", Node: "worker-1", Config: func() sites.Config { return cfg }})
	reachable := func() int {
		n, err := testutil.GatherAndCount(wrap(c), "dialin_port_reachable")
		require.NoError(t, err)
		return n
	}
	require.Equal(t, 1, reachable())

	cfg = sites.Config{Sites: []sites.Site{{Name: "acme", Ports: []sites.Port{{Name: "http"}, {Name: "alt"}}}}}
	assert.Equal(t, 2, reachable(), "the added port appears in the next Collect")
}

// heldPeers holds every peer and may send to each.
type heldPeers struct{}

func (heldPeers) Held(wgdev.Key) bool    { return true }
func (heldPeers) CanSend(wgdev.Key) bool { return true }

// blockingDialer connects at once, except to port blocked: there it signals
// on dialing and waits until release closes.
type blockingDialer struct {
	blocked uint16
	dialing chan struct{}
	release chan struct{}
}

func (d *blockingDialer) DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	if addr.Port() == d.blocked {
		d.dialing <- struct{}{}
		select {
		case <-d.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	conn, other := net.Pipe()
	_ = other.Close()
	return conn, nil
}

// An Apply that gives a held peer's port another target port extends the
// prober: until the new entry's first probe ends, the old and the new entry
// both exist, with the same site, port and peer address (carry-over item 1).
// A scrape in that window must succeed with one series per label set, the
// later entry's, while dialin_port_reachable stays the OR of both.
func TestScrapeDuringExtend(t *testing.T) {
	peer, addr := newKey(t), netip.MustParseAddr("10.33.0.5")
	config := func(target uint16) sites.Config {
		return sites.Config{Sites: []sites.Site{{
			Name:  "acme",
			Ports: []sites.Port{{Name: "http", GatewayPort: 20000, TargetPort: target}},
			Peers: []sites.Peer{{PublicKey: peer, Address: addr}},
		}}}
	}
	dialer := &blockingDialer{blocked: 8081, dialing: make(chan struct{}, 1), release: make(chan struct{})}
	p := probe.New(sites.Config{}, dialer, heldPeers{}, probe.Options{})
	p.Extend(t.Context(), config(8080))
	require.True(t, p.Reachable("acme", "http"), "the old target passes")

	extended := make(chan struct{})
	go func() {
		defer close(extended)
		p.Extend(context.Background(), config(8081))
	}()
	select {
	case <-dialer.dialing:
	case <-time.After(5 * time.Second):
		t.Fatal("the new entry's first probe did not start")
	}
	defer func() {
		close(dialer.release)
		<-extended
	}()

	served := config(8081)
	c := newTestCollector(Sources{Gateway: "main", Node: "worker-1",
		Config: func() sites.Config { return served }, Probes: p.Snapshot})
	want := fmt.Sprintf(`
# HELP %[1]s %[2]s
# TYPE %[1]s gauge
%[1]s{gateway="main",node="worker-1",peer="10.33.0.5",port="http",site="acme"} 0
# HELP %[3]s %[4]s
# TYPE %[3]s gauge
%[3]s{gateway="main",node="worker-1",port="http",site="acme"} 1
`, probeSuccess.name, probeSuccess.help, portReachable.name, portReachable.help)
	require.NoError(t, testutil.GatherAndCompare(wrap(c), strings.NewReader(want), probeSuccess.name, portReachable.name),
		"the new entry's probe runs: it wins with 0, while the old entry still makes the port reachable")
	n, err := testutil.GatherAndCount(wrap(c), probeDuration.name)
	require.NoError(t, err)
	assert.Zero(t, n, "the new entry has no successful probe yet")
}
