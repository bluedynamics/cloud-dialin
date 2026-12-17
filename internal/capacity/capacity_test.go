//go:build capacity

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

package capacity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/k8stest"
	"github.com/bluedynamics/cloud-dialin/internal/metrics"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/proxy"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

// The size of the check and its thresholds: the spec's capacity target (C17),
// with the values of the plan's Task 15.
const (
	siteCount       = 500
	peersPerSite    = 3
	remoteCount     = 50 // the first peer of each of the first 50 sites
	remoteKeepalive = 15 * time.Second
	connsPerSite    = 20 // per site with a remote: 1,000 connections
	blockSize       = 64 << 10
	loadDuration    = 10 * time.Second

	openLimit      = 10 * time.Second
	holdLimit      = 60 * time.Second
	pollRuns       = 20
	pollLimit      = 100 * time.Millisecond
	tickLimit      = 2 * time.Second
	establishLimit = 15 * time.Second
	minLoadBytes   = 125_000_000 // 100 Mbit/s for loadDuration
	maxStateSize   = 512 << 10
	// The most series one pod may export at the target: the carry-over's
	// estimate when every reason of every counter occurs (extrapolated, see
	// measureSeries), and the measured count without the peer-labelled series.
	maxSeries         = 46_500
	maxSeriesNoDetail = 12_100

	// harnessInbox is the depth of every socket's inbox in the harness; at
	// about 3 MB per socket, the 51 sockets cost about 160 MB. On
	// an idle host the load queues fewer than 1,000 datagrams, but a busy
	// host can fill NewNetwork's 4,096; one run lost about 5,000 datagrams
	// that way. The numbers must be the pod's, not the harness's.
	harnessInbox = 64 << 10

	// minOpenFiles leaves room for the about 3,500 sockets the check holds:
	// 1,500 listeners and both ends of 1,000 connections.
	minOpenFiles = 8192
)

var (
	gwSource = netip.MustParseAddrPort("192.0.2.1:51820")
	// tunnel is the gateway's address in a /21: 1,500 peers do not fit into
	// the /24 of the other tests.
	tunnel   = netip.MustParsePrefix("10.33.0.1/21")
	loopback = netip.MustParseAddr("127.0.0.1")
	// sitePorts are the ports of every site. Gateway port 0 lets the proxy's
	// listeners take free ports on loopback.
	sitePorts = []sites.Port{
		{Name: "http", TargetPort: 8080},
		{Name: "alt", TargetPort: 8081},
		{Name: "admin", TargetPort: 8082},
	}
	// hello is the round trip that proves a connection reached the remote.
	hello = []byte("capacity")
)

const node = "worker-1"

// pod is one gateway pod's data plane, built from the packages as
// gateway.Run builds it, so that the check can time single steps.
type pod struct {
	net     *wgtest.Network
	gwKey   wgdev.PrivateKey
	cfg     sites.Config
	keys    []wgdev.PrivateKey // of the peers, in the order of cfg.Peers
	log     *slog.Logger
	tracker *hold.Tracker
	dev     *wgdev.Device
	prober  *probe.Prober
	proxy   *proxy.Proxy
}

// selector is the gateway's peer selection: the pod may send to the peer and
// the port passes there.
type selector struct {
	tracker *hold.Tracker
	prober  *probe.Prober
}

func (s selector) Usable(pub wgdev.Key, port string) bool {
	return s.tracker.CanSend(pub) && s.prober.Passing(pub, port)
}

