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

package probe_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/netstack"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

func key(t *testing.T) wgdev.Key {
	t.Helper()
	k, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return k.PublicKey()
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)} }

type holder struct {
	mu      sync.Mutex
	held    map[wgdev.Key]bool
	cantSnd map[wgdev.Key]bool
}

func newHolder(held ...wgdev.Key) *holder {
	h := &holder{held: map[wgdev.Key]bool{}, cantSnd: map[wgdev.Key]bool{}}
	for _, k := range held {
		h.held[k] = true
	}
	return h
}

func (h *holder) Held(k wgdev.Key) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[k]
}

func (h *holder) CanSend(k wgdev.Key) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[k] && !h.cantSnd[k]
}

func (h *holder) set(k wgdev.Key, held, canSend bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held[k] = held
	h.cantSnd[k] = !canSend
}

// dialer answers every dial with the result of its fn and records the targets.
type dialer struct {
	mu    sync.Mutex
	fn    func(ctx context.Context, addr netip.AddrPort) error
	dials []netip.AddrPort
}

func (d *dialer) DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	d.mu.Lock()
	d.dials = append(d.dials, addr)
	fn := d.fn
	d.mu.Unlock()
	if err := fn(ctx, addr); err != nil {
		return nil, err
	}
	c, _ := net.Pipe()
	return c, nil
}

func (d *dialer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.dials)
}

func (d *dialer) dialed() []netip.AddrPort {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.dials)
}

// countTo returns the number of dials to addr.
func (d *dialer) countTo(addr netip.AddrPort) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, a := range d.dials {
		if a == addr {
			n++
		}
	}
	return n
}

func (d *dialer) set(fn func(ctx context.Context, addr netip.AddrPort) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fn = fn
}

func result(err error) func(context.Context, netip.AddrPort) error {
	return func(context.Context, netip.AddrPort) error { return err }
}

func oneSite(peers ...wgdev.Key) sites.Config {
	s := sites.Site{
		Name: "acme", ServiceName: "acme",
		Ports: []sites.Port{{Name: "http", GatewayPort: 20001, TargetPort: 8080}},
	}
	for i, k := range peers {
		s.Peers = append(s.Peers, sites.Peer{PublicKey: k, Address: netip.MustParseAddr(fmt.Sprintf("10.33.0.%d", 5+i))})
	}
	return sites.Config{Sites: []sites.Site{s}}
}

// tick ticks p and waits until every probe the tick started has its result.
// The clock must have moved since the last result, so that only the results
// of this tick carry its time or a later one. It returns the number of
// probes the tick started.
func tick(t *testing.T, p *probe.Prober, clk *clock) int {
	t.Helper()
	at := clk.Now()
	n := p.Tick(context.Background())
	if n == 0 {
		return 0
	}
	require.Eventually(t, func() bool {
		ended := 0
		for _, r := range p.Snapshot() {
			if !r.LastAt.Before(at) {
				ended++
			}
		}
		return ended == n
	}, 5*time.Second, time.Millisecond, "the probes of the tick did not end")
	return n
}

// httpResult returns the probe result of the port http at the peer.
func httpResult(p *probe.Prober, pub wgdev.Key) probe.Result {
	for _, r := range p.Snapshot() {
		if r.Peer == pub && r.Port == "http" {
			return r
		}
	}
	return probe.Result{}
}

func TestHeldPeerProbedAtOnce(t *testing.T) {
	a := key(t)
	h := newHolder()
	d := &dialer{fn: result(nil)}
	clk := newClock()
	p := probe.New(oneSite(a), d, h, probe.Options{Now: clk.Now})

	require.Zero(t, tick(t, p, clk))
	require.Zero(t, d.count())

	h.set(a, true, true)
	require.Equal(t, 1, tick(t, p, clk))
	require.Equal(t, []netip.AddrPort{netip.MustParseAddrPort("10.33.0.5:8080")}, d.dialed())
	assert.True(t, p.Passing(a, "http"))
}

// After its first probe an entry is probed again within one interval, after
// an offset of its own, and from then on every interval.
func TestLaterProbesFollowTheInterval(t *testing.T) {
	a := key(t)
	d := &dialer{fn: result(nil)}
	clk := newClock()
	p := probe.New(oneSite(a), d, newHolder(a), probe.Options{Now: clk.Now})
	require.Equal(t, 1, tick(t, p, clk))

	second := 0
	for s := 1; s <= 5 && second == 0; s++ {
		clk.Advance(time.Second)
		if tick(t, p, clk) == 1 {
			second = s
		}
	}
	require.NotZero(t, second, "no second probe within the interval of 5 s")

	for s := 1; s <= 10; s++ {
		clk.Advance(time.Second)
		want := 0
		if s%5 == 0 {
			want = 1
		}
		require.Equal(t, want, tick(t, p, clk), "%d s after the second probe", s)
	}
	assert.Equal(t, 4, d.count())
}

func TestPassingAndThreshold(t *testing.T) {
	a := key(t)
	d := &dialer{}
	clk := newClock()
	p := probe.New(oneSite(a), d, newHolder(a), probe.Options{Now: clk.Now})
	steps := []struct {
		err     error
		passing bool
	}{
		{errors.New("x"), false},
		{errors.New("x"), false},
		{nil, true},
		{errors.New("x"), true},
		{errors.New("x"), false},
	}
	for i, s := range steps {
		d.set(result(s.err))
		tick(t, p, clk)
		assert.Equal(t, s.passing, p.Passing(a, "http"), "step %d", i)
		clk.Advance(5 * time.Second)
	}
}

