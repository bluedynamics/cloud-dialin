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

// Package gateway runs the data plane of one gateway pod: the WireGuard
// device, the hold of the peers, the probes, the proxy of the site ports,
// the member Lease and the EndpointSlices, the restart takeover and the
// address state. It reports them over HTTP and as metrics.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/metrics"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/proxy"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/takeover"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

const (
	// takeoverPoll is how often Run reads the takeover's results, and how
	// often the takeover's probe looks for a handshake while it dials.
	takeoverPoll = 50 * time.Millisecond
	// loadBackoff is the pause between two attempts to load the address state.
	loadBackoff = 500 * time.Millisecond
	// defaultHandshakeSaveInterval is the shortest time between two saves of
	// the address state that change only handshake times.
	defaultHandshakeSaveInterval = 30 * time.Second
	// maxInitiationReach bounds InitiationWindow plus two HoldPollIntervals,
	// the time after a peer's last packet until which the gate may still let
	// a handshake initiation pass. It must stay below the 15 s after which
	// wireguard-go starts a handshake of its own (C4).
	maxInitiationReach = 15 * time.Second

	defaultTakeoverDeadline      = 30 * time.Second
	defaultPeerIdleTimeout       = 45 * time.Second
	defaultHoldPollInterval      = time.Second
	defaultInitiationWindow      = 12 * time.Second
	defaultProbeInterval         = 5 * time.Second
	defaultProbeTimeout          = 2 * time.Second
	defaultProbeFailureThreshold = 2
	defaultLeaseDuration         = 10 * time.Second
	defaultLeaseRenewInterval    = 2 * time.Second
	defaultProxyDialTimeout      = 5 * time.Second
	defaultMaxConnections        = 2000
	defaultStateInterval         = 5 * time.Second
	defaultLoadTimeout           = 10 * time.Second
	defaultLoadAttemptTimeout    = 3 * time.Second
	defaultDrainDelay            = 5 * time.Second
	defaultDrainTimeout          = 20 * time.Second
)

// handshakeSaveInterval is defaultHandshakeSaveInterval; tests can change it.
var handshakeSaveInterval = defaultHandshakeSaveInterval

// Options configures a Gateway. Zero durations and counts take the
// production values noted.
type Options struct {
	// Device configures the WireGuard device. Run sets WatchEndpoints and
	// MayInitiate, and Logger when it is nil. Its ListenPort is also the port
	// of the pod's endpoint in the WireGuard Service.
	Device wgdev.Config
	// Sites are the sites the gateway starts with, with their ports and
	// peers; Apply replaces them. New validates them against Device.Address.
	Sites sites.Config
	// Store keeps the pod's address state, per public address or per node;
	// addrstate.Discard keeps none. It is required.
	Store addrstate.Store
	// Client reaches the API server for the member Leases and the
	// EndpointSlices. It is required.
	Client kubernetes.Interface

	// Gateway names the gateway, and Namespace holds its Leases and slices.
	// Node is the node the pod runs on, written into the address state, the
	// Lease and the slices. Identity names this start of the pod: the pod's
	// name with a suffix of its own, which a container restart in place
	// changes. It is the Lease's holder and the slices' LabelPod, so the
	// deletes for a previous start never hit the slices of this one.
	Gateway, Namespace, Node, Identity string
	// PodIP is the pod's address: the proxy listens on it and the slices
	// name it. It is required.
	PodIP netip.Addr
	// Zone is the node's zone for the slices; "" for none.
	Zone string
	// Owner, when set, is the owner reference of the member Lease and of the
	// pod's slice of the WireGuard Service: the DialinGateway, so that deleting
	// it removes both (C34). A site's slices are owned by the site, by
	// sites.Site.UID.
	Owner *metav1.OwnerReference

	// Takeover enables the restart takeover of the peers in the address state.
	Takeover bool
	// TakeoverDeadline bounds the wait for the listed peers before the
	// gateway becomes ready; 30 s when zero.
	TakeoverDeadline time.Duration
	// PeerIdleTimeout is how long a held peer may send nothing before the
	// pod lets go of it; 45 s when zero.
	PeerIdleTimeout time.Duration
	// HoldPollInterval is the time between two reads of the device's
	// counters; 1 s when zero.
	HoldPollInterval time.Duration
	// InitiationWindow is how long after a peer's last transport data a
	// handshake initiation may still go to it; 12 s when zero.
	// InitiationWindow plus two HoldPollIntervals must stay below 15 s.
	InitiationWindow time.Duration
	// ProbeInterval is the time between two probes of a port at a peer; 5 s
	// when zero.
	ProbeInterval time.Duration
	// ProbeTimeout bounds one probe; 2 s when zero.
	ProbeTimeout time.Duration
	// ProbeFailureThreshold is the number of failed probes in a row after
	// which a port stops passing; 2 when zero.
	ProbeFailureThreshold int
	// LeaseDuration is the member Lease's duration; 10 s when zero.
	LeaseDuration time.Duration
	// LeaseRenewInterval is the time between two renewals of the member
	// Lease; 2 s when zero.
	LeaseRenewInterval time.Duration
	// ProxyDialTimeout bounds the proxy's dial through the tunnel; 5 s when
	// zero.
	ProxyDialTimeout time.Duration
	// MaxConnections bounds the proxy's connections over all sites; 2000
	// when zero.
	MaxConnections int
	// StateInterval is the time between two address-state checks; 5 s when zero.
	StateInterval time.Duration
	// LoadTimeout bounds the loading of the address state at start, all
	// attempts together; 10 s when zero. The device opens only after it,
	// because the takeover must know the endpoints to listen for.
	LoadTimeout time.Duration
	// LoadAttemptTimeout bounds one attempt to load the address state; 3 s
	// when zero.
	LoadAttemptTimeout time.Duration
	// DrainDelay is how long after Run's context ended the site ports still
	// take connections, while the slices of the pod's sites are deleted and the
	// cluster's data plane drops the pod; 5 s when zero.
	DrainDelay time.Duration
	// DrainTimeout is how long running connections may go on once the site
	// ports have closed; the proxy closes the rest then. 20 s when zero.
	DrainTimeout time.Duration
	// NoPeerMetrics leaves the metrics with a peer label out of the export.
	NoPeerMetrics bool
	// Logger receives the gateway's logs; nil discards them.
	Logger *slog.Logger
}

