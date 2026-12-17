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

package hold_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

var errFake = errors.New("fake device error")

// resetCall is one ResetPeer call on a fakeDevice.
type resetCall struct {
	pub     wgdev.Key
	allowed netip.Prefix
}

// releaseCall is one OnRelease call.
type releaseCall struct {
	pub    wgdev.Key
	reason string
}

// pause holds one device call until resume is closed.
type pause struct {
	entered, resume chan struct{}
}

// newPause returns a pause and its resume, which is safe to call more than
// once. The test's cleanup resumes it too.
func newPause(t *testing.T) (*pause, func()) {
	p := &pause{entered: make(chan struct{}), resume: make(chan struct{})}
	var once sync.Once
	resume := func() { once.Do(func() { close(p.resume) }) }
	t.Cleanup(resume)
	return p, resume
}

// hold closes entered and waits until the pause is resumed.
func (p *pause) hold() {
	close(p.entered)
	<-p.resume
}

// fakeDevice is a device whose peer statistics the test sets. ResetPeer
// zeroes a peer's endpoint, handshake time and counters, as the reset of a
// real device does.
type fakeDevice struct {
	mu         sync.Mutex
	peers      []wgdev.PeerStats
	readErr    error // returned by the next Peers call
	resetFails int   // the number of ResetPeer calls that fail from now on
	resets     []resetCall
	readPause  *pause // holds the next Peers call
	resetPause *pause // holds the next ResetPeer call
}

// Peers takes its snapshot when called, as IpcGet does, and returns it after
// a pause.
func (f *fakeDevice) Peers() ([]wgdev.PeerStats, error) {
	f.mu.Lock()
	out, err, p := slices.Clone(f.peers), f.readErr, f.readPause
	f.readErr, f.readPause = nil, nil
	f.mu.Unlock()
	if p != nil {
		p.hold()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ResetPeer resets the peer after a pause, as IpcSet does once the peer's
// routines have stopped.
func (f *fakeDevice) ResetPeer(pub wgdev.Key, allowed netip.Prefix) error {
	f.mu.Lock()
	p := f.resetPause
	f.resetPause = nil
	f.mu.Unlock()
	if p != nil {
		p.hold()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resets = append(f.resets, resetCall{pub, allowed})
	if f.resetFails > 0 {
		f.resetFails--
		return errFake
	}
	if i := f.index(pub); i >= 0 {
		f.peers[i] = wgdev.PeerStats{PublicKey: pub}
	}
	return nil
}

func (f *fakeDevice) index(pub wgdev.Key) int {
	return slices.IndexFunc(f.peers, func(p wgdev.PeerStats) bool { return p.PublicKey == pub })
}

// update changes the statistics of a peer the device has.
func (f *fakeDevice) update(pub wgdev.Key, change func(*wgdev.PeerStats)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.peers[f.index(pub)])
}

func (f *fakeDevice) remove(pub wgdev.Key) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.peers = slices.Delete(f.peers, f.index(pub), f.index(pub)+1)
}

func (f *fakeDevice) add(p wgdev.PeerStats) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.peers = append(f.peers, p)
}

func (f *fakeDevice) failNextRead() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readErr = errFake
}

func (f *fakeDevice) failResets(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resetFails = n
}

// pauseNextRead holds the next Peers call. entered is closed once the call
// has taken its snapshot; resume lets it return, and is safe to call more
// than once. The test's cleanup resumes it too.
func (f *fakeDevice) pauseNextRead(t *testing.T) (entered <-chan struct{}, resume func()) {
	p, resume := newPause(t)
	f.mu.Lock()
	f.readPause = p
	f.mu.Unlock()
	return p.entered, resume
}

// pauseNextReset holds the next ResetPeer call before it resets the peer, as
// pauseNextRead does for Peers.
func (f *fakeDevice) pauseNextReset(t *testing.T) (entered <-chan struct{}, resume func()) {
	p, resume := newPause(t)
	f.mu.Lock()
	f.resetPause = p
	f.mu.Unlock()
	return p.entered, resume
}

func (f *fakeDevice) resetCalls() []resetCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.resets)
}