// TestCapacity is the spec's pass/fail capacity check. One pod serves 500
// sites with 3 peers and 3 ports each; 50 remotes dial it, and callers push
// 1,000 echo connections through its proxy. Every step logs its value and
// fails the test when it misses its threshold; a step that later steps need
// stops the test.
func TestCapacity(t *testing.T) {
	var lim syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim))
	if lim.Cur < minOpenFiles {
		t.Skipf("the soft limit for open files is %d, below %d: the check holds about 3,500 sockets",
			lim.Cur, minOpenFiles)
	}

	p := newPod(t)
	ctx, cancel := context.WithCancel(context.Background())
	p.openDevice(t)
	p.openListeners(t)
	var loops sync.WaitGroup
	loops.Go(func() { p.tracker.Run(ctx, p.dev) })
	loops.Go(func() { p.prober.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		loops.Wait()
	})

	p.holdRemotes(t)
	p.measurePoll(t)
	p.measureTick(ctx, t)
	conns := p.establish(t)
	load(t, conns)
	t.Logf("the harness lost %d datagrams to a full inbox of %d", p.net.Overflows(), harnessInbox)
	p.measureState(t)
	p.measureSync(ctx, t)
	p.measureSeries(t)
}

// newPod returns the pod's configuration, keys and tracker. The tracker
// comes first, as in gateway.Run: the device's gate asks it.
func newPod(t *testing.T) *pod {
	t.Helper()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	p := &pod{
		net:   wgtest.NewNetworkWithInbox(harnessInbox),
		gwKey: gwKey,
		log:   slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
	addr := tunnel.Addr()
	for s := range siteCount {
		site := sites.Site{Name: siteName(s), Ports: sitePorts}
		site.ServiceName = site.Name
		for range peersPerSite {
			key, err := wgdev.GeneratePrivateKey()
			require.NoError(t, err)
			addr = addr.Next()
			p.keys = append(p.keys, key)
			site.Peers = append(site.Peers, sites.Peer{PublicKey: key.PublicKey(), Address: addr})
		}
		p.cfg.Sites = append(p.cfg.Sites, site)
	}
	peers := make([]hold.Peer, 0, len(p.keys))
	for _, sp := range p.cfg.Peers() {
		peers = append(peers, hold.Peer{PublicKey: sp.PublicKey, Allowed: sp.AllowedIPs()})
	}
	p.tracker = hold.New(peers, hold.Options{
		// As in gateway.Run: the tracker clears the hold before it calls
		// OnRelease, and the proxy exists before the tracker runs.
		OnRelease: func(pub wgdev.Key, _ string) { p.proxy.Abort(pub) },
		Logger:    p.log,
	})
	return p
}

func siteName(i int) string { return fmt.Sprintf("site-%03d", i) }

// openDevice opens the device with the tracker's gate and adds every peer,
// without endpoint, and times both together.
func (p *pod) openDevice(t *testing.T) {
	t.Helper()
	start := time.Now()
	dev, err := wgdev.New(wgdev.Config{
		PrivateKey:  p.gwKey,
		ListenPort:  int(gwSource.Port()),
		Address:     tunnel,
		Bind:        p.net.Bind(gwSource),
		MayInitiate: p.tracker.MayInitiate,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = dev.Close() })
	peers := p.cfg.Peers()
	for _, sp := range peers {
		require.NoError(t, dev.AddPeer(sp.PublicKey, sp.AllowedIPs()))
	}
	took := time.Since(start)
	p.dev = dev
	t.Logf("open the device and add %d peers: %v (limit %v)", len(peers), took, openLimit)
	assert.Less(t, took, openLimit, "opening the device and adding the peers took too long")
}

// openListeners builds the prober and the proxy, and opens the proxy's
// listeners, one per site port.
func (p *pod) openListeners(t *testing.T) {
	t.Helper()
	p.prober = probe.New(p.cfg, p.dev, p.tracker, probe.Options{Logger: p.log})
	p.proxy = proxy.New(p.cfg, p.dev, selector{tracker: p.tracker, prober: p.prober},
		proxy.Options{ListenAddr: loopback, Logger: p.log})
	start := time.Now()
	err := p.proxy.Start()
	took := time.Since(start)
	require.NoError(t, err, "open the listeners")
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = p.proxy.Shutdown(ctx) // closes the connections still open at once
	})
	open := 0
	for _, s := range p.cfg.Sites {
		for _, port := range s.Ports {
			if p.proxy.Addr(s.Name, port.Name) != nil {
				open++
			}
		}
	}
	t.Logf("open %d listeners: succeeded in %v", open, took)
	require.Equal(t, siteCount*len(sitePorts), open)
}

