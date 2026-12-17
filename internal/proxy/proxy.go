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

// Package proxy forwards the site ports: one listener per site and port on
// the pod IP, and every accepted connection spliced through the tunnel to a
// usable peer of the site.
package proxy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// The results a connection ends with.
const (
	ResultOK        = "ok"
	ResultDialError = "dial-error"
	ResultNoPeer    = "no-peer"
	ResultLimit     = "limit"
)

const (
	defaultDialTimeout    = 5 * time.Second
	defaultMaxConnections = 2000
	// acceptBackoff is the pause after an accept error other than a closed
	// listener, such as running out of file descriptors.
	acceptBackoff  = 50 * time.Millisecond
	copyBufferSize = 32 << 10
)

// Dialer opens a connection through the tunnel. DialContext must return soon
// after its context is cancelled: Abort and Shutdown end a dialing
// connection by cancelling its dial, and Shutdown waits until every dial
// has returned.
type Dialer interface {
	DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
}

// Selector tells whether a peer may serve a port of its site now.
type Selector interface {
	Usable(pub wgdev.Key, port string) bool
}

// Options configure a Proxy. Zero values take the defaults noted.
type Options struct {
	ListenAddr     netip.Addr    // the pod IP
	DialTimeout    time.Duration // 5 s when zero
	MaxConnections int           // over all sites; 2000 when zero
	Logger         *slog.Logger
}

// Stats are the counters of one site port.
type Stats struct {
	Site, Port                 string
	Connections                map[string]uint64 // ended connections by result
	Active                     int               // connections dialing or spliced
	BytesToSite, BytesFromSite uint64
}

// halfCloser is a connection whose write half closes on its own, such as a
// *net.TCPConn or a *gonet.TCPConn.
type halfCloser interface{ CloseWrite() error }

type siteState struct {
	name string
	next atomic.Uint64 // the round-robin position, one step per accepted connection

	// Guarded by Proxy.mu. peers is replaced by SetConfig, never changed in
	// place, so a copy of the slice header stays valid without the lock.
	peers []sites.Peer
	limit int // the site's open connections at most
	open  int // the slots the site holds
}

type portState struct {
	site *siteState
	port sites.Port // Name and GatewayPort stay; they identify the port
	log  *slog.Logger

	target           atomic.Uint32 // the port at the remote peers, SetConfig may change it
	toSite, fromSite atomic.Uint64 // bytes, counted while they are copied

	// Guarded by Proxy.mu.
	ln          net.Listener
	active      int
	connections map[string]uint64
	removed     bool // SetConfig closed the port; a connection accepted meanwhile is dropped
}

// connection is an accepted connection that holds a slot of MaxConnections,
// from its admission until its goroutine releases it.
type connection struct {
	sp     *portState
	client net.Conn
	// ctx bounds the dials; Abort and Shutdown cancel it.
	ctx    context.Context
	cancel context.CancelFunc

	// Guarded by Proxy.mu. Only the connection's own goroutine changes peer,
	// so that goroutine reads it without the lock.
	peer   sites.Peer
	tunnel net.Conn // nil until a dial succeeded
	closed bool     // Abort or Shutdown closed the connection
}

// Proxy listens on the site ports and splices each connection to a peer.
type Proxy struct {
	dialer Dialer
	sel    Selector
	opts   Options
	ports  []*portState // in file order
	sites  map[string]*siteState

	loops sync.WaitGroup // the accept loops
	conns sync.WaitGroup // the goroutines of the admitted connections

	mu      sync.Mutex
	cfg     sites.Config // what the proxy serves, see Config
	started bool
	stopped bool // Shutdown began
	open    int  // the slots held over all sites
	// byPeer holds every admitted connection under the peer it dials or runs
	// through.
	byPeer  map[wgdev.Key]map[*connection]struct{}
	drained chan struct{} // closed when open drops to 0 while Shutdown waits
}

