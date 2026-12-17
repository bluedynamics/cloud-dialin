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

// Package takeover recovers the sessions a restarted gateway pod lost.
//
// A new pod starts without sessions, while each remote keeps sending
// keepalives on its old session to the same node. The takeover waits until a
// datagram from a peer's previous endpoint has arrived at this pod, then sets
// that endpoint, unless the device already holds one, and probes the peer
// through the tunnel until it answers. It never sends earlier: a datagram
// sent to the remote before the remote's own datagram has reached this pod
// creates a conntrack entry that clashes with the remote's flow.
//
// A remote may start a handshake of its own at the same time: it restarted
// too, or its session is due for a rekey, which it starts right after a
// keepalive. Two handshake initiations that cross are both lost, and
// WireGuard retries only after 5 s. So the takeover waits SettleTime after the
// first datagram before it sets the endpoint and probes.
package takeover

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

const (
	// probeInterval is the time between the starts of two probe attempts.
	probeInterval = 500 * time.Millisecond
	// probeTimeout bounds one probe attempt.
	probeTimeout = time.Second
)

// SettleTime is how long the takeover waits after a peer's first datagram
// before it sets the endpoint and probes. A handshake initiation right behind
// that datagram, from a remote that rekeys after its keepalive or that
// restarted, is answered meanwhile, and the answer keeps the device from
// initiating for RekeyTimeout (5 s), so the probe cannot cross it.
const SettleTime = 100 * time.Millisecond

// settleTime is the settle time in use: SettleTime, which tests can change.
var settleTime = SettleTime

// ErrUntilPassed is the cause when a peer's takeover window, its Until, has
// passed before the peer recovered.
var ErrUntilPassed = errors.New("takeover window passed")

// ErrRemoved is the cause when Remove ended a peer's takeover.
var ErrRemoved = errors.New("peer removed from the takeover")

// Device is the part of a WireGuard device the takeover uses.
type Device interface {
	// WaitForSource blocks until a datagram from endpoint has arrived since
	// the device was created; a datagram that arrived before Start counts. It
	// must return when ctx ends.
	WaitForSource(ctx context.Context, endpoint string) error
	// SetEndpoint sets the endpoint of an existing peer.
	SetEndpoint(pub wgdev.Key, endpoint string) error
	// Endpoint returns the current endpoint of an existing peer, "" while
	// the device holds none.
	Endpoint(pub wgdev.Key) (string, error)
}

// Peer is a peer that had a session with the previous pod.
type Peer struct {
	// PublicKey identifies the peer; the device must already have it.
	PublicKey wgdev.Key
	// Endpoint is the endpoint ("ip:port") the peer used before the restart.
	Endpoint string
	// ProbeAddr is the peer's tunnel address and a port that accepts TCP.
	ProbeAddr netip.AddrPort
	// Until is the peer's recorded last handshake plus 180 s; the takeover
	// gives up on the peer then.
	Until time.Time
}

// ProbeFunc checks that addr answers through the tunnel. It must return when
// ctx ends.
type ProbeFunc func(ctx context.Context, addr netip.AddrPort) error

// Result is the state of one peer's takeover.
type Result struct {
	// PublicKey identifies the peer.
	PublicKey wgdev.Key
	// SourceSeen is true once the takeover saw a datagram from Endpoint.
	SourceSeen bool
	// SourceAfter is the time from Start until the takeover saw the first
	// datagram from Endpoint; about 0 when it arrived before Start.
	SourceAfter time.Duration
	// Recovered is true once a probe through the tunnel succeeded.
	Recovered bool
	// After is the time from Start to the first successful probe.
	After time.Duration
	// Err is nil while the peer's takeover runs and when it recovered.
	// Otherwise it says why the peer did not recover: ErrUntilPassed when its
	// window passed (wrapped together with the last probe error if probing
	// had started), ErrRemoved when Remove ended it (wrapped likewise), the
	// cause of Start's context when that ended, or the device's error.
	Err error
}

// Takeover tracks the takeover of a list of peers. Its methods are safe for
// concurrent use.
type Takeover struct {
	start time.Time
	done  chan struct{}
	// runs follows the order of the peers given to Start; it is fixed once
	// Start returned.
	runs []peerRun

	mu      sync.Mutex
	results []Result
}

// peerRun is the goroutine that takes over one peer; the zero value for a
// peer whose Until had passed at Start, which has none.
type peerRun struct {
	cancel context.CancelCauseFunc // ends the peer's takeover with a cause
	ended  chan struct{}           // closed when the goroutine returned
}