// holdRemotes starts the remotes, each with an echo server on its site's
// target ports, and waits until the pod holds every one and all their
// entries pass, timed from the first remote's start.
func (p *pod) holdRemotes(t *testing.T) {
	t.Helper()
	start := time.Now()
	for r := range remoteCount {
		peer := p.cfg.Sites[r].Peers[0]
		remote := wgtest.NewRemote(t, p.net.Bind(remoteSource(r)), wgtest.RemoteConfig{
			Key:             p.keys[r*peersPerSite],
			GatewayKey:      p.gwKey.PublicKey(),
			Address:         peer.Address,
			GatewayAddress:  tunnel.Addr(),
			GatewayEndpoint: gwSource.String(),
			Keepalive:       remoteKeepalive,
		})
		for _, port := range sitePorts {
			remote.ServeEcho(t, port.TargetPort)
		}
	}
	started := time.Since(start)
	ok := assert.Eventually(t, func() bool {
		held, passing := p.heldAndPassing()
		return held == remoteCount && passing == remoteCount*len(sitePorts)
	}, max(time.Second, holdLimit-time.Since(start)), 50*time.Millisecond)
	took := time.Since(start)
	held, passing := p.heldAndPassing()
	t.Logf("all %d remotes held and all their %d entries passing: %v (limit %v), of which starting the "+
		"remotes %v; held %d, passing %d",
		remoteCount, remoteCount*len(sitePorts), took, holdLimit, started, held, passing)
	require.True(t, ok, "not every remote was held with all its entries passing in time")
}

// remoteSource is the UDP address of remote r.
func remoteSource(r int) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 51, 100, byte(r + 1)}), 4000)
}

// heldAndPassing counts the remotes the pod holds and their passing entries.
func (p *pod) heldAndPassing() (held, passing int) {
	for _, s := range p.cfg.Sites[:remoteCount] {
		pub := s.Peers[0].PublicKey
		if p.tracker.Held(pub) {
			held++
		}
		for _, port := range s.Ports {
			if p.prober.Passing(pub, port.Name) {
				passing++
			}
		}
	}
	return held, passing
}

// measurePoll times tracker.Poll over every peer pollRuns times. The
// tracker's own loop keeps running, as in a pod, so a run may wait for one
// of its polls; a few such runs do not move the median.
func (p *pod) measurePoll(t *testing.T) {
	t.Helper()
	took := make([]time.Duration, pollRuns)
	for i := range took {
		start := time.Now()
		require.NoError(t, p.tracker.Poll(p.dev))
		took[i] = time.Since(start)
	}
	slices.Sort(took)
	median := (took[pollRuns/2-1] + took[pollRuns/2]) / 2
	t.Logf("tracker.Poll over %d peers: median of %d %v (limit %v), min %v, max %v",
		siteCount*peersPerSite, pollRuns, median, pollLimit, took[0], took[pollRuns-1])
	assert.Less(t, median, pollLimit, "the median poll took too long")
}

// measureTick times the probes of one Tick of a new prober on the pod's
// device and tracker, from the Tick until every probe it started has ended:
// every entry of a held peer is due at once, as after a start. The pod's own
// prober keeps probing meanwhile. It waits twice tickLimit, so that a miss
// still shows its time.
func (p *pod) measureTick(ctx context.Context, t *testing.T) {
	t.Helper()
	fresh := probe.New(p.cfg, p.dev, p.tracker, probe.Options{Logger: p.log})
	results := func() (ended, passing int) {
		for _, r := range fresh.Snapshot() {
			if !r.LastAt.IsZero() {
				ended++
			}
			if r.Passing {
				passing++
			}
		}
		return ended, passing
	}
	start := time.Now()
	probed := fresh.Tick(ctx)
	ok := assert.Eventually(t, func() bool {
		ended, _ := results()
		return ended == probed
	}, 2*tickLimit, 10*time.Millisecond)
	took := time.Since(start)
	_, passing := results()
	t.Logf("the probes of one prober.Tick over %d held entries: %v (limit %v), %d passing",
		probed, took, tickLimit, passing)
	assert.True(t, ok, "the probes of the Tick did not end")
	assert.Equal(t, remoteCount*len(sitePorts), probed, "the Tick did not probe every held entry")
	assert.Equal(t, remoteCount*len(sitePorts), passing, "not every probed entry passes")
	assert.Less(t, took, tickLimit, "the probes of the Tick took too long")
}

