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

package takeover_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/takeover"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

var probeAddr = netip.MustParseAddrPort("10.33.0.5:8080")

// setEndpointCall records one SetEndpoint call and whether a datagram from
// that endpoint had been released before it.
type setEndpointCall struct {
	pub      wgdev.Key
	endpoint string
	seen     bool
}

// fakeDevice releases WaitForSource per endpoint on demand and records calls.
type fakeDevice struct {
	mu        sync.Mutex
	sources   map[string]chan struct{}
	waits     []string
	endpoints []setEndpointCall
	queries   []wgdev.Key
	held      string // the endpoint Endpoint reports
	waitErr   error
	setErr    error
	queryErr  error
	onSet     func()
}

func newFakeDevice() *fakeDevice {
	return &fakeDevice{sources: map[string]chan struct{}{}}
}

// sourceLocked returns the release channel of endpoint; f.mu must be held.
func (f *fakeDevice) sourceLocked(endpoint string) chan struct{} {
	ch, ok := f.sources[endpoint]
	if !ok {
		ch = make(chan struct{})
		f.sources[endpoint] = ch
	}
	return ch
}

// seenLocked reports whether endpoint was released; f.mu must be held.
func (f *fakeDevice) seenLocked(endpoint string) bool {
	select {
	case <-f.sourceLocked(endpoint):
		return true
	default:
		return false
	}
}

// release lets every present and future WaitForSource for endpoint return.
func (f *fakeDevice) release(endpoint string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.seenLocked(endpoint) {
		close(f.sourceLocked(endpoint))
	}
}

func (f *fakeDevice) WaitForSource(ctx context.Context, endpoint string) error {
	f.mu.Lock()
	f.waits = append(f.waits, endpoint)
	ch := f.sourceLocked(endpoint)
	err := f.waitErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	// Like wgdev, a sighting is latched: it wins over an ended context.
	select {
	case <-ch:
		return nil
	default:
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeDevice) SetEndpoint(pub wgdev.Key, endpoint string) error {
	f.mu.Lock()
	f.endpoints = append(f.endpoints, setEndpointCall{pub: pub, endpoint: endpoint, seen: f.seenLocked(endpoint)})
	onSet, err := f.onSet, f.setErr
	f.mu.Unlock()
	if onSet != nil {
		onSet()
	}
	return err
}

func (f *fakeDevice) Endpoint(pub wgdev.Key) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, pub)
	return f.held, f.queryErr
}

func (f *fakeDevice) endpointQueries() []wgdev.Key {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.queries)
}

func (f *fakeDevice) waitCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.waits)
}

func (f *fakeDevice) setEndpointCalls() []setEndpointCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.endpoints)
}

func newKey(t *testing.T) wgdev.Key {
	t.Helper()
	k, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return k.PublicKey()
}

var errRefused = errors.New("refused")

func probeOK(context.Context, netip.AddrPort) error { return nil }

// requireDone fails the test unless Done closes within limit.
func requireDone(t *testing.T, tk *takeover.Takeover, limit time.Duration) {
	t.Helper()
	select {
	case <-tk.Done():
	case <-time.After(limit):
		t.Fatalf("Done not closed within %v", limit)
	}
}

func TestNoEndpointBeforeSource(t *testing.T) {
	const endpoint = "203.0.113.7:4000"
	dev := newFakeDevice()
	pub := newKey(t)

	tk := takeover.Start(context.Background(), dev,
		[]takeover.Peer{{PublicKey: pub, Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)}},
		probeOK)
	time.AfterFunc(300*time.Millisecond, func() { dev.release(endpoint) })
	requireDone(t, tk, 2*time.Second)

	calls := dev.setEndpointCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, setEndpointCall{pub: pub, endpoint: endpoint, seen: true}, calls[0])
	res := tk.Results()
	require.Len(t, res, 1)
	assert.Equal(t, pub, res[0].PublicKey)
	assert.True(t, res[0].SourceSeen)
	assert.True(t, res[0].Recovered)
	assert.NoError(t, res[0].Err)
	assert.GreaterOrEqual(t, res[0].SourceAfter, 300*time.Millisecond)
	assert.Less(t, res[0].SourceAfter, 700*time.Millisecond)
	assert.GreaterOrEqual(t, res[0].After, res[0].SourceAfter)

	res[0].Recovered = false
	assert.True(t, tk.Results()[0].Recovered, "Results must return a snapshot")
}

