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

package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/netstack"
	"github.com/bluedynamics/cloud-dialin/internal/proxy"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

var (
	addrA    = netip.MustParseAddr("10.33.0.5")
	addrB    = netip.MustParseAddr("10.33.0.6")
	addrC    = netip.MustParseAddr("10.33.0.7")
	loopback = netip.MustParseAddr("127.0.0.1")
)

const (
	siteName   = "acme"
	portName   = "http"
	targetPort = 8080
)

// server is a local TCP server that stands in for a peer's service.
type server struct {
	ln       net.Listener
	mu       sync.Mutex
	open     map[net.Conn]struct{}
	accepted int
}

// startServer runs handle for every connection it accepts, in a goroutine of
// its own, and closes the connection after it. When the test ends it closes
// the listener and the connections still open, and waits for the handlers.
func startServer(t *testing.T, handle func(net.Conn)) *server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &server{ln: ln, open: map[net.Conn]struct{}{}}
	var handlers sync.WaitGroup
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.open[c] = struct{}{}
			s.accepted++
			s.mu.Unlock()
			handlers.Go(func() {
				handle(c)
				_ = c.Close()
				s.mu.Lock()
				delete(s.open, c)
				s.mu.Unlock()
			})
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-loopDone
		s.mu.Lock()
		for c := range s.open {
			_ = c.Close()
		}
		s.mu.Unlock()
		handlers.Wait()
	})
	return s
}

// openConns returns the number of connections whose handler still runs.
func (s *server) openConns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open)
}

// acceptedConns returns the number of connections accepted so far.
func (s *server) acceptedConns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accepted
}

func echo(c net.Conn) { _, _ = io.Copy(c, c) }

// dialer dials the local server that stands in for a peer's target port. It
// fails the dials to the peer addresses in fail and records every call.
type dialer struct {
	mu      sync.Mutex
	servers map[netip.AddrPort]string
	fail    map[netip.Addr]bool
	calls   []netip.Addr
}

func newDialer() *dialer {
	return &dialer{servers: map[netip.AddrPort]string{}, fail: map[netip.Addr]bool{}}
}

// serve lets s answer the dials to the peer's target port.
func (d *dialer) serve(peer netip.Addr, s *server) { d.serveAt(peer, targetPort, s) }

// serveAt lets s answer the dials to one port of the peer.
func (d *dialer) serveAt(peer netip.Addr, port uint16, s *server) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.servers[netip.AddrPortFrom(peer, port)] = s.ln.Addr().String()
}

// failTo makes the dials to the peer fail.
func (d *dialer) failTo(peer netip.Addr) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fail[peer] = true
}

func (d *dialer) DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	d.mu.Lock()
	d.calls = append(d.calls, addr.Addr())
	fail := d.fail[addr.Addr()]
	target, ok := d.servers[addr]
	d.mu.Unlock()
	if fail {
		return nil, fmt.Errorf("dial %s: %w", addr, netstack.ErrRefused)
	}
	if !ok {
		return nil, fmt.Errorf("dial %s: no server", addr)
	}
	var nd net.Dialer
	return nd.DialContext(ctx, "tcp", target)
}

// dialed returns the peer addresses dialed so far, in order.
func (d *dialer) dialed() []netip.Addr {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]netip.Addr(nil), d.calls...)
}

// heldDialer holds every dial until release is closed and then completes
// it, whatever ctx says: a dial that succeeds just as it is cancelled.
type heldDialer struct {
	*dialer
	started chan struct{} // receives once per dial
	release chan struct{}
}

func (d heldDialer) DialContext(_ context.Context, addr netip.AddrPort) (net.Conn, error) {
	d.started <- struct{}{}
	<-d.release
	return d.dialer.DialContext(context.Background(), addr)
}

// selector makes the peers usable on the port "http" that the test sets.
type selector struct {
	mu     sync.Mutex
	usable map[wgdev.Key]bool
}

func newSelector(usable ...sites.Peer) *selector {
	s := &selector{usable: map[wgdev.Key]bool{}}
	for _, p := range usable {
		s.usable[p.PublicKey] = true
	}
	return s
}

func (s *selector) set(p sites.Peer, usable bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usable[p.PublicKey] = usable
}

func (s *selector) Usable(pub wgdev.Key, port string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return port == portName && s.usable[pub]
}

func newPeer(t *testing.T, addr netip.Addr) sites.Peer {
	t.Helper()
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return sites.Peer{PublicKey: key.PublicKey(), Address: addr}
}

// config is the site acme with its port http on a port the kernel chooses.
func config(peers ...sites.Peer) sites.Config {
	return sites.Config{Sites: []sites.Site{{
		Name: siteName, ServiceName: siteName,
		Ports: []sites.Port{{Name: portName, GatewayPort: 0, TargetPort: targetPort}},
		Peers: peers,
	}}}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// startProxy starts a proxy on the loopback address. When the test ends it
// shuts the proxy down at once, which closes every connection and waits for
// the proxy's goroutines.
func startProxy(t *testing.T, cfg sites.Config, d proxy.Dialer, sel proxy.Selector, opts proxy.Options) *proxy.Proxy {
	t.Helper()
	opts.ListenAddr = loopback
	if opts.Logger == nil {
		opts.Logger = discard()
	}
	p := proxy.New(cfg, d, sel, opts)
	require.NoError(t, p.Start())
	t.Cleanup(func() { shutdownNow(p) })
	return p
}

func shutdownNow(p *proxy.Proxy) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = p.Shutdown(ctx)
}

// dialProxy connects to the listener of acme/http.
func dialProxy(t *testing.T, p *proxy.Proxy) *net.TCPConn {
	t.Helper()
	return dialSite(t, p, siteName, portName)
}