// fakeClock is the tracker's Now.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fixture is a tracker with the default options over a fake device and a
// fake clock, logging JSON into logs. Peer i has the tunnel address
// 10.33.0.(5+i) and starts with a handshake at the start time and zero
// counters.
type fixture struct {
	t     *testing.T
	dev   *fakeDevice
	clock *fakeClock
	keys  []wgdev.Key
	tr    *hold.Tracker

	mu       sync.Mutex
	releases []releaseCall
	logs     bytes.Buffer
}

func newFixture(t *testing.T, peers int) *fixture {
	t.Helper()
	f := &fixture{
		t:     t,
		dev:   &fakeDevice{},
		clock: &fakeClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)},
	}
	listed := make([]hold.Peer, 0, peers)
	for i := range peers {
		pub := newKey(t)
		f.keys = append(f.keys, pub)
		f.dev.add(wgdev.PeerStats{PublicKey: pub, LastHandshake: f.clock.Now()})
		listed = append(listed, hold.Peer{PublicKey: pub, Allowed: prefix(i)})
	}
	f.tr = hold.New(listed, hold.Options{
		Now: f.clock.Now,
		OnRelease: func(pub wgdev.Key, reason string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.releases = append(f.releases, releaseCall{pub, reason})
		},
		Logger: slog.New(slog.NewJSONHandler(lockedWriter{f}, nil)),
	})
	return f
}

// lockedWriter writes into the fixture's logs under its lock.
type lockedWriter struct{ f *fixture }

func (w lockedWriter) Write(p []byte) (int, error) {
	w.f.mu.Lock()
	defer w.f.mu.Unlock()
	return w.f.logs.Write(p)
}

// logRecords returns the log records with message msg.
func (f *fixture) logRecords(msg string) []map[string]any {
	f.t.Helper()
	f.mu.Lock()
	text := f.logs.String()
	f.mu.Unlock()
	var out []map[string]any
	for line := range strings.Lines(text) {
		var rec map[string]any
		require.NoError(f.t, json.Unmarshal([]byte(line), &rec), "log line %q", line)
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

func newKey(t *testing.T) wgdev.Key {
	t.Helper()
	k, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return k.PublicKey()
}

// prefix is the tunnel address of peer i.
func prefix(i int) netip.Prefix {
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 33, 0, byte(5 + i)}), 32)
}

// poll advances the clock by 1 s and polls.
func (f *fixture) poll() {
	f.t.Helper()
	f.clock.Advance(time.Second)
	require.NoError(f.t, f.tr.Poll(f.dev))
}

// addRx adds n bytes to the rx counter of peer i.
func (f *fixture) addRx(i int, n uint64) {
	f.dev.update(f.keys[i], func(p *wgdev.PeerStats) { p.RxBytes += n })
}

func (f *fixture) setHandshake(i int, at time.Time) {
	f.dev.update(f.keys[i], func(p *wgdev.PeerStats) { p.LastHandshake = at })
}

func (f *fixture) released() []releaseCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.releases)
}

// letGo polls until the tracker resets peer i, at most 46 times.
func (f *fixture) letGo(i int) {
	f.t.Helper()
	before := len(f.dev.resetCalls())
	for range 46 {
		f.poll()
		if calls := f.dev.resetCalls(); len(calls) > before {
			require.Equal(f.t, f.keys[i], calls[len(calls)-1].pub)
			return
		}
	}
	f.t.Fatalf("peer %d not let go after 46 polls", i)
}

func TestHeldOnFirstAuthenticatedPacket(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]

	f.poll()
	assert.False(t, f.tr.Held(pub), "rx 0")
	assert.False(t, f.tr.CanSend(pub), "rx 0")

	f.addRx(0, 148)
	f.poll()
	assert.True(t, f.tr.Held(pub), "rx 148")
	assert.False(t, f.tr.CanSend(pub), "rx 148: a handshake initiation is no transport data")

	f.addRx(0, 32)
	f.poll()
	assert.True(t, f.tr.Held(pub), "rx 180")
	assert.True(t, f.tr.CanSend(pub), "rx 180")
}