func TestNoSession(t *testing.T) {
	a := key(t)
	h := newHolder(a)
	h.set(a, true, false)
	d := &dialer{fn: result(nil)}
	clk := newClock()
	p := probe.New(oneSite(a), d, h, probe.Options{Now: clk.Now})
	for i := 1; i <= 3; i++ {
		tick(t, p, clk)
		clk.Advance(5 * time.Second)
		snap := p.Snapshot()
		require.Len(t, snap, 1)
		assert.Equal(t, uint64(i), snap[0].Failures[probe.ReasonNoSession])
		assert.Equal(t, probe.ReasonNoSession, snap[0].LastReason)
		assert.True(t, snap[0].Probed)
		assert.False(t, snap[0].Passing)
	}
	assert.Zero(t, d.count())
}

// A peer whose probe found no session is probed again at the next tick once
// the pod may send to it, not only after the interval: a newly held peer is
// probed at once, often before its first keepalive brought transport data.
func TestNoSessionProbedAgainOnceItCanSend(t *testing.T) {
	a := key(t)
	h := newHolder(a)
	h.set(a, true, false)
	d := &dialer{fn: result(nil)}
	clk := newClock()
	p := probe.New(oneSite(a), d, h, probe.Options{Now: clk.Now})

	require.Equal(t, 1, tick(t, p, clk))
	require.Equal(t, probe.ReasonNoSession, p.Snapshot()[0].LastReason)
	// The second probe comes within one interval, after the entry's offset.
	for range 5 {
		clk.Advance(time.Second)
		if tick(t, p, clk) == 1 {
			break
		}
	}
	require.Equal(t, uint64(2), p.Snapshot()[0].Failures[probe.ReasonNoSession], "no second probe within the interval")
	clk.Advance(time.Second)
	require.Zero(t, tick(t, p, clk), "no probe before the interval while the pod still may not send")

	h.set(a, true, true)
	clk.Advance(time.Second)
	require.Equal(t, 1, tick(t, p, clk), "the tick after CanSend turned true probes")
	assert.Equal(t, 1, d.count())
	assert.True(t, p.Passing(a, "http"))

	clk.Advance(time.Second)
	assert.Zero(t, tick(t, p, clk), "after a probe that reached the peer the interval applies again")
}

func TestNotHeldIsNotProbed(t *testing.T) {
	a := key(t)
	h := newHolder(a)
	d := &dialer{fn: result(nil)}
	clk := newClock()
	p := probe.New(oneSite(a), d, h, probe.Options{Now: clk.Now})
	tick(t, p, clk)
	require.True(t, p.Passing(a, "http"))

	h.set(a, false, false)
	clk.Advance(time.Second)
	require.Zero(t, tick(t, p, clk))
	assert.False(t, p.Passing(a, "http"))
	snap := p.Snapshot()
	assert.False(t, snap[0].Probed)
	assert.False(t, snap[0].Passing)

	// A peer that was never held counts no failure either.
	b := key(t)
	d2 := &dialer{fn: result(nil)}
	p2 := probe.New(oneSite(b), d2, newHolder(), probe.Options{Now: clk.Now})
	require.Zero(t, tick(t, p2, clk))
	assert.Zero(t, d2.count())
	assert.Empty(t, p2.Snapshot()[0].Failures)
	assert.False(t, p2.Snapshot()[0].Probed)

	// Held again: probed at once.
	h.set(a, true, true)
	clk.Advance(time.Second)
	require.Equal(t, 1, tick(t, p, clk))
	assert.Equal(t, 2, d.count())
	assert.True(t, p.Passing(a, "http"))
}

func TestReasons(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"refused", fmt.Errorf("dial: %w", netstack.ErrRefused), probe.ReasonRefused},
		{"deadline", context.DeadlineExceeded, probe.ReasonTimeout},
		{"other", errors.New("x"), probe.ReasonTimeout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := key(t)
			clk := newClock()
			p := probe.New(oneSite(a), &dialer{fn: result(c.err)}, newHolder(a), probe.Options{Now: clk.Now})
			tick(t, p, clk)
			snap := p.Snapshot()[0]
			assert.Equal(t, c.reason, snap.LastReason)
			assert.Equal(t, uint64(1), snap.Failures[c.reason])
		})
	}
}

// The dial gets a deadline Timeout away and ends with it.
func TestTimeoutBoundsTheDial(t *testing.T) {
	const timeout = 100 * time.Millisecond
	a := key(t)
	var mu sync.Mutex
	var left time.Duration // until the dial's deadline, when the dial started
	hasDeadline := false
	d := &dialer{fn: func(ctx context.Context, _ netip.AddrPort) error {
		deadline, ok := ctx.Deadline()
		mu.Lock()
		left, hasDeadline = time.Until(deadline), ok
		mu.Unlock()
		<-ctx.Done()
		return ctx.Err()
	}}
	clk := newClock()
	p := probe.New(oneSite(a), d, newHolder(a), probe.Options{Timeout: timeout, Now: clk.Now})
	tick(t, p, clk)
	assert.Equal(t, probe.ReasonTimeout, p.Snapshot()[0].LastReason)
	mu.Lock()
	defer mu.Unlock()
	require.True(t, hasDeadline, "the dial has no deadline")
	assert.LessOrEqual(t, left, timeout)
}

func TestSuccessClearsReasonAndSetsLastAt(t *testing.T) {
	a := key(t)
	d := &dialer{fn: result(errors.New("x"))}
	clk := newClock()
	p := probe.New(oneSite(a), d, newHolder(a), probe.Options{Now: clk.Now})
	tick(t, p, clk)
	d.set(result(nil))
	clk.Advance(5 * time.Second)
	tick(t, p, clk)
	snap := p.Snapshot()[0]
	assert.Empty(t, snap.LastReason)
	assert.Equal(t, clk.Now(), snap.LastAt)
	assert.Equal(t, uint64(1), snap.Failures[probe.ReasonTimeout], "failure counts are never reset")
}