// dialSite connects to the listener of a site port.
func dialSite(t *testing.T, p *proxy.Proxy, site, port string) *net.TCPConn {
	t.Helper()
	addr := p.Addr(site, port)
	require.NotNil(t, addr)
	c, err := net.Dial("tcp", addr.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c.(*net.TCPConn)
}

// roundTrip sends msg and requires it back.
func roundTrip(t *testing.T, c net.Conn, msg string) {
	t.Helper()
	require.NoError(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	_, err := io.WriteString(c, msg)
	require.NoError(t, err)
	got := make([]byte, len(msg))
	_, err = io.ReadFull(c, got)
	require.NoError(t, err)
	require.Equal(t, msg, string(got))
	require.NoError(t, c.SetDeadline(time.Time{}))
}

// requireClosedWithin requires that a read on c returns EOF or another
// error, not a timeout, within limit after start.
func requireClosedWithin(t *testing.T, c net.Conn, start time.Time, limit time.Duration) {
	t.Helper()
	require.NoError(t, c.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err := c.Read(make([]byte, 1))
	require.Error(t, err, "the connection is still open")
	var ne net.Error
	require.False(t, errors.As(err, &ne) && ne.Timeout(), "the read timed out")
	require.Less(t, time.Since(start), limit)
}

// stats returns the counters of acme/http.
func stats(p *proxy.Proxy) proxy.Stats { return statsOf(p, siteName) }

// statsOf returns the counters of the port http of a site.
func statsOf(p *proxy.Proxy, site string) proxy.Stats {
	for _, s := range p.Snapshot() {
		if s.Site == site && s.Port == portName {
			return s
		}
	}
	return proxy.Stats{}
}

// pattern returns n bytes that repeat only every 64 KiB.
func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>8)
	}
	return b
}

// echoThrough writes data through c and reads it back, both at once.
func echoThrough(t *testing.T, c net.Conn, data []byte) {
	t.Helper()
	require.NoError(t, c.SetDeadline(time.Now().Add(30*time.Second)))
	written := make(chan error, 1)
	go func() {
		_, err := c.Write(data)
		written <- err
	}()
	got := make([]byte, len(data))
	n, err := io.ReadFull(c, got)
	require.NoError(t, err, "read %d of %d bytes", n, len(data))
	require.NoError(t, <-written)
	require.True(t, bytes.Equal(data, got), "the echo differs")
	require.NoError(t, c.SetDeadline(time.Time{}))
}

// logBuffer collects the proxy's JSON log lines, which its goroutines write.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// records returns the log records written so far.
func (b *logBuffer) records(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	dec := json.NewDecoder(bytes.NewReader(b.buf.Bytes()))
	for dec.More() {
		var r map[string]any
		require.NoError(t, dec.Decode(&r))
		out = append(out, r)
	}
	return out
}

func TestSplicesBothDirections(t *testing.T) {
	a := newPeer(t, addrA)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	p := startProxy(t, config(a), d, newSelector(a), proxy.Options{})

	c := dialProxy(t, p)
	echoThrough(t, c, pattern(64<<10))
	require.Equal(t, 1, stats(p).Active, "during the connection")
	require.Eventually(t, func() bool {
		s := stats(p)
		return s.BytesToSite == 65536 && s.BytesFromSite == 65536
	}, 5*time.Second, 10*time.Millisecond, "the bytes are not counted while the connection is open")

	require.NoError(t, c.Close())
	require.Eventually(t, func() bool {
		s := stats(p)
		return s.Active == 0 && s.Connections[proxy.ResultOK] == 1
	}, 5*time.Second, 10*time.Millisecond, "the connection did not end as ok")
	s := stats(p)
	assert.Equal(t, siteName, s.Site)
	assert.Equal(t, portName, s.Port)
	assert.Equal(t, uint64(65536), s.BytesToSite)
	assert.Equal(t, uint64(65536), s.BytesFromSite)
	assert.Equal(t, []netip.Addr{addrA}, d.dialed())
}

func TestRoundRobinOverUsablePeers(t *testing.T) {
	a, b := newPeer(t, addrA), newPeer(t, addrB)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	d.serve(addrB, startServer(t, echo))
	sel := newSelector(a, b)
	p := startProxy(t, config(a, b), d, sel, proxy.Options{})
	connect := func() {
		c := dialProxy(t, p)
		roundTrip(t, c, "hello")
		require.NoError(t, c.Close())
	}
	count := func(addrs []netip.Addr, want netip.Addr) int {
		n := 0
		for _, got := range addrs {
			if got == want {
				n++
			}
		}
		return n
	}

	for range 10 {
		connect()
	}
	dialed := d.dialed()
	require.Len(t, dialed, 10)
	assert.Equal(t, 5, count(dialed, addrA), "dialed %v", dialed)
	assert.Equal(t, 5, count(dialed, addrB), "dialed %v", dialed)

	sel.set(b, false)
	for range 10 {
		connect()
	}
	dialed = d.dialed()[10:]
	require.Len(t, dialed, 10)
	assert.Equal(t, 10, count(dialed, addrA), "dialed %v", dialed)
}

func TestRetriesTheNextPeerOnce(t *testing.T) {
	setup := func(t *testing.T, fail ...netip.Addr) (*proxy.Proxy, *dialer, sites.Peer, *logBuffer) {
		t.Helper()
		a, b, c := newPeer(t, addrA), newPeer(t, addrB), newPeer(t, addrC)
		d := newDialer()
		for _, addr := range []netip.Addr{addrA, addrB, addrC} {
			d.serve(addr, startServer(t, echo))
		}
		for _, addr := range fail {
			d.failTo(addr)
		}
		logs := &logBuffer{}
		logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		p := startProxy(t, config(a, b, c), d, newSelector(a, b, c), proxy.Options{Logger: logger})
		return p, d, a, logs
	}

	t.Run("the next peer serves", func(t *testing.T) {
		p, d, a, logs := setup(t, addrA)

		c := dialProxy(t, p)
		roundTrip(t, c, "hello")
		assert.Equal(t, []netip.Addr{addrA, addrB}, d.dialed())
		require.NoError(t, c.Close())
		require.Eventually(t, func() bool { return stats(p).Connections[proxy.ResultOK] == 1 },
			5*time.Second, 10*time.Millisecond, "the connection did not end as ok")
		assert.Zero(t, stats(p).Connections[proxy.ResultDialError])

		var warnings []map[string]any
		for _, r := range logs.records(t) {
			if r["level"] == "WARN" {
				warnings = append(warnings, r)
			}
		}
		require.Len(t, warnings, 1, "one dial failed")
		w := warnings[0]
		assert.Equal(t, siteName, w["site"])
		assert.Equal(t, portName, w["port"])
		assert.Equal(t, a.PublicKey.String(), w["peer"])
		assert.Equal(t, addrA.String(), w["address"])
		assert.Contains(t, w["error"], "connection refused")
	})

	t.Run("a second dial error closes the connection", func(t *testing.T) {
		p, d, _, _ := setup(t, addrA, addrB)

		c := dialProxy(t, p)
		requireClosedWithin(t, c, time.Now(), 5*time.Second)
		require.Eventually(t, func() bool { return stats(p).Connections[proxy.ResultDialError] == 1 },
			5*time.Second, 10*time.Millisecond, "no dial-error counted")
		assert.Equal(t, []netip.Addr{addrA, addrB}, d.dialed(), "the dialer was called exactly twice")
		assert.Zero(t, stats(p).Active)
	})
}