// establish opens connsPerSite echo connections to every site with a
// remote, all at once and spread over the site's ports. A connection counts
// as established after one round trip through the remote's echo server.
// It waits twice establishLimit, so that a miss still shows its time.
func (p *pod) establish(t *testing.T) []net.Conn {
	t.Helper()
	targets := make([]string, 0, remoteCount*connsPerSite)
	for _, s := range p.cfg.Sites[:remoteCount] {
		for k := range connsPerSite {
			port := s.Ports[k%len(s.Ports)]
			targets = append(targets, p.proxy.Addr(s.Name, port.Name).String())
		}
	}
	conns := make([]net.Conn, len(targets))
	errs := make([]error, len(targets))
	took := make([]time.Duration, len(targets))
	start := time.Now()
	deadline := start.Add(2 * establishLimit)
	var wg sync.WaitGroup
	for i, addr := range targets {
		wg.Go(func() {
			conns[i], errs[i] = establishOne(addr, deadline)
			took[i] = time.Since(start)
		})
	}
	wg.Wait()
	t.Cleanup(func() {
		for _, c := range conns {
			if c != nil {
				_ = c.Close()
			}
		}
	})
	failed, firstErr := countErrors(errs)
	slowest := slices.Max(took)
	t.Logf("%d echo connections at once, %d per active site: %d established, slowest %v (limit %v)",
		len(targets), connsPerSite, len(targets)-failed, slowest, establishLimit)
	require.Zero(t, failed, "connections failed, the first with: %v", firstErr)
	assert.Less(t, slowest, establishLimit, "the connections took too long to establish")
	return conns
}

// establishOne dials addr and makes one round trip of hello.
func establishOne(addr string, deadline time.Time) (net.Conn, error) {
	d := net.Dialer{Deadline: deadline}
	c, err := d.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	if err := roundTrip(c, deadline); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func roundTrip(c net.Conn, deadline time.Time) error {
	if err := c.SetDeadline(deadline); err != nil {
		return err
	}
	if _, err := c.Write(hello); err != nil {
		return err
	}
	buf := make([]byte, len(hello))
	if _, err := io.ReadFull(c, buf); err != nil {
		return err
	}
	if !bytes.Equal(buf, hello) {
		return errors.New("the echo differs from what was sent")
	}
	return nil
}

// load makes every connection send a 64 KiB block and read its echo, again
// and again for loadDuration. The deadline ends every connection at the
// same moment, so only bytes read within loadDuration count.
func load(t *testing.T, conns []net.Conn) {
	t.Helper()
	block := make([]byte, blockSize)
	for i := range block {
		block[i] = byte(i % 251)
	}
	read := make([]int64, len(conns))
	errs := make([]error, len(conns))
	end := time.Now().Add(loadDuration)
	var wg sync.WaitGroup
	for i, c := range conns {
		wg.Go(func() { read[i], errs[i] = echoUntil(c, block, end) })
	}
	wg.Wait()
	var total int64
	for _, n := range read {
		total += n
	}
	failed, firstErr := countErrors(errs)
	t.Logf("%d connections send and read %d KiB blocks for %v: %d failed, %d bytes read (limit %d), "+
		"%.1f Mbit/s (limit 100), per connection min %d, max %d bytes",
		len(conns), blockSize>>10, loadDuration, failed, total, minLoadBytes,
		float64(total)*8/loadDuration.Seconds()/1e6, slices.Min(read), slices.Max(read))
	assert.Zero(t, failed, "connections failed, the first with: %v", firstErr)
	assert.GreaterOrEqual(t, total, int64(minLoadBytes), "the callers read too little")
}

// echoUntil writes block and reads it back until end, and returns the bytes
// read. Reaching end is no error; an echo that differs from block is.
func echoUntil(c net.Conn, block []byte, end time.Time) (int64, error) {
	if err := c.SetDeadline(end); err != nil {
		return 0, err
	}
	buf := make([]byte, len(block))
	var read int64
	for {
		if _, err := c.Write(block); err != nil {
			return read, deadlineIsNoError(err)
		}
		n, err := io.ReadFull(c, buf)
		read += int64(n)
		if !bytes.Equal(buf[:n], block[:n]) {
			return read, errors.New("the echo differs from what was sent")
		}
		if err != nil {
			return read, deadlineIsNoError(err)
		}
	}
}

func deadlineIsNoError(err error) error {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil
	}
	return err
}