func TestReachableAndSiteReady(t *testing.T) {
	a, b, c := key(t), key(t), key(t)
	cfg := sites.Config{Sites: []sites.Site{
		{
			Name: "acme", ServiceName: "acme",
			Ports: []sites.Port{{Name: "http", GatewayPort: 20001, TargetPort: 8080}, {Name: "alt", GatewayPort: 20002, TargetPort: 8081}},
			Peers: []sites.Peer{{PublicKey: a, Address: netip.MustParseAddr("10.33.0.5")}, {PublicKey: b, Address: netip.MustParseAddr("10.33.0.6")}},
		},
		{
			Name: "other", ServiceName: "other",
			Ports: []sites.Port{{Name: "http", GatewayPort: 20003, TargetPort: 8080}},
			Peers: []sites.Peer{{PublicKey: c, Address: netip.MustParseAddr("10.33.0.7")}},
		},
	}}
	var mu sync.Mutex
	down := map[string]bool{}
	d := &dialer{fn: func(_ context.Context, addr netip.AddrPort) error {
		mu.Lock()
		defer mu.Unlock()
		if down[addr.String()] {
			return errors.New("down")
		}
		return nil
	}}
	setDown := func(addrs ...string) {
		mu.Lock()
		defer mu.Unlock()
		down = map[string]bool{}
		for _, s := range addrs {
			down[s] = true
		}
	}
	// http passes on A only, alt on B only.
	setDown("10.33.0.6:8080", "10.33.0.5:8081")
	clk := newClock()
	p := probe.New(cfg, d, newHolder(a, b, c), probe.Options{Now: clk.Now})
	tick(t, p, clk)
	assert.True(t, p.Passing(a, "http"))
	assert.False(t, p.Passing(b, "http"))
	assert.True(t, p.Reachable("acme", "http"))
	assert.True(t, p.Reachable("acme", "alt"))
	assert.True(t, p.SiteReady(cfg.Sites[0]))

	// alt fails on A and B.
	setDown("10.33.0.5:8081", "10.33.0.6:8081")
	for range 2 {
		clk.Advance(5 * time.Second)
		tick(t, p, clk)
	}
	assert.False(t, p.Reachable("acme", "alt"))
	assert.False(t, p.SiteReady(cfg.Sites[0]))
	assert.True(t, p.Reachable("acme", "http"))
	assert.True(t, p.SiteReady(cfg.Sites[1]))

	assert.False(t, p.Reachable("nope", "http"))
	assert.False(t, p.Reachable("acme", "nope"))
	assert.False(t, p.SiteReady(sites.Site{Name: "nope", Ports: cfg.Sites[0].Ports}))
}

// sitePeers is a prober of a site with the port http at the peers a and b,
// of which the pod holds a and may send to it.
type sitePeers struct {
	t    *testing.T
	p    *probe.Prober
	h    *holder
	d    *dialer
	clk  *clock
	a, b wgdev.Key
}

// probe runs a round of probes whose dials end with err, an interval after
// the round before.
func (s *sitePeers) probe(err error) {
	s.t.Helper()
	s.d.set(result(err))
	s.clk.Advance(5 * time.Second)
	tick(s.t, s.p, s.clk)
}

// A site is decided once each of its ports passes at some held peer, or has
// been dialed at every held peer since the pod holds it.
func TestSiteDecided(t *testing.T) {
	refused := fmt.Errorf("dial: %w", netstack.ErrRefused)
	cases := []struct {
		name string
		run  func(s *sitePeers)
		want bool
	}{
		{"no probe yet", func(*sitePeers) {}, false},
		{"a probe without a session", func(s *sitePeers) {
			s.h.set(s.a, true, false)
			s.probe(nil)
		}, false},
		{"a dial that still runs", func(s *sitePeers) {
			ctx, cancel := context.WithCancel(context.Background())
			s.t.Cleanup(cancel)
			s.d.set(func(ctx context.Context, _ netip.AddrPort) error {
				<-ctx.Done()
				return ctx.Err()
			})
			require.Equal(s.t, 1, s.p.Tick(ctx))
		}, false},
		{"a dial that passed", func(s *sitePeers) { s.probe(nil) }, true},
		{"a dial that was refused", func(s *sitePeers) { s.probe(refused) }, true},
		{"a dial that timed out", func(s *sitePeers) { s.probe(context.DeadlineExceeded) }, true},
		{"a probe without a session after a dial", func(s *sitePeers) {
			s.probe(refused)
			s.h.set(s.a, true, false)
			s.probe(nil)
		}, true},
		{"two held peers, a dial refused at one", func(s *sitePeers) {
			s.h.set(s.b, true, false)
			s.probe(refused)
		}, false},
		{"two held peers, a dial passed at one", func(s *sitePeers) {
			s.h.set(s.b, true, false)
			s.probe(nil)
		}, true},
		{"two held peers, a dial refused at both", func(s *sitePeers) {
			s.h.set(s.b, true, true)
			s.probe(refused)
		}, true},
		{"a peer that is not held beside one that has dialed", func(s *sitePeers) {
			s.probe(refused)
			require.False(s.t, s.h.Held(s.b))
		}, true},
		{"a peer held again after the pod let go of it", func(s *sitePeers) {
			s.probe(refused)
			s.h.set(s.a, false, false)
			s.probe(nil)
			s.h.set(s.a, true, true)
		}, false},
		{"a peer held again, a probe without a session", func(s *sitePeers) {
			s.probe(refused)
			s.h.set(s.a, false, false)
			s.probe(nil)
			s.h.set(s.a, true, false)
			s.probe(nil)
		}, false},
		{"a peer held again, a new dial", func(s *sitePeers) {
			s.probe(refused)
			s.h.set(s.a, false, false)
			s.probe(nil)
			s.h.set(s.a, true, true)
			s.probe(refused)
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &sitePeers{t: t, d: &dialer{}, clk: newClock(), a: key(t), b: key(t)}
			s.h = newHolder(s.a)
			cfg := oneSite(s.a, s.b)
			s.p = probe.New(cfg, s.d, s.h, probe.Options{Now: s.clk.Now})
			c.run(s)
			assert.Equal(t, c.want, s.p.SiteDecided(cfg.Sites[0]))
		})
	}
}

