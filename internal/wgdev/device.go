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

package wgdev

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"

	"github.com/bluedynamics/cloud-dialin/internal/netstack"
)

const defaultMTU = 1420

// Config configures a Device.
type Config struct {
	// PrivateKey is the device's own key.
	PrivateKey PrivateKey
	// ListenPort is the UDP port the device listens on.
	ListenPort int
	// Address is the device's address in the tunnel; its prefix is the tunnel subnet.
	Address netip.Prefix
	// MTU of the tunnel; 0 means 1420.
	MTU int
	// Bind is the datagram transport; nil means the standard UDP bind.
	Bind conn.Bind
	// WatchEndpoints lists the peer endpoints ("ip:port") whose datagrams
	// WaitForSource can report.
	WatchEndpoints []string
	// Logger receives wireguard-go's log lines; nil discards them.
	Logger *slog.Logger
	// MayInitiate decides whether a handshake initiation may leave for dst,
	// an endpoint with any IPv4-mapped address unmapped. The device leaves
	// out the initiations it refuses and counts them in BlockedInitiations.
	// It runs on wireguard-go's send path, so it must neither block nor call
	// the device. nil lets every initiation pass.
	MayInitiate func(dst netip.AddrPort) bool
}

// Device is a userspace WireGuard device on a gVisor netstack. It needs no
// privileges and no kernel interface. A peer has no endpoint until
// SetEndpoint sets one or an authenticated datagram of the peer, such as its
// handshake initiation, arrives from it.
type Device struct {
	dev    *device.Device
	tnet   *netstack.Net
	bind   *wrappedBind
	watch  *watcher
	health *health

	closeOnce sync.Once
}

// New creates the device, sets its private key and listen port, and brings it up.
func New(cfg Config) (*Device, error) {
	mtu := cfg.MTU
	if mtu == 0 {
		mtu = defaultMTU
	}
	bind := cfg.Bind
	if bind == nil {
		bind = conn.NewStdNetBind()
	}
	w, err := newWatcher(cfg.WatchEndpoints)
	if err != nil {
		return nil, err
	}
	tun, tnet, err := netstack.CreateNetTUN([]netip.Addr{cfg.Address.Addr()}, mtu)
	if err != nil {
		return nil, fmt.Errorf("create netstack TUN: %w", err)
	}
	h := newHealth(cfg.Logger)
	wb := &wrappedBind{Bind: bind, w: w, h: h, mayInitiate: cfg.MayInitiate}
	dev := device.NewDevice(tun, wb, deviceLogger(cfg.Logger))
	// device.Close also closes the TUN.
	ipc := fmt.Sprintf("private_key=%s\nlisten_port=%d\n", cfg.PrivateKey.Hex(), cfg.ListenPort)
	if err := dev.IpcSet(ipc); err != nil {
		dev.Close()
		return nil, fmt.Errorf("configure device: %w", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, fmt.Errorf("bring device up: %w", err)
	}
	return &Device{dev: dev, tnet: tnet, bind: wb, watch: w, health: h}, nil
}

// BlockedInitiations returns the number of handshake initiations that
// Config.MayInitiate kept from leaving. wireguard-go counts them as sent, in
// the peer's tx_bytes as well.
func (d *Device) BlockedInitiations() uint64 {
	return d.bind.blocked.Load()
}

// noEndpoint ends wireguard-go's error for a send to a peer without endpoint
// (device/peer.go, SendBuffers).
const noEndpoint = "no known endpoint for peer"

// deviceLogger adapts wireguard-go's logger to slog. A send to a peer without
// endpoint is logged at Debug, not at Error: no peer gets an endpoint from
// configuration and ResetPeer drops it, so such a send is expected, for
// example the handshake initiation that a dial without session starts (W6),
// which wireguard-go then repeats.
func deviceLogger(l *slog.Logger) *device.Logger {
	if l == nil {
		l = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &device.Logger{
		Verbosef: func(format string, args ...any) {
			if l.Enabled(context.Background(), slog.LevelDebug) {
				l.Debug(fmt.Sprintf(format, args...))
			}
		},
		Errorf: func(format string, args ...any) {
			msg := fmt.Sprintf(format, args...)
			if strings.HasSuffix(msg, noEndpoint) {
				l.Debug(msg)
				return
			}
			l.Error(msg)
		},
	}
}

// AddPeer adds a peer without endpoint and keepalive, or replaces the allowed
// IPs of an existing one.
func (d *Device) AddPeer(pub Key, allowed netip.Prefix) error {
	if err := d.dev.IpcSet(peerConfig(pub, allowed)); err != nil {
		return fmt.Errorf("add peer %s: %w", pub, err)
	}
	return nil
}

// RemovePeer removes a peer.
func (d *Device) RemovePeer(pub Key) error {
	if err := d.dev.IpcSet(removePeerConfig(pub)); err != nil {
		return fmt.Errorf("remove peer %s: %w", pub, err)
	}
	return nil
}

// ResetPeer removes a peer and adds it again with the allowed IPs given, in
// one configuration change. The peer loses its endpoint, its session and its
// timers, so the device sends nothing more to it: a send without a session
// starts a handshake, and that has nowhere to go until an authenticated
// datagram from the peer sets an endpoint again. Its counters start from 0.
// A peer the device does not have is added.
func (d *Device) ResetPeer(pub Key, allowed netip.Prefix) error {
	if err := d.dev.IpcSet(resetPeerConfig(pub, allowed)); err != nil {
		return fmt.Errorf("reset peer %s: %w", pub, err)
	}
	return nil
}

// SetEndpoint sets the endpoint of an existing peer.
func (d *Device) SetEndpoint(pub Key, endpoint string) error {
	if err := d.dev.IpcSet(endpointConfig(pub, endpoint)); err != nil {
		return fmt.Errorf("set endpoint %q of peer %s: %w", endpoint, pub, err)
	}
	return nil
}

// Endpoint returns the current endpoint of a peer, "" while the device holds
// none. It returns an error when the peer is not configured.
func (d *Device) Endpoint(pub Key) (string, error) {
	peers, err := d.Peers()
	if err != nil {
		return "", err
	}
	for _, p := range peers {
		if p.PublicKey == pub {
			return p.Endpoint, nil
		}
	}
	return "", fmt.Errorf("endpoint of peer %s: peer not configured", pub)
}

// Peers returns the statistics of all peers.
func (d *Device) Peers() ([]PeerStats, error) {
	dump, err := d.dev.IpcGet()
	if err != nil {
		return nil, fmt.Errorf("read device state: %w", err)
	}
	return parsePeers(dump)
}

// DialContext opens a TCP connection through the tunnel. Its errors are the
// netstack's, unchanged: one that wraps netstack.ErrRefused when the remote
// answered with a reset, the context's error when ctx ended first.
func (d *Device) DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	c, err := d.tnet.DialContextTCPAddrPort(ctx, addr)
	if err != nil {
		return nil, err // not c: a nil *gonet.TCPConn would be a non-nil net.Conn
	}
	return c, nil
}

// Close stops the device and its netstack. It is safe to call more than once.
func (d *Device) Close() error {
	d.closeOnce.Do(func() {
		d.dev.Close()
	})
	return nil
}

// Healthy reports whether the device still receives. It turns false, for
// good, when a receive routine of wireguard-go ended before Close: wireguard-go
// ends it silently on net.ErrClosed, on a non-temporary net.Error and on the
// 11th error in a row, and the device then drops all traffic on that socket.
func (d *Device) Healthy() bool {
	return d.health.healthy()
}