func TestSilentPeerDoesNotBlockOthers(t *testing.T) {
	dev := newFakeDevice()
	a, b := newKey(t), newKey(t)
	until := time.Now().Add(time.Second)
	dev.release("198.51.100.1:4000")

	start := time.Now()
	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: a, Endpoint: "198.51.100.1:4000", ProbeAddr: probeAddr, Until: until},
		{PublicKey: b, Endpoint: "198.51.100.2:4000", ProbeAddr: probeAddr, Until: until},
	}, probeOK)

	require.Eventually(t, func() bool { return tk.Results()[0].Recovered }, 500*time.Millisecond, 10*time.Millisecond,
		"A must recover while B is still waiting")
	select {
	case <-tk.Done():
		t.Fatal("Done closed before B's Until")
	default:
	}
	requireDone(t, tk, 1200*time.Millisecond)
	assert.Less(t, time.Since(start), 1200*time.Millisecond)

	res := tk.Results()
	require.Len(t, res, 2)
	assert.Equal(t, a, res[0].PublicKey)
	assert.True(t, res[0].SourceSeen)
	assert.True(t, res[0].Recovered)
	assert.NoError(t, res[0].Err)
	assert.Equal(t, b, res[1].PublicKey)
	assert.False(t, res[1].SourceSeen)
	assert.False(t, res[1].Recovered)
	assert.ErrorIs(t, res[1].Err, takeover.ErrUntilPassed)
	calls := dev.setEndpointCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, a, calls[0].pub)
}

func TestUnknownSourceTriggersNothing(t *testing.T) {
	dev := newFakeDevice()
	dev.release("192.0.2.99:4000")

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: "192.0.2.10:4000", ProbeAddr: probeAddr, Until: time.Now().Add(500 * time.Millisecond)},
	}, probeOK)
	requireDone(t, tk, 2*time.Second)

	assert.Empty(t, dev.setEndpointCalls())
	res := tk.Results()
	require.Len(t, res, 1)
	assert.False(t, res[0].SourceSeen)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, takeover.ErrUntilPassed)
}

func TestExpiredPeerSkipped(t *testing.T) {
	dev := newFakeDevice()
	pub := newKey(t)

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: pub, Endpoint: "192.0.2.10:4000", ProbeAddr: probeAddr, Until: time.Now().Add(-time.Second)},
	}, probeOK)
	requireDone(t, tk, 10*time.Millisecond)

	assert.Empty(t, dev.waitCalls())
	assert.Empty(t, dev.setEndpointCalls())
	assert.Equal(t, []takeover.Result{{PublicKey: pub, Err: takeover.ErrUntilPassed}}, tk.Results())
}

func TestEmptyListDoneAtOnce(t *testing.T) {
	tk := takeover.Start(context.Background(), newFakeDevice(), nil, probeOK)
	requireDone(t, tk, 10*time.Millisecond)
	assert.Empty(t, tk.Results())
}