// SiteDecided judges the ports the site lists, each on its own.
func TestSiteDecidedJudgesTheListedPorts(t *testing.T) {
	a := key(t)
	s := oneSite(a).Sites[0]
	s.Ports = append(s.Ports, sites.Port{Name: "alt", GatewayPort: 20002, TargetPort: 8081})
	altEnds := make(chan struct{})
	d := &dialer{fn: func(ctx context.Context, addr netip.AddrPort) error {
		if addr.Port() != 8081 {
			return nil
		}
		select {
		case <-altEnds:
			return netstack.ErrRefused
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	p := probe.New(sites.Config{Sites: []sites.Site{s}}, d, newHolder(a), probe.Options{Timeout: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	require.Equal(t, 2, p.Tick(ctx))
	require.Eventually(t, func() bool { return p.Passing(a, "http") }, 5*time.Second, time.Millisecond)

	assert.False(t, p.SiteDecided(s), "the dial of alt still runs")
	onlyHTTP := s
	onlyHTTP.Ports = s.Ports[:1]
	assert.True(t, p.SiteDecided(onlyHTTP), "a port the site does not list counted")
	withoutPorts := s
	withoutPorts.Ports = nil
	assert.True(t, p.SiteDecided(withoutPorts))
	unknown := s
	unknown.Ports = []sites.Port{{Name: "nope", GatewayPort: 20003, TargetPort: 8082}}
	assert.False(t, p.SiteDecided(unknown), "a port the prober does not probe has no result")

	close(altEnds)
	require.Eventually(t, func() bool { return p.SiteDecided(s) }, 5*time.Second, time.Millisecond,
		"not decided although the dial of alt was refused")
}

// Two rounds, for a first one without a session, and the dial's timeout.
func TestFirstResultWait(t *testing.T) {
	for _, c := range []struct {
		name string
		opts probe.Options
		want time.Duration
	}{
		{"defaults", probe.Options{}, 4 * time.Second},
		{"a timeout of 300 ms", probe.Options{Timeout: 300 * time.Millisecond}, 2300 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := probe.New(sites.Config{}, &dialer{}, newHolder(), c.opts)
			assert.Equal(t, c.want, p.FirstResultWait())
		})
	}
}

func TestSnapshotIsACopyInFileOrder(t *testing.T) {
	a, b := key(t), key(t)
	clk := newClock()
	p := probe.New(oneSite(a, b), &dialer{fn: result(errors.New("x"))}, newHolder(a, b), probe.Options{Now: clk.Now})
	tick(t, p, clk)
	snap := p.Snapshot()
	require.Len(t, snap, 2)
	assert.Equal(t, a, snap[0].Peer)
	assert.Equal(t, b, snap[1].Peer)
	snap[0].Failures[probe.ReasonTimeout] = 99
	assert.Equal(t, uint64(1), p.Snapshot()[0].Failures[probe.ReasonTimeout])
}

func TestTickIsRaceFreeWithReaders(t *testing.T) {
	a := key(t)
	clk := newClock()
	p := probe.New(oneSite(a), &dialer{fn: result(nil)}, newHolder(a), probe.Options{Now: clk.Now})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				p.Passing(a, "http")
				p.Reachable("acme", "http")
				p.SiteReady(oneSite(a).Sites[0])
				p.Snapshot()
			}
		}
	})
	for range 50 {
		clk.Advance(5 * time.Second)
		tick(t, p, clk)
	}
	close(stop)
	wg.Wait()
}

// logRecords is a log sink that keeps the records and their attributes.
type logRecords struct {
	mu   sync.Mutex
	recs []map[string]any
}

func (l *logRecords) Enabled(context.Context, slog.Level) bool { return true }
func (l *logRecords) Handle(_ context.Context, r slog.Record) error {
	rec := map[string]any{"level": r.Level, "msg": r.Message}
	r.Attrs(func(a slog.Attr) bool {
		rec[a.Key] = a.Value.Any()
		return true
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, rec)
	return nil
}

// WithAttrs returns a handler that adds attrs to every record it keeps.
func (l *logRecords) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &logAttrs{parent: l, attrs: attrs}
}
func (l *logRecords) WithGroup(string) slog.Handler { return l }

type logAttrs struct {
	parent *logRecords
	attrs  []slog.Attr
}

func (h *logAttrs) Enabled(context.Context, slog.Level) bool { return true }
func (h *logAttrs) Handle(ctx context.Context, r slog.Record) error {
	r.AddAttrs(h.attrs...)
	return h.parent.Handle(ctx, r)
}
func (h *logAttrs) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &logAttrs{parent: h.parent, attrs: append(append([]slog.Attr(nil), h.attrs...), attrs...)}
}
func (h *logAttrs) WithGroup(string) slog.Handler { return h }

// at returns the records with the level and message.
func (l *logRecords) at(level slog.Level, msg string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, r := range l.recs {
		if r["level"] == level && r["msg"] == msg {
			out = append(out, r)
		}
	}
	return out
}