func TestSnapshotDisplayFields(t *testing.T) {
	f := newFixture(t, 1)
	handshake := f.clock.Now()
	f.dev.update(f.keys[0], func(p *wgdev.PeerStats) { p.Endpoint = "192.0.2.7:51820" })

	f.addRx(0, 148)
	f.poll()
	polled := f.clock.Now()
	s := f.tr.Snapshot()[0]
	assert.Equal(t, polled, s.LastReceive, "rx 148")
	assert.True(t, s.LastTransport.IsZero(), "rx 148: a handshake initiation is no transport data")
	assert.Equal(t, "192.0.2.7:51820", s.Endpoint)
	assert.Equal(t, handshake, s.LastHandshake)

	f.addRx(0, 32)
	f.poll()
	polled = f.clock.Now()
	s = f.tr.Snapshot()[0]
	assert.Equal(t, polled, s.LastReceive, "rx 180")
	assert.Equal(t, polled, s.LastTransport, "rx 180")
}

func TestLetGoAfterIdle(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.addRx(0, 180)
	f.poll()

	for i := 1; i <= 45; i++ {
		f.poll()
		require.True(t, f.tr.Held(pub), "poll %d after the last growth", i)
	}
	require.Empty(t, f.dev.resetCalls())
	require.Empty(t, f.released())

	f.poll()
	assert.Equal(t, []resetCall{{pub, netip.MustParsePrefix("10.33.0.5/32")}}, f.dev.resetCalls())
	assert.Equal(t, []releaseCall{{pub, "idle"}}, f.released())
	assert.False(t, f.tr.Held(pub))
	snap := f.tr.Snapshot()
	assert.Equal(t, uint64(1), snap[0].Released["idle"])

	snap[0].Released["idle"] = 99
	assert.Equal(t, uint64(1), f.tr.Snapshot()[0].Released["idle"], "Snapshot shares its map with the tracker")
}

func TestInitiationsHoldButDoNotAllowSending(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.addRx(0, 180)
	f.poll()

	for i := 1; i <= 100; i++ {
		if i%5 == 0 {
			f.addRx(0, 148)
		}
		f.poll()
		require.True(t, f.tr.Held(pub), "poll %d", i)
		require.Equal(t, i <= 45, f.tr.CanSend(pub), "CanSend at poll %d", i)
	}
	assert.Empty(t, f.dev.resetCalls())
}

func TestKeepalivesAllowSending(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.addRx(0, 180)
	f.poll()
	require.True(t, f.tr.CanSend(pub))

	for i := 1; i <= 120; i++ {
		if i%15 == 0 {
			f.addRx(0, 32)
		}
		if i%100 == 0 {
			f.setHandshake(0, f.clock.Now())
		}
		f.poll()
		require.True(t, f.tr.CanSend(pub), "poll %d", i)
	}
}

func TestResponseCountsAsTransport(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.poll()
	require.False(t, f.tr.Held(pub))

	f.addRx(0, 92)
	f.poll()

	assert.True(t, f.tr.Held(pub))
	assert.True(t, f.tr.CanSend(pub))
}

func TestOldHandshakeBlocksSending(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.setHandshake(0, f.clock.Now().Add(-170*time.Second))
	f.addRx(0, 180)
	f.poll()
	require.True(t, f.tr.CanSend(pub), "transport data now, handshake 171 s ago")

	for i := 1; i <= 10; i++ {
		f.poll()
		age := 171 + i
		require.Equal(t, age < 180, f.tr.CanSend(pub), "transport data %d s ago, handshake %d s ago", i, age)
	}

	// Transport data 10 s ago, handshake 181 s ago.
	assert.True(t, f.tr.Held(pub))
	assert.False(t, f.tr.CanSend(pub))
}

func TestPauseDoesNotLetGo(t *testing.T) {
	f := newFixture(t, 3)
	for range 10 {
		for i := range f.keys {
			f.addRx(i, 180)
		}
		f.poll()
	}

	f.clock.Advance(120 * time.Second)
	require.NoError(t, f.tr.Poll(f.dev)) // poll 11

	require.Empty(t, f.dev.resetCalls(), "poll 11, after the jump")
	for i, pub := range f.keys {
		require.True(t, f.tr.Held(pub), "peer %d at poll 11", i)
	}
	for poll := 12; poll <= 53; poll++ {
		f.poll()
		require.Empty(t, f.dev.resetCalls(), "poll %d", poll)
	}
	f.poll() // poll 54

	assert.Len(t, f.dev.resetCalls(), 3)
	for i, s := range f.tr.Snapshot() {
		assert.Equal(t, f.keys[i], s.PublicKey, "Snapshot is in the order of the peers given to New")
		assert.False(t, s.Held, "peer %d at poll 54", i)
	}
}

