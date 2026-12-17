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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/conn/bindtest"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/k8stest"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

var (
	gwAddr     = netip.MustParseAddr("10.33.0.1")
	remoteAddr = netip.MustParseAddr("10.33.0.5")
)

const (
	// remoteSource is how a gateway on binds[0] sees the remote on binds[1].
	remoteSource = "127.0.0.1:3"
	probePort    = 8080
	loopInterval = 200 * time.Millisecond
	nodeName     = "node-a"
	poll         = 10 * time.Millisecond

	gatewayName = "main"
	namespace   = "dialin"
	podName     = "main-gateway-x"

	// testDrainDelay and testDrainTimeout keep the drain at the end of every
	// test short; the drain tests set their own.
	testDrainDelay   = 10 * time.Millisecond
	testDrainTimeout = time.Second
)

// podIP is the pod address the gateways of the tests listen on.
var podIP = netip.MustParseAddr("127.0.0.1")

func newPublicKey(t *testing.T) wgdev.Key {
	t.Helper()
	k, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return k.PublicKey()
}

// reserved holds a listener on every port freePort handed out until a
// gateway is about to listen there, so that no other test process takes the
// port meanwhile.
var reserved sync.Map // uint16 → net.Listener

// freePort returns a free TCP port on podIP for a site port's gateway port:
// the site configuration does not take 0. A listener keeps the port until
// newGateway releases it for the gateway, or the test ends.
func freePort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", netip.AddrPortFrom(podIP, 0).String())
	require.NoError(t, err)
	port := netip.MustParseAddrPort(ln.Addr().String()).Port()
	reserved.Store(port, ln)
	t.Cleanup(func() { releasePort(port) })
	return port
}

// releasePort closes the listener that keeps port, if any.
func releasePort(port uint16) {
	if ln, ok := reserved.LoadAndDelete(port); ok {
		_ = ln.(net.Listener).Close()
	}
}

// releaseSitePorts frees the gateway ports of cfg for a gateway that is
// about to listen on them.
func releaseSitePorts(cfg sites.Config) {
	for _, s := range cfg.Sites {
		for _, p := range s.Ports {
			releasePort(p.GatewayPort)
		}
	}
}

// savedState is one Save call the memStore accepted.
type savedState struct {
	at    time.Time
	state addrstate.State
}

// memStore is an in-memory addrstate.Store that records every Save.
type memStore struct {
	mu         sync.Mutex
	state      addrstate.State
	loadErr    error // every Load fails with it
	blockLoads int   // Loads to block until their context ends
	failLoads  int   // Loads to fail, after the blocked ones, before the next one succeeds
	loads      int
	failNext   int // Saves to fail before the next one succeeds
	failed     int
	saves      []savedState
}

func cloneState(s addrstate.State) addrstate.State {
	s.Peers = slices.Clone(s.Peers)
	for i := range s.Peers {
		s.Peers[i].Ports = maps.Clone(s.Peers[i].Ports)
	}
	return s
}

func (s *memStore) Load(ctx context.Context) (addrstate.State, error) {
	s.mu.Lock()
	s.loads++
	block := s.blockLoads > 0
	if block {
		s.blockLoads--
	}
	s.mu.Unlock()
	if block {
		<-ctx.Done()
		return addrstate.State{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failLoads > 0 {
		s.failLoads--
		return addrstate.State{}, errors.New("injected load failure")
	}
	if s.loadErr != nil {
		return addrstate.State{}, s.loadErr
	}
	return cloneState(s.state), nil
}

// failNextLoads makes the next n Loads fail.
func (s *memStore) failNextLoads(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failLoads = n
}

// blockNextLoads makes the next n Loads block until their context ends.
func (s *memStore) blockNextLoads(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blockLoads = n
}

func (s *memStore) loadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads
}

func (s *memStore) Save(_ context.Context, st addrstate.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext > 0 {
		s.failNext--
		s.failed++
		return errors.New("injected save failure")
	}
	s.state = cloneState(st)
	s.saves = append(s.saves, savedState{at: time.Now(), state: cloneState(st)})
	return nil
}

func (s *memStore) current() addrstate.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneState(s.state)
}

func (s *memStore) savedStates() []savedState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]savedState, len(s.saves))
	for i, sv := range s.saves {
		out[i] = savedState{at: sv.at, state: cloneState(sv.state)}
	}
	return out
}

func (s *memStore) failedSaves() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// logBuffer collects log output from several goroutines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *logBuffer) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// jsonLogger returns a logger that writes JSON records into l, for records.
func (l *logBuffer) jsonLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// records returns the records with message msg that a jsonLogger wrote.
// It must run in the test's goroutine.
func (l *logBuffer) records(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(l.String()) {
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &rec), "log line %q", line)
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