// Gateway runs the data plane of one gateway pod. Apply, Status, Handler,
// Collector and ProxyAddr are safe for concurrent use, also before Run
// starts and after it returned.
type Gateway struct {
	opts      Options // without Sites: cfg holds the configuration
	log       *slog.Logger
	saveHold  time.Duration // after a failed load, no save before Run's start plus saveHold
	collector prometheus.Collector

	started atomic.Bool
	running atomic.Bool

	// cfg is the configuration the pod serves; Apply replaces it.
	cfg atomic.Pointer[sites.Config]
	// applyMu serializes Apply, and Apply with the building of Run's parts
	// and with the drain. It guards stopped and run.
	applyMu sync.Mutex
	stopped bool     // set at the start of the drain and when Run returns
	run     *applied // nil until Run has built its parts

	devMu sync.RWMutex
	dev   *wgdev.Device // the open device, nil outside Run

	// parts holds what Run builds around the device; nil before. It stays
	// after Run returned, for the status and the metrics.
	parts atomic.Pointer[runParts]

	mu         sync.Mutex
	runStart   time.Time
	ready      bool
	readyAfter time.Duration // from Run's start until ready
	draining   bool          // set when the drain starts; /readyz answers 503 from then on
	tk         TakeoverStatus
}

// runParts are the tracker, the prober and the proxy of a Run, and the
// device's count of blocked initiations.
type runParts struct {
	tracker *hold.Tracker
	prober  *probe.Prober
	proxy   *proxy.Proxy
	blocked func() uint64
}

// listedPeer is a configured peer from the address state whose session is
// still within its window, so the takeover waits for it.
type listedPeer struct {
	peer     sites.SitePeer
	probe    netip.AddrPort      // the peer's address on the first target port of its site
	endpoint netip.AddrPort      // state.Endpoint, parsed
	state    addrstate.PeerState // as loaded
	until    time.Time           // min(state.LastHandshake, time of listing) + hold.SessionLifetime
}

