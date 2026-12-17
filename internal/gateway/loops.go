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
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/takeover"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// loop is a goroutine of Run with a context of its own, so that the drain
// can stop it before the others.
type loop struct {
	cancel context.CancelFunc
	done   chan struct{} // closed when fn returned
}

// startLoop runs fn in a goroutine that joins wg, with a context that ends
// with parent or at stop.
func startLoop(parent context.Context, wg *sync.WaitGroup, fn func(context.Context)) *loop {
	ctx, cancel := context.WithCancel(parent)
	l := &loop{cancel: cancel, done: make(chan struct{})}
	wg.Go(func() {
		defer close(l.done)
		fn(ctx)
	})
	return l
}

// stop ends the loop's context and waits until its function returned.
func (l *loop) stop() {
	l.cancel()
	<-l.done
}

// dialFunc dials an address through the tunnel, as wgdev.Device.DialContext.
type dialFunc func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)

// readFunc reads the device's peers, as wgdev.Device.Peers.
type readFunc func() ([]wgdev.PeerStats, error)

// recoveryProbe returns the takeover's probe (C13). A peer counts as
// recovered once a dial to its probe address succeeds or the device reports
// a handshake with it newer than since, which the probe checks every
// takeoverPoll while the dial runs and once more when the dial ends. A
// refused dial after a handshake can therefore be a recovery: the site's
// service may be down, the tunnel is not. All probes of one takeover look
// the handshakes up in hs, whose shared read may be up to takeoverPoll old:
// a refused dial counts as a recovery once a read that started after the
// handshake sees it; otherwise the probe returns the dial's error, and the
// next attempt sees the handshake if the peer's window leaves room for one.
// keys maps the probe addresses' tunnel addresses to the peers.
func recoveryProbe(dial dialFunc, hs *handshakeCache, keys map[netip.Addr]wgdev.Key,
	since time.Time) takeover.ProbeFunc {
	return func(ctx context.Context, addr netip.AddrPort) error {
		pub := keys[addr.Addr()]
		dialCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var dialErr error
		dialed := make(chan struct{}) // closed once dialErr is set
		go func() {
			defer close(dialed)
			c, err := dial(dialCtx, addr)
			if err == nil {
				_ = c.Close()
			}
			dialErr = err
		}()
		tick := time.NewTicker(takeoverPoll)
		defer tick.Stop()
		for {
			select {
			case <-dialed:
				if dialErr != nil && hs.since(pub, since) {
					return nil
				}
				return dialErr
			case <-tick.C:
				if hs.since(pub, since) {
					cancel()
					<-dialed // the dial ends with the probe
					return nil
				}
			}
		}
	}
}

// handshakeCache shares one read of the device per takeoverPoll among the
// probes of a takeover. A read dumps every configured peer while it holds
// the device's configuration lock, which the takeover's endpoint changes
// wait for; one read per probe and check would grow with listed times
// configured peers.
type handshakeCache struct {
	read readFunc

	mu    sync.Mutex
	at    time.Time               // start of the last read; zero before the first
	times map[wgdev.Key]time.Time // each peer's last handshake at that read; nil after a failed one
}

func newHandshakeCache(read readFunc) *handshakeCache {
	return &handshakeCache{read: read}
}

// since reports whether the device reported a handshake with pub after
// since, at a read that started at most takeoverPoll ago.
func (c *handshakeCache) since(pub wgdev.Key, since time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); c.at.IsZero() || now.Sub(c.at) >= takeoverPoll {
		c.at = now
		c.times = nil // a failed read counts as no handshake until the next one
		if stats, err := c.read(); err == nil {
			c.times = make(map[wgdev.Key]time.Time, len(stats))
			for _, s := range stats {
				c.times[s.PublicKey] = s.LastHandshake
			}
		}
	}
	t := c.times[pub]
	return !t.IsZero() && t.After(since)
}

// alive reports whether a session with this last handshake counts as alive at now.
func alive(lastHandshake, now time.Time) bool {
	return !lastHandshake.IsZero() && now.Sub(lastHandshake) < hold.SessionLifetime
}