// newClient returns a fake API server that carries out DeleteCollection.
func newClient() *fake.Clientset {
	c := fake.NewSimpleClientset()
	k8stest.AddSliceDeleteCollection(c)
	return c
}

// testbed is a gateway key and a remote key on a pair of channel binds: the
// gateway uses binds[0], the remote binds[1]. A closed bind reopens on the
// next Open, so a restarted gateway reuses binds[0]. Its gateways share one
// fake API server and the gateway port of the remote's site.
type testbed struct {
	binds     [2]conn.Bind
	gwKey     wgdev.PrivateKey
	remoteKey wgdev.PrivateKey
	client    *fake.Clientset
	gwPort    uint16
}

func newTestbed(t *testing.T) *testbed {
	t.Helper()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return &testbed{
		binds: bindtest.NewChannelBinds(), gwKey: gwKey, remoteKey: remoteKey,
		client: newClient(), gwPort: freePort(t),
	}
}

func (tb *testbed) remotePub() wgdev.Key {
	return tb.remoteKey.PublicKey()
}

// baseOptions are the options the testbed and the site bed share: the names
// of the gateway and the pod, the pod's address, takeover on with a deadline
// long enough that readiness before it comes from recovery, and short
// timings for the hold, the Lease, the address state and the drain. The beds
// add the device, the sites, the store, the API server, the node and their
// probe timings.
func baseOptions() gateway.Options {
	return gateway.Options{
		Gateway:            gatewayName,
		Namespace:          namespace,
		Identity:           podName,
		PodIP:              podIP,
		Takeover:           true,
		TakeoverDeadline:   20 * time.Second,
		HoldPollInterval:   100 * time.Millisecond,
		LeaseRenewInterval: loopInterval,
		StateInterval:      loopInterval,
		DrainDelay:         testDrainDelay,
		DrainTimeout:       testDrainTimeout,
	}
}

// options configures a gateway with the remote as the only peer of its only
// site.
func (tb *testbed) options(store addrstate.Store) gateway.Options {
	opts := baseOptions()
	opts.Device = wgdev.Config{
		PrivateKey: tb.gwKey,
		ListenPort: 51820,
		Address:    netip.PrefixFrom(gwAddr, 24),
		Bind:       tb.binds[0],
	}
	opts.Sites = sites.Config{Sites: []sites.Site{{
		Name: "acme", ServiceName: "acme",
		Ports: []sites.Port{{Name: "http", GatewayPort: tb.gwPort, TargetPort: probePort}},
		Peers: []sites.Peer{{PublicKey: tb.remotePub(), Address: remoteAddr}},
	}}}
	opts.Store, opts.Client, opts.Node = store, tb.client, nodeName
	opts.ProbeInterval, opts.ProbeTimeout = loopInterval, time.Second
	return opts
}

// startRemote starts a remote with the testbed's remote key that dials the
// gateway and serves the probe port.
func (tb *testbed) startRemote(t *testing.T) {
	t.Helper()
	r := wgtest.NewRemote(t, tb.binds[1], wgtest.RemoteConfig{
		Key:             tb.remoteKey,
		GatewayKey:      tb.gwKey.PublicKey(),
		Address:         remoteAddr,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: "127.0.0.1:2",
		Keepalive:       time.Second,
	})
	r.Serve(t, probePort)
}

// pendingState is an address state that lists the testbed's remote at
// remoteSource with the given last handshake.
func (tb *testbed) pendingState(lastHandshake time.Time) addrstate.State {
	return addrstate.State{Node: nodeName, Peers: []addrstate.PeerState{
		{PublicKey: tb.remotePub().String(), Endpoint: remoteSource, LastHandshake: lastHandshake},
	}}
}

// expiringState lists the testbed's remote with a window, its last handshake
// plus 180 s, that ends 1 s from now.
func (tb *testbed) expiringState() addrstate.State {
	return tb.pendingState(time.Now().Add(-179 * time.Second))
}

// gatedBind drops every received datagram until pass is called, like a path
// that does not deliver the remote's datagrams to the new pod yet, and counts
// the datagrams it passes. Holding back a remote that keeps sending on its
// old session, instead of starting a new remote later, keeps the remote's own
// handshake initiation out of the test: the takeover would answer it with a
// crossing initiation, and the retries of a crossed handshake can cross again.
type gatedBind struct {
	conn.Bind
	passing atomic.Bool
	passed  atomic.Int64
}