// New returns a Gateway for opts. It returns an error when opts.Store or
// opts.Client is nil, opts.PodIP is not valid, the sites do not validate
// against the device's address, or InitiationWindow plus two
// HoldPollIntervals reaches 15 s.
func New(opts Options) (*Gateway, error) {
	if opts.Store == nil {
		return nil, errors.New("gateway: Options.Store is required")
	}
	if opts.Client == nil {
		return nil, errors.New("gateway: Options.Client is required")
	}
	if !opts.PodIP.IsValid() {
		return nil, errors.New("gateway: Options.PodIP is required")
	}
	if err := opts.Sites.Validate(opts.Device.Address); err != nil {
		return nil, fmt.Errorf("gateway: site configuration: %w", err)
	}
	opts = withDefaults(opts)
	if reach := opts.InitiationWindow + 2*opts.HoldPollInterval; reach >= maxInitiationReach {
		return nil, fmt.Errorf("gateway: InitiationWindow %v plus two HoldPollIntervals of %v is %v; "+
			"it must stay below %v, when wireguard-go starts a handshake of its own",
			opts.InitiationWindow, opts.HoldPollInterval, reach, maxInitiationReach)
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	cfg := cloneSites(opts.Sites)
	opts.Sites = sites.Config{}
	g := &Gateway{
		opts: opts, log: log, saveHold: hold.SessionLifetime,
		tk: TakeoverStatus{Peers: []TakeoverPeer{}},
	}
	g.cfg.Store(&cfg)
	g.collector = metrics.NewCollector(g.metricSources())
	return g, nil
}

// withDefaults returns opts with the production value for every zero
// duration and count.
func withDefaults(opts Options) Options {
	opts.TakeoverDeadline = orDefault(opts.TakeoverDeadline, defaultTakeoverDeadline)
	opts.PeerIdleTimeout = orDefault(opts.PeerIdleTimeout, defaultPeerIdleTimeout)
	opts.HoldPollInterval = orDefault(opts.HoldPollInterval, defaultHoldPollInterval)
	opts.InitiationWindow = orDefault(opts.InitiationWindow, defaultInitiationWindow)
	opts.ProbeInterval = orDefault(opts.ProbeInterval, defaultProbeInterval)
	opts.ProbeTimeout = orDefault(opts.ProbeTimeout, defaultProbeTimeout)
	opts.ProbeFailureThreshold = orDefault(opts.ProbeFailureThreshold, defaultProbeFailureThreshold)
	opts.LeaseDuration = orDefault(opts.LeaseDuration, defaultLeaseDuration)
	opts.LeaseRenewInterval = orDefault(opts.LeaseRenewInterval, defaultLeaseRenewInterval)
	opts.ProxyDialTimeout = orDefault(opts.ProxyDialTimeout, defaultProxyDialTimeout)
	opts.MaxConnections = orDefault(opts.MaxConnections, defaultMaxConnections)
	opts.StateInterval = orDefault(opts.StateInterval, defaultStateInterval)
	opts.LoadTimeout = orDefault(opts.LoadTimeout, defaultLoadTimeout)
	opts.LoadAttemptTimeout = orDefault(opts.LoadAttemptTimeout, defaultLoadAttemptTimeout)
	opts.DrainDelay = orDefault(opts.DrainDelay, defaultDrainDelay)
	opts.DrainTimeout = orDefault(opts.DrainTimeout, defaultDrainTimeout)
	return opts
}

func orDefault[T time.Duration | int](v, def T) T {
	if v <= 0 {
		return def
	}
	return v
}

// ProxyAddr returns the address of the proxy's listener for a site port;
// nil before the listeners are open and for an unknown site port.
func (g *Gateway) ProxyAddr(site, port string) net.Addr {
	p := g.parts.Load()
	if p == nil {
		return nil
	}
	return p.proxy.Addr(site, port)
}

// Run loads the address state, retrying for up to LoadTimeout, opens the
// device and the site ports for the configuration of the last Apply, or of
// New, and starts the hold of the peers, the probes, the member Lease and the
// EndpointSlices, so that a recovered site serves at once. The takeover
// allows readiness when every listed peer has recovered or was removed by
// Apply, the takeover has ended or TakeoverDeadline has passed, whichever
// comes first; with the takeover off or no listed peer, at once. From then on
// Run saves the address state until ctx ends; after a failed load it saves
// nothing until 180 s after its start. Run becomes ready once a sync of the
// pod's slices that started after the takeover allowed readiness, and with
// the first probe results of every site the pod holds a peer of, has
// succeeded (C21), so the pod is back in its sites' Services; the saves do
// not wait for that. A site without results holds it back for
// Prober.FirstResultWait at most, 4 s with the defaults, and a pod that holds
// no peer waits for none. When ctx ends, Run drains (see drain), stops
// its goroutines, closes the site ports and the device and returns nil; when
// ctx ends while the address state loads, it returns nil at once. It returns
// an error only when the device or the site ports cannot be set up. Run may
// be called only once per Gateway; a second call returns an error at once.
func (g *Gateway) Run(ctx context.Context) error {
	if !g.started.CompareAndSwap(false, true) {
		return errors.New("gateway: Run called more than once")
	}
	g.running.Store(true)
	defer g.running.Store(false)
	// For a Run that fails or whose ctx ends before its parts exist; once
	// they exist, the drain stops Apply before it takes them out of service.
	defer g.stopApplying()
	start := time.Now()
	g.setRunStart(start)

	st, saveFrom := g.loadState(ctx, start)
	if ctx.Err() != nil {
		return nil
	}
	// An Apply waits while Run builds its parts from the configuration, and
	// then applies to them: none is lost, and none reaches a part that is not
	// running yet.
	g.applyMu.Lock()
	cfg := g.config()
	listed := g.listPeers(st, cfg, time.Now())

	// The tracker comes before the device, whose gate asks it. The proxy
	// that OnRelease reaches comes after the device it dials through, and
	// is set before the tracker runs.
	var px *proxy.Proxy
	tracker := hold.New(holdPeers(cfg.Peers()), hold.Options{
		IdleTimeout:      g.opts.PeerIdleTimeout,
		PollInterval:     g.opts.HoldPollInterval,
		InitiationWindow: g.opts.InitiationWindow,
		// The tracker clears the peer's hold under its lock before it calls
		// OnRelease, so the proxy's selector refuses the peer before Abort
		// runs: a connection admitted meanwhile is closed by the proxy's
		// second look at the selector.
		OnRelease: func(pub wgdev.Key, _ string) { px.Abort(pub) },
		Logger:    g.log,
	})
	dev, err := g.openDevice(cfg, listed, tracker.MayInitiate)
	if err != nil {
		g.applyMu.Unlock()
		return err
	}
	defer g.closeDevice()
	prober := probe.New(cfg, dev, tracker, probe.Options{
		Interval:         g.opts.ProbeInterval,
		Timeout:          g.opts.ProbeTimeout,
		FailureThreshold: g.opts.ProbeFailureThreshold,
		Logger:           g.log,
	})
	px = proxy.New(cfg, dev, selector{tracker: tracker, prober: prober}, proxy.Options{
		ListenAddr:     g.opts.PodIP,
		DialTimeout:    g.opts.ProxyDialTimeout,
		MaxConnections: g.opts.MaxConnections,
		Logger:         g.log,
	})
	if err := px.Start(); err != nil {
		g.applyMu.Unlock()
		return fmt.Errorf("open the site ports: %w", err)
	}
	defer closeProxy(px)
	g.parts.Store(&runParts{tracker: tracker, prober: prober, proxy: px, blocked: dev.BlockedInitiations})
	g.expectTakeover(tracker, listed)

	// ctx ends the takeover and starts the drain. The loops that work through
	// the drain run on loopCtx, which ends when Run returns.
	loopCtx, stopLoops := context.WithCancel(context.WithoutCancel(ctx))
	var wg sync.WaitGroup
	// Deferred after closeDevice and closeProxy, so they run first: every
	// goroutine ends before the proxy and the device close.
	defer wg.Wait()
	defer stopLoops()
	wg.Go(func() { tracker.Run(loopCtx, dev) })
	wg.Go(func() { prober.Run(loopCtx) })
	gate := newSliceGate()
	writer, sliceLoop := g.startServing(loopCtx, &wg, tracker, prober, gate)
	tk, ready := g.startTakeover(ctx, loopCtx, &wg, dev, tracker, listed, start)
	g.run = &applied{ctx: ctx, dev: dev, peers: peerMap(cfg), takeover: tk}
	g.applyMu.Unlock()

	d := drainParts{slices: sliceLoop, writer: writer, px: px, tracker: tracker, prober: prober, listed: listed, saveFrom: saveFrom}
	reason := g.awaitTakeover(ctx, ready)
	if ctx.Err() == nil {
		close(gate.takeoverDone)
		// The saves wait for the takeover only, so they do not overwrite the
		// state it works from. Waiting for readiness too would let a site
		// whose slice keeps failing stop every save, and cost the next
		// restart its takeover.
		d.state = startLoop(loopCtx, &wg, func(ctx context.Context) { g.stateLoop(ctx, tracker, prober, listed, saveFrom) })
		select {
		case <-gate.synced:
			g.setReady(reason)
			<-ctx.Done()
		case <-ctx.Done():
		}
	}
	g.drain(d)
	return nil
}

// selector lets the proxy use a peer on a port while the pod may send to
// the peer and the port passes there.
type selector struct {
	tracker *hold.Tracker
	prober  *probe.Prober
}

func (s selector) Usable(pub wgdev.Key, port string) bool {
	return s.tracker.CanSend(pub) && s.prober.Passing(pub, port)
}

// closeProxy closes the proxy's listeners and its connections at once and
// waits for the proxy's goroutines.
func closeProxy(px *proxy.Proxy) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = px.Shutdown(ctx) // its error says only that connections were still open
}

