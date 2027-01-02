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

// Package probe checks, for every port of every held peer, that the peer's
// service accepts a TCP connection. Health and peer selection share the
// result.
package probe

import (
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/netstack"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// The reasons of a failed probe.
const (
	ReasonTimeout   = "timeout"
	ReasonRefused   = "refused"
	ReasonNoSession = "no-session"
)

const (
	defaultInterval         = 5 * time.Second
	defaultTimeout          = 2 * time.Second
	defaultFailureThreshold = 2
	runPeriod               = time.Second
)

// Dialer opens a connection through the tunnel.
type Dialer interface {
	DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
}

// Holder tells which peers the pod holds and may send to.
type Holder interface {
	Held(pub wgdev.Key) bool
	CanSend(pub wgdev.Key) bool
}

// Options configure a Prober. Zero values take the defaults noted.
type Options struct {
	Interval         time.Duration // 5 s when zero
	Timeout          time.Duration // 2 s when zero
	FailureThreshold int           // 2 when zero
	Now              func() time.Time
	Logger           *slog.Logger
}

// Result is the probe state of one port at one peer.
type Result struct {
	Site, Port string
	Peer       wgdev.Key
	Address    netip.Addr
	Probed     bool // false while the peer is not held
	Passing    bool
	LastReason string // "" after a success
	LastAt     time.Time
	Duration   time.Duration     // of the last successful probe
	Failures   map[string]uint64 // by reason, never reset
}

// entryID tells entries apart: an entry stays across SetConfig while its
// site, port, target port, peer and peer address stay.
type entryID struct {
	site       string
	port       string
	targetPort uint16
	peer       wgdev.Key
	address    netip.Addr
}

type entry struct {
	entryID
	// offset is the time from the entry's first probe to its second, a
	// fraction of the interval derived from a hash of the entry. The entries
	// probed together in one tick, such as those of the peers a restart
	// takes back, so spread their later probes over the interval.
	offset time.Duration

	// The fields below are guarded by Prober.mu.
	probed      bool
	dialed      bool      // a probe that dialed has ended since the pod holds the peer
	running     bool      // a probe of the entry runs
	next        time.Time // when the entry's next probe is due
	passing     bool
	lastReason  string
	lastAt      time.Time
	duration    time.Duration
	consecutive int // failures in a row
	failures    map[string]uint64
}

type entryKey struct {
	peer wgdev.Key
	port string
}

// Prober probes the ports of the held peers.
type Prober struct {
	dialer Dialer
	holder Holder
	opts   Options
	// probes tracks the running probes, for Run to wait for.
	probes sync.WaitGroup

	mu      sync.Mutex
	entries []*entry // in file order
	byKey   map[entryKey]*entry
	bySite  map[string]map[string][]*entry // by site and port name
}

// New returns a Prober with one entry per site, port and peer of cfg.
func New(cfg sites.Config, dialer Dialer, holder Holder, opts Options) *Prober {
	if opts.Interval == 0 {
		opts.Interval = defaultInterval
	}
	if opts.Timeout == 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.FailureThreshold == 0 {
		opts.FailureThreshold = defaultFailureThreshold
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	p := &Prober{dialer: dialer, holder: holder, opts: opts}
	p.setEntries(cfg, nil)
	return p
}

// SetConfig makes cfg the probed configuration. Entries (site, port, peer)
// that stay keep their state, new ones start unprobed, removed ones are
// dropped, also those Extend kept. An entry whose target port or peer
// address changed counts as removed and new. A probe that still runs for a dropped entry counts
// nothing.
func (p *Prober) SetConfig(cfg sites.Config) {
	p.mu.Lock()
	defer p.mu.Unlock()
	old := make(map[entryID]*entry, len(p.entries))
	for _, e := range p.entries {
		old[e.entryID] = e
	}
	p.setEntries(cfg, old)
	for _, e := range old {
		// A probe that still runs for e then counts nothing when it ends,
		// as for a peer the pod let go of.
		e.probed = false
	}
}

// setEntries makes the entries one per site, port and peer of cfg, in file
// order, and indexes them. It reuses the entries of keep and deletes those
// it reused from keep. The caller holds p.mu, or New has p to itself.
func (p *Prober) setEntries(cfg sites.Config, keep map[entryID]*entry) {
	p.entries = nil
	for _, id := range entryIDs(cfg) {
		e, ok := keep[id]
		if ok {
			delete(keep, id)
		} else {
			e = p.newEntry(id)
		}
		p.entries = append(p.entries, e)
	}
	p.index()
}

// entryIDs returns the IDs of the entries of cfg, one per site, port and
// peer, in file order.
func entryIDs(cfg sites.Config) []entryID {
	var ids []entryID
	for _, s := range cfg.Sites {
		for _, port := range s.Ports {
			for _, peer := range s.Peers {
				ids = append(ids, entryID{
					site: s.Name, port: port.Name, targetPort: port.TargetPort,
					peer: peer.PublicKey, address: peer.Address,
				})
			}
		}
	}
	return ids
}

// newEntry returns an unprobed entry.
func (p *Prober) newEntry(id entryID) *entry {
	return &entry{
		entryID:  id,
		offset:   offset(id.site, id.port, id.peer, p.opts.Interval),
		failures: map[string]uint64{},
	}
}

// index indexes p.entries by site and port name, and by peer and port name.
// Where two entries have the same peer and port name, as after Extend, the
// later one is indexed by peer. The caller holds p.mu, or New has p to
// itself.
func (p *Prober) index() {
	p.byKey = make(map[entryKey]*entry, len(p.entries))
	p.bySite = map[string]map[string][]*entry{}
	for _, e := range p.entries {
		p.byKey[entryKey{e.peer, e.port}] = e
		ports := p.bySite[e.site]
		if ports == nil {
			ports = map[string][]*entry{}
			p.bySite[e.site] = ports
		}
		ports[e.port] = append(ports[e.port], e)
	}
}

// offset returns hash(site, port, peer) mod interval.
func offset(site, port string, peer wgdev.Key, interval time.Duration) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(site))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(port))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(peer[:])
	return time.Duration(h.Sum64() % uint64(interval))
}