func (b *gatedBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	fns, actual, err := b.Bind.Open(port)
	if err != nil {
		return nil, 0, err
	}
	for i, fn := range fns {
		fns[i] = func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
			n, err := fn(packets, sizes, eps)
			if !b.passing.Load() {
				return 0, err
			}
			b.passed.Add(int64(n))
			return n, err
		}
	}
	return fns, actual, nil
}

func (b *gatedBind) pass() {
	b.passing.Store(true)
}

// gate puts a gatedBind between opts' device and its bind.
func gate(opts *gateway.Options) *gatedBind {
	b := &gatedBind{Bind: opts.Device.Bind}
	opts.Device.Bind = b
	return b
}

// runner runs a Gateway in a goroutine until stop.
type runner struct {
	g      *gateway.Gateway
	cancel context.CancelFunc
	done   chan struct{} // closed once Run returned, with its result in err
	err    error
}

func runGateway(t *testing.T, g *gateway.Gateway) *runner {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{g: g, cancel: cancel, done: make(chan struct{})}
	go func() {
		r.err = g.Run(ctx)
		close(r.done)
	}()
	t.Cleanup(func() { r.stop(t) })
	return r
}

func run(t *testing.T, opts gateway.Options) *runner {
	t.Helper()
	return runGateway(t, newGateway(t, opts))
}

// newGateway returns gateway.New(opts) and fails t when New fails. It frees
// the gateway ports of opts that freePort keeps, for the gateway's Run.
func newGateway(t *testing.T, opts gateway.Options) *gateway.Gateway {
	t.Helper()
	releaseSitePorts(opts.Sites)
	g, err := gateway.New(opts)
	require.NoError(t, err)
	return g
}

// stop cancels Run and waits until it returned, so the device is closed and
// the bind is free for the next gateway. Run returns nil on shutdown.
func (r *runner) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	assert.NoError(t, r.wait(wgtest.SessionTimeout))
}

// wait waits up to within until Run returned and returns its result, or an
// error when Run is still running then.
func (r *runner) wait(within time.Duration) error {
	select {
	case <-r.done:
		return r.err
	case <-time.After(within):
		return fmt.Errorf("gateway.Run did not return within %v", within)
	}
}

// finished reports whether Run has returned.
func (r *runner) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (r *runner) status() gateway.Status {
	return r.g.Status()
}

func (r *runner) waitReady(t *testing.T, within time.Duration) {
	t.Helper()
	require.Eventually(t, func() bool { return r.status().Ready }, within, poll, "gateway not ready")
}

// establish runs a first gateway with an empty store and a remote until the
// gateway reports a confirmed session with the remote and the store holds
// the peer. It returns the gateway still running; the remote runs until the
// test ends and keeps sending keepalives on its session with this gateway.
func establish(t *testing.T, tb *testbed, store *memStore) *runner {
	t.Helper()
	g1 := run(t, tb.options(store))
	tb.startRemote(t)
	// The gateway's view of wgtest.WaitForSession: the responder records the
	// handshake only once the session is confirmed.
	require.Eventually(t, func() bool { return !g1.status().Peers[0].LastHandshake.IsZero() },
		wgtest.SessionTimeout, 50*time.Millisecond, "no confirmed session with the remote")
	require.Eventually(t, func() bool {
		p := store.current().Peers
		return len(p) == 1 && p[0].Endpoint == remoteSource
	}, wgtest.SessionTimeout, poll, "the store never held the peer")
	return g1
}

func samePeerState(a, b addrstate.PeerState) bool {
	return a.PublicKey == b.PublicKey && a.Endpoint == b.Endpoint && a.LastHandshake.Equal(b.LastHandshake)
}

// failingBind is a bind that cannot open.
type failingBind struct{ conn.Bind }

func (failingBind) Open(uint16) ([]conn.ReceiveFunc, uint16, error) {
	return nil, 0, errors.New("injected open failure")
}

// deadReceiveBind is a bind whose receive functions fail with a non-temporary
// error, which ends wireguard-go's receive routine.
type deadReceiveBind struct{ conn.Bind }

type fatalReceiveError struct{}

func (fatalReceiveError) Error() string   { return "injected receive failure" }
func (fatalReceiveError) Timeout() bool   { return false }
func (fatalReceiveError) Temporary() bool { return false }

func (b deadReceiveBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	fns, actual, err := b.Bind.Open(port)
	if err != nil {
		return nil, 0, err
	}
	dead := make([]conn.ReceiveFunc, len(fns))
	for i := range fns {
		dead[i] = func([][]byte, []int, []conn.Endpoint) (int, error) {
			return 0, fatalReceiveError{}
		}
	}
	return dead, actual, nil
}

