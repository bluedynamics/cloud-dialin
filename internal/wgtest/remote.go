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

// Package wgtest provides test helpers that emulate a stock WireGuard client.
package wgtest

import (
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/bluedynamics/cloud-dialin/internal/netstack"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// SessionTimeout bounds a test's wait for a tunnel: two wireguard-go handshake
// retry intervals (RekeyTimeout, 5 s), so a lost or crossed first handshake
// still fits.
const SessionTimeout = 10 * time.Second

// WaitForSession waits up to SessionTimeout until dev reports a handshake with
// peer. On the responder side wireguard-go records the handshake only when the
// initiator's first data packet confirms the session, so a dial from dev after
// this does not start a handshake initiation that crosses the peer's.
func WaitForSession(t testing.TB, dev *wgdev.Device, peer wgdev.Key) {
	t.Helper()
	require.Eventually(t, func() bool {
		peers, err := dev.Peers()
		if err != nil {
			return false
		}
		for _, p := range peers {
			if p.PublicKey == peer && !p.LastHandshake.IsZero() {
				return true
			}
		}
		return false
	}, SessionTimeout, 50*time.Millisecond, "no confirmed session with peer %s", peer)
}

// RemoteConfig describes the remote and the one gateway peer it dials.
type RemoteConfig struct {
	Key        wgdev.PrivateKey
	GatewayKey wgdev.Key
	// Address is the remote's tunnel address; GatewayAddress the gateway's.
	Address, GatewayAddress netip.Addr
	// GatewayEndpoint is the gateway's UDP endpoint, as in a client's wg config.
	GatewayEndpoint string
	// Keepalive is the persistent keepalive interval, rounded down to whole
	// seconds; 0 turns it off. A keepalive below one second fails the test.
	Keepalive time.Duration
}

// Remote is a raw wireguard-go device with one peer, configured like a stock
// client. It is not a wgdev.Device.
type Remote struct {
	cfg  RemoteConfig
	dev  *device.Device
	tnet *netstack.Net
	once sync.Once
}

// NewRemote starts a remote on bind and registers its cleanup with t.
func NewRemote(t testing.TB, bind conn.Bind, cfg RemoteConfig) *Remote {
	t.Helper()
	ipc := cfg.ipc(t, netip.PrefixFrom(cfg.GatewayAddress, 32))
	tun, tnet, err := netstack.CreateNetTUN([]netip.Addr{cfg.Address}, 1420)
	if err != nil {
		t.Fatalf("create remote netstack: %v", err)
	}
	r := &Remote{cfg: cfg, dev: startDevice(t, tun, bind, ipc), tnet: tnet}
	t.Cleanup(r.Close)
	return r
}

// ipc returns the device configuration of a stock client with one peer, the
// gateway, that routes the addresses in allowed through the tunnel. WireGuard
// counts the keepalive in whole seconds, so it fails the test for a keepalive
// that would silently turn into 0.
func (cfg RemoteConfig) ipc(t testing.TB, allowed netip.Prefix) string {
	t.Helper()
	if cfg.Keepalive != 0 && cfg.Keepalive < time.Second {
		t.Fatalf("remote keepalive %v: below one second, which WireGuard turns off", cfg.Keepalive)
	}
	return fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=%s\nallowed_ip=%s\npersistent_keepalive_interval=%d\n",
		cfg.Key.Hex(), cfg.GatewayKey.Hex(), cfg.GatewayEndpoint, allowed, int(cfg.Keepalive/time.Second))
}

// startDevice starts a silent wireguard-go device on tun and bind with the
// configuration ipc. It closes the device, and with it tun, when that fails.
func startDevice(t testing.TB, tun wgtun.Device, bind conn.Bind, ipc string) *device.Device {
	t.Helper()
	dev := device.NewDevice(tun, bind, device.NewLogger(device.LogLevelSilent, ""))
	if err := dev.IpcSet(ipc); err != nil {
		dev.Close()
		t.Fatalf("configure remote: %v", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		t.Fatalf("bring remote up: %v", err)
	}
	return dev
}

// Serve accepts TCP connections on Address:port in the remote's netstack and
// closes each one at once. It stops when the test ends.
func (r *Remote) Serve(t testing.TB, port uint16) {
	t.Helper()
	r.serve(t, port, func(net.Conn) {})
}

// ServeEcho accepts TCP connections on Address:port in the remote's netstack
// and echoes on each until the caller closes it. It stops when the test ends.
func (r *Remote) ServeEcho(t testing.TB, port uint16) {
	t.Helper()
	r.serve(t, port, func(c net.Conn) { _, _ = io.Copy(c, c) })
}

// ServeEchoUntilStopped is ServeEcho and returns a function that closes the
// listener and the connections still open, so later dials are refused. It is
// safe to call more than once.
func (r *Remote) ServeEchoUntilStopped(t testing.TB, port uint16) (stop func()) {
	t.Helper()
	return r.serve(t, port, func(c net.Conn) { _, _ = io.Copy(c, c) })
}

// ServeText accepts TCP connections on Address:port in the remote's netstack,
// writes text to each and closes it. It stops when the test ends.
func (r *Remote) ServeText(t testing.TB, port uint16, text string) {
	t.Helper()
	r.serve(t, port, func(c net.Conn) { _, _ = io.WriteString(c, text) })
}

// ServeFunc accepts TCP connections on Address:port in the remote's netstack,
// runs handle for each in a goroutine of its own and closes the connection
// after it. It stops when the test ends.
func (r *Remote) ServeFunc(t testing.TB, port uint16, handle func(net.Conn)) {
	t.Helper()
	r.serve(t, port, handle)
}

// serve accepts TCP connections on Address:port in the remote's netstack and
// runs handle for each in a goroutine of its own, then closes the connection.
// When the test ends it closes the listener and the connections still open,
// and waits for the handlers.
func (r *Remote) serve(t testing.TB, port uint16, handle func(net.Conn)) (stop func()) {
	t.Helper()
	ln, err := r.tnet.ListenTCPAddrPort(netip.AddrPortFrom(r.cfg.Address, port))
	if err != nil {
		t.Fatalf("listen on remote port %d: %v", port, err)
	}
	var (
		mu       sync.Mutex
		open     = map[net.Conn]struct{}{}
		handlers sync.WaitGroup
		accepted = make(chan struct{})
	)
	go func() {
		defer close(accepted)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			open[c] = struct{}{}
			mu.Unlock()
			handlers.Go(func() {
				handle(c)
				_ = c.Close()
				mu.Lock()
				delete(open, c)
				mu.Unlock()
			})
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			_ = ln.Close()
			// The accept loop has ended once accepted is closed, so no
			// connection joins open after the loop below.
			<-accepted
			mu.Lock()
			for c := range open {
				_ = c.Close()
			}
			mu.Unlock()
			handlers.Wait()
		})
	}
	t.Cleanup(stop)
	return stop
}

// Close stops the remote's device. It is safe to call more than once.
func (r *Remote) Close() {
	r.once.Do(func() {
		r.dev.Close()
	})
}
