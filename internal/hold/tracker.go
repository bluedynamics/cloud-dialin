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

// Package hold decides which peers a gateway pod holds, lets go of the idle
// ones and guards what the pod sends to each.
//
// Several pods share one WireGuard key, and a pod never starts a handshake on
// its own. So a pod holds a peer while the peer sends to it, and sends to the
// peer only while the peer sends it transport data. The tracker reads both
// from the device's counters: rx_bytes grows with every authenticated packet,
// and handshake initiations, 148 bytes each, are the only packets that add
// multiples of 148. A held peer that sent nothing for the idle timeout is
// reset in the device, which drops its endpoint and its session, so that the
// device sends nothing more to it. The device's own handshakes pass a gate
// the tracker keeps as well, MayInitiate.
package hold

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"sync"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// The reasons for letting go of a peer, in OnRelease, State.Released and the logs.
const (
	// ReasonIdle: the peer sent nothing for the idle timeout.
	ReasonIdle = "idle"
	// ReasonRemoved: the peer was removed from the configuration.
	ReasonRemoved = "removed"
	// ReasonShutdown: the pod shuts down.
	ReasonShutdown = "shutdown"
)

// SessionLifetime is how long a session counts as alive after its last
// handshake. A send after that would start a new handshake.
const SessionLifetime = 180 * time.Second

const (
	defaultIdleTimeout      = 45 * time.Second
	defaultPollInterval     = time.Second
	defaultInitiationWindow = 12 * time.Second
	// initiationSize is the size of a handshake initiation. A response adds
	// 92 to rx_bytes and a transport datagram its padded plaintext plus 32,
	// so a growth that is not a multiple of it contains transport data.
	initiationSize = 148
	// maxPollStep bounds the advance of the tracker's clock in one poll, in
	// poll intervals.
	maxPollStep = 3
)

// Device is the part of a WireGuard device the tracker uses.
type Device interface {
	// Peers returns the statistics of all peers.
	Peers() ([]wgdev.PeerStats, error)
	// ResetPeer removes a peer and adds it again with the allowed IPs given:
	// it has no endpoint and no session afterwards, and its counters are 0.
	ResetPeer(pub wgdev.Key, allowed netip.Prefix) error
}

// Peer is a peer the tracker watches.
type Peer struct {
	// PublicKey identifies the peer.
	PublicKey wgdev.Key
	// Allowed is the peer's tunnel address, with which a reset adds the peer again.
	Allowed netip.Prefix
}

// Options configures a Tracker.
type Options struct {
	// IdleTimeout is how long a held peer may send nothing before the tracker
	// lets go of it; 45 s when zero.
	IdleTimeout time.Duration
	// PollInterval is the time between two polls of Run; 1 s when zero.
	PollInterval time.Duration
	// InitiationWindow is how long after a peer's last transport data a
	// handshake initiation may still go to it; 12 s when zero.
	InitiationWindow time.Duration
	// Now returns the current time; time.Now when nil.
	Now func() time.Time
	// OnRelease, when set, is called after the tracker let go of a peer, once
	// the reset is done, outside the tracker's locks.
	OnRelease func(pub wgdev.Key, reason string)
	// Logger receives the tracker's logs; nil discards them.
	Logger *slog.Logger
}

// State is the tracker's view of one peer.
type State struct {
	PublicKey wgdev.Key
	// Held is true while the pod holds the peer; CanSend while it may send to it.
	Held, CanSend bool
	// Endpoint and LastHandshake are the device's at the last poll, or
	// empty when the tracker reset the peer since then.
	Endpoint      string
	LastHandshake time.Time
	// LastReceive is the time of the last poll that saw an authenticated packet.
	LastReceive time.Time
	// LastTransport is the time of the last poll that saw transport data.
	LastTransport time.Time
	// RxBytes and TxBytes are the device's counters, summed over resets.
	RxBytes, TxBytes uint64
	// EndpointChanges counts the endpoints that differed from the last
	// endpoint seen before them, also across resets, so a peer that comes
	// back from elsewhere counts.
	EndpointChanges uint64
	// Released counts the times the tracker let go of the peer, by reason.
	Released map[string]uint64
}