// The site testbed: a gateway on a wgtest.Network, a fake API server and
// the remotes of its sites, with the short timings of the site tests.
var (
	gwSource    = netip.MustParseAddrPort("192.0.2.1:51820")
	acmeSource  = netip.MustParseAddrPort("198.51.100.5:4000")
	otherSource = netip.MustParseAddrPort("198.51.100.6:4000")
	otherAddr   = netip.MustParseAddr("10.33.0.6")
)

const workerNode = "worker-1"

// siteRemote is the remote of one site: its key, tunnel address and source.
type siteRemote struct {
	key    wgdev.PrivateKey
	addr   netip.Addr
	source netip.AddrPort
}

func (r siteRemote) pub() wgdev.Key { return r.key.PublicKey() }

// siteBed is a gateway key, the sites with their remotes, a network and a
// fake API server.
type siteBed struct {
	net    *wgtest.Network
	gwKey  wgdev.PrivateKey
	client *fake.Clientset
	sites  sites.Config
}

func newSiteBed(t *testing.T) *siteBed {
	t.Helper()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return &siteBed{net: wgtest.NewNetwork(), gwKey: gwKey, client: newClient()}
}

// sitePort is a site port with a free gateway port.
func sitePort(t *testing.T, name string, target uint16) sites.Port {
	t.Helper()
	return sites.Port{Name: name, GatewayPort: freePort(t), TargetPort: target}
}

// addSite adds a site with one remote at addr and source and returns the
// remote, which the test starts itself.
func (b *siteBed) addSite(t *testing.T, name string, addr netip.Addr, source netip.AddrPort,
	ports ...sites.Port) siteRemote {
	t.Helper()
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	r := siteRemote{key: key, addr: addr, source: source}
	b.sites.Sites = append(b.sites.Sites, sites.Site{
		Name: name, ServiceName: name, Ports: ports,
		Peers: []sites.Peer{{PublicKey: r.pub(), Address: addr}},
	})
	return r
}

// options configures a gateway on the bed with the short timings of the
// site tests: idle timeout 3 s, initiation window 1 s, Lease duration 2 s.
func (b *siteBed) options(store addrstate.Store) gateway.Options {
	opts := baseOptions()
	opts.Device = wgdev.Config{
		PrivateKey: b.gwKey,
		ListenPort: int(gwSource.Port()),
		Address:    netip.PrefixFrom(gwAddr, 24),
		Bind:       b.net.Bind(gwSource),
	}
	opts.Sites = b.sites
	opts.Store, opts.Client, opts.Node = store, b.client, workerNode
	opts.PeerIdleTimeout = 3 * time.Second
	opts.InitiationWindow = time.Second
	opts.ProbeInterval, opts.ProbeTimeout = 500*time.Millisecond, 300*time.Millisecond
	opts.LeaseDuration = 2 * time.Second
	return opts
}

// startRemote starts the remote r, which dials the gateway with a
// keepalive of 1 s.
func (b *siteBed) startRemote(t *testing.T, r siteRemote) *wgtest.Remote {
	t.Helper()
	return wgtest.NewRemote(t, b.net.Bind(r.source), wgtest.RemoteConfig{
		Key:             r.key,
		GatewayKey:      b.gwKey.PublicKey(),
		Address:         r.addr,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: gwSource.String(),
		Keepalive:       time.Second,
	})
}

// newAcmeBed returns a bed with the site acme (http → 8080) and its remote.
func newAcmeBed(t *testing.T) (*siteBed, siteRemote) {
	t.Helper()
	b := newSiteBed(t)
	return b, b.addSite(t, "acme", remoteAddr, acmeSource, sitePort(t, "http", 8080))
}

// serveAcme runs a gateway on b, starts acme's remote with an echo on 8080,
// and waits up to 15 s until the slice of acme is ready.
func serveAcme(t *testing.T, b *siteBed, acme siteRemote) *runner {
	t.Helper()
	return serveAcmeWith(t, b, acme, b.options(&memStore{}))
}

// serveAcmeWith is serveAcme with a gateway configured by opts.
func serveAcmeWith(t *testing.T, b *siteBed, acme siteRemote, opts gateway.Options) *runner {
	t.Helper()
	g := run(t, opts)
	b.startRemote(t, acme).ServeEcho(t, 8080)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) }, 15*time.Second, sitePoll,
		"the slice of acme never turned ready")
	return g
}