// New returns a Proxy for every site port of cfg. It opens nothing before
// Start.
func New(cfg sites.Config, dialer Dialer, sel Selector, opts Options) *Proxy {
	if opts.DialTimeout == 0 {
		opts.DialTimeout = defaultDialTimeout
	}
	if opts.MaxConnections == 0 {
		opts.MaxConnections = defaultMaxConnections
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	p := &Proxy{dialer: dialer, sel: sel, opts: opts, byPeer: map[wgdev.Key]map[*connection]struct{}{}}
	p.commit(p.plan(cfg))
	return p
}

type portID struct{ site, port string }

// layout is a configuration turned into states.
type layout struct {
	cfg   sites.Config
	sites map[string]*siteState
	ports []*portState // in file order
	added []*portState // the ports of ports that are new
	// targets are the target ports to set, which may change on a port that stays.
	targets map[*portState]uint16
}

// plan returns the layout of cfg. A port of the current ports with the same
// site, name and gateway port stays: it keeps its state, and so its counters
// and connections; the sites keep their state by name. plan changes nothing
// that is shared, so the caller may drop the layout. The caller holds p.mu,
// except in New.
func (p *Proxy) plan(cfg sites.Config) layout {
	l := layout{cfg: cfg, sites: map[string]*siteState{}, targets: map[*portState]uint16{}}
	oldPorts := map[portID]*portState{}
	for _, sp := range p.ports {
		oldPorts[portID{sp.site.name, sp.port.Name}] = sp
	}
	for _, s := range cfg.Sites {
		site := p.sites[s.Name]
		if site == nil {
			site = &siteState{name: s.Name}
		}
		l.sites[s.Name] = site
		for _, port := range s.Ports {
			sp := oldPorts[portID{s.Name, port.Name}]
			if sp == nil || sp.port.GatewayPort != port.GatewayPort {
				sp = &portState{
					site: site, port: port, connections: map[string]uint64{},
					log: p.opts.Logger.With("site", s.Name, "port", port.Name),
				}
				l.added = append(l.added, sp)
			}
			l.ports = append(l.ports, sp)
			l.targets[sp] = port.TargetPort
		}
	}
	return l
}

// commit makes l the served layout and sets the peers, limits and target
// ports of its sites and ports. The caller holds p.mu, except in New.
func (p *Proxy) commit(l layout) {
	p.cfg = l.cfg
	p.sites = l.sites
	p.ports = l.ports
	for _, s := range l.cfg.Sites {
		site := l.sites[s.Name]
		site.peers = s.Peers
		site.limit = cmp.Or(s.MaxConnections, sites.DefaultMaxConnections)
	}
	for sp, target := range l.targets {
		sp.target.Store(uint32(target))
	}
}

// Start opens a listener on ListenAddr for every site port and accepts on
// them. It opens every listener or none: after a listen error it closes the
// listeners it opened. A started Proxy does not start again.
func (p *Proxy) Start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return errors.New("proxy already started")
	}
	if !p.opts.ListenAddr.IsValid() {
		return errors.New("proxy has no listen address")
	}
	for i, sp := range p.ports {
		addr := netip.AddrPortFrom(p.opts.ListenAddr, sp.port.GatewayPort)
		ln, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(addr))
		if err != nil {
			for _, opened := range p.ports[:i] {
				_ = opened.ln.Close()
				opened.ln = nil
			}
			return fmt.Errorf("site %q port %q: %w", sp.site.name, sp.port.Name, err)
		}
		sp.ln = ln
	}
	p.started = true
	for _, sp := range p.ports {
		ln := sp.ln
		p.loops.Go(func() { p.accept(sp, ln) })
	}
	return nil
}