func TestFailedReadBlocksSending(t *testing.T) {
	f := newFixture(t, 2)
	busy, idle := f.keys[0], f.keys[1]
	f.addRx(0, 180)
	f.addRx(1, 180)
	f.poll()
	for range 45 {
		f.addRx(0, 32)
		f.poll()
	}
	require.True(t, f.tr.CanSend(busy))
	require.True(t, f.tr.CanSend(idle), "transport data 45 s ago")

	// The idle peer would be let go at this poll.
	f.dev.failNextRead()
	f.clock.Advance(time.Second)
	require.ErrorIs(t, f.tr.Poll(f.dev), errFake)

	assert.False(t, f.tr.CanSend(busy))
	assert.False(t, f.tr.CanSend(idle))
	assert.True(t, f.tr.Held(busy))
	assert.True(t, f.tr.Held(idle))
	assert.Empty(t, f.dev.resetCalls())
	for _, s := range f.tr.Snapshot() {
		assert.False(t, s.CanSend, "Snapshot of %s", s.PublicKey)
	}

	f.addRx(0, 32)
	f.poll()

	assert.True(t, f.tr.CanSend(busy))
	assert.Equal(t, []resetCall{{idle, prefix(1)}}, f.dev.resetCalls(),
		"the idle peer is let go at the next good poll")
}

func TestFailedResetIsRetried(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.addRx(0, 180)
	f.poll()
	for range 45 {
		f.poll()
	}

	f.dev.failResets(1)
	f.clock.Advance(time.Second)
	require.ErrorIs(t, f.tr.Poll(f.dev), errFake) // poll 46

	assert.Len(t, f.dev.resetCalls(), 1)
	assert.True(t, f.tr.Held(pub), "poll 46")
	assert.Empty(t, f.released(), "poll 46")

	f.poll() // poll 47

	assert.Len(t, f.dev.resetCalls(), 2)
	assert.False(t, f.tr.Held(pub), "poll 47")
	assert.Equal(t, []releaseCall{{pub, "idle"}}, f.released())
	assert.Equal(t, uint64(1), f.tr.Snapshot()[0].Released["idle"])
}

func TestCountersSurviveReset(t *testing.T) {
	f := newFixture(t, 1)
	f.dev.update(f.keys[0], func(p *wgdev.PeerStats) { p.RxBytes, p.TxBytes = 500, 400 })
	f.poll()
	f.letGo(0)

	f.dev.update(f.keys[0], func(p *wgdev.PeerStats) { p.RxBytes, p.TxBytes = 200, 50 })
	f.poll()

	s := f.tr.Snapshot()[0]
	assert.Equal(t, uint64(700), s.RxBytes)
	assert.Equal(t, uint64(450), s.TxBytes)
}

func TestCounterBelowBaselineCountsAsAReset(t *testing.T) {
	f := newFixture(t, 1)
	f.addRx(0, 500)
	f.poll()

	// The device's counter started from 0 again without the tracker's reset.
	f.dev.update(f.keys[0], func(p *wgdev.PeerStats) { p.RxBytes = 100 })
	f.poll()

	assert.Equal(t, uint64(600), f.tr.Snapshot()[0].RxBytes)
	assert.Empty(t, f.dev.resetCalls())
}

// endpointChanges polls once per entry of seq with the device reporting that
// endpoint, and with an authenticated packet unless the endpoint is empty.
// The entry "reset" lets the peer go instead. It returns the endpoint changes
// the tracker counted.
func endpointChanges(t *testing.T, seq ...string) uint64 {
	t.Helper()
	f := newFixture(t, 1)
	for _, ep := range seq {
		if ep == "reset" {
			f.letGo(0)
			require.Empty(t, f.tr.Snapshot()[0].Endpoint, "the reset took the endpoint")
			continue
		}
		f.dev.update(f.keys[0], func(p *wgdev.PeerStats) {
			p.Endpoint = ep
			if ep != "" {
				p.RxBytes += 32
			}
		})
		f.poll()
	}
	return f.tr.Snapshot()[0].EndpointChanges
}