// followTakeover copies the takeover's results into the status every
// takeoverPoll until the takeover is done, each after settleResults has
// acted on it. Once every listed peer has recovered or was removed by Apply,
// or the takeover has ended, whichever it sees first, it sends the reason the
// gateway may become ready on ready, once and after the status holds the
// results. Then it stops watching and logs each final result. ctx ends only
// when Run's loops stop, after the drain.
func (g *Gateway) followTakeover(ctx context.Context, tk *takeover.Takeover, dev *wgdev.Device,
	tracker *hold.Tracker, ready chan<- string) {
	tick := time.NewTicker(takeoverPoll)
	defer tick.Stop()
	settled := make([]bool, len(tk.Results()))
	signalled := false
	for {
		done := false
		select {
		case <-tk.Done():
			done = true
		case <-tick.C:
		}
		results := tk.Results()
		g.settleResults(ctx, results, settled, dev, tracker)
		allRecovered := g.applyTakeover(results, done)
		if !signalled && (allRecovered || done) {
			reason := "takeover ended"
			if allRecovered {
				reason = "listed peers recovered"
			}
			ready <- reason
			signalled = true
		}
		if done {
			dev.StopWatching()
			g.logTakeover(results)
			return
		}
	}
}

// settleResults makes the tracker and the device agree with the results not
// settled yet, before the status shows them, and marks them settled. A new
// recovery polls the tracker once: the recovery's handshake grew the peer's
// counters, so a recovered peer is held, and the address state writes it
// from the tracker without a gap. A peer whose takeover ended without
// recovery is reset unless the pod holds it, which drops the endpoint the
// takeover may have set, so the device cannot go on initiating towards it,
// also when the drain ended the takeover. A peer that Apply removed is
// Apply's: the device no longer has it as listed. Once ctx has ended, when
// the loops stop, nothing is reset: the device closes anyway.
func (g *Gateway) settleResults(ctx context.Context, results []takeover.Result, settled []bool,
	dev *wgdev.Device, tracker *hold.Tracker) {
	polled := false
	for i, r := range results {
		switch {
		case settled[i]:
		case errors.Is(r.Err, takeover.ErrRemoved):
			settled[i] = true
		case r.Recovered:
			if !polled {
				_ = tracker.Poll(dev) // Poll logs its errors
				polled = true
			}
			settled[i] = true
		case r.Err != nil && ctx.Err() == nil:
			// ResetIfNotHeld logs its errors; the gate still blocks the
			// initiations once the peer's window has passed.
			_, _ = tracker.ResetIfNotHeld(dev, r.PublicKey)
			settled[i] = true
		}
	}
}

// logTakeover logs each peer's final takeover result.
func (g *Gateway) logTakeover(results []takeover.Result) {
	for _, r := range results {
		if r.Recovered {
			g.log.Info("takeover result", "peer", r.PublicKey.String(), "recovered", true,
				"sourceAfter", r.SourceAfter, "after", r.After)
			continue
		}
		if errors.Is(r.Err, takeover.ErrRemoved) {
			g.log.Info("takeover result", "peer", r.PublicKey.String(), "recovered", false, "reason", "removed")
			continue
		}
		g.log.Warn("takeover result", "peer", r.PublicKey.String(), "recovered", false,
			"sourceSeen", r.SourceSeen, "sourceAfter", r.SourceAfter, "error", r.Err)
	}
}