// SetConfig makes cfg the served configuration. It first opens the listeners
// of new ports whose gateway ports no removed port uses; if one fails it closes
// those it opened and returns the error, and the old configuration stays.
// Then it closes every removed or moved port and ends its connections, and
// only then opens the new ports that take over such a gateway port. If one of
// those opens fails, SetConfig closes what it opened, returns the error, and
// the proxy serves the old configuration minus all removed and moved ports,
// not just the reused ones, as Config then says; the next SetConfig diffs
// from that state and retries. On success it switches the sites' peers and limits. A port whose
// gateway port changed counts as removed and new. Connections of ports that
// stay are untouched: a lowered limit closes none, it refuses new connections
// until the site is below it. It returns an error before Start and after
// Shutdown.
func (p *Proxy) SetConfig(cfg sites.Config) error {
	p.mu.Lock()
	if !p.started || p.stopped {
		p.mu.Unlock()
		return errors.New("proxy is not running")
	}
	l := p.plan(cfg)
	keep := map[*portState]bool{}
	for _, sp := range l.ports {
		keep[sp] = true
	}
	var removed []*portState
	held := map[uint16]bool{} // gateway ports of the ports being removed
	for _, sp := range p.ports {
		if !keep[sp] {
			removed = append(removed, sp)
			held[sp.port.GatewayPort] = true
		}
	}
	var fresh, reused []*portState
	for _, sp := range l.added {
		if held[sp.port.GatewayPort] {
			reused = append(reused, sp)
		} else {
			fresh = append(fresh, sp)
		}
	}

	if err := p.listen(fresh); err != nil {
		p.mu.Unlock()
		return err
	}
	closeAll := p.drop(removed)
	if err := p.listen(reused); err != nil {
		for _, sp := range fresh {
			_ = sp.ln.Close()
		}
		p.ports = slices.DeleteFunc(slices.Clone(p.ports), func(sp *portState) bool { return !keep[sp] })
		p.cfg = withoutPorts(p.cfg, removed)
		p.mu.Unlock()
		closeAll()
		return err
	}
	p.commit(l)
	for _, sp := range l.added {
		ln := sp.ln
		p.loops.Go(func() { p.accept(sp, ln) })
	}
	p.mu.Unlock()
	closeAll()
	return nil
}

// Config returns the configuration the proxy serves: the one of New or of
// the last SetConfig that succeeded, without the ports a failed SetConfig
// closed since, and without a site left with no port. Callers must not
// change it.
func (p *Proxy) Config() sites.Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg
}

// withoutPorts returns a copy of cfg without the ports of removed, and
// without a site left with no port.
func withoutPorts(cfg sites.Config, removed []*portState) sites.Config {
	gone := make(map[portID]bool, len(removed))
	for _, sp := range removed {
		gone[portID{sp.site.name, sp.port.Name}] = true
	}
	var out sites.Config
	for _, s := range cfg.Sites {
		s.Ports = slices.DeleteFunc(slices.Clone(s.Ports), func(port sites.Port) bool {
			return gone[portID{s.Name, port.Name}]
		})
		if len(s.Ports) > 0 {
			out.Sites = append(out.Sites, s)
		}
	}
	return out
}

// listen opens the listeners of ports. After an error it closes those it
// opened and returns the error. The caller holds p.mu.
func (p *Proxy) listen(ports []*portState) error {
	for i, sp := range ports {
		addr := netip.AddrPortFrom(p.opts.ListenAddr, sp.port.GatewayPort)
		ln, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(addr))
		if err != nil {
			for _, opened := range ports[:i] {
				_ = opened.ln.Close()
				opened.ln = nil
			}
			return fmt.Errorf("site %q port %q: %w", sp.site.name, sp.port.Name, err)
		}
		sp.ln = ln
	}
	return nil
}

// drop closes the listeners of removed ports and marks their connections
// closed. It returns a function that closes their sockets, which the caller,
// who holds p.mu, calls after unlocking it.
func (p *Proxy) drop(removed []*portState) func() {
	for _, sp := range removed {
		sp.removed = true
		_ = sp.ln.Close()
	}
	ended := make([]map[*connection]struct{}, 0, len(p.byPeer))
	for _, set := range p.byPeer {
		gone := map[*connection]struct{}{}
		for c := range set {
			if c.sp.removed {
				gone[c] = struct{}{}
			}
		}
		ended = append(ended, gone)
	}
	return markClosed(ended...)
}