func TestEndpointChanges(t *testing.T) {
	const a, b, c = "198.51.100.5:4000", "198.51.100.6:4000", "198.51.100.7:4000"

	assert.Equal(t, uint64(2), endpointChanges(t, "", a, a, b, "reset", "", b, c))
}

func TestEndpointChangeAcrossAResetCounts(t *testing.T) {
	const a, b = "198.51.100.5:4000", "198.51.100.6:4000"

	assert.Equal(t, uint64(1), endpointChanges(t, "", a, "reset", "", b),
		"a peer that comes back from another endpoint roamed")
}

func TestResetIfNotHeld(t *testing.T) {
	f := newFixture(t, 2)
	idle, held := f.keys[0], f.keys[1]
	// Two handshake initiations of this pod that got no answer.
	f.dev.update(idle, func(p *wgdev.PeerStats) { p.TxBytes = 296 })
	f.addRx(1, 180)
	f.poll()
	require.False(t, f.tr.Held(idle))
	require.True(t, f.tr.Held(held))

	f.dev.failResets(1)
	did, err := f.tr.ResetIfNotHeld(f.dev, idle)
	require.ErrorIs(t, err, errFake)
	assert.False(t, did, "the reset failed")

	did, err = f.tr.ResetIfNotHeld(f.dev, idle)
	require.NoError(t, err)
	assert.True(t, did, "not held")
	assert.Equal(t, []resetCall{{idle, prefix(0)}, {idle, prefix(0)}}, f.dev.resetCalls())

	did, err = f.tr.ResetIfNotHeld(f.dev, held)
	require.NoError(t, err)
	assert.False(t, did, "held")
	assert.Len(t, f.dev.resetCalls(), 2, "the held peer was reset")

	_, err = f.tr.ResetIfNotHeld(f.dev, newKey(t))
	assert.Error(t, err, "a peer the tracker does not know")
	assert.Len(t, f.dev.resetCalls(), 2)

	assert.Empty(t, f.released(), "a peer that was not held is not released")
	assert.Empty(t, f.tr.Snapshot()[0].Released)

	// The reset took the baseline back to 0: all 444 bytes are new.
	f.dev.update(idle, func(p *wgdev.PeerStats) { p.TxBytes = 444 })
	f.poll()
	assert.Equal(t, uint64(296+444), f.tr.Snapshot()[0].TxBytes)
}

func TestUnknownAndMissingPeers(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	stranger := newKey(t)
	f.dev.add(wgdev.PeerStats{PublicKey: stranger, RxBytes: 180, LastHandshake: f.clock.Now()})
	f.addRx(0, 180)
	f.poll()

	assert.False(t, f.tr.Held(stranger), "a peer the tracker was not given")
	assert.Len(t, f.tr.Snapshot(), 1)

	// A peer missing from the device keeps its state and ages as if it sent nothing.
	f.dev.remove(pub)
	for i := 1; i <= 45; i++ {
		f.poll()
		require.True(t, f.tr.Held(pub), "poll %d without the peer", i)
	}
	assert.Equal(t, uint64(180), f.tr.Snapshot()[0].RxBytes)
	f.poll()
	assert.Equal(t, []resetCall{{pub, prefix(0)}}, f.dev.resetCalls())
}

