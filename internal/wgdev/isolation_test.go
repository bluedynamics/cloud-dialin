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

package wgdev_test

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

// quiet is how long an isolation test waits for a packet that must not come.
const quiet = 2 * time.Second

var (
	gwSource = netip.MustParseAddrPort("192.0.2.1:51820")
	sourceA  = netip.MustParseAddrPort("198.51.100.5:4000")
	sourceB  = netip.MustParseAddrPort("198.51.100.6:4000")
	addrA    = netip.MustParseAddr("10.33.0.5")
	addrB    = netip.MustParseAddr("10.33.0.6")
)

// isolated is a gateway device on a wgtest.Network with two raw remotes, A at
// 10.33.0.5 and B at 10.33.0.6, both with a confirmed session. A raw remote
// routes every address into the tunnel and accepts every source, so a packet
// the gateway forwarded or answered would reach the test.
type isolated struct {
	gw   *wgdev.Device
	a, b *wgtest.RawRemote
}

func newIsolated(t *testing.T) *isolated {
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
	return &isolated{
		gw: gw,
		a:  rawPeer(t, n, gw, key.PublicKey(), sourceA, addrA),
		b:  rawPeer(t, n, gw, key.PublicKey(), sourceB, addrB),
	}
}

// rawPeer adds a peer with the tunnel address addr to gw, starts a raw remote
// for it at source and waits for its session.
func rawPeer(t *testing.T, n *wgtest.Network, gw *wgdev.Device, gwPub wgdev.Key,
	source netip.AddrPort, addr netip.Addr) *wgtest.RawRemote {
	t.Helper()
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	require.NoError(t, gw.AddPeer(key.PublicKey(), netip.PrefixFrom(addr, 32)))
	r := wgtest.NewRawRemote(t, n.Bind(source), wgtest.RemoteConfig{
		Key:             key,
		GatewayKey:      gwPub,
		GatewayEndpoint: gwSource.String(),
		Keepalive:       time.Second,
	})
	wgtest.WaitForSession(t, gw, key.PublicKey())
	return r
}

// requireNothing fails the test for every remote that receives a packet
// within quiet. It waits for all remotes at once.
func requireNothing(t *testing.T, remotes map[string]*wgtest.RawRemote) {
	t.Helper()
	var wg sync.WaitGroup
	for name, r := range remotes {
		wg.Go(func() {
			if p, ok := r.Receive(quiet); ok {
				t.Errorf("%s received a packet: % x", name, p)
			}
		})
	}
	wg.Wait()
}

func TestPeerToPeerIsDropped(t *testing.T) {
	iso := newIsolated(t)

	iso.a.Send(wgtest.SYN(netip.AddrPortFrom(addrA, 40000), netip.AddrPortFrom(addrB, 8080)))
	iso.a.Send(wgtest.Ping(addrA, addrB))

	requireNothing(t, map[string]*wgtest.RawRemote{"A": iso.a, "B": iso.b})
}

func TestPeerToGatewayIsRefused(t *testing.T) {
	iso := newIsolated(t)

	iso.a.Send(wgtest.SYN(netip.AddrPortFrom(addrA, 40000), netip.AddrPortFrom(gwAddr, 20001)))

	p, ok := iso.a.Receive(quiet)
	require.True(t, ok, "no answer to the SYN")
	ip := requireFrom(t, p, header.TCPProtocolNumber, gwAddr)
	tcp := header.TCP(ip.Payload())
	assert.True(t, tcp.Flags().Contains(header.TCPFlagRst), "flags %s", tcp.Flags())
	assert.Equal(t, uint16(20001), tcp.SourcePort())
	assert.Equal(t, uint16(40000), tcp.DestinationPort())
}

func TestGatewayAnswersPingAndDropsUDP(t *testing.T) {
	iso := newIsolated(t)

	iso.a.Send(wgtest.Ping(addrA, gwAddr))

	p, ok := iso.a.Receive(quiet)
	require.True(t, ok, "no answer to the ping")
	ip := requireFrom(t, p, header.ICMPv4ProtocolNumber, gwAddr)
	assert.Equal(t, header.ICMPv4EchoReply, header.ICMPv4(ip.Payload()).Type())

	iso.a.Send(wgtest.UDP(netip.AddrPortFrom(addrA, 40000), netip.AddrPortFrom(gwAddr, 53), []byte("x")))

	requireNothing(t, map[string]*wgtest.RawRemote{"A": iso.a})
}