func TestNoUsablePeerClosesAtOnce(t *testing.T) {
	a := newPeer(t, addrA)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	p := startProxy(t, config(a), d, newSelector(), proxy.Options{})

	start := time.Now()
	c := dialProxy(t, p)
	requireClosedWithin(t, c, start, 200*time.Millisecond)
	require.Eventually(t, func() bool { return stats(p).Connections[proxy.ResultNoPeer] == 1 },
		5*time.Second, 10*time.Millisecond, "no no-peer counted")
	assert.Empty(t, d.dialed(), "the dialer was called")
	assert.Zero(t, stats(p).Active)
}

func TestLimit(t *testing.T) {
	a := newPeer(t, addrA)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	p := startProxy(t, config(a), d, newSelector(a), proxy.Options{MaxConnections: 2})
	first, second := dialProxy(t, p), dialProxy(t, p)
	roundTrip(t, first, "one")
	roundTrip(t, second, "two")

	start := time.Now()
	third := dialProxy(t, p)
	requireClosedWithin(t, third, start, 200*time.Millisecond)
	require.Eventually(t, func() bool { return stats(p).Connections[proxy.ResultLimit] == 1 },
		5*time.Second, 10*time.Millisecond, "no limit counted")

	require.NoError(t, first.Close())
	require.Eventually(t, func() bool { return stats(p).Active == 1 },
		5*time.Second, 10*time.Millisecond, "the first connection did not end")
	fourth := dialProxy(t, p)
	roundTrip(t, fourth, "four")
	roundTrip(t, second, "two again")
	assert.Equal(t, uint64(1), stats(p).Connections[proxy.ResultLimit])
}

func TestHalfClose(t *testing.T) {
	a := newPeer(t, addrA)
	big := pattern(1 << 20)
	received := make(chan string, 1)
	d := newDialer()
	d.serve(addrA, startServer(t, func(c net.Conn) {
		// The caller's end of sending arrives through the proxy as EOF.
		got, _ := io.ReadAll(c)
		received <- string(got)
		_, _ = c.Write(big)
	}))
	p := startProxy(t, config(a), d, newSelector(a), proxy.Options{})

	c := dialProxy(t, p)
	require.NoError(t, c.SetDeadline(time.Now().Add(30*time.Second)))
	_, err := io.WriteString(c, "ping")
	require.NoError(t, err)
	require.NoError(t, c.CloseWrite())
	got, err := io.ReadAll(c)
	require.NoError(t, err)
	assert.Equal(t, "ping", <-received)
	require.True(t, bytes.Equal(big, got), "read %d of %d bytes", len(got), len(big))
}

func TestAbortClosesThePeersConnections(t *testing.T) {
	a, b := newPeer(t, addrA), newPeer(t, addrB)
	serverA, serverB := startServer(t, echo), startServer(t, echo)
	d := newDialer()
	d.serve(addrA, serverA)
	d.serve(addrB, serverB)
	p := startProxy(t, config(a, b), d, newSelector(a, b), proxy.Options{})

	// The round robin sends them to A, B and A.
	viaA1 := dialProxy(t, p)
	roundTrip(t, viaA1, "a1")
	viaB := dialProxy(t, p)
	roundTrip(t, viaB, "b")
	viaA2 := dialProxy(t, p)
	roundTrip(t, viaA2, "a2")
	require.Equal(t, []netip.Addr{addrA, addrB, addrA}, d.dialed())
	require.Equal(t, 2, serverA.openConns())
	require.Equal(t, 1, serverB.openConns())

	start := time.Now()
	p.Abort(a.PublicKey)
	requireClosedWithin(t, viaA1, start, 200*time.Millisecond)
	requireClosedWithin(t, viaA2, start, 200*time.Millisecond)
	require.Eventually(t, func() bool { return serverA.openConns() == 0 },
		5*time.Second, 10*time.Millisecond, "the connections to A are still open")

	roundTrip(t, viaB, "b still echoes")
	assert.Equal(t, 1, serverB.openConns())
	require.Eventually(t, func() bool { return stats(p).Active == 1 },
		5*time.Second, 10*time.Millisecond, "the aborted connections still count as active")
}

func TestAbortWhileDialing(t *testing.T) {
	a := newPeer(t, addrA)
	srv := startServer(t, echo)
	d := newDialer()
	d.serve(addrA, srv)
	held := heldDialer{dialer: d, started: make(chan struct{}, 1), release: make(chan struct{})}
	p := startProxy(t, config(a), held, newSelector(a), proxy.Options{})
	// Runs before the proxy's cleanup, whose Shutdown waits for the dial.
	release := sync.OnceFunc(func() { close(held.release) })
	t.Cleanup(release)

	c := dialProxy(t, p)
	select {
	case <-held.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy did not dial")
	}
	start := time.Now()
	p.Abort(a.PublicKey)
	requireClosedWithin(t, c, start, 200*time.Millisecond)

	release()
	require.Eventually(t, func() bool {
		s := stats(p)
		return s.Active == 0 && s.Connections[proxy.ResultDialError] == 1
	}, 5*time.Second, 10*time.Millisecond, "the aborted connection did not end as dial-error")
	require.Eventually(t, func() bool { return srv.acceptedConns() == 1 && srv.openConns() == 0 },
		5*time.Second, 10*time.Millisecond, "the connection the dial opened is still open")
	assert.Equal(t, []netip.Addr{addrA}, d.dialed(), "the proxy tried another peer after the abort")
}