func TestTransitionsAreLogged(t *testing.T) {
	a := key(t)
	d := &dialer{fn: result(nil)}
	clk := newClock()
	logs := &logRecords{}
	p := probe.New(oneSite(a), d, newHolder(a), probe.Options{Now: clk.Now, Logger: slog.New(logs)})
	step := func() {
		tick(t, p, clk)
		clk.Advance(5 * time.Second)
	}

	step()
	passes := logs.at(slog.LevelInfo, "port passes")
	require.Len(t, passes, 1, "a first success is a change")
	assert.Equal(t, "acme", passes[0]["site"])
	assert.Equal(t, "http", passes[0]["port"])
	assert.Equal(t, a.String(), passes[0]["peer"])
	assert.Equal(t, "10.33.0.5", passes[0]["address"])
	step()
	assert.Len(t, logs.at(slog.LevelInfo, "port passes"), 1, "no change, no record")

	d.set(result(errors.New("x")))
	step() // the first failure is below the threshold
	assert.Empty(t, logs.at(slog.LevelWarn, "port stopped passing"))
	step()
	stopped := logs.at(slog.LevelWarn, "port stopped passing")
	require.Len(t, stopped, 1)
	assert.Equal(t, "acme", stopped[0]["site"])
	assert.Equal(t, "http", stopped[0]["port"])
	assert.Equal(t, a.String(), stopped[0]["peer"])
	assert.Equal(t, "10.33.0.5", stopped[0]["address"])
	assert.Equal(t, probe.ReasonTimeout, stopped[0]["reason"])
	step()
	assert.Len(t, logs.at(slog.LevelWarn, "port stopped passing"), 1, "no change, no record")

	d.set(result(nil))
	step()
	assert.Len(t, logs.at(slog.LevelInfo, "port passes"), 2, "a port that recovers is logged again")
}

func TestDurationOfASuccess(t *testing.T) {
	a := key(t)
	clk := newClock()
	d := &dialer{}
	d.set(func(context.Context, netip.AddrPort) error {
		clk.Advance(30 * time.Millisecond)
		return nil
	})
	p := probe.New(oneSite(a), d, newHolder(a), probe.Options{Now: clk.Now})

	assert.Zero(t, p.Snapshot()[0].Duration, "before any probe")
	tick(t, p, clk)
	assert.Equal(t, 30*time.Millisecond, p.Snapshot()[0].Duration)

	d.set(result(errors.New("x")))
	clk.Advance(5 * time.Second)
	tick(t, p, clk)
	snap := p.Snapshot()[0]
	assert.Equal(t, probe.ReasonTimeout, snap.LastReason)
	assert.Equal(t, 30*time.Millisecond, snap.Duration, "a failure keeps the duration of the last success")
}

// Letting go of a peer clears its probe result but not the failures it
// counted: they only grow.
func TestFailureCountsSurviveARelease(t *testing.T) {
	a := key(t)
	h := newHolder(a)
	d := &dialer{fn: result(errors.New("x"))}
	clk := newClock()
	p := probe.New(oneSite(a), d, h, probe.Options{Now: clk.Now})

	tick(t, p, clk)
	require.Equal(t, uint64(1), p.Snapshot()[0].Failures[probe.ReasonTimeout])

	h.set(a, false, false)
	clk.Advance(5 * time.Second)
	require.Zero(t, tick(t, p, clk))
	snap := p.Snapshot()[0]
	require.False(t, snap.Probed, "released")
	assert.Equal(t, uint64(1), snap.Failures[probe.ReasonTimeout])

	h.set(a, true, true)
	clk.Advance(5 * time.Second)
	tick(t, p, clk)
	assert.Equal(t, uint64(2), p.Snapshot()[0].Failures[probe.ReasonTimeout])
}

// Run returns when its context ends, also while a probe is dialing, and a
// probe the cancel cut short counts as nothing.
func TestRunEndsWithItsContext(t *testing.T) {
	a := key(t)
	dialing := make(chan struct{}, 1)
	d := &dialer{fn: func(ctx context.Context, _ netip.AddrPort) error {
		dialing <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}}
	// A timeout far above the test's bounds: only the cancel can end the dial.
	p := probe.New(oneSite(a), d, newHolder(a), probe.Options{Timeout: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(ctx)
	}()

	select {
	case <-dialing:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not probe")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end with its context")
	}
	snap := p.Snapshot()[0]
	assert.Empty(t, snap.Failures, "a probe cut short by the cancel counts no failure")
	assert.False(t, snap.Passing)
}