// loadState loads the address state and returns it with the time from which
// the state loop may save, zero after a successful load. A failed load counts
// as an empty state: the gateway then starts without takeover, and the
// remotes come back on their own timers. The stored state can still list
// sessions that a later start could take over, so the saves wait until every
// one of them has expired: saveHold after started, which precedes the load.
func (g *Gateway) loadState(ctx context.Context, started time.Time) (addrstate.State, time.Time) {
	st, attempts, err := g.loadWithRetry(ctx)
	if err == nil {
		return st, time.Time{}
	}
	saveFrom := started.Add(g.saveHold)
	if ctx.Err() == nil {
		g.log.Error("load address state failed: the takeover is off for this start, "+
			"and the stored state is kept until keepUntil", "error", err, "attempts", attempts, "keepUntil", saveFrom)
	}
	return addrstate.State{}, saveFrom
}

// loadWithRetry loads the address state, retrying a failed attempt after
// loadBackoff until LoadTimeout has passed or ctx ends, and returns the number
// of attempts. An unparseable state is not retried: every attempt would read
// the same content.
func (g *Gateway) loadWithRetry(ctx context.Context) (addrstate.State, int, error) {
	deadline := time.Now().Add(g.opts.LoadTimeout)
	for attempt := 1; ; attempt++ {
		st, err := g.loadAttempt(ctx, deadline)
		if err == nil || ctx.Err() != nil {
			return st, attempt, err
		}
		if errors.Is(err, addrstate.ErrInvalidState) || time.Until(deadline) <= loadBackoff {
			return st, attempt, err
		}
		g.log.Warn("load address state failed, retrying", "attempt", attempt, "error", err)
		select {
		case <-ctx.Done():
			return addrstate.State{}, attempt, ctx.Err()
		case <-time.After(loadBackoff):
		}
	}
}