// stateLoop saves the address state at once and then every StateInterval
// until ctx ends, each time only when saveDue says so. A failed save is
// retried on the next round. Before saveFrom it saves nothing; see loadState.
func (g *Gateway) stateLoop(ctx context.Context, tracker *hold.Tracker, prober *probe.Prober, listed []listedPeer,
	saveFrom time.Time) {
	tick := time.NewTicker(g.opts.StateInterval)
	defer tick.Stop()
	var last *stateSave
	for {
		if !time.Now().Before(saveFrom) {
			last = g.saveState(ctx, tracker, prober, listed, last)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// stateSave is an address state the store accepted, and when it was saved.
type stateSave struct {
	state addrstate.State
	at    time.Time
}

// saveState saves the current address state when there was no save yet or
// saveDue says so, and returns the last save.
func (g *Gateway) saveState(ctx context.Context, tracker *hold.Tracker, prober *probe.Prober,
	listed []listedPeer, last *stateSave) *stateSave {
	now := time.Now()
	st := g.currentState(tracker, prober, listed, now)
	if last != nil && !saveDue(last.state, st, last.at, now) {
		return last
	}
	if err := g.opts.Store.Save(ctx, st); err != nil {
		if ctx.Err() == nil {
			g.log.Error("save address state failed, retrying next round", "error", err)
		}
		return last
	}
	g.log.Debug("address state saved", "peers", len(st.Peers))
	return &stateSave{state: st, at: now}
}

// currentState holds the peers the pod holds that have an endpoint and a
// live session, as the tracker saw them at its last poll, plus every listed
// peer the takeover has not recovered whose window is still open and that
// is still configured, with its loaded state: a second restart can still
// take it over. Each peer carries its site from the served configuration.
// A held peer carries the pod's probe result per port of its site; a listed
// one is not held and has no ports, whatever the loaded state says, as it
// describes the old pod. Peers are sorted by public key.
func (g *Gateway) currentState(tracker *hold.Tracker, prober *probe.Prober, listed []listedPeer,
	now time.Time) addrstate.State {
	cfg := g.config()
	configured := peerMap(cfg)
	ports := passingPorts(cfg, prober.Snapshot())
	// The recovered flags come first: a recovery is published only after a
	// poll, so a peer recovered here is held in the snapshot below.
	recovered := g.recoveredListed()
	snapshot := tracker.Snapshot()
	st := addrstate.State{Node: g.opts.Node, Peers: make([]addrstate.PeerState, 0, len(snapshot))}
	live := make(map[wgdev.Key]bool, len(snapshot))
	for _, s := range snapshot {
		if !s.Held || s.Endpoint == "" || !alive(s.LastHandshake, now) {
			continue
		}
		live[s.PublicKey] = true
		st.Peers = append(st.Peers, addrstate.PeerState{
			PublicKey: s.PublicKey.String(), Endpoint: s.Endpoint, LastHandshake: s.LastHandshake,
			Site: configured[s.PublicKey].Site, Held: true, Ports: ports[s.PublicKey],
		})
	}
	for i, l := range listed {
		sp, ok := configured[l.peer.PublicKey]
		if !ok || live[l.peer.PublicKey] || recovered[i] ||
			!now.Before(l.until) {
			continue
		}
		ps := l.state
		ps.Site, ps.Held, ps.Ports = sp.Site, false, nil
		st.Peers = append(st.Peers, ps)
	}
	slices.SortFunc(st.Peers, func(a, b addrstate.PeerState) int { return strings.Compare(a.PublicKey, b.PublicKey) })
	return st
}

// passingPorts returns, for each peer of cfg, whether each port of its site
// passes: a port counts only when its result is probed and passing, one
// without a result or not probed yet does not. Of two results for the same
// site, port and peer, which Apply keeps for a short time next to each
// other, the later in the snapshot wins, as in the proxy's index.
func passingPorts(cfg sites.Config, results []probe.Result) map[wgdev.Key]map[string]bool {
	type key struct {
		site, port string
		peer       wgdev.Key
	}
	passing := make(map[key]bool, len(results))
	for _, r := range results {
		passing[key{r.Site, r.Port, r.Peer}] = r.Probed && r.Passing
	}
	out := map[wgdev.Key]map[string]bool{}
	for _, s := range cfg.Sites {
		for _, p := range s.Peers {
			m := make(map[string]bool, len(s.Ports))
			for _, port := range s.Ports {
				m[port.Name] = passing[key{s.Name, port.Name, p.PublicKey}]
			}
			out[p.PublicKey] = m
		}
	}
	return out
}

// saveDue reports whether current must be saved over saved, which was saved
// at lastSave. A change of the node, the peer set or an endpoint is due at
// once: a restart takes over only the peers and endpoints it finds. A change
// of handshake times only is due once handshakeSaveInterval has passed since
// lastSave; with many peers some handshake changes in nearly every round. A
// crash can therefore lose up to handshakeSaveInterval of handshake
// progress, which shortens the next pod's takeover window, 180 s after the
// saved handshake, by as much: a smaller cost than a write in nearly every
// round. Peers are compared in order; currentState sorts them.
func saveDue(saved, current addrstate.State, lastSave, now time.Time) bool {
	samePeers := slices.EqualFunc(saved.Peers, current.Peers, func(a, b addrstate.PeerState) bool {
		return a.PublicKey == b.PublicKey && a.Endpoint == b.Endpoint &&
			a.Site == b.Site && a.Held == b.Held && maps.Equal(a.Ports, b.Ports)
	})
	if saved.Node != current.Node || !samePeers {
		return true
	}
	sameHandshakes := slices.EqualFunc(saved.Peers, current.Peers, func(a, b addrstate.PeerState) bool {
		return a.LastHandshake.Equal(b.LastHandshake)
	})
	return !sameHandshakes && now.Sub(lastSave) >= handshakeSaveInterval
}