// One entry whose dial hangs until the probe timeout does not delay the
// others: Tick starts the due probes and returns, and an entry whose probe
// still runs is not started again.
func TestSlowProbeDoesNotHoldOthers(t *testing.T) {
	a, c := key(t), key(t)
	cfg := sites.Config{Sites: []sites.Site{
		{
			Name: "acme", ServiceName: "acme",
			Ports: []sites.Port{{Name: "http", GatewayPort: 20001, TargetPort: 8080}},
			Peers: []sites.Peer{{PublicKey: a, Address: netip.MustParseAddr("10.33.0.5")}},
		},
		{
			Name: "other", ServiceName: "other",
			Ports: []sites.Port{{Name: "http", GatewayPort: 20002, TargetPort: 8080}},
			Peers: []sites.Peer{{PublicKey: c, Address: netip.MustParseAddr("10.33.0.7")}},
		},
	}}
	slow, fast := netip.MustParseAddrPort("10.33.0.5:8080"), netip.MustParseAddrPort("10.33.0.7:8080")
	var slowEnded atomic.Bool
	d := &dialer{fn: func(ctx context.Context, addr netip.AddrPort) error {
		if addr != slow {
			return nil
		}
		<-ctx.Done()
		slowEnded.Store(true)
		return ctx.Err()
	}}
	clk := newClock()
	p := probe.New(cfg, d, newHolder(a, c), probe.Options{
		Interval: 500 * time.Millisecond, Timeout: 2 * time.Second, Now: clk.Now,
		Logger: slog.New(slog.DiscardHandler),
	})
	ctx := context.Background()
	fastResultAt := func(at time.Time) {
		t.Helper()
		require.Eventually(t, func() bool { return !httpResult(p, c).LastAt.Before(at) },
			5*time.Second, time.Millisecond, "the other site's probe did not end")
	}

	require.Equal(t, 2, p.Tick(ctx), "both entries are new")
	fastResultAt(clk.Now())
	for i := 1; i <= 4; i++ {
		clk.Advance(500 * time.Millisecond)
		require.Equal(t, 1, p.Tick(ctx), "tick %d: the other site's entry only, while acme's probe runs", i)
		fastResultAt(clk.Now())
	}
	require.False(t, slowEnded.Load(), "the slow dial ended before the ticks were done")
	assert.Equal(t, 1, d.countTo(slow))
	assert.Equal(t, 5, d.countTo(fast))
	assert.True(t, p.Passing(c, "http"))

	require.Eventually(t, func() bool { return httpResult(p, a).LastReason == probe.ReasonTimeout },
		5*time.Second, 10*time.Millisecond, "the slow probe did not end with its timeout")
}

// The entries of the peers held in one tick are all probed at once, and
// their second probes spread over the interval instead of coming in one
// burst.
func TestLaterProbesSpread(t *testing.T) {
	const peers = 50
	keys := make([]wgdev.Key, peers)
	for i := range keys {
		keys[i] = key(t)
	}
	h := newHolder()
	clk := newClock()
	p := probe.New(oneSite(keys...), &dialer{fn: result(nil)}, h,
		probe.Options{Now: clk.Now, Logger: slog.New(slog.DiscardHandler)})
	require.Zero(t, tick(t, p, clk))

	for _, k := range keys {
		h.set(k, true, true)
	}
	clk.Advance(time.Second)
	require.Equal(t, peers, tick(t, p, clk), "not all held peers probed at once")

	// Through one interval of 5 s in steps of 10 ms, the time of every
	// probe after the first ones.
	held := clk.Now()
	second := make([]time.Duration, 0, peers)
	for range 500 {
		clk.Advance(10 * time.Millisecond)
		for range tick(t, p, clk) {
			second = append(second, clk.Now().Sub(held))
		}
	}
	require.Len(t, second, peers, "not every entry had its second probe within the interval")
	for i, from := range second {
		in := 0
		for _, at := range second[i:] {
			if at-from < 100*time.Millisecond {
				in++
			}
		}
		require.LessOrEqual(t, in, peers/2, "%d second probes within 100 ms from %v after the first ones", in, from)
	}
}

// A failed dial's error reaches the log under the key "error": in the Debug
// record of every failure, and in the Warn record of the failure that made
// the port stop passing.
func TestProbeErrorIsLogged(t *testing.T) {
	a := key(t)
	h := newHolder(a)
	d := &dialer{fn: result(nil)}
	clk := newClock()
	logs := &logRecords{}
	p := probe.New(oneSite(a), d, h, probe.Options{Now: clk.Now, Logger: slog.New(logs)})
	tick(t, p, clk)
	require.True(t, p.Passing(a, "http"))

	unreachable := errors.New("host unreachable")
	d.set(result(unreachable))
	for range 2 {
		clk.Advance(5 * time.Second)
		tick(t, p, clk)
	}
	failed := logs.at(slog.LevelDebug, "probe failed")
	require.Len(t, failed, 2)
	for _, rec := range failed {
		assert.Equal(t, probe.ReasonTimeout, rec["reason"])
		assert.Equal(t, unreachable, rec["error"])
	}
	stopped := logs.at(slog.LevelWarn, "port stopped passing")
	require.Len(t, stopped, 1)
	assert.Equal(t, unreachable, stopped[0]["error"])

	// A probe that found no session dialed nothing and has no error.
	h.set(a, true, false)
	clk.Advance(5 * time.Second)
	tick(t, p, clk)
	failed = logs.at(slog.LevelDebug, "probe failed")
	require.Len(t, failed, 3)
	assert.Equal(t, probe.ReasonNoSession, failed[2]["reason"])
	assert.NotContains(t, failed[2], "error")
}

// A probe that ends after the pod let go of its peer counts nothing: the
// tick that saw the release cleared the entry, and a late success must not
// make the port pass at a peer the pod no longer holds.
func TestReleaseDuringAProbeCountsNothing(t *testing.T) {
	a := key(t)
	h := newHolder(a)
	d := &dialer{fn: result(nil)}
	clk := newClock()
	logs := &logRecords{}
	// A timeout far above the test's bounds: only the test ends the dials.
	p := probe.New(oneSite(a), d, h, probe.Options{Timeout: time.Minute, Now: clk.Now, Logger: slog.New(logs)})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tick(t, p, clk)
	require.True(t, p.Passing(a, "http"))
	first := p.Snapshot()[0].LastAt

	dialing, answer := make(chan struct{}), make(chan error)
	d.set(func(context.Context, netip.AddrPort) error {
		close(dialing)
		return <-answer
	})
	clk.Advance(5 * time.Second)
	require.Equal(t, 1, p.Tick(ctx))
	select {
	case <-dialing:
	case <-time.After(5 * time.Second):
		t.Fatal("the second probe did not dial")
	}
	h.set(a, false, false)
	clk.Advance(time.Second)
	require.Zero(t, p.Tick(ctx))
	require.False(t, p.Passing(a, "http"), "the tick after the release cleared the entry")

	// The probe succeeds after the release. Once it ended, the entry of the
	// peer held again starts a new probe, which hangs until the test ends.
	answer <- nil
	h.set(a, true, true)
	d.set(func(ctx context.Context, _ netip.AddrPort) error {
		<-ctx.Done()
		return ctx.Err()
	})
	require.Eventually(t, func() bool { return p.Tick(ctx) == 1 }, 5*time.Second, time.Millisecond,
		"the probe that ran across the release did not end")
	snap := p.Snapshot()[0]
	assert.False(t, snap.Passing, "the late success made the port pass")
	assert.Equal(t, first, snap.LastAt, "the late success counted")
	assert.Len(t, logs.at(slog.LevelInfo, "port passes"), 1)
}