// abortingSelector stands in for a tracker that lets go of a peer while the
// proxy admits a connection to it. The first Usable for the peer abort marks
// it unusable and calls Abort on it before it returns true: the let-go falls
// between the proxy's pick of the peer and the attach of the connection, so
// Abort finds no connection under the peer.
type abortingSelector struct {
	mu      sync.Mutex
	p       *proxy.Proxy
	usable  map[wgdev.Key]bool
	abort   wgdev.Key
	aborted bool
}

func (s *abortingSelector) setProxy(p *proxy.Proxy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p = p
}

func (s *abortingSelector) Usable(pub wgdev.Key, _ string) bool {
	s.mu.Lock()
	usable := s.usable[pub]
	fire := usable && pub == s.abort && !s.aborted
	if fire {
		s.usable[pub] = false
		s.aborted = true
	}
	p := s.p
	s.mu.Unlock()
	if fire {
		p.Abort(pub)
	}
	return usable
}

// countingServer is a server that reads everything a connection sends and
// counts the bytes.
func countingServer(t *testing.T) (*server, *atomic.Int64) {
	t.Helper()
	var received atomic.Int64
	s := startServer(t, func(c net.Conn) {
		n, _ := io.Copy(io.Discard, c)
		received.Add(n)
	})
	return s, &received
}

func TestAbortBetweenPickAndAttach(t *testing.T) {
	t.Run("admit", func(t *testing.T) {
		a := newPeer(t, addrA)
		srv, received := countingServer(t)
		d := newDialer()
		d.serve(addrA, srv)
		sel := &abortingSelector{usable: map[wgdev.Key]bool{a.PublicKey: true}, abort: a.PublicKey}
		p := startProxy(t, config(a), d, sel, proxy.Options{})
		sel.setProxy(p)

		start := time.Now()
		c := dialProxy(t, p)
		_, _ = io.WriteString(c, "hello") // fails once the proxy has closed the connection
		requireClosedWithin(t, c, start, 200*time.Millisecond)
		require.Eventually(t, func() bool {
			s := stats(p)
			return s.Active == 0 && s.Connections[proxy.ResultDialError] == 1
		}, 5*time.Second, 10*time.Millisecond, "the connection did not end as dial-error")
		assert.Zero(t, srv.acceptedConns(), "the proxy connected to the let-go peer")
		assert.Zero(t, received.Load(), "bytes reached the let-go peer")
	})

	t.Run("retry", func(t *testing.T) {
		a, b := newPeer(t, addrA), newPeer(t, addrB)
		srvB, received := countingServer(t)
		d := newDialer()
		d.failTo(addrA)
		d.serve(addrB, srvB)
		sel := &abortingSelector{
			usable: map[wgdev.Key]bool{a.PublicKey: true, b.PublicKey: true},
			abort:  b.PublicKey,
		}
		p := startProxy(t, config(a, b), d, sel, proxy.Options{})
		sel.setProxy(p)

		// The round robin starts at A, whose dial fails; the retry picks B.
		start := time.Now()
		c := dialProxy(t, p)
		_, _ = io.WriteString(c, "hello") // fails once the proxy has closed the connection
		requireClosedWithin(t, c, start, 200*time.Millisecond)
		require.Eventually(t, func() bool {
			s := stats(p)
			return s.Active == 0 && s.Connections[proxy.ResultDialError] == 1
		}, 5*time.Second, 10*time.Millisecond, "the connection did not end as dial-error")
		assert.Equal(t, []netip.Addr{addrA}, d.dialed(), "the proxy dialed the let-go peer")
		assert.Zero(t, srvB.acceptedConns(), "the proxy connected to the let-go peer")
		assert.Zero(t, received.Load(), "bytes reached the let-go peer")
	})
}

func TestShutdownWaitsThenCloses(t *testing.T) {
	t.Run("an open connection", func(t *testing.T) {
		a := newPeer(t, addrA)
		d := newDialer()
		d.serve(addrA, startServer(t, echo))
		p := startProxy(t, config(a), d, newSelector(a), proxy.Options{})
		addr := p.Addr(siteName, portName).String()
		c := dialProxy(t, p)
		roundTrip(t, c, "hello")

		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- p.Shutdown(ctx) }()
		require.Eventually(t, func() bool {
			nc, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
			if err == nil {
				_ = nc.Close()
				return false
			}
			return errors.Is(err, syscall.ECONNREFUSED)
		}, 100*time.Millisecond, 5*time.Millisecond, "a new connect was not refused")

		err := <-done
		elapsed := time.Since(start)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.GreaterOrEqual(t, elapsed, 300*time.Millisecond)
		assert.Less(t, elapsed, time.Second)
		requireClosedWithin(t, c, time.Now(), 200*time.Millisecond)
		assert.Zero(t, stats(p).Active)
	})

	t.Run("no open connection", func(t *testing.T) {
		a := newPeer(t, addrA)
		p := startProxy(t, config(a), newDialer(), newSelector(a), proxy.Options{})

		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		require.NoError(t, p.Shutdown(ctx))
		assert.Less(t, time.Since(start), 100*time.Millisecond)
	})
}

func TestStartOpensAllOrNothing(t *testing.T) {
	// The second port is held open by the test for the whole test, so the
	// failure does not depend on a port staying free. The first port is a
	// free one the test finds; when another process takes it in the meantime,
	// Start fails on that port instead, and the test tries another.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = busy.Close() })
	busyPort := netip.MustParseAddrPort(busy.Addr().String()).Port()

	var (
		p    *proxy.Proxy
		free uint16
	)
	for range 5 {
		finder, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		free = netip.MustParseAddrPort(finder.Addr().String()).Port()
		require.NoError(t, finder.Close())

		cfg := sites.Config{Sites: []sites.Site{{
			Name: siteName, ServiceName: siteName,
			Ports: []sites.Port{
				{Name: portName, GatewayPort: free, TargetPort: targetPort},
				{Name: "alt", GatewayPort: busyPort, TargetPort: 8081},
			},
			Peers: []sites.Peer{newPeer(t, addrA)},
		}}}
		p = proxy.New(cfg, newDialer(), newSelector(), proxy.Options{ListenAddr: loopback, Logger: discard()})
		err = p.Start()
		require.Error(t, err)
		if strings.Contains(err.Error(), `port "alt"`) {
			assert.ErrorContains(t, err, `site "acme"`)
			break
		}
		p = nil // the free port was taken meanwhile
	}
	require.NotNil(t, p, "no free port for the first site port")
	assert.Nil(t, p.Addr(siteName, portName))
	again, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", free))
	require.NoError(t, err, "the first port's listener is still open")
	require.NoError(t, again.Close())

	// Once the busy port is free, Start opens both listeners; a second Start
	// fails.
	require.NoError(t, busy.Close())
	require.NoError(t, p.Start())
	t.Cleanup(func() { shutdownNow(p) })
	assert.Equal(t, fmt.Sprintf("127.0.0.1:%d", busyPort), p.Addr(siteName, "alt").String())
	assert.Error(t, p.Start(), "a second Start")
}