// Tracker holds the peers that send to the pod, lets go of the idle ones and
// tells whether the pod may send to a peer. Its methods are safe for
// concurrent use.
type Tracker struct {
	opts Options
	log  *slog.Logger

	// pollMu serialises Poll and ResetIfNotHeld from the device read to the
	// last reset, so that no reset falls between a read and the update it
	// feeds: the update would apply the counters from before the reset.
	// SetPeers takes it too, so that no poll resets a peer SetPeers forgot.
	pollMu sync.Mutex

	// mu guards the fields below. It is held for work in memory only, never
	// across a device call, because Held, CanSend and MayInitiate run in the
	// device's send path: a reset waits in the device until the peer's
	// routines have stopped, and one of them may wait in MayInitiate for mu.
	mu    sync.RWMutex
	peers []*peerState // in the order given to New or the last SetPeers
	byKey map[wgdev.Key]*peerState
	// clock is the tracker's clock, which advances by at most maxPollStep
	// poll intervals per poll; lastPoll is the time of the last poll.
	clock    time.Duration
	lastPoll time.Time
	// readFailed is true while the last poll could not read the device.
	readFailed bool
}

// peerState is what the tracker knows of one peer. Its fields are guarded
// by Tracker.mu; peer is fixed.
type peerState struct {
	peer Peer
	held bool
	// lastAuth and lastTransport are on the tracker's clock; lastTransport
	// counts only once sawTransport is set.
	lastAuth, lastTransport time.Duration
	sawTransport            bool
	// baseRx and baseTx are the device's counters at the last poll or reset.
	baseRx, baseTx uint64
	// lastEndpoint is the last endpoint seen that was not empty. It outlives
	// resets, so a peer that comes back from elsewhere counts as a change.
	lastEndpoint string
	// endpointAddr is endpoint parsed for the gate, the zero value while
	// the device reports none.
	endpointAddr netip.AddrPort
	// expect is the restart takeover's endpoint for the gate; the first
	// transport data ends it.
	expect expectation

	endpoint                          string
	lastHandshake                     time.Time
	lastReceiveAt, lastTransportAt    time.Time
	rxBytes, txBytes, endpointChanges uint64
	released                          map[string]uint64
}

