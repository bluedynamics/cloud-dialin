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

package wgtest_test

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/conn"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

const echoPort = 8080

var (
	gwSource = netip.MustParseAddrPort("192.0.2.1:51820")
	gwAddr   = netip.MustParseAddr("10.33.0.1")
	source5  = netip.MustParseAddrPort("198.51.100.5:4000")
	source6  = netip.MustParseAddrPort("198.51.100.6:4000")
	addr5    = netip.MustParseAddr("10.33.0.5")
	addr6    = netip.MustParseAddr("10.33.0.6")
)

// testnet is a gateway device on a Network.
type testnet struct {
	net   *wgtest.Network
	gw    *wgdev.Device
	gwKey wgdev.PrivateKey
}

func newTestnet(t *testing.T) *testnet {
	t.Helper()
	n := wgtest.NewNetwork()
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	gw, err := wgdev.New(wgdev.Config{
		PrivateKey: key,
		ListenPort: int(gwSource.Port()),
		Address:    netip.PrefixFrom(gwAddr, 24),
		Bind:       n.Bind(gwSource),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	return &testnet{net: n, gw: gw, gwKey: key}
}

// remoteConfig adds a peer with the tunnel address addr to the gateway and
// returns the configuration of a remote that dials the gateway with a
// keepalive of 1 s.
func (tn *testnet) remoteConfig(t *testing.T, addr netip.Addr) wgtest.RemoteConfig {
	t.Helper()
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	require.NoError(t, tn.gw.AddPeer(key.PublicKey(), netip.PrefixFrom(addr, 32)))
	return wgtest.RemoteConfig{
		Key:             key,
		GatewayKey:      tn.gwKey.PublicKey(),
		Address:         addr,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: gwSource.String(),
		Keepalive:       time.Second,
	}
}

// addRemote starts a remote at source with the tunnel address addr that
// echoes on echoPort, and waits for its session.
func (tn *testnet) addRemote(t *testing.T, source netip.AddrPort, addr netip.Addr) wgdev.Key {
	t.Helper()
	cfg := tn.remoteConfig(t, addr)
	wgtest.NewRemote(t, tn.net.Bind(source), cfg).ServeEcho(t, echoPort)
	wgtest.WaitForSession(t, tn.gw, cfg.Key.PublicKey())
	return cfg.Key.PublicKey()
}

// echo sends "ping" through the gateway to addr:echoPort and returns the answer.
func echo(gw *wgdev.Device, addr netip.Addr, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c, err := gw.DialContext(ctx, netip.AddrPortFrom(addr, echoPort))
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	if _, err := io.WriteString(c, "ping"); err != nil {
		return "", err
	}
	buf := make([]byte, len("ping"))
	if _, err := io.ReadFull(c, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

// peer returns the gateway's statistics of a peer, false while they cannot be read.
func peer(gw *wgdev.Device, pub wgdev.Key) (wgdev.PeerStats, bool) {
	peers, err := gw.Peers()
	if err != nil {
		return wgdev.PeerStats{}, false
	}
	for _, p := range peers {
		if p.PublicKey == pub {
			return p, true
		}
	}
	return wgdev.PeerStats{}, false
}

func TestNetworkCarriesATunnel(t *testing.T) {
	tn := newTestnet(t)
	pub5 := tn.addRemote(t, source5, addr5)
	pub6 := tn.addRemote(t, source6, addr6)

	for _, addr := range []netip.Addr{addr5, addr6} {
		got, err := echo(tn.gw, addr, 5*time.Second)
		require.NoError(t, err, "echo through %s", addr)
		assert.Equal(t, "ping", got)
	}
	p5, ok := peer(tn.gw, pub5)
	require.True(t, ok)
	assert.Equal(t, "198.51.100.5:4000", p5.Endpoint)
	p6, ok := peer(tn.gw, pub6)
	require.True(t, ok)
	assert.Equal(t, "198.51.100.6:4000", p6.Endpoint)
}

func TestDropIsOneWay(t *testing.T) {
	tn := newTestnet(t)
	pub := tn.addRemote(t, source5, addr5)

	tn.net.Drop(gwSource, source5, true)

	before, ok := peer(tn.gw, pub)
	require.True(t, ok)
	sentBefore := tn.net.Sent(gwSource, source5).Transport
	require.Eventually(t, func() bool {
		p, ok := peer(tn.gw, pub)
		return ok && p.RxBytes > before.RxBytes
	}, wgtest.SessionTimeout, 50*time.Millisecond, "the remote's keepalives stopped arriving")
	_, err := echo(tn.gw, addr5, time.Second)
	require.Error(t, err, "a dial through the dropped direction succeeded")
	assert.Greater(t, tn.net.Sent(gwSource, source5).Transport, sentBefore, "lost datagrams are counted")

	tn.net.Drop(gwSource, source5, false)

	require.Eventually(t, func() bool {
		got, err := echo(tn.gw, addr5, time.Second)
		return err == nil && got == "ping"
	}, wgtest.SessionTimeout, 100*time.Millisecond, "the healed direction carries no dial")
}

func TestSentCountsByType(t *testing.T) {
	tn := newTestnet(t)
	tn.addRemote(t, source5, addr5)

	toGateway := tn.net.Sent(source5, gwSource)
	fromGateway := tn.net.Sent(gwSource, source5)
	assert.Equal(t, 1, toGateway.Initiation)
	assert.Equal(t, 1, fromGateway.Response)
	assert.GreaterOrEqual(t, toGateway.Transport, 1)
	assert.Zero(t, fromGateway.Initiation, "the gateway started a handshake")
	assert.Equal(t, wgtest.Counts{}, tn.net.Sent(source6, gwSource), "a host that sent nothing")
}

func TestMoveChangesTheSource(t *testing.T) {
	tn := newTestnet(t)
	pub := tn.addRemote(t, source5, addr5)
	moved := netip.MustParseAddrPort("198.51.100.9:4000")

	tn.net.Move(source5, moved)

	require.Eventually(t, func() bool {
		p, ok := peer(tn.gw, pub)
		return ok && p.Endpoint == "198.51.100.9:4000"
	}, wgtest.SessionTimeout, 50*time.Millisecond, "the gateway kept the old endpoint")
	got, err := echo(tn.gw, addr5, 5*time.Second)
	require.NoError(t, err, "the moved host does not receive at its new address")
	assert.Equal(t, "ping", got)
}

func TestServeTextWritesAndCloses(t *testing.T) {
	tn := newTestnet(t)
	cfg := tn.remoteConfig(t, addr5)
	wgtest.NewRemote(t, tn.net.Bind(source5), cfg).ServeText(t, 8081, "hello")
	wgtest.WaitForSession(t, tn.gw, cfg.Key.PublicKey())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := tn.gw.DialContext(ctx, netip.AddrPortFrom(addr5, 8081))
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	got, err := io.ReadAll(c)
	require.NoError(t, err, "the remote did not close after the text")
	assert.Equal(t, "hello", string(got))
}

func TestRawRemoteSeesAnswers(t *testing.T) {
	tn := newTestnet(t)
	cfg := tn.remoteConfig(t, addr5)
	raw := wgtest.NewRawRemote(t, tn.net.Bind(source5), cfg)
	wgtest.WaitForSession(t, tn.gw, cfg.Key.PublicKey())

	raw.Send(wgtest.SYN(netip.AddrPortFrom(addr5, 40000), netip.AddrPortFrom(gwAddr, 9)))

	pkt, ok := raw.Receive(2 * time.Second)
	require.True(t, ok, "no answer to the SYN")
	ip := header.IPv4(pkt)
	require.True(t, ip.IsValid(len(pkt)))
	require.Equal(t, uint8(header.TCPProtocolNumber), ip.Protocol())
	tcp := header.TCP(ip.Payload())
	assert.True(t, tcp.Flags().Contains(header.TCPFlagRst), "flags %s", tcp.Flags())
	assert.Equal(t, uint16(40000), tcp.DestinationPort())
}

// TestRawRemoteCarriesAnyAddress points two raw remotes at each other. A
// packet with addresses outside both tunnel addresses crosses unchanged: the
// sender routes it into the tunnel and the receiver accepts its source.
func TestRawRemoteCarriesAnyAddress(t *testing.T) {
	n := wgtest.NewNetwork()
	keyA, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	keyB, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	a := wgtest.NewRawRemote(t, n.Bind(source5), wgtest.RemoteConfig{
		Key: keyA, GatewayKey: keyB.PublicKey(),
		GatewayEndpoint: source6.String(), Keepalive: time.Second,
	})
	b := wgtest.NewRawRemote(t, n.Bind(source6), wgtest.RemoteConfig{
		Key: keyB, GatewayKey: keyA.PublicKey(),
		GatewayEndpoint: source5.String(), Keepalive: time.Second,
	})
	pkt := wgtest.UDP(netip.MustParseAddrPort("192.0.2.7:40000"), netip.MustParseAddrPort("203.0.113.9:53"), []byte("x"))

	a.Send(pkt)

	got, ok := b.Receive(wgtest.SessionTimeout)
	require.True(t, ok, "the packet did not cross")
	assert.Equal(t, pkt, got)
}

func TestUnreachableQuotesThePacket(t *testing.T) {
	quoted := wgtest.SYN(netip.MustParseAddrPort("10.33.0.1:50000"), netip.MustParseAddrPort("10.33.0.5:8080"))

	pkt := wgtest.Unreachable(quoted)

	ip := header.IPv4(pkt)
	require.True(t, ip.IsValid(len(pkt)))
	assert.True(t, ip.IsChecksumValid())
	assert.Equal(t, uint8(header.ICMPv4ProtocolNumber), ip.Protocol())
	assert.Equal(t, "10.33.0.5", ip.SourceAddress().String())
	assert.Equal(t, "10.33.0.1", ip.DestinationAddress().String())
	icmp := header.ICMPv4(ip.Payload())
	assert.Equal(t, header.ICMPv4DstUnreachable, icmp.Type())
	assert.Equal(t, header.ICMPv4HostUnreachable, icmp.Code())
	assert.Equal(t, uint16(0xffff), checksum.Checksum(icmp, 0), "ICMP checksum")
	assert.Equal(t, quoted[:header.IPv4MinimumSize+8], icmp.Payload())
}

func TestUDPHasValidChecksums(t *testing.T) {
	pkt := wgtest.UDP(netip.MustParseAddrPort("10.33.0.5:40000"), netip.MustParseAddrPort("10.33.0.1:53"), []byte("hello"))

	ip := header.IPv4(pkt)
	require.True(t, ip.IsValid(len(pkt)))
	assert.True(t, ip.IsChecksumValid())
	assert.Equal(t, uint8(header.UDPProtocolNumber), ip.Protocol())
	udp := header.UDP(ip.Payload())
	assert.Equal(t, uint16(40000), udp.SourcePort())
	assert.Equal(t, uint16(53), udp.DestinationPort())
	assert.Equal(t, []byte("hello"), udp.Payload())
	assert.True(t, udp.IsChecksumValid(ip.SourceAddress(), ip.DestinationAddress(), checksum.Checksum(udp.Payload(), 0)))
}

func TestPingHasValidChecksums(t *testing.T) {
	pkt := wgtest.Ping(netip.MustParseAddr("10.33.0.5"), netip.MustParseAddr("10.33.0.1"))

	ip := header.IPv4(pkt)
	require.True(t, ip.IsValid(len(pkt)))
	assert.True(t, ip.IsChecksumValid())
	assert.Equal(t, uint8(header.ICMPv4ProtocolNumber), ip.Protocol())
	assert.Equal(t, "10.33.0.5", ip.SourceAddress().String())
	assert.Equal(t, "10.33.0.1", ip.DestinationAddress().String())
	icmp := header.ICMPv4(ip.Payload())
	assert.Equal(t, header.ICMPv4Echo, icmp.Type())
	assert.Equal(t, header.ICMPv4UnusedCode, icmp.Code())
	assert.Equal(t, uint16(0xffff), checksum.Checksum(icmp, 0), "ICMP checksum")
}

func TestBindReplacesAClosedOne(t *testing.T) {
	n := wgtest.NewNetwork()
	first := n.Bind(gwSource)
	_, _, err := first.Open(gwSource.Port())
	require.NoError(t, err)
	second := n.Bind(gwSource)
	_, _, err = second.Open(gwSource.Port())
	require.Error(t, err, "two open binds share an address")

	require.NoError(t, first.Close())
	fns, port, err := second.Open(gwSource.Port())
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Close() })
	assert.Equal(t, gwSource.Port(), port)

	sender := n.Bind(source5)
	_, _, err = sender.Open(0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sender.Close() })
	ep, err := sender.ParseEndpoint(gwSource.String())
	require.NoError(t, err)
	require.NoError(t, sender.Send([][]byte{{4, 0, 0, 0}}, ep))

	bufs, sizes, eps := [][]byte{make([]byte, 16)}, make([]int, 1), make([]conn.Endpoint, 1)
	got, err := fns[0](bufs, sizes, eps)
	require.NoError(t, err)
	require.Equal(t, 1, got)
	assert.Equal(t, []byte{4, 0, 0, 0}, bufs[0][:sizes[0]])
	assert.Equal(t, "198.51.100.5:4000", eps[0].DstToString())
}

func TestOverflowsCountFullInboxLosses(t *testing.T) {
	n := wgtest.NewNetworkWithInbox(2)
	receiver := n.Bind(gwSource)
	fns, _, err := receiver.Open(gwSource.Port())
	require.NoError(t, err)
	t.Cleanup(func() { _ = receiver.Close() })
	sender := n.Bind(source5)
	_, _, err = sender.Open(0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sender.Close() })
	toGateway, err := sender.ParseEndpoint(gwSource.String())
	require.NoError(t, err)
	toNobody, err := sender.ParseEndpoint(source6.String())
	require.NoError(t, err)

	for i := range 5 {
		require.NoError(t, sender.Send([][]byte{{4, byte(i)}}, toGateway))
	}
	assert.Equal(t, 3, n.Overflows(), "an inbox of two loses the next three datagrams")

	n.Drop(source5, gwSource, true)
	require.NoError(t, sender.Send([][]byte{{4, 5}}, toGateway))
	require.NoError(t, sender.Send([][]byte{{4, 6}}, toNobody))
	assert.Equal(t, 3, n.Overflows(), "a dropped datagram and one to no bind are no overflow")

	bufs, sizes, eps := [][]byte{make([]byte, 16)}, make([]int, 1), make([]conn.Endpoint, 1)
	for i := range 2 {
		_, err := fns[0](bufs, sizes, eps)
		require.NoError(t, err)
		assert.Equal(t, []byte{4, byte(i)}, bufs[0][:sizes[0]], "the inbox keeps the first datagrams")
	}
}

// fatalRecorder records a Fatalf and ends the goroutine, as testing.T does.
type fatalRecorder struct {
	testing.TB
	msg string
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestKeepaliveBelowOneSecondFails(t *testing.T) {
	rec := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		wgtest.NewRemote(rec, wgtest.NewNetwork().Bind(source5), wgtest.RemoteConfig{Keepalive: 500 * time.Millisecond})
	}()
	<-done

	assert.Contains(t, rec.msg, "keepalive 500ms")
}