// TestQueriesDoNotWaitForTheDevice stops the tracker in each of its device
// calls; the queries must answer meanwhile. The bind's gate calls MayInitiate
// on wireguard-go's send path, and a reset waits in IpcSet until the peer's
// routines have stopped: a query that waited for the reset would deadlock.
func TestQueriesDoNotWaitForTheDevice(t *testing.T) {
	type stopped struct {
		entered <-chan struct{}
		resume  func()
		call    func() error // the tracker call that stops in the device
	}
	for _, tc := range []struct {
		name string
		stop func(f *fixture) stopped
	}{
		{"read", func(f *fixture) stopped {
			entered, resume := f.dev.pauseNextRead(f.t)
			return stopped{entered, resume, func() error { return f.tr.Poll(f.dev) }}
		}},
		{"reset of an idle peer", func(f *fixture) stopped {
			for range 45 {
				f.poll()
			}
			f.clock.Advance(time.Second) // the next poll lets go of peer 0
			entered, resume := f.dev.pauseNextReset(f.t)
			return stopped{entered, resume, func() error { return f.tr.Poll(f.dev) }}
		}},
		{"reset of a peer not held", func(f *fixture) stopped {
			entered, resume := f.dev.pauseNextReset(f.t)
			return stopped{entered, resume, func() error {
				_, err := f.tr.ResetIfNotHeld(f.dev, f.keys[1])
				return err
			}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 2)
			pub := f.keys[0]
			f.sendFrom(0, epE, 180)
			f.poll()
			s := tc.stop(f)
			called := make(chan error, 1)
			go func() { called <- s.call() }()
			select {
			case <-s.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the tracker made no device call")
			}

			answered := make(chan struct{})
			go func() {
				f.tr.Held(pub)
				f.tr.CanSend(pub)
				f.tr.MayInitiate(epE)
				f.tr.Snapshot()
				f.tr.ExpectTakeover(pub, epF, f.clock.Now().Add(time.Minute))
				close(answered)
			}()

			require.Eventually(t, func() bool {
				select {
				case <-answered:
					return true
				default:
					return false
				}
			}, time.Second, 10*time.Millisecond, "a query waited for the device call")
			s.resume()
			require.NoError(t, <-called)
		})
	}
}

func TestResetIfNotHeldWaitsForAPoll(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.poll()
	require.False(t, f.tr.Held(pub))
	f.addRx(0, 148)
	entered, resume := f.dev.pauseNextRead(t)
	polled := make(chan error, 1)
	go func() { polled <- f.tr.Poll(f.dev) }()
	<-entered

	type result struct {
		did bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		did, err := f.tr.ResetIfNotHeld(f.dev, pub)
		done <- result{did, err}
	}()

	// A reset now would come after the read and before the update, which
	// would then hold the peer on counters the reset has zeroed.
	require.Never(t, func() bool { return len(f.dev.resetCalls()) > 0 },
		200*time.Millisecond, 10*time.Millisecond, "the reset ran during a poll")
	resume()
	require.NoError(t, <-polled)
	r := <-done
	require.NoError(t, r.err)
	assert.False(t, r.did, "the poll held the peer first")
	assert.Empty(t, f.dev.resetCalls())
	assert.True(t, f.tr.Held(pub))
}

func TestReleaseAllCountsHeldPeers(t *testing.T) {
	f := newFixture(t, 3)
	for i := range 2 {
		f.dev.update(f.keys[i], func(p *wgdev.PeerStats) { p.Endpoint = fmt.Sprintf("192.0.2.%d:4000", 10+i) })
		f.addRx(i, 180)
	}
	f.poll()
	before := f.tr.Snapshot()
	require.True(t, before[0].Held && before[1].Held && !before[2].Held, "peers 0 and 1 held, 2 not")

	f.tr.ReleaseAll(hold.ReasonShutdown)

	after := f.tr.Snapshot()
	for i, want := range []uint64{1, 1, 0} {
		assert.Equal(t, want, after[i].Released[hold.ReasonShutdown], "peer %d", i)
	}
	assert.Empty(t, f.dev.resetCalls(), "ReleaseAll reset a peer")
	assert.Empty(t, f.released(), "ReleaseAll called OnRelease")
	// The last address-state save of the drain follows and must still list
	// the held peers with their endpoints.
	for i := range after {
		after[i].Released = before[i].Released
	}
	assert.Equal(t, before, after, "ReleaseAll changed more than the release counts")

	logged := f.logRecords("let go of peer")
	require.Len(t, logged, 2)
	for i, rec := range logged {
		assert.Equal(t, f.keys[i].String(), rec["peer"])
		assert.Equal(t, hold.ReasonShutdown, rec["reason"])
	}
}

// keysOf returns the public keys of states, in their order.
func keysOf(states []hold.State) []wgdev.Key {
	keys := make([]wgdev.Key, 0, len(states))
	for _, s := range states {
		keys = append(keys, s.PublicKey)
	}
	return keys
}