func TestMaxConnectionsCountsAllSites(t *testing.T) {
	a, b := newPeer(t, addrA), newPeer(t, addrB)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	d.serve(addrB, startServer(t, echo))
	cfg := sites.Config{Sites: []sites.Site{
		{
			Name: siteName, ServiceName: siteName, Peers: []sites.Peer{a},
			Ports: []sites.Port{{Name: portName, TargetPort: targetPort}},
		},
		{
			Name: "other", ServiceName: "other", Peers: []sites.Peer{b},
			Ports: []sites.Port{{Name: portName, TargetPort: targetPort}},
		},
	}}
	p := startProxy(t, cfg, d, newSelector(a, b), proxy.Options{MaxConnections: 3})
	for _, c := range []net.Conn{
		dialSite(t, p, siteName, portName), dialSite(t, p, siteName, portName), dialSite(t, p, "other", portName),
	} {
		roundTrip(t, c, "hold")
	}

	// A fourth connection is over the limit on either site.
	for _, site := range []string{siteName, "other"} {
		start := time.Now()
		extra := dialSite(t, p, site, portName)
		requireClosedWithin(t, extra, start, 200*time.Millisecond)
		require.Eventually(t, func() bool { return statsOf(p, site).Connections[proxy.ResultLimit] == 1 },
			5*time.Second, 10*time.Millisecond, "no limit counted for %s", site)
	}
	assert.Equal(t, 2, stats(p).Active)
	assert.Equal(t, 1, statsOf(p, "other").Active)
	assert.Len(t, d.dialed(), 3, "a connection over the limit is not dialed")
}

// twoSites is acme with the given site limit and other without one, each with
// one peer that echoes.
func twoSites(t *testing.T, acmeLimit, otherLimit int) (sites.Config, *dialer, *selector) {
	t.Helper()
	a, b := newPeer(t, addrA), newPeer(t, addrB)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	d.serve(addrB, startServer(t, echo))
	cfg := sites.Config{Sites: []sites.Site{
		{
			Name: siteName, ServiceName: siteName, Peers: []sites.Peer{a}, MaxConnections: acmeLimit,
			Ports: []sites.Port{{Name: portName, TargetPort: targetPort}},
		},
		{
			Name: "other", ServiceName: "other", Peers: []sites.Peer{b}, MaxConnections: otherLimit,
			Ports: []sites.Port{{Name: portName, TargetPort: targetPort}},
		},
	}}
	return cfg, d, newSelector(a, b)
}

func requireOneLimit(t *testing.T, p *proxy.Proxy, site string) {
	t.Helper()
	require.Eventually(t, func() bool { return statsOf(p, site).Connections[proxy.ResultLimit] == 1 },
		5*time.Second, 10*time.Millisecond, "no limit counted for %s", site)
}

func TestSiteLimit(t *testing.T) {
	cfg, d, sel := twoSites(t, 3, 0)
	p := startProxy(t, cfg, d, sel, proxy.Options{})
	held := make([]*net.TCPConn, 0, 3)
	for range 3 {
		c := dialSite(t, p, siteName, portName)
		roundTrip(t, c, "hold")
		held = append(held, c)
	}

	start := time.Now()
	extra := dialSite(t, p, siteName, portName)
	requireClosedWithin(t, extra, start, 200*time.Millisecond)
	requireOneLimit(t, p, siteName)
	assert.Len(t, d.dialed(), 3, "a connection over the limit is not dialed")

	// Another site is not affected.
	roundTrip(t, dialSite(t, p, "other", portName), "other")

	// Closing one frees its place.
	require.NoError(t, held[0].Close())
	require.Eventually(t, func() bool { return statsOf(p, siteName).Active == 2 },
		5*time.Second, 10*time.Millisecond, "the connection did not end")
	roundTrip(t, dialSite(t, p, siteName, portName), "again")
	assert.Equal(t, uint64(1), statsOf(p, siteName).Connections[proxy.ResultLimit])
}

func TestSiteLimitDefault(t *testing.T) {
	cfg, d, sel := twoSites(t, 0, 0)
	p := startProxy(t, cfg, d, sel, proxy.Options{})
	for range sites.DefaultMaxConnections {
		roundTrip(t, dialSite(t, p, siteName, portName), "hold")
	}
	assert.Equal(t, sites.DefaultMaxConnections, statsOf(p, siteName).Active)

	start := time.Now()
	extra := dialSite(t, p, siteName, portName)
	requireClosedWithin(t, extra, start, 200*time.Millisecond)
	requireOneLimit(t, p, siteName)
}

func TestPodLimitStillApplies(t *testing.T) {
	cfg, d, sel := twoSites(t, 10, 10)
	p := startProxy(t, cfg, d, sel, proxy.Options{MaxConnections: 4})
	for _, site := range []string{siteName, "other", siteName, "other"} {
		roundTrip(t, dialSite(t, p, site, portName), "hold")
	}

	start := time.Now()
	extra := dialSite(t, p, siteName, portName)
	requireClosedWithin(t, extra, start, 200*time.Millisecond)
	requireOneLimit(t, p, siteName)
	assert.Len(t, d.dialed(), 4)
}