func TestProbeRetriesUntilSuccess(t *testing.T) {
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	dev.release(endpoint)
	var (
		mu    sync.Mutex
		calls []time.Time
		spans []time.Duration
	)
	probe := func(ctx context.Context, addr netip.AddrPort) error {
		now := time.Now()
		deadline, ok := ctx.Deadline()
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, now)
		if ok {
			spans = append(spans, deadline.Sub(now))
		}
		if addr != probeAddr || len(calls) < 3 {
			return errRefused
		}
		return nil
	}

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probe)
	requireDone(t, tk, 3*time.Second)

	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].Recovered)
	assert.NoError(t, res[0].Err)
	assert.GreaterOrEqual(t, res[0].After, 900*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, calls, 3)
	require.Len(t, spans, 3, "every probe attempt needs a deadline")
	for i := 1; i < len(calls); i++ {
		assert.GreaterOrEqual(t, calls[i].Sub(calls[i-1]), 450*time.Millisecond, "attempt %d too early", i)
	}
	for _, s := range spans {
		assert.LessOrEqual(t, s, time.Second)
		assert.Greater(t, s, 900*time.Millisecond)
	}
}

func TestProbeBoundedByUntil(t *testing.T) {
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	dev.release(endpoint)
	failing := func(context.Context, netip.AddrPort) error { return errRefused }

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(time.Second)},
	}, failing)
	requireDone(t, tk, 1200*time.Millisecond)

	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].SourceSeen)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, takeover.ErrUntilPassed)
	assert.ErrorIs(t, res[0].Err, errRefused, "the last probe error must stay visible")
}

func TestSetEndpointErrorEndsPeer(t *testing.T) {
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	dev.setErr = errors.New("no such peer")
	dev.release(endpoint)
	var probed atomic.Bool
	probe := func(context.Context, netip.AddrPort) error { probed.Store(true); return nil }

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probe)
	requireDone(t, tk, time.Second)

	assert.False(t, probed.Load())
	assert.Len(t, dev.setEndpointCalls(), 1)
	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].SourceSeen)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, dev.setErr)
}

func TestWaitErrorEndsPeer(t *testing.T) {
	dev := newFakeDevice()
	dev.waitErr = wgdev.ErrNotWatched

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: "192.0.2.10:4000", ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probeOK)
	requireDone(t, tk, time.Second)

	assert.Empty(t, dev.setEndpointCalls())
	res := tk.Results()
	require.Len(t, res, 1)
	assert.False(t, res[0].SourceSeen)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, wgdev.ErrNotWatched)
}

func TestCancelEndsEveryWait(t *testing.T) {
	dev := newFakeDevice()
	until := time.Now().Add(10 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tk := takeover.Start(ctx, dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: "192.0.2.10:4000", ProbeAddr: probeAddr, Until: until},
		{PublicKey: newKey(t), Endpoint: "192.0.2.11:4000", ProbeAddr: probeAddr, Until: until},
	}, probeOK)
	time.AfterFunc(100*time.Millisecond, cancel)
	requireDone(t, tk, time.Second)

	assert.Empty(t, dev.setEndpointCalls())
	for _, r := range tk.Results() {
		assert.False(t, r.SourceSeen)
		assert.False(t, r.Recovered)
		assert.ErrorIs(t, r.Err, context.Canceled)
		assert.NotErrorIs(t, r.Err, takeover.ErrUntilPassed)
	}
}

func TestEndedContextBeatsLatchedSighting(t *testing.T) {
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	dev.release(endpoint)
	var probed atomic.Bool
	probe := func(context.Context, netip.AddrPort) error { probed.Store(true); return nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	tk := takeover.Start(ctx, dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probe)
	requireDone(t, tk, time.Second)

	assert.Empty(t, dev.setEndpointCalls())
	assert.False(t, probed.Load())
	res := tk.Results()
	require.Len(t, res, 1)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, context.Canceled)
}

func TestEndedContextStopsProbing(t *testing.T) {
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	dev.release(endpoint)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dev.onSet = cancel
	var probed atomic.Bool
	probe := func(context.Context, netip.AddrPort) error { probed.Store(true); return nil }

	tk := takeover.Start(ctx, dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probe)
	requireDone(t, tk, time.Second)

	assert.Len(t, dev.setEndpointCalls(), 1)
	assert.False(t, probed.Load(), "no probe attempt after the context ended")
	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].SourceSeen)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, context.Canceled)
}