// Run ticks every second until ctx ends, and returns once the probes it
// started have ended; the end of ctx cuts them short.
func (p *Prober) Run(ctx context.Context) {
	defer p.probes.Wait()
	ticker := time.NewTicker(runPeriod)
	defer ticker.Stop()
	for {
		p.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Tick starts the due probes and returns their number without waiting for
// them. An entry whose probe still runs is not started again, so a port
// whose probe waits for its timeout delays no other.
func (p *Prober) Tick(ctx context.Context) int {
	due := p.due()
	for _, e := range due {
		p.probes.Go(func() { p.probe(ctx, e) })
	}
	return len(due)
}

// Extend adds an entry, unprobed, for every site, port and peer of cfg that
// the prober lacks, and keeps every entry it has until the next SetConfig,
// also those cfg does not list. So a caller that still judges a site by its
// old ports finds their entries while the new ones are probed. Where a kept
// entry and one of cfg have the same peer and port name, Passing reports
// the one of cfg. Extend probes the added entries of held peers at once,
// instead of at the next tick, and returns once their first probes have
// ended or ctx has ended, whichever comes first; it waits for no other
// probe. ctx bounds the probes it starts, as Run's context bounds those of
// the ticks. Call it before Run returns: Run waits for these probes too.
func (p *Prober) Extend(ctx context.Context, cfg sites.Config) {
	p.mu.Lock()
	have := make(map[entryID]bool, len(p.entries))
	for _, e := range p.entries {
		have[e.entryID] = true
	}
	var added []*entry
	for _, id := range entryIDs(cfg) {
		if !have[id] {
			added = append(added, p.newEntry(id))
		}
	}
	p.entries = append(p.entries, added...)
	p.index()
	now := p.opts.Now()
	var start []*entry
	for _, e := range added {
		if p.holder.Held(e.peer) {
			e.next = now.Add(e.offset)
			e.probed, e.running = true, true
			start = append(start, e)
		}
	}
	p.mu.Unlock()

	var probes sync.WaitGroup
	for _, e := range start {
		probes.Add(1)
		p.probes.Go(func() {
			defer probes.Done()
			p.probe(ctx, e)
		})
	}
	ended := make(chan struct{})
	go func() {
		probes.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-ctx.Done():
	}
}

// due returns the entries to probe now and marks their probes as running.
// Entries of peers that are not held lose their result, so a peer that is
// held again is probed at once. An entry's second probe is due its offset
// after the first, every later one Interval after the one before. An entry
// whose last probe found no session gets an extra probe as soon as the pod
// may send to the peer (see sessionCameUp), which leaves its schedule as it
// is.
func (p *Prober) due() []*entry {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.opts.Now()
	var due []*entry
	for _, e := range p.entries {
		if !p.holder.Held(e.peer) {
			if e.probed || e.passing {
				p.setPassing(e, false, "not held", nil)
			}
			e.probed, e.dialed = false, false
			continue
		}
		if e.running {
			continue
		}
		switch {
		case !e.probed:
			e.next = now.Add(e.offset)
		case !now.Before(e.next):
			e.next = now.Add(p.opts.Interval)
		case p.sessionCameUp(e):
			// An extra probe: the next one stays due when it was.
		default:
			continue
		}
		e.probed, e.running = true, true
		due = append(due, e)
	}
	return due
}

// sessionCameUp reports whether the last probe of e found no session and the
// pod may now send to the peer. The probe of a newly held peer often comes
// before the peer's first keepalive brought transport data; without a probe
// at the next tick the peer's site would turn ready up to an interval late.
// The caller holds p.mu.
func (p *Prober) sessionCameUp(e *entry) bool {
	return e.lastReason == ReasonNoSession && p.holder.CanSend(e.peer)
}

func (p *Prober) probe(ctx context.Context, e *entry) {
	var reason string
	var err error
	var took time.Duration
	if !p.holder.CanSend(e.peer) {
		reason = ReasonNoSession
	} else {
		start := p.opts.Now()
		reason, err = p.dial(ctx, e)
		took = p.opts.Now().Sub(start)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	e.running = false
	if ctx.Err() != nil && reason != "" {
		// The shutdown cut the probe short; it says nothing about the peer.
		return
	}
	if !e.probed {
		// While the probe ran, the pod let go of the peer and a tick cleared
		// the entry, or SetConfig dropped it: a late success must not make
		// the port pass again.
		return
	}
	e.dialed = e.dialed || reason != ReasonNoSession
	e.lastAt = p.opts.Now()
	e.lastReason = reason
	log := p.opts.Logger.With("site", e.site, "port", e.port,
		"peer", e.peer.String(), "address", e.address.String())
	if reason == "" {
		e.duration = took
		e.consecutive = 0
		log.Debug("probe succeeded", "duration", took)
		p.setPassing(e, true, "", nil)
		return
	}
	e.failures[reason]++
	e.consecutive++
	log.Debug("probe failed", failure(reason, err)...)
	if e.consecutive >= p.opts.FailureThreshold {
		p.setPassing(e, false, reason, err)
	}
}

// dial returns "" on success, else the reason of the failure and the error
// of the dial.
func (p *Prober) dial(ctx context.Context, e *entry) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.opts.Timeout)
	defer cancel()
	c, err := p.dialer.DialContext(ctx, netip.AddrPortFrom(e.address, e.targetPort))
	if err != nil {
		if errors.Is(err, netstack.ErrRefused) {
			return ReasonRefused, err
		}
		return ReasonTimeout, err
	}
	_ = c.Close()
	return "", nil
}

// failure returns the log attributes of a failed probe: its reason and, when
// the probe dialed, the dial's error.
func failure(reason string, err error) []any {
	if err == nil {
		return []any{"reason", reason}
	}
	return []any{"reason", reason, "error", err}
}

// setPassing sets e.passing and logs a change; a stop with the reason and
// the error of the failure that caused it, err nil when it has none. The
// caller holds p.mu.
func (p *Prober) setPassing(e *entry, passing bool, reason string, err error) {
	if e.passing == passing {
		return
	}
	e.passing = passing
	log := p.opts.Logger.With("site", e.site, "port", e.port,
		"peer", e.peer.String(), "address", e.address.String())
	if passing {
		log.Info("port passes")
		return
	}
	log.Warn("port stopped passing", failure(reason, err)...)
}

// Passing reports whether the port passes at the peer.
func (p *Prober) Passing(pub wgdev.Key, port string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byKey[entryKey{pub, port}]
	return ok && e.passing
}

// Reachable reports whether some held peer of the site passes on the port.
// A peer that is not held never passes.
func (p *Prober) Reachable(site, port string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return anyPassing(p.bySite[site][port])
}

// SiteReady reports whether every port of s is reachable at a held peer of
// the site s.Name. It judges the ports s lists, not those the prober
// probes: a port s lists that the prober does not probe for the site is not
// reachable, and a port it probes that s does not list counts for nothing.
// A site without ports is not ready.
func (p *Prober) SiteReady(s sites.Site) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, port := range s.Ports {
		if !anyPassing(p.bySite[s.Name][port.Name]) {
			return false
		}
	}
	return len(s.Ports) > 0
}