func TestUnreachableEndsTheDial(t *testing.T) {
	iso := newIsolated(t)
	target := netip.AddrPortFrom(addrA, 8080)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		err error
		at  time.Time
	}
	done := make(chan result, 1)
	go func() {
		c, err := iso.gw.DialContext(ctx, target)
		if err == nil {
			_ = c.Close()
		}
		done <- result{err, time.Now()}
	}()

	syn, ok := iso.a.Receive(quiet)
	require.True(t, ok, "the gateway sent no SYN")
	ip := requireFrom(t, syn, header.TCPProtocolNumber, gwAddr)
	require.Equal(t, target.Port(), header.TCP(ip.Payload()).DestinationPort())
	sent := time.Now()
	iso.a.Send(wgtest.Unreachable(syn))

	select {
	case r := <-done:
		require.Error(t, r.err)
		assert.NotErrorIs(t, r.err, context.DeadlineExceeded)
		assert.Less(t, r.at.Sub(sent), time.Second)
	case <-time.After(time.Second):
		t.Fatal("the dial still runs 1 s after the host unreachable")
	}
}

// TestUnreachableFromAnotherPeerIsDropped: peer A forges, from its own tunnel
// address, which W12 lets through, a host unreachable for the gateway's dial
// to peer B. The dial goes on and completes when B answers.
func TestUnreachableFromAnotherPeerIsDropped(t *testing.T) {
	iso := newIsolated(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		c   net.Conn
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := iso.gw.DialContext(ctx, netip.AddrPortFrom(addrB, 8080))
		done <- result{c, err}
	}()

	syn, ok := iso.b.Receive(quiet)
	require.True(t, ok, "the gateway sent no SYN to B")
	iso.a.Send(forgedError(addrA, syn, header.ICMPv4HostUnreachable, 0))
	requirePingAnswered(t, iso.a, addrA)
	require.Never(t, func() bool { return len(done) > 0 }, 500*time.Millisecond, 10*time.Millisecond,
		"A's forged unreachable ended the dial to B")

	synSeq := header.TCP(header.IPv4(syn).Payload()).SequenceNumber()
	iso.b.Send(segmentFrom(syn, header.TCPFlagSyn|header.TCPFlagAck, 1000, synSeq+1))
	select {
	case r := <-done:
		require.NoError(t, r.err)
		_ = r.c.Close()
	case <-time.After(quiet):
		t.Fatal("the dial to B did not complete after B's SYN-ACK")
	}
}

// TestFragmentationNeededFromAnotherPeerIsDropped: peer A forges, from its
// own tunnel address, a fragmentation needed with MTU 0 for an established
// connection of the gateway to peer B. The gateway's segments to B keep
// their size.
func TestFragmentationNeededFromAnotherPeerIsDropped(t *testing.T) {
	iso := newIsolated(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		c   net.Conn
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := iso.gw.DialContext(ctx, netip.AddrPortFrom(addrB, 8080))
		done <- result{c, err}
	}()
	syn, ok := iso.b.Receive(quiet)
	require.True(t, ok, "the gateway sent no SYN to B")
	next := header.TCP(header.IPv4(syn).Payload()).SequenceNumber() + 1 // the gateway's next sequence number
	iso.b.Send(segmentFrom(syn, header.TCPFlagSyn|header.TCPFlagAck, 1000, next))
	r := <-done
	require.NoError(t, r.err)
	c := r.c
	t.Cleanup(func() { _ = c.Close() })

	// firstSegment writes 600 bytes to B and returns the payload size of the
	// first segment that carries them. With all, it reads every segment and
	// acknowledges them, so nothing is sent again later.
	firstSegment := func(all bool) int {
		t.Helper()
		const size = 600
		_, err := c.Write(make([]byte, size))
		require.NoError(t, err)
		first, got := 0, 0
		for got < size {
			p, ok := iso.b.Receive(quiet)
			require.True(t, ok, "B received %d of %d bytes", got, size)
			ip := header.IPv4(p)
			if ip.Protocol() != uint8(header.TCPProtocolNumber) || len(header.TCP(ip.Payload()).Payload()) == 0 {
				continue
			}
			n := len(header.TCP(ip.Payload()).Payload())
			if first == 0 {
				first = n
				if !all {
					return first
				}
			}
			got += n
		}
		next += size
		iso.b.Send(segmentFrom(syn, header.TCPFlagAck, 1001, next))
		return first
	}
	before := firstSegment(true)
	iso.a.Send(forgedError(addrA, syn, header.ICMPv4FragmentationNeeded, 0))
	requirePingAnswered(t, iso.a, addrA)
	assert.Equal(t, before, firstSegment(false), "the segments to B changed size after A's forged error")
}