func TestSettlesBeforeSetEndpoint(t *testing.T) {
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	pub := newKey(t)
	var setAt atomic.Pointer[time.Time]
	dev.onSet = func() {
		now := time.Now()
		setAt.Store(&now)
	}

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: pub, Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probeOK)
	released := time.Now()
	dev.release(endpoint)
	requireDone(t, tk, time.Second)

	calls := dev.setEndpointCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, setEndpointCall{pub: pub, endpoint: endpoint, seen: true}, calls[0])
	at := setAt.Load()
	require.NotNil(t, at)
	assert.GreaterOrEqual(t, at.Sub(released), takeover.SettleTime)
	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].Recovered)
	assert.GreaterOrEqual(t, res[0].After-res[0].SourceAfter, takeover.SettleTime)
}

// TestUntilEndsSettle lets the window end within the settle time: the wait
// ends at Until, not at the settle time's end, and nothing is sent.
func TestUntilEndsSettle(t *testing.T) {
	takeover.SetSettleTime(t, 500*time.Millisecond)
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	var probed atomic.Bool
	probe := func(context.Context, netip.AddrPort) error { probed.Store(true); return nil }

	released := time.Now()
	dev.release(endpoint)
	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: endpoint, ProbeAddr: probeAddr, Until: released.Add(250 * time.Millisecond)},
	}, probe)
	requireDone(t, tk, time.Second)
	doneAfter := time.Since(released)

	assert.GreaterOrEqual(t, doneAfter, 250*time.Millisecond)
	assert.Less(t, doneAfter, 400*time.Millisecond, "the wait must end at Until, not at the settle time's end")
	assert.Empty(t, dev.setEndpointCalls(), "nothing may be sent once the window has passed")
	assert.False(t, probed.Load())
	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].SourceSeen)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, takeover.ErrUntilPassed)
}

func TestCancelEndsSettle(t *testing.T) {
	takeover.SetSettleTime(t, 500*time.Millisecond)
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	var probed atomic.Bool
	probe := func(context.Context, netip.AddrPort) error { probed.Store(true); return nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dev.release(endpoint)
	tk := takeover.Start(ctx, dev, []takeover.Peer{
		{PublicKey: newKey(t), Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probe)
	var cancelledAt atomic.Pointer[time.Time]
	time.AfterFunc(100*time.Millisecond, func() {
		now := time.Now()
		cancelledAt.Store(&now)
		cancel()
	})
	requireDone(t, tk, time.Second)
	doneAt := time.Now()

	at := cancelledAt.Load()
	require.NotNil(t, at, "Done closed before the cancel")
	assert.Less(t, doneAt.Sub(*at), 150*time.Millisecond, "the cancel must end the settle wait")
	assert.Empty(t, dev.setEndpointCalls())
	assert.False(t, probed.Load())
	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].SourceSeen)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, context.Canceled)
}

// TestKeepsNewerEndpoint gives the device an endpoint of its own for the
// peer, which only an authenticated datagram can set: the takeover keeps it.
func TestKeepsNewerEndpoint(t *testing.T) {
	const source = "203.0.113.7:4000"
	dev := newFakeDevice()
	dev.held = "198.51.100.9:7000"
	pub := newKey(t)
	var probed atomic.Bool
	probe := func(context.Context, netip.AddrPort) error { probed.Store(true); return nil }
	dev.release(source)

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: pub, Endpoint: source, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probe)
	requireDone(t, tk, time.Second)

	assert.Equal(t, []wgdev.Key{pub}, dev.endpointQueries())
	assert.Empty(t, dev.setEndpointCalls(), "the device's own endpoint must not be overwritten")
	assert.True(t, probed.Load())
	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].Recovered)
	assert.NoError(t, res[0].Err)
}