// New returns a tracker for peers, of which none is held yet. The peers'
// public keys must differ.
func New(peers []Peer, opts Options) *Tracker {
	if opts.IdleTimeout == 0 {
		opts.IdleTimeout = defaultIdleTimeout
	}
	if opts.PollInterval == 0 {
		opts.PollInterval = defaultPollInterval
	}
	if opts.InitiationWindow == 0 {
		opts.InitiationWindow = defaultInitiationWindow
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	t := &Tracker{opts: opts, log: log, byKey: make(map[wgdev.Key]*peerState, len(peers))}
	for _, p := range peers {
		ps := &peerState{peer: p, released: map[string]uint64{}}
		t.peers = append(t.peers, ps)
		t.byKey[p.PublicKey] = ps
	}
	return t
}

// SetPeers makes peers the tracked set. A new peer starts not held. A peer
// that is no longer listed is forgotten; if it was held, SetPeers releases
// it with ReasonRemoved: it logs the release and calls OnRelease before it
// returns. Peers that stay keep their state. A listed key with another
// address counts as removed and new, because the device must remove the peer
// and add it again, which drops its session; until the device did, its
// counters still hold the old session's bytes, so the new state starts from
// them and counts only what comes after. A key removed and later listed
// again must be removed from the device in between, because its new state
// counts the device's counters from 0. Poll ignores device peers that are
// not tracked. A running Poll finishes first: a reset of a peer SetPeers
// forgot would add the peer to the device again. The peers' public keys must
// differ.
func (t *Tracker) SetPeers(peers []Peer) {
	for _, pub := range t.setPeers(peers) {
		t.log.Info("let go of peer", "peer", pub.String(), "reason", ReasonRemoved)
		if t.opts.OnRelease != nil {
			t.opts.OnRelease(pub, ReasonRemoved)
		}
	}
}

// setPeers is SetPeers without the logs and the OnRelease calls. It returns
// the held peers it forgot.
func (t *Tracker) setPeers(peers []Peer) []wgdev.Key {
	t.pollMu.Lock()
	defer t.pollMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	list := make([]*peerState, 0, len(peers))
	byKey := make(map[wgdev.Key]*peerState, len(peers))
	for _, p := range peers {
		ps, ok := t.byKey[p.PublicKey]
		switch {
		case !ok:
			ps = &peerState{peer: p, released: map[string]uint64{}}
		case ps.peer != p:
			ps = &peerState{peer: p, released: map[string]uint64{}, baseRx: ps.baseRx, baseTx: ps.baseTx}
		}
		list = append(list, ps)
		byKey[p.PublicKey] = ps
	}
	var released []wgdev.Key
	for _, ps := range t.peers {
		if ps.held && byKey[ps.peer.PublicKey] != ps {
			released = append(released, ps.peer.PublicKey)
		}
	}
	t.peers, t.byKey = list, byKey
	return released
}

// Run polls the device at once and then every PollInterval until ctx ends.
func (t *Tracker) Run(ctx context.Context, dev Device) {
	tick := time.NewTicker(t.opts.PollInterval)
	defer tick.Stop()
	for {
		_ = t.Poll(dev) // Poll logs its errors
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Poll reads the device once and updates every peer from it. A peer that
// sent an authenticated packet since the last poll is held; a held peer that
// sent nothing for longer than IdleTimeout is reset in the device and let go.
// Poll returns the read error, or the errors of the resets that failed; the
// next poll tries those again.
func (t *Tracker) Poll(dev Device) error {
	released, err := t.poll(dev)
	if t.opts.OnRelease != nil {
		for _, pub := range released {
			t.opts.OnRelease(pub, ReasonIdle)
		}
	}
	return err
}

// poll is Poll without the OnRelease calls. It returns the peers it let go of.
func (t *Tracker) poll(dev Device) ([]wgdev.Key, error) {
	t.pollMu.Lock()
	defer t.pollMu.Unlock()
	stats, err := dev.Peers()
	idle := t.update(stats, err, t.opts.Now())
	if err != nil {
		t.log.Warn("read device peers failed", "error", err)
		return nil, err
	}
	var released []wgdev.Key
	var errs []error
	for _, ps := range idle {
		pub := ps.peer.PublicKey
		if err := dev.ResetPeer(pub, ps.peer.Allowed); err != nil {
			t.log.Warn("let go of peer failed, retrying at the next poll",
				"peer", pub.String(), "reason", ReasonIdle, "error", err)
			errs = append(errs, err)
			continue
		}
		t.mu.Lock()
		ps.reset()
		ps.held = false
		ps.released[ReasonIdle]++
		t.mu.Unlock()
		t.log.Info("let go of peer", "peer", pub.String(), "reason", ReasonIdle)
		released = append(released, pub)
	}
	return released, errors.Join(errs...)
}

// update advances the tracker's clock and applies one device read, unless
// the read failed. It returns the held peers that sent nothing for longer
// than IdleTimeout.
func (t *Tracker) update(stats []wgdev.PeerStats, readErr error, now time.Time) []*peerState {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.lastPoll.IsZero() {
		// A paused process or a jump of the wall clock ages the peers by a
		// few seconds instead of letting go of all of them at once.
		t.clock += min(max(now.Sub(t.lastPoll), 0), maxPollStep*t.opts.PollInterval)
	}
	t.lastPoll = now
	t.readFailed = readErr != nil
	if t.readFailed {
		return nil
	}
	for _, s := range stats {
		if ps, ok := t.byKey[s.PublicKey]; ok {
			ps.observe(s, t.clock, now)
		}
	}
	var idle []*peerState
	for _, ps := range t.peers {
		if ps.held && t.clock-ps.lastAuth > t.opts.IdleTimeout {
			idle = append(idle, ps)
		}
	}
	return idle
}

// observe applies the device's statistics of the peer, read at clock on the
// tracker's clock and at now on the wall clock.
func (ps *peerState) observe(s wgdev.PeerStats, clock time.Duration, now time.Time) {
	rx := growth(&ps.baseRx, s.RxBytes)
	ps.rxBytes += rx
	ps.txBytes += growth(&ps.baseTx, s.TxBytes)
	if rx > 0 {
		ps.held = true
		ps.lastAuth = clock
		ps.lastReceiveAt = now
		if rx%initiationSize != 0 {
			ps.sawTransport = true
			ps.lastTransport = clock
			ps.lastTransportAt = now
			ps.expect = expectation{}
		}
	}
	if s.Endpoint != "" {
		if ps.lastEndpoint != "" && s.Endpoint != ps.lastEndpoint {
			ps.endpointChanges++
		}
		ps.lastEndpoint = s.Endpoint
	}
	ps.endpoint = s.Endpoint
	ps.endpointAddr = parseEndpoint(s.Endpoint)
	ps.lastHandshake = s.LastHandshake
}

// growth returns how far a device counter grew since *base and moves *base
// to it. A counter below *base was reset outside the tracker and grew from 0.
func growth(base *uint64, counter uint64) uint64 {
	g := counter - *base // wraps when counter < *base; the branch replaces it then
	if counter < *base {
		g = counter
	}
	*base = counter
	return g
}

// reset records that the device reset the peer.
func (ps *peerState) reset() {
	ps.baseRx, ps.baseTx = 0, 0
	ps.endpoint = ""
	ps.endpointAddr = netip.AddrPort{}
	ps.lastHandshake = time.Time{}
}

// Held reports whether the pod holds the peer: it sent an authenticated
// packet within IdleTimeout, or the reset that lets go of it is still
// running or failed.
func (t *Tracker) Held(pub wgdev.Key) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	ps, ok := t.byKey[pub]
	return ok && ps.held
}

// CanSend reports whether the pod may send to the peer: it holds the peer,
// saw transport data from it within IdleTimeout, the last handshake is less
// than SessionLifetime old and the last poll could read the device.
func (t *Tracker) CanSend(pub wgdev.Key) bool {
	now := t.opts.Now()
	t.mu.RLock()
	defer t.mu.RUnlock()
	ps, ok := t.byKey[pub]
	return ok && t.canSend(ps, now)
}

// canSend is CanSend for a peer's state. Callers hold t.mu.
func (t *Tracker) canSend(ps *peerState, now time.Time) bool {
	return !t.readFailed && ps.held &&
		ps.sawTransport && t.clock-ps.lastTransport <= t.opts.IdleTimeout &&
		!ps.lastHandshake.IsZero() && now.Sub(ps.lastHandshake) < SessionLifetime
}

// Snapshot returns the state of every peer, in the order of the peers given
// to New or the last SetPeers.
func (t *Tracker) Snapshot() []State {
	now := t.opts.Now()
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]State, 0, len(t.peers))
	for _, ps := range t.peers {
		out = append(out, State{
			PublicKey:       ps.peer.PublicKey,
			Held:            ps.held,
			CanSend:         t.canSend(ps, now),
			Endpoint:        ps.endpoint,
			LastHandshake:   ps.lastHandshake,
			LastReceive:     ps.lastReceiveAt,
			LastTransport:   ps.lastTransportAt,
			RxBytes:         ps.rxBytes,
			TxBytes:         ps.txBytes,
			EndpointChanges: ps.endpointChanges,
			Released:        maps.Clone(ps.released),
		})
	}
	return out
}