// SetPeers lets go of a removed held peer at once: before SetPeers returns
// it logs one release with reason removed and calls OnRelease, and from then
// on the pod may not send to the peer and no initiation leaves for its
// endpoint. A removed peer that was not held is forgotten without a release.
// An added peer turns held once its remote sends.
func TestSetPeersAddsAndRemoves(t *testing.T) {
	f := newFixture(t, 3)
	gone, stays, quiet := f.keys[0], f.keys[1], f.keys[2]
	f.sendFrom(0, epE, 180)
	f.sendFrom(1, epF, 180)
	f.poll()
	require.True(t, f.tr.CanSend(gone))
	require.True(t, f.tr.MayInitiate(epE))
	require.False(t, f.tr.Held(quiet))

	added := newKey(t)
	f.dev.add(wgdev.PeerStats{PublicKey: added, LastHandshake: f.clock.Now()})
	f.tr.SetPeers([]hold.Peer{{PublicKey: stays, Allowed: prefix(1)}, {PublicKey: added, Allowed: prefix(3)}})

	assert.Equal(t, []releaseCall{{gone, hold.ReasonRemoved}}, f.released(), "OnRelease")
	logged := f.logRecords("let go of peer")
	require.Len(t, logged, 1)
	assert.Equal(t, gone.String(), logged[0]["peer"])
	assert.Equal(t, hold.ReasonRemoved, logged[0]["reason"])
	assert.False(t, f.tr.Held(gone))
	assert.False(t, f.tr.CanSend(gone))
	assert.False(t, f.tr.MayInitiate(epE))
	assert.Equal(t, []wgdev.Key{stays, added}, keysOf(f.tr.Snapshot()), "the removed peers are forgotten")
	assert.Empty(t, f.dev.resetCalls(), "SetPeers leaves the device to its caller")

	// The device lists the removed peer until its caller removes it there;
	// the tracker ignores it.
	f.sendFrom(0, epE, 32)
	f.poll()
	assert.False(t, f.tr.Held(gone))
	assert.False(t, f.tr.MayInitiate(epE))
	_, err := f.tr.ResetIfNotHeld(f.dev, gone)
	assert.Error(t, err, "a removed peer is still tracked")

	assert.False(t, f.tr.Held(added))
	f.dev.update(added, func(p *wgdev.PeerStats) {
		p.Endpoint = epG.String()
		p.RxBytes += 180
	})
	f.poll()
	assert.True(t, f.tr.Held(added))
	assert.True(t, f.tr.CanSend(added))
	assert.True(t, f.tr.MayInitiate(epG))
	assert.Len(t, f.released(), 1)
}

// A held peer that stays keeps its whole state: it stays held, the pod may
// still send to it, and it ages from its last packet as before.
func TestSetPeersKeepsStayingPeers(t *testing.T) {
	f := newFixture(t, 2)
	stays := f.keys[1]
	f.sendFrom(1, epF, 180)
	f.poll()
	before := f.tr.Snapshot()[1]
	require.True(t, before.Held)

	f.tr.SetPeers([]hold.Peer{{PublicKey: stays, Allowed: prefix(1)}})

	after := f.tr.Snapshot()
	require.Len(t, after, 1)
	assert.Equal(t, before, after[0])
	assert.True(t, f.tr.CanSend(stays))
	assert.True(t, f.tr.MayInitiate(epF))
	assert.Empty(t, f.released())

	for i := 1; i <= 45; i++ {
		f.poll()
		require.True(t, f.tr.Held(stays), "poll %d after its last packet", i)
	}
	f.poll()
	assert.False(t, f.tr.Held(stays), "the idle time started again")
	assert.Equal(t, []releaseCall{{stays, hold.ReasonIdle}}, f.released())
}

// A listed key with another address counts as removed and new: the device
// must remove the peer and add it with the new address, which drops its
// session, so none of its state carries over. Until the device did, a poll
// still reads the old counters, which must not hold the peer again.
func TestSetPeersTreatsANewAddressAsANewPeer(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.sendFrom(0, epE, 180)
	f.poll()

	moved := netip.MustParsePrefix("10.33.0.9/32")
	f.tr.SetPeers([]hold.Peer{{PublicKey: pub, Allowed: moved}})

	assert.Equal(t, []releaseCall{{pub, hold.ReasonRemoved}}, f.released())
	s := f.tr.Snapshot()
	require.Len(t, s, 1)
	assert.False(t, s[0].Held)
	assert.False(t, s[0].CanSend)
	assert.Zero(t, s[0].RxBytes)
	assert.Empty(t, s[0].Released)
	assert.False(t, f.tr.MayInitiate(epE))

	f.poll() // the device still has the old peer with its counters
	s = f.tr.Snapshot()
	assert.False(t, s[0].Held, "the old session's bytes held the peer again")
	assert.False(t, s[0].CanSend)
	assert.Zero(t, s[0].RxBytes, "the old session's bytes counted again")
	assert.False(t, f.tr.MayInitiate(epE))

	did, err := f.tr.ResetIfNotHeld(f.dev, pub)
	require.NoError(t, err)
	assert.True(t, did)
	assert.Equal(t, []resetCall{{pub, moved}}, f.dev.resetCalls(), "a reset adds the peer with its new address")
}