// forgedError returns an ICMP destination unreachable with code and the MTU
// field mtu, which src sends to the source of quoted, an IPv4 packet,
// quoting its IP header and the first 8 bytes of its payload.
func forgedError(src netip.Addr, quoted []byte, code header.ICMPv4Code, mtu uint16) []byte {
	q := header.IPv4(quoted)
	n := min(len(quoted), int(q.HeaderLength())+header.ICMPv4MinimumErrorPayloadSize)
	pkt := make([]byte, header.IPv4MinimumSize+header.ICMPv4MinimumSize+n)
	ip := header.IPv4(pkt)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(pkt)), TTL: 64, Protocol: uint8(header.ICMPv4ProtocolNumber),
		SrcAddr: tcpip.AddrFrom4(src.As4()), DstAddr: q.SourceAddress(),
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	icmp := header.ICMPv4(pkt[header.IPv4MinimumSize:])
	icmp.SetType(header.ICMPv4DstUnreachable)
	icmp.SetCode(code)
	icmp.SetMTU(mtu)
	copy(icmp.Payload(), quoted[:n])
	icmp.SetChecksum(^checksum.Checksum(icmp, 0))
	return pkt
}

// segmentFrom returns a TCP segment without payload that the destination of
// p, a TCP segment of the gateway, sends back on the same connection.
func segmentFrom(p []byte, flags header.TCPFlags, seq, ack uint32) []byte {
	q := header.IPv4(p)
	qt := header.TCP(q.Payload())
	pkt := make([]byte, header.IPv4MinimumSize+header.TCPMinimumSize)
	ip := header.IPv4(pkt)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(pkt)), TTL: 64, Protocol: uint8(header.TCPProtocolNumber),
		SrcAddr: q.DestinationAddress(), DstAddr: q.SourceAddress(),
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	tcp := header.TCP(pkt[header.IPv4MinimumSize:])
	tcp.Encode(&header.TCPFields{
		SrcPort: qt.DestinationPort(), DstPort: qt.SourcePort(), SeqNum: seq, AckNum: ack,
		DataOffset: header.TCPMinimumSize, Flags: flags, WindowSize: 65535,
	})
	xsum := header.PseudoHeaderChecksum(header.TCPProtocolNumber, ip.SourceAddress(), ip.DestinationAddress(),
		header.TCPMinimumSize)
	tcp.SetChecksum(^tcp.CalculateChecksum(xsum))
	return pkt
}

// requirePingAnswered pings the gateway from r, whose tunnel address is src,
// and waits for the reply. The gateway handles a remote's packets in order,
// so every packet r sent before has been handled then.
func requirePingAnswered(t *testing.T, r *wgtest.RawRemote, src netip.Addr) {
	t.Helper()
	r.Send(wgtest.Ping(src, gwAddr))
	p, ok := r.Receive(quiet)
	require.True(t, ok, "no answer to the ping")
	ip := requireFrom(t, p, header.ICMPv4ProtocolNumber, gwAddr)
	require.Equal(t, header.ICMPv4EchoReply, header.ICMPv4(ip.Payload()).Type())
}

func TestNothingBehindTheGatewayIsReachable(t *testing.T) {
	iso := newIsolated(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	accepted := make(chan struct{})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_ = c.Close()
		close(accepted)
	}()
	t.Cleanup(func() { _ = ln.Close() })
	behind := ln.Addr().(*net.TCPAddr).AddrPort()
	behind = netip.AddrPortFrom(behind.Addr().Unmap(), behind.Port())

	iso.a.Send(wgtest.SYN(netip.AddrPortFrom(addrA, 40000), behind))

	// The listener is watched for the whole of quiet, also when A receives
	// a packet early.
	var wg sync.WaitGroup
	wg.Go(func() {
		select {
		case <-accepted:
			t.Errorf("the listener at %s accepted a connection from the tunnel", behind)
		case <-time.After(quiet):
		}
	})
	requireNothing(t, map[string]*wgtest.RawRemote{"A": iso.a})
	wg.Wait()
}

func TestSpoofedSourceIsDropped(t *testing.T) {
	iso := newIsolated(t)

	iso.a.Send(wgtest.SYN(netip.AddrPortFrom(addrB, 40000), netip.AddrPortFrom(gwAddr, 20001)))

	requireNothing(t, map[string]*wgtest.RawRemote{"A": iso.a, "B": iso.b})
}

// requireFrom fails the test unless p is a valid IPv4 packet of proto from
// src, and returns it.
func requireFrom(t *testing.T, p []byte, proto tcpip.TransportProtocolNumber, src netip.Addr) header.IPv4 {
	t.Helper()
	ip := header.IPv4(p)
	require.True(t, ip.IsValid(len(p)), "not an IPv4 packet: % x", p)
	require.Equal(t, uint8(proto), ip.Protocol())
	require.Equal(t, src.String(), ip.SourceAddress().String())
	return ip
}