func TestLimitLogNamesTheLimit(t *testing.T) {
	cfg, d, sel := twoSites(t, 1, 0)
	var buf logBuffer
	p := startProxy(t, cfg, d, sel, proxy.Options{
		MaxConnections: 2,
		Logger:         slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	roundTrip(t, dialSite(t, p, siteName, portName), "hold")
	roundTrip(t, dialSite(t, p, "other", portName), "hold")
	requireClosedWithin(t, dialSite(t, p, siteName, portName), time.Now(), 200*time.Millisecond)
	requireClosedWithin(t, dialSite(t, p, "other", portName), time.Now(), 200*time.Millisecond)
	requireOneLimit(t, p, siteName)
	requireOneLimit(t, p, "other")

	got := map[string]string{}
	for _, r := range buf.records(t) {
		if r["reason"] == proxy.ResultLimit {
			got[r["site"].(string)], _ = r["limit"].(string)
		}
	}
	assert.Equal(t, map[string]string{siteName: "site", "other": "pod"}, got)
}

func TestRoundRobinIsSharedAcrossPorts(t *testing.T) {
	a, b := newPeer(t, addrA), newPeer(t, addrB)
	d := newDialer()
	for _, addr := range []netip.Addr{addrA, addrB} {
		d.serveAt(addr, targetPort, startServer(t, echo))
		d.serveAt(addr, 8081, startServer(t, echo))
	}
	cfg := sites.Config{Sites: []sites.Site{{
		Name: siteName, ServiceName: siteName, Peers: []sites.Peer{a, b},
		Ports: []sites.Port{
			{Name: portName, TargetPort: targetPort},
			{Name: "alt", TargetPort: 8081},
		},
	}}}
	p := startProxy(t, cfg, d, always{}, proxy.Options{})

	// The position belongs to the site, so the ports take turns on it.
	for _, port := range []string{portName, "alt", portName, "alt", "alt", portName} {
		c := dialSite(t, p, siteName, port)
		roundTrip(t, c, "hello")
		require.NoError(t, c.Close())
	}
	assert.Equal(t, []netip.Addr{addrA, addrB, addrA, addrB, addrA, addrB}, d.dialed())
}

func TestSnapshotOrder(t *testing.T) {
	a := newPeer(t, addrA)
	// Names that do not sort the way they are configured.
	cfg := sites.Config{Sites: []sites.Site{
		{
			Name: "zeta", ServiceName: "zeta", Peers: []sites.Peer{a},
			Ports: []sites.Port{{Name: "b", TargetPort: 1}, {Name: "a", TargetPort: 2}},
		},
		{
			Name: "alpha", ServiceName: "alpha", Peers: []sites.Peer{a},
			Ports: []sites.Port{{Name: "z", TargetPort: 3}, {Name: "m", TargetPort: 4}},
		},
	}}
	p := proxy.New(cfg, newDialer(), newSelector(), proxy.Options{ListenAddr: loopback, Logger: discard()})

	snapshot := p.Snapshot()
	got := make([]string, 0, len(snapshot))
	for _, s := range snapshot {
		got = append(got, s.Site+"/"+s.Port)
	}
	assert.Equal(t, []string{"zeta/b", "zeta/a", "alpha/z", "alpha/m"}, got)
}

// blockingDialer holds every dial until its context ends.
type blockingDialer struct {
	started chan struct{} // receives once per dial
}

func (d blockingDialer) DialContext(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
	d.started <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestShutdownCancelsADialingConnection(t *testing.T) {
	a := newPeer(t, addrA)
	dl := blockingDialer{started: make(chan struct{}, 1)}
	// A dial timeout far above the test's bounds: only Shutdown can end the dial.
	p := startProxy(t, config(a), dl, newSelector(a), proxy.Options{DialTimeout: time.Minute})

	c := dialProxy(t, p)
	select {
	case <-dl.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy did not dial")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := p.Shutdown(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second, "Shutdown waited for the dial timeout")
	requireClosedWithin(t, c, start, 5*time.Second)
	s := stats(p)
	assert.Zero(t, s.Active)
	assert.Equal(t, uint64(1), s.Connections[proxy.ResultDialError])
}

// retryDialer fails the dial to A and holds the dial to B until its context
// ends, which is what Abort or Shutdown does to it.
type retryDialer struct {
	*dialer
	dialingB chan struct{} // receives once B's dial has started
}

func (d retryDialer) DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	if addr.Addr() == addrA {
		return d.dialer.DialContext(ctx, addr)
	}
	d.mu.Lock()
	d.calls = append(d.calls, addr.Addr())
	d.mu.Unlock()
	d.dialingB <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

// The dial of A fails and the retry dials B; an Abort of B while that second
// dial runs closes the caller's connection and cancels the dial. B stays
// usable in the selector, so only Abort can end the retry early.
func TestAbortDuringRetry(t *testing.T) {
	a, b := newPeer(t, addrA), newPeer(t, addrB)
	d := newDialer()
	d.failTo(addrA)
	// A dial timeout far above the test's bounds: only Abort can end the dial.
	dl := retryDialer{dialer: d, dialingB: make(chan struct{}, 1)}
	p := startProxy(t, config(a, b), dl, newSelector(a, b), proxy.Options{DialTimeout: time.Minute})

	// The round robin starts at A, whose dial fails; the retry picks B.
	c := dialProxy(t, p)
	select {
	case <-dl.dialingB:
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy did not retry on B")
	}
	start := time.Now()
	p.Abort(b.PublicKey)
	requireClosedWithin(t, c, start, 200*time.Millisecond)
	require.Eventually(t, func() bool {
		s := stats(p)
		return s.Active == 0 && s.Connections[proxy.ResultDialError] == 1
	}, 5*time.Second, 10*time.Millisecond, "the aborted connection did not end as dial-error")
	assert.Equal(t, []netip.Addr{addrA, addrB}, d.dialed(), "no further dial after the abort")
}

// freePort returns a port nothing listens on at the moment.
func freePort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := netip.MustParseAddrPort(ln.Addr().String()).Port()
	require.NoError(t, ln.Close())
	return port
}

// siteWith is a site whose ports echo through the peer.
func siteWith(name string, peer sites.Peer, ports ...sites.Port) sites.Site {
	return sites.Site{Name: name, ServiceName: name, Peers: []sites.Peer{peer}, Ports: ports}
}

func httpPort() sites.Port { return sites.Port{Name: portName, TargetPort: targetPort} }

func TestSetConfigOpensAndCloses(t *testing.T) {
	a, b, c := newPeer(t, addrA), newPeer(t, addrB), newPeer(t, addrC)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	d.serve(addrB, startServer(t, echo))
	d.serve(addrC, startServer(t, echo))
	sel := newSelector(a, b, c)
	cfg := sites.Config{Sites: []sites.Site{siteWith(siteName, a, httpPort()), siteWith("third", c, httpPort())}}
	p := startProxy(t, cfg, d, sel, proxy.Options{})
	acmeConn, thirdConn := dialSite(t, p, siteName, portName), dialSite(t, p, "third", portName)
	roundTrip(t, acmeConn, "acme")
	roundTrip(t, thirdConn, "third")
	acmeAddr := p.Addr(siteName, portName).String()

	stop := make(chan struct{})
	thirdErr := make(chan error, 1)
	var ticks atomic.Int64
	go func() {
		defer close(thirdErr)
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
			if err := echoOnce(thirdConn, "tick"); err != nil {
				thirdErr <- err
				return
			}
			ticks.Add(1)
		}
	}()

	start := time.Now()
	require.NoError(t, p.SetConfig(sites.Config{Sites: []sites.Site{siteWith("other", b, httpPort()), siteWith("third", c, httpPort())}}))
	roundTrip(t, dialSite(t, p, "other", portName), "other")
	requireClosedWithin(t, acmeConn, start, time.Second)
	_, err := net.DialTimeout("tcp", acmeAddr, time.Second)
	require.Error(t, err, "acme's listener is closed")
	assert.Nil(t, p.Addr(siteName, portName))

	// Three more echoes of third's connection after the change.
	seen := ticks.Load()
	require.Eventually(t, func() bool { return ticks.Load() >= seen+3 }, 5*time.Second, 10*time.Millisecond)
	close(stop)
	require.NoError(t, <-thirdErr, "third's connection stayed open")
	roundTrip(t, thirdConn, "still")
}

// echoOnce sends msg on c and reads it back.
func echoOnce(c net.Conn, msg string) error {
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if _, err := io.WriteString(c, msg); err != nil {
		return err
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(c, got); err != nil {
		return err
	}
	if string(got) != msg {
		return fmt.Errorf("got %q, want %q", got, msg)
	}
	return nil
}

func TestSetConfigIsAllOrNothing(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = busy.Close() })
	busyPort := netip.MustParseAddrPort(busy.Addr().String()).Port()

	a := newPeer(t, addrA)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	cfg := sites.Config{Sites: []sites.Site{siteWith(siteName, a, httpPort())}}
	p := startProxy(t, cfg, d, newSelector(a), proxy.Options{})
	conn := dialProxy(t, p)
	roundTrip(t, conn, "before")

	// "fresh" opens first, in file order, and must be closed again.
	free := freePort(t)
	next := sites.Config{Sites: []sites.Site{siteWith(siteName, a,
		sites.Port{Name: portName, TargetPort: targetPort},
		sites.Port{Name: "fresh", GatewayPort: free, TargetPort: targetPort},
		sites.Port{Name: "taken", GatewayPort: busyPort, TargetPort: targetPort},
	)}}
	err = p.SetConfig(next)
	require.ErrorContains(t, err, `port "taken"`)
	assert.ErrorContains(t, err, `site "acme"`)

	roundTrip(t, conn, "after")
	roundTrip(t, dialProxy(t, p), "new connection")
	assert.Nil(t, p.Addr(siteName, "fresh"))
	again, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", free))
	require.NoError(t, err, "the listener opened before the failure is closed")
	require.NoError(t, again.Close())
}

// allUsable makes every peer usable on every port.
type allUsable struct{}

func (allUsable) Usable(wgdev.Key, string) bool { return true }

func TestSetConfigMovesAGatewayPort(t *testing.T) {
	a := newPeer(t, addrA)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	old, moved := freePort(t), freePort(t)
	altPort := freePort(t)
	mk := func(httpPort uint16) sites.Config {
		return sites.Config{Sites: []sites.Site{siteWith(siteName, a,
			sites.Port{Name: portName, GatewayPort: httpPort, TargetPort: targetPort},
			sites.Port{Name: "alt", GatewayPort: altPort, TargetPort: targetPort},
		)}}
	}
	p := startProxy(t, mk(old), d, allUsable{}, proxy.Options{})
	httpConn, altConn := dialSite(t, p, siteName, portName), dialSite(t, p, siteName, "alt")
	roundTrip(t, httpConn, "http")
	roundTrip(t, altConn, "alt")

	start := time.Now()
	require.NoError(t, p.SetConfig(mk(moved)))
	requireClosedWithin(t, httpConn, start, time.Second)
	_, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", old), time.Second)
	require.Error(t, err, "the old gateway port refuses")
	roundTrip(t, dialSite(t, p, siteName, portName), "moved")
	assert.Equal(t, fmt.Sprintf("127.0.0.1:%d", moved), p.Addr(siteName, portName).String())
	roundTrip(t, altConn, "alt again")
}

func TestSetConfigChangesLimits(t *testing.T) {
	cfg, d, sel := twoSites(t, 3, 0)
	p := startProxy(t, cfg, d, sel, proxy.Options{})
	first, second := dialSite(t, p, siteName, portName), dialSite(t, p, siteName, portName)
	roundTrip(t, first, "one")
	roundTrip(t, second, "two")

	cfg.Sites[0].MaxConnections = 1
	require.NoError(t, p.SetConfig(cfg))
	roundTrip(t, first, "one again")
	roundTrip(t, second, "two again")
	assert.Equal(t, 2, stats(p).Active)

	start := time.Now()
	refused := dialSite(t, p, siteName, portName)
	requireClosedWithin(t, refused, start, 200*time.Millisecond)
	requireOneLimit(t, p, siteName)

	// Below the limit again once both are closed, a new connection fits.
	require.NoError(t, first.Close())
	require.NoError(t, second.Close())
	require.Eventually(t, func() bool { return stats(p).Active == 0 }, 5*time.Second, 10*time.Millisecond)
	roundTrip(t, dialSite(t, p, siteName, portName), "fits")
}

// reuseSetup starts acme with the ports http and alt on free gateway ports,
// both answered, and an open connection on each.
func reuseSetup(t *testing.T) (p *proxy.Proxy, a sites.Peer, httpGW, altGW uint16, httpConn, altConn *net.TCPConn) {
	t.Helper()
	a = newPeer(t, addrA)
	d := newDialer()
	d.serve(addrA, startServer(t, echo))
	httpGW, altGW = freePort(t), freePort(t)
	p = startProxy(t, reuseConfig(a, sites.Port{Name: portName, GatewayPort: httpGW, TargetPort: targetPort},
		sites.Port{Name: "alt", GatewayPort: altGW, TargetPort: targetPort}), d, allUsable{}, proxy.Options{})
	httpConn, altConn = dialSite(t, p, siteName, portName), dialSite(t, p, siteName, "alt")
	roundTrip(t, httpConn, "http")
	roundTrip(t, altConn, "alt")
	return p, a, httpGW, altGW, httpConn, altConn
}

func reuseConfig(a sites.Peer, ports ...sites.Port) sites.Config {
	return sites.Config{Sites: []sites.Site{siteWith(siteName, a, ports...)}}
}

func TestSetConfigReusesARenamedPortsGatewayPort(t *testing.T) {
	p, a, httpGW, altGW, httpConn, altConn := reuseSetup(t)
	start := time.Now()
	require.NoError(t, p.SetConfig(reuseConfig(a,
		sites.Port{Name: "web", GatewayPort: httpGW, TargetPort: targetPort},
		sites.Port{Name: "alt", GatewayPort: altGW, TargetPort: targetPort})))
	requireClosedWithin(t, httpConn, start, time.Second)
	roundTrip(t, dialSite(t, p, siteName, "web"), "web")
	assert.Nil(t, p.Addr(siteName, portName))
	roundTrip(t, altConn, "alt again")
}

func TestSetConfigSwapsGatewayPorts(t *testing.T) {
	p, a, httpGW, altGW, _, _ := reuseSetup(t)
	require.NoError(t, p.SetConfig(reuseConfig(a,
		sites.Port{Name: portName, GatewayPort: altGW, TargetPort: targetPort},
		sites.Port{Name: "alt", GatewayPort: httpGW, TargetPort: targetPort})))
	roundTrip(t, dialSite(t, p, siteName, portName), "http")
	roundTrip(t, dialSite(t, p, siteName, "alt"), "alt")
	assert.Equal(t, fmt.Sprintf("127.0.0.1:%d", altGW), p.Addr(siteName, portName).String())
}

func TestSetConfigFailureAfterReuseKeepsTheRest(t *testing.T) {
	p, a, httpGW, altGW, httpConn, altConn := reuseSetup(t)
	// "gone" is removed by the failing call and nobody takes its gateway port.
	goneGW := freePort(t)
	require.NoError(t, p.SetConfig(reuseConfig(a,
		sites.Port{Name: portName, GatewayPort: httpGW, TargetPort: targetPort},
		sites.Port{Name: "alt", GatewayPort: altGW, TargetPort: targetPort},
		sites.Port{Name: "gone", GatewayPort: goneGW, TargetPort: targetPort})))
	goneConn := dialSite(t, p, siteName, "gone")
	roundTrip(t, goneConn, "gone")
	// Two new ports ask for the freed gateway port, so the second open fails
	// after the old port is closed.
	start := time.Now()
	err := p.SetConfig(reuseConfig(a,
		sites.Port{Name: "web", GatewayPort: httpGW, TargetPort: targetPort},
		sites.Port{Name: "web2", GatewayPort: httpGW, TargetPort: targetPort},
		sites.Port{Name: "alt", GatewayPort: altGW, TargetPort: targetPort}))
	require.ErrorContains(t, err, `port "web2"`)
	requireClosedWithin(t, httpConn, start, time.Second)
	requireClosedWithin(t, goneConn, start, time.Second)
	_, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", goneGW), time.Second)
	require.Error(t, dialErr, "the removed port's listener is closed although its gateway port is not reused")
	assert.Nil(t, p.Addr(siteName, "gone"))
	assert.Nil(t, p.Addr(siteName, portName))
	assert.Nil(t, p.Addr(siteName, "web"), "what this call opened is closed again")
	roundTrip(t, altConn, "alt again")
	roundTrip(t, dialSite(t, p, siteName, "alt"), "alt new")

	require.NoError(t, p.SetConfig(reuseConfig(a,
		sites.Port{Name: "web", GatewayPort: httpGW, TargetPort: targetPort},
		sites.Port{Name: "alt", GatewayPort: altGW, TargetPort: targetPort})))
	roundTrip(t, dialSite(t, p, siteName, "web"), "web")
	roundTrip(t, altConn, "alt still")
}

// Config follows what the proxy serves: the configuration of New or of the
// last SetConfig that succeeded; after a failed one, the old configuration
// without the ports that call closed, and without a site left with none.
func TestConfigFollowsWhatIsServed(t *testing.T) {
	a, c := newPeer(t, addrA), newPeer(t, addrC)
	httpGW, altGW := freePort(t), freePort(t)
	alt := sites.Port{Name: "alt", GatewayPort: altGW, TargetPort: targetPort}
	cfg := sites.Config{Sites: []sites.Site{
		siteWith(siteName, a, sites.Port{Name: portName, GatewayPort: httpGW, TargetPort: targetPort}, alt),
		siteWith("third", c, sites.Port{Name: portName, GatewayPort: freePort(t), TargetPort: targetPort}),
	}}
	p := startProxy(t, cfg, newDialer(), allUsable{}, proxy.Options{})
	assert.Equal(t, cfg, p.Config())

	// Two new ports ask for http's freed gateway port, so the second open
	// fails after http is closed. The call also removes the site third.
	web := sites.Port{Name: "web", GatewayPort: httpGW, TargetPort: targetPort}
	web2 := sites.Port{Name: "web2", GatewayPort: httpGW, TargetPort: targetPort}
	err := p.SetConfig(sites.Config{Sites: []sites.Site{siteWith(siteName, a, web, web2, alt)}})
	require.ErrorContains(t, err, `port "web2"`)
	assert.Equal(t, sites.Config{Sites: []sites.Site{siteWith(siteName, a, alt)}}, p.Config())

	next := sites.Config{Sites: []sites.Site{siteWith(siteName, a, web, alt)}}
	require.NoError(t, p.SetConfig(next))
	assert.Equal(t, next, p.Config())
}