// countErrors returns the number of errors in errs and the first one.
func countErrors(errs []error) (int, error) {
	n := 0
	var first error
	for _, err := range errs {
		if err != nil {
			if first == nil {
				first = err
			}
			n++
		}
	}
	return n, first
}

// measureState encodes an address state that lists every peer with an IPv6
// endpoint of full length, as the ConfigMap store does.
func (p *pod) measureState(t *testing.T) {
	t.Helper()
	peers := p.cfg.Peers()
	st := addrstate.State{Node: node, Peers: make([]addrstate.PeerState, 0, len(peers))}
	for i, sp := range peers {
		// Eight groups of four digits: no group shortens, none is left out.
		ip := netip.AddrFrom16([16]byte{
			0x20, 0x01, 0x0d, 0xb8, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
			byte(0x10 + i>>8), byte(i),
		})
		st.Peers = append(st.Peers, addrstate.PeerState{
			PublicKey:     sp.PublicKey.String(),
			Endpoint:      netip.AddrPortFrom(ip, 65535).String(),
			LastHandshake: time.Unix(1_800_000_000, 123_456_789),
		})
	}
	raw, err := json.Marshal(st)
	require.NoError(t, err)
	t.Logf("json.Marshal of an address state with %d peers and IPv6 endpoints: %d bytes (limit %d)",
		len(st.Peers), len(raw), maxStateSize)
	assert.Less(t, len(raw), maxStateSize, "the address state is too large")
}

// measureSync writes a slice for every site against the fake API server,
// then syncs the same slices once more, which must make no API call. The
// fake does not validate, so the ports keep gateway port 0.
func (p *pod) measureSync(ctx context.Context, t *testing.T) {
	t.Helper()
	client := fake.NewSimpleClientset()
	k8stest.AddSliceDeleteCollection(client)
	w := epslices.NewWriter(epslices.Options{
		Client: client, Namespace: "dialin-system", Gateway: "main", Node: node, Zone: "zone-a",
		PodIP: loopback, Logger: p.log,
	})
	desired := make([]epslices.Desired, 0, len(p.cfg.Sites))
	for _, s := range p.cfg.Sites {
		desired = append(desired, epslices.Desired{Site: s.Name, ServiceName: s.ServiceName, Ports: s.Ports, Ready: true})
	}

	start := time.Now()
	require.NoError(t, w.Sync(ctx, desired))
	first := time.Since(start)
	creates := 0
	for _, a := range client.Actions() {
		if a.GetVerb() == "create" {
			creates++
		}
	}
	client.ClearActions()
	start = time.Now()
	require.NoError(t, w.Sync(ctx, desired))
	second := time.Since(start)
	calls := len(client.Actions())
	t.Logf("Writer.Sync for %d sites: first %v with %d creates, second %v with %d API calls (limit 0)",
		len(desired), first, creates, second, calls)
	assert.Equal(t, siteCount, creates, "the first Sync did not create every slice")
	assert.Zero(t, calls, "the second Sync called the API")
}