// SiteDecided reports whether the site s.Name has its first probe results:
// every port s lists passes at some held peer, or has a result at every peer
// of s that the pod holds. A result is a probe that dialed since the pod
// holds the peer, whether the dial passed or failed. A probe without a session
// is none: a newly held peer's first probe often finds no session, which says
// nothing about the service. A site without ports is decided. Like Passing,
// it learns at the next tick that the pod let go of a peer.
func (p *Prober) SiteDecided(s sites.Site) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, port := range s.Ports {
		if !anyPassing(p.bySite[s.Name][port.Name]) && !p.dialedAtHeld(s.Peers, port.Name) {
			return false
		}
	}
	return true
}

// dialedAtHeld reports whether the port has a result at every one of the
// peers that the pod holds. The caller holds p.mu.
func (p *Prober) dialedAtHeld(peers []sites.Peer, port string) bool {
	for _, peer := range peers {
		if !p.holder.Held(peer.PublicKey) {
			continue
		}
		if e, ok := p.byKey[entryKey{peer.PublicKey, port}]; !ok || !e.dialed {
			return false
		}
	}
	return true
}

// FirstResultWait returns how long to wait for the first probe results of the
// peers the pod holds: a round that can come before a peer's session, a second
// one that dials, and the dial's timeout.
func (p *Prober) FirstResultWait() time.Duration {
	return 2*runPeriod + p.opts.Timeout
}

// anyPassing reports whether one of the entries passes. The caller holds
// p.mu.
func anyPassing(entries []*entry) bool {
	for _, e := range entries {
		if e.passing {
			return true
		}
	}
	return false
}

// Snapshot returns a copy of every entry's state, in file order.
func (p *Prober) Snapshot() []Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Result, 0, len(p.entries))
	for _, e := range p.entries {
		out = append(out, Result{
			Site: e.site, Port: e.port, Peer: e.peer, Address: e.address,
			Probed: e.probed, Passing: e.passing, LastReason: e.lastReason,
			LastAt: e.lastAt, Duration: e.duration, Failures: maps.Clone(e.failures),
		})
	}
	return out
}