// Once the device removed the moved peer and added it again, its counters
// start below the base the tracker kept, and every byte after that counts.
func TestSetPeersCountsANewAddressFromTheDevicesReAdd(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.sendFrom(0, epE, 180)
	f.poll()
	f.tr.SetPeers([]hold.Peer{{PublicKey: pub, Allowed: netip.MustParsePrefix("10.33.0.9/32")}})
	f.poll()

	f.dev.remove(pub)
	f.dev.add(wgdev.PeerStats{PublicKey: pub})
	f.poll()
	require.False(t, f.tr.Held(pub), "after the device's re-add")

	f.dev.update(pub, func(p *wgdev.PeerStats) {
		p.Endpoint = epF.String()
		p.RxBytes = 92 + 32
		p.LastHandshake = f.clock.Now()
	})
	f.poll()
	s := f.tr.Snapshot()[0]
	assert.True(t, s.Held)
	assert.True(t, s.CanSend)
	assert.Equal(t, uint64(92+32), s.RxBytes, "the bytes after the re-add")
	assert.True(t, f.tr.MayInitiate(epF))
}

// A key removed and listed again, with the device removing and adding the
// peer in between, starts not held and turns held only on new traffic.
func TestSetPeersRelistsAPeerTheDeviceAddedAgain(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.sendFrom(0, epE, 180)
	f.poll()

	f.tr.SetPeers(nil)
	f.dev.remove(pub)
	f.dev.add(wgdev.PeerStats{PublicKey: pub, LastHandshake: f.clock.Now()})
	f.tr.SetPeers([]hold.Peer{{PublicKey: pub, Allowed: prefix(0)}})
	f.poll()
	s := f.tr.Snapshot()
	require.Len(t, s, 1)
	assert.False(t, s[0].Held)
	assert.False(t, s[0].CanSend)
	assert.Zero(t, s[0].RxBytes)
	assert.Empty(t, s[0].Released)
	assert.Equal(t, []releaseCall{{pub, hold.ReasonRemoved}}, f.released())

	f.sendFrom(0, epF, 180)
	f.poll()
	assert.True(t, f.tr.Held(pub))
	assert.True(t, f.tr.CanSend(pub))
	assert.Equal(t, uint64(180), f.tr.Snapshot()[0].RxBytes)
}

// SetPeers waits for a running poll. Otherwise a poll that read the device
// before SetPeers removed an idle peer would reset the peer afterwards,
// which adds it to the device again, and release it a second time.
func TestSetPeersWaitsForAPoll(t *testing.T) {
	f := newFixture(t, 1)
	pub := f.keys[0]
	f.addRx(0, 180)
	f.poll()
	for range 45 {
		f.poll()
	}
	f.clock.Advance(time.Second) // the next poll lets go of the peer
	entered, resume := f.dev.pauseNextReset(t)
	polled := make(chan error, 1)
	go func() { polled <- f.tr.Poll(f.dev) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the poll did not reset the idle peer")
	}

	set := make(chan struct{})
	go func() {
		f.tr.SetPeers(nil)
		close(set)
	}()
	require.Never(t, func() bool {
		select {
		case <-set:
			return true
		default:
			return false
		}
	}, 200*time.Millisecond, 10*time.Millisecond, "SetPeers ran during the poll's reset")
	resume()
	require.NoError(t, <-polled)
	<-set
	assert.Equal(t, []releaseCall{{pub, hold.ReasonIdle}}, f.released(), "released once, for idleness")
	assert.Len(t, f.dev.resetCalls(), 1)
	assert.Empty(t, f.tr.Snapshot())
}