func TestEndpointQueryErrorFallsBack(t *testing.T) {
	const source = "203.0.113.7:4000"
	dev := newFakeDevice()
	dev.queryErr = errors.New("device state unreadable")
	pub := newKey(t)
	dev.release(source)

	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: pub, Endpoint: source, ProbeAddr: probeAddr, Until: time.Now().Add(5 * time.Second)},
	}, probeOK)
	requireDone(t, tk, time.Second)

	assert.Equal(t, []setEndpointCall{{pub: pub, endpoint: source, seen: true}}, dev.setEndpointCalls())
	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].Recovered)
	assert.NoError(t, res[0].Err)
}

// Remove ends one peer's takeover while the others go on, and returns only
// once the takeover makes no more calls for that peer.
func TestRemoveEndsOnePeer(t *testing.T) {
	const removedEndpoint, keptEndpoint = "192.0.2.10:4000", "192.0.2.11:4000"
	removedAddr := netip.MustParseAddrPort("10.33.0.5:8080")
	keptAddr := netip.MustParseAddrPort("10.33.0.6:8080")
	dev := newFakeDevice()
	removed, kept := newKey(t), newKey(t)
	// Every probe hangs until its attempt ends, as through a tunnel whose
	// handshake never completes.
	var probing atomic.Int32 // probes of the removed peer that run
	probe := func(ctx context.Context, addr netip.AddrPort) error {
		if addr == removedAddr {
			probing.Add(1)
			defer probing.Add(-1)
		}
		<-ctx.Done()
		return errRefused
	}
	ctx := t.Context()

	dev.release(removedEndpoint)
	until := time.Now().Add(time.Minute)
	tk := takeover.Start(ctx, dev, []takeover.Peer{
		{PublicKey: removed, Endpoint: removedEndpoint, ProbeAddr: removedAddr, Until: until},
		{PublicKey: kept, Endpoint: keptEndpoint, ProbeAddr: keptAddr, Until: until},
	}, probe)
	require.Eventually(t, func() bool { return probing.Load() == 1 }, 2*time.Second, time.Millisecond,
		"the removed peer was never probed")

	tk.Remove(removed)
	assert.Zero(t, probing.Load(), "Remove returned while a probe of the peer still ran")
	calls := len(dev.setEndpointCalls())
	assert.Never(t, func() bool { return probing.Load() > 0 || len(dev.setEndpointCalls()) != calls },
		700*time.Millisecond, 10*time.Millisecond, "the takeover went on with the removed peer")
	res := tk.Results()
	require.Len(t, res, 2)
	assert.False(t, res[0].Recovered)
	assert.ErrorIs(t, res[0].Err, takeover.ErrRemoved)
	assert.NoError(t, res[1].Err, "the other peer's takeover ended too")
	select {
	case <-tk.Done():
		t.Fatal("Done closed while a peer's takeover still runs")
	default:
	}

	tk.Remove(kept)
	requireDone(t, tk, time.Second)
	assert.ErrorIs(t, tk.Results()[1].Err, takeover.ErrRemoved)
	// A peer that is not in the takeover, or whose takeover ended, changes nothing.
	tk.Remove(newKey(t))
	tk.Remove(removed)
	assert.ErrorIs(t, tk.Results()[0].Err, takeover.ErrRemoved)
}

// Remove leaves a recovered peer's result as it is.
func TestRemoveKeepsARecovery(t *testing.T) {
	const endpoint = "192.0.2.10:4000"
	dev := newFakeDevice()
	pub := newKey(t)
	dev.release(endpoint)
	tk := takeover.Start(context.Background(), dev, []takeover.Peer{
		{PublicKey: pub, Endpoint: endpoint, ProbeAddr: probeAddr, Until: time.Now().Add(time.Minute)},
	}, probeOK)
	requireDone(t, tk, time.Second)

	tk.Remove(pub)
	res := tk.Results()
	require.Len(t, res, 1)
	assert.True(t, res[0].Recovered)
	assert.NoError(t, res[0].Err)
}