// An entry that stays keeps its state across SetConfig: a port that passes
// still passes without a probe in between, and its counts, times and
// schedule stay.
func TestSetConfigKeepsStates(t *testing.T) {
	a, b := key(t), key(t)
	d := &dialer{fn: result(errors.New("x"))}
	clk := newClock()
	p := probe.New(oneSite(a), d, newHolder(a, b), probe.Options{Now: clk.Now})
	tick(t, p, clk)
	d.set(result(nil))
	clk.Advance(5 * time.Second)
	tick(t, p, clk)
	before := p.Snapshot()[0]
	require.True(t, before.Passing)
	require.Equal(t, uint64(1), before.Failures[probe.ReasonTimeout])
	dials := d.count()

	p.SetConfig(oneSite(a, b))

	assert.Equal(t, dials, d.count(), "SetConfig probed")
	snap := p.Snapshot()
	require.Len(t, snap, 2)
	assert.Equal(t, before, snap[0])
	assert.True(t, p.Passing(a, "http"))
	assert.True(t, p.Reachable("acme", "http"))
	assert.True(t, p.SiteReady(oneSite(a, b).Sites[0]))

	clk.Advance(time.Millisecond)
	require.Equal(t, 1, tick(t, p, clk), "the new entry only: the staying one is due 5 s after its last probe")
	assert.Equal(t, before.LastAt, httpResult(p, a).LastAt)
}

// A removed port is dropped: it is not reachable and has no Snapshot entry,
// and its site is ready as its remaining ports are. A removed site is not
// ready.
func TestSetConfigDropsRemoved(t *testing.T) {
	a := key(t)
	acme := func(ports ...sites.Port) sites.Config {
		return sites.Config{Sites: []sites.Site{{
			Name: "acme", ServiceName: "acme", Ports: ports,
			Peers: []sites.Peer{{PublicKey: a, Address: netip.MustParseAddr("10.33.0.5")}},
		}}}
	}
	http := sites.Port{Name: "http", GatewayPort: 20001, TargetPort: 8080}
	alt := sites.Port{Name: "alt", GatewayPort: 20002, TargetPort: 8081}
	down := sites.Port{Name: "down", GatewayPort: 20003, TargetPort: 8082}
	d := &dialer{fn: func(_ context.Context, addr netip.AddrPort) error {
		if addr.Port() == down.TargetPort {
			return errors.New("down")
		}
		return nil
	}}
	clk := newClock()
	p := probe.New(acme(http, alt, down), d, newHolder(a), probe.Options{Now: clk.Now})
	for range 2 {
		tick(t, p, clk)
		clk.Advance(5 * time.Second)
	}
	require.True(t, p.Reachable("acme", "alt"))
	require.False(t, p.Reachable("acme", "down"))
	require.False(t, p.SiteReady(acme(http, alt, down).Sites[0]))

	p.SetConfig(acme(http))

	assert.False(t, p.Reachable("acme", "alt"))
	assert.False(t, p.Passing(a, "alt"))
	assert.False(t, p.Reachable("acme", "down"))
	snap := p.Snapshot()
	require.Len(t, snap, 1)
	assert.Equal(t, "http", snap[0].Port)
	assert.True(t, p.SiteReady(acme(http).Sites[0]), "the remaining port passes")

	p.SetConfig(sites.Config{})
	assert.Empty(t, p.Snapshot())
	assert.False(t, p.Reachable("acme", "http"))
	assert.False(t, p.SiteReady(acme(http).Sites[0]))
	assert.Zero(t, tick(t, p, clk))
}