// ResetIfNotHeld resets a peer the pod does not hold, which drops the
// endpoint and the session state the device has for it, and reports whether
// it did. A held peer is left alone. A running Poll finishes first.
func (t *Tracker) ResetIfNotHeld(dev Device, pub wgdev.Key) (bool, error) {
	t.pollMu.Lock()
	defer t.pollMu.Unlock()
	t.mu.RLock()
	ps, ok := t.byKey[pub]
	held := ok && ps.held
	t.mu.RUnlock()
	if !ok {
		return false, fmt.Errorf("reset peer %s: not tracked", pub)
	}
	if held {
		return false, nil
	}
	if err := dev.ResetPeer(pub, ps.peer.Allowed); err != nil {
		t.log.Warn("reset of a peer not held failed", "peer", pub.String(), "error", err)
		return false, err
	}
	t.mu.Lock()
	ps.reset()
	t.mu.Unlock()
	return true, nil
}

// ReleaseAll counts one release with reason for every held peer and logs it,
// when the pod shuts down. It changes nothing else: the peers stay held with
// their endpoints and sessions, because the address state saved after it
// must still list them for the next pod on this address. Nor does it reset
// them in the device or call OnRelease; the device closes anyway. The
// tracker goes on polling until its Run ends, which in the gateway's drain
// is up to a few seconds later: a peer it lets go of for idleness meanwhile
// counts under both reasons.
func (t *Tracker) ReleaseAll(reason string) {
	t.mu.Lock()
	var released []wgdev.Key
	for _, ps := range t.peers {
		if ps.held {
			ps.released[reason]++
			released = append(released, ps.peer.PublicKey)
		}
	}
	t.mu.Unlock()
	for _, pub := range released {
		t.log.Info("let go of peer", "peer", pub.String(), "reason", reason)
	}
}