// Addr returns the address of the site port's listener, nil for an unknown
// site port and before Start.
func (p *Proxy) Addr(site, port string) net.Addr {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, sp := range p.ports {
		if sp.site.name == site && sp.port.Name == port && sp.ln != nil {
			return sp.ln.Addr()
		}
	}
	return nil
}

// accept admits the connections of one listener until it closes.
func (p *Proxy) accept(sp *portState, ln net.Listener) {
	for {
		client, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			sp.log.Warn("accept failed", "error", err)
			time.Sleep(acceptBackoff)
			continue
		}
		p.admit(sp, client)
	}
}

// admit picks a usable peer for a new connection and starts the connection's
// goroutine, or closes the connection at once as no-peer or limit. Usable
// runs without p.mu, so p.mu never waits for the selector's locks, and
// Abort may be called while they are held. A connection whose peer is let
// go of before the attach is closed by recheck.
func (p *Proxy) admit(sp *portState, client net.Conn) {
	start := sp.site.next.Add(1) - 1
	peer, ok := p.pick(sp, p.peersOf(sp), start, wgdev.Key{})
	if !ok {
		p.refuse(sp, client, ResultNoPeer)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &connection{sp: sp, client: client, ctx: ctx, cancel: cancel, peer: peer}
	p.mu.Lock()
	var hit string
	switch {
	case sp.removed:
		p.mu.Unlock()
		cancel()
		_ = client.Close()
		return
	case sp.site.open >= sp.site.limit:
		hit = "site"
	case p.open >= p.opts.MaxConnections:
		hit = "pod"
	}
	if hit != "" {
		p.mu.Unlock()
		cancel()
		p.refuse(sp, client, ResultLimit, "limit", hit)
		return
	}
	p.open++
	sp.site.open++
	sp.active++
	p.attach(c)
	p.mu.Unlock()
	// A closed c's goroutine ends at once, as a dial-error.
	p.recheck(c)
	p.conns.Go(func() { p.serve(c) })
}

// recheck asks the selector again, after c was attached to its peer, and
// closes c as Abort would when the peer is no longer usable. It reports
// whether c stays open. An Abort that ran between the pick and the attach
// found c under no peer and missed it; the caller lets go of a peer in the
// selector before it calls Abort, so this second Usable sees that. Only c's
// own goroutine, or admit before that goroutine starts, may call it.
func (p *Proxy) recheck(c *connection) bool {
	if p.sel.Usable(c.peer.PublicKey, c.sp.port.Name) {
		return true
	}
	p.mu.Lock()
	closeAll := markClosed(map[*connection]struct{}{c: {}})
	p.mu.Unlock()
	closeAll()
	return false
}

// peersOf returns the current peers of the port's site.
func (p *Proxy) peersOf(sp *portState) []sites.Peer {
	p.mu.Lock()
	defer p.mu.Unlock()
	return sp.site.peers
}

// pick returns the first usable of peers in round-robin order from start,
// leaving out the peer with the key skip (the zero key for none).
func (p *Proxy) pick(sp *portState, peers []sites.Peer, start uint64, skip wgdev.Key) (sites.Peer, bool) {
	for i := range len(peers) {
		peer := peers[int((start+uint64(i))%uint64(len(peers)))]
		if peer.PublicKey != skip && p.sel.Usable(peer.PublicKey, sp.port.Name) {
			return peer, true
		}
	}
	return sites.Peer{}, false
}

// refuse counts the result of a connection that gets no slot and closes it.
// logAttrs are added to the Debug log, as the limit that was hit.
func (p *Proxy) refuse(sp *portState, client net.Conn, result string, logAttrs ...any) {
	p.mu.Lock()
	sp.connections[result]++
	p.mu.Unlock()
	sp.log.Debug("connection refused", append([]any{"reason", result}, logAttrs...)...)
	_ = client.Close()
}

// serve connects c to a peer, splices, and releases c's slot at the end.
func (p *Proxy) serve(c *connection) {
	tunnel := p.connect(c)
	if tunnel == nil {
		p.release(c, ResultDialError, nil)
		return
	}
	p.release(c, ResultOK, p.splice(c, tunnel))
}

// connect dials c's peer and, after a dial error, the next usable peer of
// the site once. It returns nil when no dial succeeded or c was closed
// meanwhile; such a connection never reached the site and counts as a dial
// error.
func (p *Proxy) connect(c *connection) net.Conn {
	if tunnel := p.dial(c); tunnel != nil {
		return tunnel
	}
	if !p.retry(c) {
		return nil
	}
	return p.dial(c)
}

// dial dials c's current peer. It returns nil after a dial error, and closes
// the new connection and returns nil when c was closed during the dial.
func (p *Proxy) dial(c *connection) net.Conn {
	ctx, cancel := context.WithTimeout(c.ctx, p.opts.DialTimeout)
	defer cancel()
	target := uint16(c.sp.target.Load())
	tunnel, err := p.dialer.DialContext(ctx, netip.AddrPortFrom(c.peer.Address, target))
	if err != nil {
		if c.ctx.Err() == nil { // else Abort or Shutdown ended the dial
			c.log().Warn("dial failed", "error", err)
		}
		return nil
	}
	p.mu.Lock()
	closed := c.closed
	if !closed {
		c.tunnel = tunnel
	}
	p.mu.Unlock()
	if closed {
		_ = tunnel.Close()
		return nil
	}
	return tunnel
}

// retry moves c to the next usable peer after the one whose dial failed. It
// reports false when there is none or c was closed, also by recheck.
func (p *Proxy) retry(c *connection) bool {
	if c.ctx.Err() != nil {
		return false
	}
	peers := p.peersOf(c.sp)
	// The peers may have changed since c's peer was picked; a peer that is
	// gone gives the round-robin a start at 0.
	start := uint64(slices.IndexFunc(peers, func(q sites.Peer) bool { return q.PublicKey == c.peer.PublicKey }) + 1)
	next, ok := p.pick(c.sp, peers, start, c.peer.PublicKey)
	if !ok {
		return false
	}
	p.mu.Lock()
	if c.closed {
		p.mu.Unlock()
		return false
	}
	p.detach(c)
	c.peer = next
	p.attach(c)
	p.mu.Unlock()
	return p.recheck(c)
}

// splice copies both directions between the caller and the site. When one
// side ends its sending, the other direction still flows; when a direction
// fails, both connections close. It returns the first error.
func (p *Proxy) splice(c *connection, tunnel net.Conn) error {
	errs := make(chan error, 2)
	go func() { errs <- pipe(tunnel, c.client, &c.sp.toSite) }()
	go func() { errs <- pipe(c.client, tunnel, &c.sp.fromSite) }()
	first := <-errs
	if first != nil {
		// The other direction then fails on the closed connections.
		_ = c.client.Close()
		_ = tunnel.Close()
	}
	second := <-errs
	if first != nil {
		return first
	}
	return second
}

// pipe copies src to dst and adds every byte written to n. At the end of src
// it closes dst's write half, where dst can do that.
func pipe(dst, src net.Conn, n *atomic.Uint64) error {
	buf := make([]byte, copyBufferSize)
	for {
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			n.Add(uint64(nw))
			if werr != nil {
				return werr
			}
		}
		if errors.Is(rerr, io.EOF) {
			if hc, ok := dst.(halfCloser); ok {
				return hc.CloseWrite()
			}
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

// release frees c's slot, counts its result and closes both of its
// connections.
func (p *Proxy) release(c *connection, result string, err error) {
	p.mu.Lock()
	tunnel := c.tunnel
	p.detach(c)
	p.open--
	c.sp.site.open--
	c.sp.active--
	c.sp.connections[result]++
	if p.open == 0 && p.drained != nil {
		close(p.drained)
		p.drained = nil
	}
	p.mu.Unlock()
	c.cancel()
	_ = c.client.Close()
	if tunnel != nil {
		_ = tunnel.Close()
	}
	log := c.log().With("reason", result)
	if err != nil {
		log = log.With("error", err)
	}
	log.Debug("connection ended")
}

// log returns the logger of c's port with c's current peer. Only c's own
// goroutine may call it.
func (c *connection) log() *slog.Logger {
	return c.sp.log.With("peer", c.peer.PublicKey.String(), "address", c.peer.Address.String())
}

// attach records c under its current peer. The caller holds p.mu.
func (p *Proxy) attach(c *connection) {
	key := c.peer.PublicKey
	set := p.byPeer[key]
	if set == nil {
		set = map[*connection]struct{}{}
		p.byPeer[key] = set
	}
	set[c] = struct{}{}
}

// detach removes c from its current peer. The caller holds p.mu.
func (p *Proxy) detach(c *connection) {
	key := c.peer.PublicKey
	delete(p.byPeer[key], c)
	if len(p.byPeer[key]) == 0 {
		delete(p.byPeer, key)
	}
}

// Abort closes every connection that dials or runs through the peer, at once
// and without waiting for the connections' goroutines: the caller's side
// closes and nothing more is copied towards the peer. A running dial is
// cancelled, and a dial that succeeds anyway closes its connection at once.
func (p *Proxy) Abort(pub wgdev.Key) {
	p.mu.Lock()
	closeAll := markClosed(p.byPeer[pub])
	p.mu.Unlock()
	closeAll()
}

// markClosed marks the connections closed and cancels their dials. It
// returns a function that closes their sockets, which the caller, who holds
// p.mu, calls after unlocking it.
func markClosed(sets ...map[*connection]struct{}) func() {
	var sockets []net.Conn
	for _, set := range sets {
		for c := range set {
			if c.closed {
				continue
			}
			c.closed = true
			c.cancel()
			sockets = append(sockets, c.client)
			if c.tunnel != nil {
				sockets = append(sockets, c.tunnel)
			}
		}
	}
	return func() {
		for _, s := range sockets {
			_ = s.Close()
		}
	}
}

// Shutdown closes the listeners, so that new connects are refused at once,
// and waits until no connection is open or ctx ends. When ctx ends first, it
// closes the remaining connections and returns ctx's error. It returns after
// the proxy's goroutines have ended; the goroutine of a dialing connection
// ends only when its DialContext returns, so Shutdown relies on the Dialer
// returning once the dial's context is cancelled.
func (p *Proxy) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.stopped = true
	for _, sp := range p.ports {
		if sp.ln != nil {
			_ = sp.ln.Close()
		}
	}
	p.mu.Unlock()
	// No connection is admitted after the accept loops have ended.
	p.loops.Wait()

	p.mu.Lock()
	var drained chan struct{}
	if p.open > 0 {
		if p.drained == nil {
			p.drained = make(chan struct{})
		}
		drained = p.drained
	}
	p.mu.Unlock()
	var err error
	if drained != nil {
		select {
		case <-drained:
		case <-ctx.Done():
			err = ctx.Err()
			p.mu.Lock()
			closeAll := markClosed(slices.Collect(maps.Values(p.byPeer))...)
			p.mu.Unlock()
			closeAll()
		}
	}
	p.conns.Wait()
	return err
}

// Snapshot returns the counters of every site port, in file order.
func (p *Proxy) Snapshot() []Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Stats, 0, len(p.ports))
	for _, sp := range p.ports {
		out = append(out, Stats{
			Site: sp.site.name, Port: sp.port.Name,
			Connections: maps.Clone(sp.connections),
			Active:      sp.active,
			BytesToSite: sp.toSite.Load(), BytesFromSite: sp.fromSite.Load(),
		})
	}
	return out
}