// New entries start unprobed, and those of held peers are probed at once at
// the next tick. An entry whose target port changed counts as new.
func TestSetConfigAddsUnprobed(t *testing.T) {
	a, b, c := key(t), key(t), key(t)
	d := &dialer{fn: result(nil)}
	clk := newClock()
	p := probe.New(oneSite(a), d, newHolder(a, b, c), probe.Options{Now: clk.Now})
	tick(t, p, clk)
	require.True(t, p.Passing(a, "http"))

	withOther := func(otherTarget uint16) sites.Config {
		return sites.Config{Sites: []sites.Site{
			{
				Name: "acme", ServiceName: "acme",
				Ports: []sites.Port{
					{Name: "http", GatewayPort: 20001, TargetPort: 8080},
					{Name: "alt", GatewayPort: 20002, TargetPort: 8081},
				},
				Peers: []sites.Peer{
					{PublicKey: a, Address: netip.MustParseAddr("10.33.0.5")},
					{PublicKey: b, Address: netip.MustParseAddr("10.33.0.6")},
				},
			},
			{
				Name: "other", ServiceName: "other",
				Ports: []sites.Port{{Name: "http", GatewayPort: 20003, TargetPort: otherTarget}},
				Peers: []sites.Peer{{PublicKey: c, Address: netip.MustParseAddr("10.33.0.7")}},
			},
		}}
	}
	p.SetConfig(withOther(8080))

	snap := p.Snapshot()
	require.Len(t, snap, 5)
	assert.True(t, snap[0].Passing, "acme's http at A stays")
	for _, r := range snap[1:] {
		assert.False(t, r.Probed, "%s %s at %s", r.Site, r.Port, r.Address)
		assert.False(t, r.Passing, "%s %s at %s", r.Site, r.Port, r.Address)
		assert.Empty(t, r.Failures, "%s %s at %s", r.Site, r.Port, r.Address)
		assert.True(t, r.LastAt.IsZero(), "%s %s at %s", r.Site, r.Port, r.Address)
	}
	assert.False(t, p.SiteReady(withOther(8080).Sites[0]), "alt is not probed yet")
	assert.False(t, p.SiteReady(withOther(8080).Sites[1]))
	assert.True(t, p.SiteReady(oneSite(a).Sites[0]), "SiteReady judges a port the site does not list")

	clk.Advance(time.Millisecond)
	tick(t, p, clk)
	for _, r := range p.Snapshot() {
		assert.True(t, r.Passing, "%s %s at %s", r.Site, r.Port, r.Address)
	}
	assert.True(t, p.SiteReady(withOther(8080).Sites[0]))
	assert.True(t, p.SiteReady(withOther(8080).Sites[1]))

	p.SetConfig(withOther(8090))
	moved := httpResult(p, c)
	assert.False(t, moved.Probed, "the entry with the new target port is not new")
	assert.False(t, moved.Passing)
	clk.Advance(time.Millisecond)
	tick(t, p, clk)
	assert.Contains(t, d.dialed(), netip.MustParseAddrPort("10.33.0.7:8090"))
	assert.True(t, p.SiteReady(withOther(8090).Sites[1]))
}

// Extend adds the entries of the next configuration and keeps the old ones
// until the next SetConfig, so the old configuration's site stays ready
// while the new entries are probed. It probes the added entries of held
// peers at once and returns no later than ctx ends, even when a dial does
// not heed ctx.
func TestExtend(t *testing.T) {
	a, b := key(t), key(t)
	webB := netip.MustParseAddrPort("10.33.0.6:8082")
	release := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	d := &dialer{fn: func(_ context.Context, addr netip.AddrPort) error {
		if addr == webB {
			<-release
		}
		return nil
	}}
	clk := newClock()
	http := sites.Port{Name: "http", GatewayPort: 20001, TargetPort: 8080}
	alt := sites.Port{Name: "alt", GatewayPort: 20002, TargetPort: 8081}
	web := sites.Port{Name: "web", GatewayPort: 20003, TargetPort: 8082}
	acme := func(ports ...sites.Port) sites.Config {
		cfg := oneSite(a, b)
		cfg.Sites[0].Ports = ports
		return cfg
	}
	old, next := acme(http, alt), acme(http, web)
	p := probe.New(old, d, newHolder(a, b), probe.Options{Now: clk.Now})
	tick(t, p, clk)
	require.True(t, p.SiteReady(old.Sites[0]))
	dials := d.count()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Extend(ctx, next)
	}()
	require.Eventually(t, func() bool { return p.Passing(a, "web") }, time.Second, time.Millisecond,
		"web at A was not probed at once")
	assert.True(t, p.SiteReady(old.Sites[0]), "the old site lost alt while web was probed")
	assert.True(t, p.SiteReady(next.Sites[0]))
	require.Never(t, func() bool { return isClosed(done) }, 200*time.Millisecond, 10*time.Millisecond,
		"Extend returned before the first probe of web at B ended")
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Extend did not return when its context ended")
	}
	assert.Equal(t, dials+2, d.count(), "Extend probed more than web at A and B")
	assert.Len(t, p.Snapshot(), 6, "Extend dropped entries")

	p.SetConfig(next)
	assert.Len(t, p.Snapshot(), 4)
	assert.False(t, p.SiteReady(old.Sites[0]), "SetConfig kept alt")
	assert.True(t, p.SiteReady(next.Sites[0]))
}

// Extend waits for the entries it added only, not for an older entry whose
// first probe a tick started, and the entry of the next configuration is
// the one Passing reports when an old one has the same peer and port name.
func TestExtendWaitsForItsOwnEntries(t *testing.T) {
	a, b := key(t), key(t)
	httpB := netip.MustParseAddrPort("10.33.0.6:8080")
	release := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	d := &dialer{fn: func(_ context.Context, addr netip.AddrPort) error {
		switch addr {
		case httpB:
			<-release
		case netip.MustParseAddrPort("10.33.0.5:8090"):
			return errors.New("refused")
		}
		return nil
	}}
	clk := newClock()
	h := newHolder(a)
	p := probe.New(oneSite(a, b), d, h, probe.Options{Now: clk.Now})
	tick(t, p, clk)
	h.set(b, true, true)
	p.Tick(context.Background())
	require.Eventually(t, func() bool { return d.countTo(httpB) == 1 }, time.Second, time.Millisecond,
		"the tick did not probe http at B")

	// http moves to target port 8090, where A refuses.
	moved := oneSite(a, b)
	moved.Sites[0].Ports[0].TargetPort = 8090
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Extend(context.Background(), moved)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Extend waited for the probe a tick started")
	}
	assert.False(t, p.Passing(a, "http"), "Passing reports the old entry of http at A")
	assert.True(t, p.SiteReady(oneSite(a, b).Sites[0]), "the old entry of http at A no longer counts")
}

// isClosed reports whether ch is closed.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