// Start takes over peers on dev in one goroutine per peer and returns at once.
// A peer whose Until has passed is not recovered and costs no call to dev.
// Every other peer waits for a datagram from its Endpoint and SettleTime more,
// then gets that endpoint unless dev already holds one for it, and is probed
// every 500 ms, each attempt bounded by 1 s, until a probe succeeds. An error
// from dev ends the peer's takeover; so do its Until, Remove and the end of
// ctx.
func Start(ctx context.Context, dev Device, peers []Peer, probe ProbeFunc) *Takeover {
	t := &Takeover{
		start:   time.Now(),
		done:    make(chan struct{}),
		runs:    make([]peerRun, len(peers)),
		results: make([]Result, len(peers)),
	}
	// Fill every result before the first goroutine can touch one.
	active := make([]int, 0, len(peers))
	for i, p := range peers {
		t.results[i].PublicKey = p.PublicKey
		if t.start.Before(p.Until) {
			active = append(active, i)
		} else {
			t.results[i].Err = ErrUntilPassed
		}
	}
	if len(active) == 0 {
		close(t.done)
		return t
	}
	var wg sync.WaitGroup
	for _, i := range active {
		p := peers[i]
		peerCtx, cancel := context.WithCancelCause(ctx)
		r := peerRun{cancel: cancel, ended: make(chan struct{})}
		t.runs[i] = r
		wg.Go(func() {
			defer close(r.ended)
			defer cancel(nil)
			t.run(peerCtx, dev, i, p, probe)
		})
	}
	go func() {
		wg.Wait()
		close(t.done)
	}()
	return t
}

// Results returns a snapshot of the results, in the order of the peers given
// to Start.
func (t *Takeover) Results() []Result {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.results)
}

// Done is closed when every peer has recovered or ended its takeover.
func (t *Takeover) Done() <-chan struct{} {
	return t.done
}

// Remove ends the takeover of the peer pub with ErrRemoved, as when the peer
// is no longer configured, and returns once the takeover makes no more calls
// to the device or the probe for it. The other peers go on. A peer that has
// recovered or ended its takeover keeps its result; a key that was not given
// to Start is ignored.
func (t *Takeover) Remove(pub wgdev.Key) {
	t.mu.Lock()
	i := slices.IndexFunc(t.results, func(r Result) bool { return r.PublicKey == pub })
	t.mu.Unlock()
	if i < 0 || t.runs[i].cancel == nil {
		return
	}
	t.runs[i].cancel(ErrRemoved)
	<-t.runs[i].ended
}

// run takes over the peer at index i of the results and records the outcome.
func (t *Takeover) run(ctx context.Context, dev Device, i int, p Peer, probe ProbeFunc) {
	ctx, cancel := context.WithDeadlineCause(ctx, p.Until, ErrUntilPassed)
	defer cancel()
	err := t.takeOver(ctx, dev, i, p, probe)
	t.update(i, func(r *Result) {
		if err != nil {
			r.Err = err
			return
		}
		r.Recovered = true
		r.After = time.Since(t.start)
	})
}

// takeOver returns nil once a probe succeeded, otherwise why it stopped.
func (t *Takeover) takeOver(ctx context.Context, dev Device, i int, p Peer, probe ProbeFunc) error {
	if err := dev.WaitForSource(ctx, p.Endpoint); err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("wait for a datagram from %s: %w", p.Endpoint, err)
	}
	// The device latches a sighting, so WaitForSource can return nil after
	// ctx ended; the window is over then, and nothing may be sent.
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	t.update(i, func(r *Result) {
		r.SourceSeen = true
		r.SourceAfter = time.Since(t.start)
	})
	if err := settle(ctx); err != nil {
		return err
	}
	// Listen first: only now may the device send to the endpoint. An
	// endpoint the device already holds came from an authenticated datagram
	// of the peer, sent since this pod started, so the stored one is older.
	// When the device cannot say, the stored endpoint is set as before.
	if held, err := dev.Endpoint(p.PublicKey); err != nil || held == "" {
		if err := dev.SetEndpoint(p.PublicKey, p.Endpoint); err != nil {
			return err
		}
	}
	return probeUntilOK(ctx, probe, p.ProbeAddr)
}

// settle waits the settle time, or less when ctx ends first. It returns the
// context's cause, nil while ctx is live: a window that ended together with
// the wait still forbids sending.
func settle(ctx context.Context) error {
	select {
	case <-ctx.Done():
	case <-time.After(settleTime):
	}
	return context.Cause(ctx)
}

func (t *Takeover) update(i int, f func(*Result)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f(&t.results[i])
}

// probeUntilOK probes addr until an attempt succeeds and returns nil then.
// When ctx ends first it returns the context's cause with the last probe error.
func probeUntilOK(ctx context.Context, probe ProbeFunc, addr netip.AddrPort) error {
	tick := time.NewTicker(probeInterval)
	defer tick.Stop()
	var last error
	for {
		if ctx.Err() != nil {
			if last == nil {
				return context.Cause(ctx)
			}
			return fmt.Errorf("%w (last probe: %w)", context.Cause(ctx), last)
		}
		attemptCtx, cancel := context.WithTimeout(ctx, probeTimeout)
		last = probe(attemptCtx, addr)
		cancel()
		if last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}