// measureSeries counts the series one scrape yields. The harness holds only
// remoteCount of the 1,500 peers and probes only their entries, so the
// measurement with peer detail is partial and its total says little about the
// target. The bound with peer detail therefore applies to an extrapolation:
// the measured port and pod-level series, plus the most series any held peer
// has times all peers, plus the most series any probe entry has times all
// entries. The per-unit maxima are the carry-over's (item 24). Ports are at
// full target, so the count without peer detail is measured.
func (p *pod) measureSeries(t *testing.T) {
	t.Helper()
	gather := func(noDetail bool) []*dto.MetricFamily {
		reg := prometheus.NewRegistry()
		reg.MustRegister(metrics.NewCollector(metrics.Sources{
			Gateway:      "main",
			Node:         node,
			Config:       func() sites.Config { return p.cfg },
			Hold:         p.tracker.Snapshot,
			Probes:       p.prober.Snapshot,
			Proxy:        p.proxy.Snapshot,
			NoPeerDetail: noDetail,
		}))
		families, err := reg.Gather()
		require.NoError(t, err)
		return families
	}

	type unit struct{ site, port, peer string }
	var total, portAndRest int
	heldPeers := map[string]bool{}
	perPeer := map[unit]int{}  // series with a peer and no port label
	perEntry := map[unit]int{} // series with site, port and peer
	perPort := map[unit]int{}  // series with a port and no peer label
	for _, f := range gather(false) {
		for _, m := range f.GetMetric() {
			total++
			var u unit
			for _, l := range m.GetLabel() {
				switch l.GetName() {
				case "site":
					u.site = l.GetValue()
				case "port":
					u.port = l.GetValue()
				case "peer":
					u.peer = l.GetValue()
				}
			}
			switch {
			case u.peer != "" && u.port != "":
				perEntry[u]++
			case u.peer != "":
				perPeer[u]++
				if f.GetName() == "dialin_peer_connected" && m.GetGauge().GetValue() == 1 {
					heldPeers[u.peer] = true
				}
			case u.port != "":
				perPort[u]++
				portAndRest++
			default:
				portAndRest++
			}
		}
	}
	maxOf := func(m map[unit]int, keep func(unit) bool) int {
		var most int
		for u, n := range m {
			if keep(u) {
				most = max(most, n)
			}
		}
		return most
	}
	maxHeldPeer := maxOf(perPeer, func(u unit) bool { return heldPeers[u.peer] })
	maxEntry := maxOf(perEntry, func(unit) bool { return true })
	maxPort := maxOf(perPort, func(unit) bool { return true })
	peers, entries := len(p.keys), len(p.keys)*len(sitePorts)
	extrapolated := portAndRest + maxHeldPeer*peers + maxEntry*entries
	without := 0
	for _, f := range gather(true) {
		without += len(f.GetMetric())
	}
	t.Logf("series per scrape with peer detail: measured %d (%d held peers, %d peers with series, %d probe entries, "+
		"%d ports); per unit at most %d per held peer, %d per entry, %d per port; extrapolated to %d peers and %d "+
		"entries: %d (limit %d; carry-over estimate 24,000 to 46,500); without peer detail: %d (limit %d)",
		total, len(heldPeers), len(perPeer), len(perEntry), len(perPort),
		maxHeldPeer, maxEntry, maxPort, peers, entries, extrapolated, maxSeries, without, maxSeriesNoDetail)
	assert.LessOrEqual(t, maxHeldPeer, 8, "series per held peer")
	assert.LessOrEqual(t, maxEntry, 5, "series per probe entry")
	assert.LessOrEqual(t, maxPort, 8, "series per port")
	assert.LessOrEqual(t, extrapolated, maxSeries, "too many series with peer detail at the target")
	assert.LessOrEqual(t, without, maxSeriesNoDetail, "too many series without peer detail")
}