// loadAttempt loads the address state once, bounded by LoadAttemptTimeout
// and by deadline.
func (g *Gateway) loadAttempt(ctx context.Context, deadline time.Time) (addrstate.State, error) {
	if d := time.Now().Add(g.opts.LoadAttemptTimeout); d.Before(deadline) {
		deadline = d
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return g.opts.Store.Load(ctx)
}

// listPeers picks the peers of st that cfg configures, that have an endpoint,
// and whose LastHandshake plus 180 s is after now, and records them in the
// status.
// A peer's window ends 180 s after its LastHandshake, and at the latest 180 s
// after now: a handshake time in the future, from clock skew or an edited
// state, must not stretch the takeover.
func (g *Gateway) listPeers(st addrstate.State, cfg sites.Config, now time.Time) []listedPeer {
	configured := configuredPeers(cfg)
	listed := make([]listedPeer, 0, len(st.Peers))
	seen := make(map[string]bool, len(st.Peers))
	for _, ps := range st.Peers {
		l, ok := configured[ps.PublicKey]
		if !ok {
			g.log.Info("ignoring a peer of the address state", "peer", ps.PublicKey, "reason", "not configured")
			continue
		}
		until := ps.LastHandshake.Add(hold.SessionLifetime)
		if latest := now.Add(hold.SessionLifetime); until.After(latest) {
			until = latest
		}
		if seen[ps.PublicKey] || ps.Endpoint == "" || !now.Before(until) {
			continue
		}
		// The endpoint becomes a watched endpoint, which must parse, and goes
		// into the device's line-based configuration text, where a zone could
		// carry a newline. A bad entry must not keep the device from starting.
		ap, err := netip.ParseAddrPort(ps.Endpoint)
		if err == nil && ap.Addr().Zone() != "" {
			err = errors.New("endpoint has an IPv6 zone")
		}
		if err != nil {
			g.log.Warn("ignoring peer with an unparseable endpoint in the address state",
				"peer", ps.PublicKey, "endpoint", ps.Endpoint, "error", err)
			continue
		}
		seen[ps.PublicKey] = true
		l.endpoint, l.state, l.until = ap, ps, until
		listed = append(listed, l)
	}
	g.log.Info("address state loaded", "node", st.Node, "peers", len(st.Peers), "listed", len(listed))
	g.setListed(listed)
	return listed
}

// openDevice creates the device with the tracker's gate and adds every peer
// of cfg, without endpoint. With the takeover on it watches the listed
// peers' endpoints.
func (g *Gateway) openDevice(cfg sites.Config, listed []listedPeer,
	mayInitiate func(netip.AddrPort) bool) (*wgdev.Device, error) {
	devCfg := g.opts.Device
	devCfg.WatchEndpoints = nil
	devCfg.MayInitiate = mayInitiate
	if g.opts.Takeover {
		for _, l := range listed {
			devCfg.WatchEndpoints = append(devCfg.WatchEndpoints, l.state.Endpoint)
		}
	}
	if devCfg.Logger == nil {
		devCfg.Logger = g.log.With("component", "wireguard")
	}
	dev, err := wgdev.New(devCfg)
	if err != nil {
		return nil, fmt.Errorf("create WireGuard device: %w", err)
	}
	for _, p := range cfg.Peers() {
		if err := dev.AddPeer(p.PublicKey, p.AllowedIPs()); err != nil {
			_ = dev.Close()
			return nil, err
		}
	}
	g.devMu.Lock()
	g.dev = dev
	g.devMu.Unlock()
	return dev, nil
}

// closeDevice detaches the device from Status and closes it.
func (g *Gateway) closeDevice() {
	g.devMu.Lock()
	dev := g.dev
	g.dev = nil
	g.devMu.Unlock()
	_ = dev.Close()
}

// expectTakeover lets the takeover's handshake initiations pass the gate
// towards the listed peers' endpoints until their windows end. It runs
// before the tracker's first poll, so no poll can end an expectation with a
// read from before it. With the takeover off nothing is sent to them.
func (g *Gateway) expectTakeover(tracker *hold.Tracker, listed []listedPeer) {
	if !g.opts.Takeover {
		return
	}
	for _, l := range listed {
		tracker.ExpectTakeover(l.peer.PublicKey, l.endpoint, l.until)
	}
}

// startTakeover starts the takeover of the listed peers and returns it, nil
// without one, and the channel on which the reason the gateway may become
// ready arrives, once. The goroutine that follows the takeover joins wg,
// runs on loopCtx, which outlives ctx, and ends when the takeover has: a
// takeover the drain ends still resets the peers it did not recover. Without
// a takeover it stops the device's watching at once. since is the pod's
// start: a handshake after it recovers a peer.
func (g *Gateway) startTakeover(ctx, loopCtx context.Context, wg *sync.WaitGroup, dev *wgdev.Device,
	tracker *hold.Tracker, listed []listedPeer, since time.Time) (*takeover.Takeover, <-chan string) {
	// Buffered, so the reason waits for its reader, and followTakeover never
	// waits for a reader that is gone.
	ready := make(chan string, 1)
	if !g.opts.Takeover || len(listed) == 0 {
		dev.StopWatching()
		g.setTakeoverDone()
		reason := "no listed peers"
		if !g.opts.Takeover {
			reason = "takeover off"
		}
		ready <- reason
		return nil, ready
	}
	peers := make([]takeover.Peer, len(listed))
	keys := make(map[netip.Addr]wgdev.Key, len(listed))
	for i, l := range listed {
		peers[i] = takeover.Peer{
			PublicKey: l.peer.PublicKey, Endpoint: l.state.Endpoint, ProbeAddr: l.probe, Until: l.until,
		}
		keys[l.peer.Address] = l.peer.PublicKey
	}
	tk := takeover.Start(ctx, dev, peers, recoveryProbe(dev.DialContext, newHandshakeCache(dev.Peers), keys, since))
	wg.Go(func() { g.followTakeover(loopCtx, tk, dev, tracker, ready) })
	return tk, ready
}

// awaitTakeover returns the reason the gateway may become ready once ready
// brings it or TakeoverDeadline has passed, and "" when ctx ends first,
// which ends the takeover too.
func (g *Gateway) awaitTakeover(ctx context.Context, ready <-chan string) string {
	deadline := time.NewTimer(g.opts.TakeoverDeadline)
	defer deadline.Stop()
	select {
	case reason := <-ready:
		return reason
	case <-deadline.C:
		return "takeover deadline passed"
	case <-ctx.Done():
		return ""
	}
}
