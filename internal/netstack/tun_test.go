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

package netstack

import (
	"context"
	"encoding/binary"
	"io"
	"net/netip"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
)

const testMTU = 1420

func newTestTUN(t *testing.T, addr string) (tun.Device, *Net) {
	t.Helper()
	dev, tnet, err := CreateNetTUN([]netip.Addr{netip.MustParseAddr(addr)}, testMTU)
	require.NoError(t, err)
	return dev, tnet
}

// wire copies every packet src emits into dst until src is closed.
func wire(src, dst tun.Device) {
	bufs := [][]byte{make([]byte, testMTU)}
	sizes := []int{0}
	for {
		n, err := src.Read(bufs, sizes, 0)
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}
		if _, err := dst.Write([][]byte{bufs[0][:sizes[0]]}, 0); err != nil {
			return
		}
	}
}

func TestDialAndListen(t *testing.T) {
	devA, netA := newTestTUN(t, "10.33.0.1")
	devB, netB := newTestTUN(t, "10.33.0.5")
	var wg sync.WaitGroup
	wg.Go(func() { wire(devA, devB) })
	wg.Go(func() { wire(devB, devA) })
	t.Cleanup(func() {
		assert.NoError(t, devA.Close())
		assert.NoError(t, devB.Close())
		wg.Wait()
	})

	target := netip.MustParseAddrPort("10.33.0.5:8080")
	ln, err := netB.ListenTCPAddrPort(target)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	served := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			served <- err
			return
		}
		defer c.Close()
		b := make([]byte, 1)
		if _, err := io.ReadFull(c, b); err != nil {
			served <- err
			return
		}
		_, err = c.Write(b)
		served <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := netA.DialContextTCPAddrPort(ctx, target)
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = c.Write([]byte{42})
	require.NoError(t, err)
	b := make([]byte, 1)
	_, err = io.ReadFull(c, b)
	require.NoError(t, err)
	assert.Equal(t, byte(42), b[0])
	require.NoError(t, <-served)
}

func TestCloseWhileSending(t *testing.T) {
	for i := range 50 {
		dev, tnet := newTestTUN(t, "10.33.0.1")
		ctx, cancel := context.WithCancel(context.Background())
		dialDone := make(chan struct{})
		go func() {
			defer close(dialDone)
			// Nobody answers and nobody reads the TUN, so the SYN stays undelivered.
			c, err := tnet.DialContextTCPAddrPort(ctx, netip.MustParseAddrPort("10.33.0.9:80"))
			if err == nil {
				_ = c.Close()
			}
		}()
		time.Sleep(10 * time.Millisecond)

		closed := make(chan error, 1)
		go func() { closed <- dev.Close() }()
		select {
		case err := <-closed:
			require.NoError(t, err)
		case <-time.After(time.Second):
			cancel()
			t.Fatalf("iteration %d: Close did not return within 1 s", i)
		}
		cancel()
		select {
		case <-dialDone:
		case <-time.After(time.Second):
			t.Fatalf("iteration %d: dial did not return after Close and cancel", i)
		}
	}
}

func TestReadAfterClose(t *testing.T) {
	bufs := [][]byte{make([]byte, testMTU)}
	sizes := []int{0}

	dev, _ := newTestTUN(t, "10.33.0.1")
	require.NoError(t, dev.Close())
	require.NoError(t, dev.Close(), "a second Close is a no-op")
	_, err := dev.Read(bufs, sizes, 0)
	require.ErrorIs(t, err, os.ErrClosed)

	blocked, _ := newTestTUN(t, "10.33.0.1")
	readErr := make(chan error, 1)
	go func() {
		_, err := blocked.Read([][]byte{make([]byte, testMTU)}, []int{0}, 0)
		readErr <- err
	}()
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, blocked.Close())
	select {
	case err := <-readErr:
		require.ErrorIs(t, err, os.ErrClosed)
	case <-time.After(time.Second):
		t.Fatal("blocked Read did not return after Close")
	}
}

// closedPortSYN returns a TCP SYN from 10.33.0.9:4000 to 10.33.0.1:81, a port
// nobody listens on, so the stack answers it with a RST.
func closedPortSYN() []byte {
	b := make([]byte, header.IPv4MinimumSize+header.TCPMinimumSize)
	ip := header.IPv4(b)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(b)), TTL: 64, Protocol: uint8(header.TCPProtocolNumber),
		SrcAddr: tcpip.AddrFrom4([4]byte{10, 33, 0, 9}), DstAddr: tcpip.AddrFrom4([4]byte{10, 33, 0, 1}),
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	seg := header.TCP(b[header.IPv4MinimumSize:])
	seg.Encode(&header.TCPFields{
		SrcPort: 4000, DstPort: 81, SeqNum: 1, DataOffset: header.TCPMinimumSize,
		Flags: header.TCPFlagSyn, WindowSize: 65535,
	})
	sum := header.PseudoHeaderChecksum(header.TCPProtocolNumber, ip.SourceAddress(), ip.DestinationAddress(),
		header.TCPMinimumSize)
	seg.SetChecksum(^seg.CalculateChecksum(sum))
	return b
}

// TestCloseWhileReplyBlocked closes the device while the stack's reply to a
// written packet is blocked in WriteNotify, because nobody reads the TUN.
// Upstream's netstack closes the packet channel under that send: the race
// detector reports it, or the send panics.
func TestCloseWhileReplyBlocked(t *testing.T) {
	dev, _ := newTestTUN(t, "10.33.0.1")
	written := make(chan struct{})
	go func() {
		defer close(written)
		// The RST reply is sent inside Write and blocks there.
		_, _ = dev.Write([][]byte{closedPortSYN()}, 0)
	}()
	time.Sleep(20 * time.Millisecond)

	closed := make(chan error, 1)
	go func() { closed <- dev.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("Close did not return within 1 s")
	}
	select {
	case <-written:
	case <-time.After(time.Second):
		t.Fatal("Write did not return after Close")
	}
}

// ipPacket returns an IPv4 or IPv6 packet from src to dst that carries
// transport as proto.
func ipPacket(src, dst netip.Addr, proto tcpip.TransportProtocolNumber, transport []byte) []byte {
	srcAddr, dstAddr := tcpip.AddrFromSlice(src.AsSlice()), tcpip.AddrFromSlice(dst.AsSlice())
	if src.Is4() {
		ip := header.IPv4(make([]byte, header.IPv4MinimumSize))
		ip.Encode(&header.IPv4Fields{
			TotalLength: uint16(header.IPv4MinimumSize + len(transport)), TTL: 64,
			Protocol: uint8(proto), SrcAddr: srcAddr, DstAddr: dstAddr,
		})
		ip.SetChecksum(^ip.CalculateChecksum())
		return append([]byte(ip), transport...)
	}
	ip := header.IPv6(make([]byte, header.IPv6MinimumSize))
	ip.Encode(&header.IPv6Fields{
		PayloadLength: uint16(len(transport)), TransportProtocol: proto, HopLimit: 64,
		SrcAddr: srcAddr, DstAddr: dstAddr,
	})
	return append([]byte(ip), transport...)
}

// transportChecksum returns the checksum of transport, whose checksum field
// is still zero, from src to dst.
func transportChecksum(src, dst netip.Addr, proto tcpip.TransportProtocolNumber, transport []byte) uint16 {
	var xsum uint16
	if proto != header.ICMPv4ProtocolNumber { // ICMPv4 alone has no pseudo-header
		xsum = header.PseudoHeaderChecksum(proto, tcpip.AddrFromSlice(src.AsSlice()),
			tcpip.AddrFromSlice(dst.AsSlice()), uint16(len(transport)))
	}
	return ^checksum.Checksum(transport, xsum)
}

func synPacket(src, dst netip.AddrPort) []byte {
	seg := header.TCP(make([]byte, header.TCPMinimumSize))
	seg.Encode(&header.TCPFields{
		SrcPort: src.Port(), DstPort: dst.Port(), SeqNum: 1, DataOffset: header.TCPMinimumSize,
		Flags: header.TCPFlagSyn, WindowSize: 65535,
	})
	seg.SetChecksum(transportChecksum(src.Addr(), dst.Addr(), header.TCPProtocolNumber, seg))
	return ipPacket(src.Addr(), dst.Addr(), header.TCPProtocolNumber, seg)
}

func udpPacket(src, dst netip.AddrPort) []byte {
	d := header.UDP(make([]byte, header.UDPMinimumSize+1))
	d.Encode(&header.UDPFields{SrcPort: src.Port(), DstPort: dst.Port(), Length: uint16(len(d))})
	d.SetChecksum(transportChecksum(src.Addr(), dst.Addr(), header.UDPProtocolNumber, d))
	return ipPacket(src.Addr(), dst.Addr(), header.UDPProtocolNumber, d)
}

func echoPacket(src, dst netip.Addr) []byte {
	if src.Is4() {
		msg := header.ICMPv4(make([]byte, header.ICMPv4MinimumSize))
		msg.SetType(header.ICMPv4Echo)
		msg.SetChecksum(transportChecksum(src, dst, header.ICMPv4ProtocolNumber, msg))
		return ipPacket(src, dst, header.ICMPv4ProtocolNumber, msg)
	}
	msg := header.ICMPv6(make([]byte, header.ICMPv6EchoMinimumSize))
	msg.SetType(header.ICMPv6EchoRequest)
	msg.SetChecksum(transportChecksum(src, dst, header.ICMPv6ProtocolNumber, msg))
	return ipPacket(src, dst, header.ICMPv6ProtocolNumber, msg)
}

// readAll copies every packet dev emits into a channel until dev is closed.
func readAll(dev tun.Device) <-chan []byte {
	out := make(chan []byte, 16)
	go func() {
		defer close(out)
		bufs := [][]byte{make([]byte, testMTU)}
		sizes := []int{0}
		for {
			n, err := dev.Read(bufs, sizes, 0)
			if err != nil {
				return
			}
			if n == 1 {
				out <- append([]byte(nil), bufs[0][:sizes[0]]...)
			}
		}
	}()
	return out
}

// transportOf returns the transport protocol of an IPv4 or IPv6 packet.
func transportOf(p []byte) tcpip.TransportProtocolNumber {
	if p[0]>>4 == 4 {
		return header.IPv4(p).TransportProtocol()
	}
	return header.IPv6(p).TransportProtocol()
}

// icmpMessage returns an ICMP message from src to dst, ICMPv6 when src is an
// IPv6 address, with type typ and code, whose eight-byte header is followed
// by body.
func icmpMessage(src, dst netip.Addr, typ, code uint8, body []byte) []byte {
	proto := header.ICMPv4ProtocolNumber
	if src.Is6() {
		proto = header.ICMPv6ProtocolNumber
	}
	msg := make([]byte, header.ICMPv4MinimumSize+len(body))
	msg[0], msg[1] = typ, code
	copy(msg[header.ICMPv4MinimumSize:], body)
	binary.BigEndian.PutUint16(msg[2:], transportChecksum(src, dst, proto, msg))
	return ipPacket(src, dst, proto, msg)
}

// quote returns the part of packet that an ICMP error quotes: the IP header
// and the first 8 bytes of the payload.
func quote(packet []byte) []byte {
	if packet[0]>>4 == 4 {
		return packet[:header.IPv4(packet).HeaderLength()+8]
	}
	return packet[:header.IPv6MinimumSize+8]
}

// TestWriteAcceptsOnlyTCPAndICMP writes packets from a remote to the stack's
// own addresses and counts the packets that reach the stack's IP layer. TCP
// reaches it, and so do ICMP echo requests and ICMP errors that quote a
// packet the stack sent to the error's sender. The stack answers a SYN to a
// closed port with a reset and an echo request with a reply. Everything else
// is dropped before the stack, which would answer UDP with port unreachable,
// and Write still reports it as written.
func TestWriteAcceptsOnlyTCPAndICMP(t *testing.T) {
	local4, remote4, other4 := netip.MustParseAddr("10.33.0.1"), netip.MustParseAddr("10.33.0.5"),
		netip.MustParseAddr("10.33.0.6")
	local6, remote6, other6 := netip.MustParseAddr("fd00::1"), netip.MustParseAddr("fd00::5"),
		netip.MustParseAddr("fd00::6")
	dev, _, err := CreateNetTUN([]netip.Addr{local4, local6}, testMTU)
	require.NoError(t, err)
	t.Cleanup(func() { _ = dev.Close() })
	received := dev.(*netTun).stack.Stats().IP.PacketsReceived
	out := readAll(dev)

	// What an error quotes: the stack's SYN to the remote, its SYN to
	// another peer, and a SYN from a source that is not the stack's.
	own4 := quote(synPacket(netip.AddrPortFrom(local4, 40001), netip.AddrPortFrom(remote4, 8080)))
	toOther4 := quote(synPacket(netip.AddrPortFrom(local4, 40001), netip.AddrPortFrom(other4, 8080)))
	foreign4 := quote(synPacket(netip.AddrPortFrom(other4, 40001), netip.AddrPortFrom(remote4, 8080)))
	own6 := quote(synPacket(netip.AddrPortFrom(local6, 40001), netip.AddrPortFrom(remote6, 8080)))
	toOther6 := quote(synPacket(netip.AddrPortFrom(local6, 40001), netip.AddrPortFrom(other6, 8080)))
	foreign6 := quote(synPacket(netip.AddrPortFrom(other6, 40001), netip.AddrPortFrom(remote6, 8080)))
	shortHeader4 := append([]byte{0x44}, own4[1:]...) // IHL 4: a header of 16 bytes
	icmp4 := func(typ header.ICMPv4Type, code header.ICMPv4Code, body []byte) []byte {
		return icmpMessage(remote4, local4, uint8(typ), uint8(code), body)
	}
	icmp6 := func(typ header.ICMPv6Type, code header.ICMPv6Code, body []byte) []byte {
		return icmpMessage(remote6, local6, uint8(typ), uint8(code), body)
	}
	unreachable4 := func(quoted []byte) []byte {
		return icmp4(header.ICMPv4DstUnreachable, header.ICMPv4HostUnreachable, quoted)
	}
	unreachable6 := func(quoted []byte) []byte {
		return icmp6(header.ICMPv6DstUnreachable, header.ICMPv6AddressUnreachable, quoted)
	}

	for _, tc := range []struct {
		name    string
		packet  []byte
		reaches bool
		answer  tcpip.TransportProtocolNumber // 0: no answer
	}{
		{"IPv4 TCP", synPacket(netip.AddrPortFrom(remote4, 40000), netip.AddrPortFrom(local4, 81)), true,
			header.TCPProtocolNumber},
		{"IPv4 echo request", echoPacket(remote4, local4), true, header.ICMPv4ProtocolNumber},
		{"IPv4 UDP", udpPacket(netip.AddrPortFrom(remote4, 40000), netip.AddrPortFrom(local4, 53)), false, 0},
		{"IPv4 unreachable about the remote's own connection", unreachable4(own4), true, 0},
		{"IPv4 fragmentation needed about the remote's own connection",
			icmp4(header.ICMPv4DstUnreachable, header.ICMPv4FragmentationNeeded, own4), true, 0},
		{"IPv4 time exceeded about the remote's own connection", icmp4(header.ICMPv4TimeExceeded, 0, own4), true, 0},
		{"IPv4 parameter problem about the remote's own connection",
			icmp4(header.ICMPv4ParamProblem, 0, own4), true, 0},
		{"IPv4 unreachable about a connection to another peer", unreachable4(toOther4), false, 0},
		{"IPv4 fragmentation needed about a connection to another peer",
			icmp4(header.ICMPv4DstUnreachable, header.ICMPv4FragmentationNeeded, toOther4), false, 0},
		{"IPv4 time exceeded about a connection to another peer",
			icmp4(header.ICMPv4TimeExceeded, 0, toOther4), false, 0},
		{"IPv4 unreachable quoting a source that is not the stack's", unreachable4(foreign4), false, 0},
		{"IPv4 unreachable with a truncated quote", unreachable4(own4[:len(own4)-1]), false, 0},
		{"IPv4 unreachable quoting a header of 16 bytes", unreachable4(shortHeader4), false, 0},
		{"IPv4 unreachable quoting an IPv6 packet", unreachable4(own6), false, 0},
		{"IPv4 echo reply", icmp4(header.ICMPv4EchoReply, 0, nil), false, 0},
		{"IPv4 redirect", icmp4(header.ICMPv4Redirect, 0, own4), false, 0},
		{"IPv4 timestamp request", icmp4(header.ICMPv4Timestamp, 0, make([]byte, 12)), false, 0},
		{"IPv4 ICMP header cut short",
			ipPacket(remote4, local4, header.ICMPv4ProtocolNumber, []byte{8, 0, 0, 0}), false, 0},
		{"IPv6 TCP", synPacket(netip.AddrPortFrom(remote6, 40000), netip.AddrPortFrom(local6, 81)), true,
			header.TCPProtocolNumber},
		{"IPv6 echo request", echoPacket(remote6, local6), true, header.ICMPv6ProtocolNumber},
		{"IPv6 UDP", udpPacket(netip.AddrPortFrom(remote6, 40000), netip.AddrPortFrom(local6, 53)), false, 0},
		{"IPv6 unreachable about the remote's own connection", unreachable6(own6), true, 0},
		{"IPv6 packet too big about the remote's own connection",
			icmp6(header.ICMPv6PacketTooBig, 0, own6), true, 0},
		{"IPv6 unreachable about a connection to another peer", unreachable6(toOther6), false, 0},
		{"IPv6 packet too big about a connection to another peer",
			icmp6(header.ICMPv6PacketTooBig, 0, toOther6), false, 0},
		{"IPv6 unreachable quoting a source that is not the stack's", unreachable6(foreign6), false, 0},
		{"IPv6 unreachable with a truncated quote", unreachable6(own6[:len(own6)-1]), false, 0},
		{"IPv6 unreachable quoting an IPv4 packet", unreachable6(slices.Concat(own4, make([]byte, 20))), false, 0},
		{"IPv6 echo reply", icmp6(header.ICMPv6EchoReply, 0, nil), false, 0},
		{"IPv6 neighbor solicitation", icmp6(header.ICMPv6NeighborSolicit, 0, local6.AsSlice()), false, 0},
		{"IPv6 router advertisement", icmp6(header.ICMPv6RouterAdvert, 0, make([]byte, 8)), false, 0},
		{"IPv4 too short", []byte{0x45, 0, 0, 10, 0, 0, 0, 0, 64, 6}, false, 0},
		{"IPv6 too short", []byte{0x60, 0, 0, 0, 0, 0, 6, 64}, false, 0},
		{"IP version 5", []byte{0x50, 0, 0, 0}, false, 0},
	} {
		before := received.Value()
		n, err := dev.Write([][]byte{tc.packet}, 0)
		require.NoError(t, err, tc.name)
		require.Equal(t, 1, n, tc.name)
		if tc.reaches {
			assert.Equal(t, before+1, received.Value(), "%s: did not reach the stack", tc.name)
		} else {
			assert.Equal(t, before, received.Value(), "%s: reached the stack", tc.name)
		}
		if tc.answer == 0 {
			continue
		}
		var p []byte
		require.Eventually(t, func() bool {
			select {
			case p = <-out:
				return true
			default:
				return false
			}
		}, time.Second, 10*time.Millisecond, "%s: no answer", tc.name)
		assert.Equal(t, tc.answer, transportOf(p), tc.name)
	}
	require.Never(t, func() bool { return len(out) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"the stack answered a packet that needs no answer")
}

// fragment returns part, an IPv4 payload of proto, as one fragment from src
// to dst, at byte offset (a multiple of 8), with the More Fragments flag if
// more is set.
func fragment(src, dst netip.Addr, proto tcpip.TransportProtocolNumber, part []byte, offset int, more bool) []byte {
	fields := header.IPv4Fields{
		TotalLength: uint16(header.IPv4MinimumSize + len(part)), TTL: 64, ID: 7,
		Protocol: uint8(proto), SrcAddr: tcpip.AddrFrom4(src.As4()), DstAddr: tcpip.AddrFrom4(dst.As4()),
		FragmentOffset: uint16(offset),
	}
	if more {
		fields.Flags = header.IPv4FlagMoreFragments
	}
	ip := header.IPv4(make([]byte, header.IPv4MinimumSize))
	ip.Encode(&fields)
	ip.SetChecksum(^ip.CalculateChecksum())
	return append([]byte(ip), part...)
}

// TestWriteDropsICMPFragments writes every kind of IPv4 ICMP fragment. None
// reaches the stack, so the filter's decision never depends on how the stack
// reassembles a packet. The first fragments carry what an unfragmented
// packet is accepted for, an echo request and an error that quotes the
// remote's own connection; an unfragmented one still reaches the stack.
func TestWriteDropsICMPFragments(t *testing.T) {
	local, remote := netip.MustParseAddr("10.33.0.1"), netip.MustParseAddr("10.33.0.5")
	dev, _, err := CreateNetTUN([]netip.Addr{local}, testMTU)
	require.NoError(t, err)
	t.Cleanup(func() { _ = dev.Close() })
	received := dev.(*netTun).stack.Stats().IP.PacketsReceived
	readAll(dev)

	echo := header.IPv4(icmpMessage(remote, local, uint8(header.ICMPv4Echo), 0, make([]byte, 16))).Payload()
	own := quote(synPacket(netip.AddrPortFrom(local, 40001), netip.AddrPortFrom(remote, 8080)))
	unreachable := header.IPv4(icmpMessage(remote, local, uint8(header.ICMPv4DstUnreachable),
		uint8(header.ICMPv4HostUnreachable), own)).Payload()
	frag := func(part []byte, offset int, more bool) []byte {
		return fragment(remote, local, header.ICMPv4ProtocolNumber, part, offset, more)
	}

	for _, tc := range []struct {
		name    string
		packet  []byte
		reaches bool
	}{
		{"unfragmented echo request", frag(echo, 0, false), true},
		{"unfragmented error about the remote's own connection", frag(unreachable, 0, false), true},
		{"first fragment with an echo request", frag(echo, 0, true), false},
		{"first fragment with an error about the remote's own connection", frag(unreachable, 0, true), false},
		{"later fragment with the flag", frag(echo[16:], 16, true), false},
		{"later fragment without the flag", frag(echo[16:], 16, false), false},
	} {
		before := received.Value()
		n, err := dev.Write([][]byte{tc.packet}, 0)
		require.NoError(t, err, tc.name)
		require.Equal(t, 1, n, tc.name)
		if tc.reaches {
			assert.Equal(t, before+1, received.Value(), "%s: did not reach the stack", tc.name)
		} else {
			assert.Equal(t, before, received.Value(), "%s: reached the stack", tc.name)
		}
	}
}

// TestWriteDropsFragments writes IPv4 TCP packets that are fragments. None
// reaches the stack, so one remote cannot fill the reassembly memory that all
// peers share. An unfragmented packet still does.
func TestWriteDropsFragments(t *testing.T) {
	local, remote := netip.MustParseAddr("10.33.0.1"), netip.MustParseAddr("10.33.0.5")
	dev, _, err := CreateNetTUN([]netip.Addr{local}, testMTU)
	require.NoError(t, err)
	t.Cleanup(func() { _ = dev.Close() })
	received := dev.(*netTun).stack.Stats().IP.PacketsReceived
	readAll(dev)

	syn := header.IPv4(synPacket(netip.AddrPortFrom(remote, 40001), netip.AddrPortFrom(local, 8080))).Payload()
	frag := func(offset int, more bool) []byte {
		return fragment(remote, local, header.TCPProtocolNumber, syn, offset, more)
	}

	for _, tc := range []struct {
		name    string
		packet  []byte
		reaches bool
	}{
		{"unfragmented", frag(0, false), true},
		{"more fragments set", frag(0, true), false},
		{"fragment offset 8", frag(8, false), false},
		{"more fragments set and offset 8", frag(8, true), false},
	} {
		before := received.Value()
		n, err := dev.Write([][]byte{tc.packet}, 0)
		require.NoError(t, err, tc.name)
		require.Equal(t, 1, n, tc.name)
		if tc.reaches {
			assert.Equal(t, before+1, received.Value(), "%s: did not reach the stack", tc.name)
		} else {
			assert.Equal(t, before, received.Value(), "%s: reached the stack", tc.name)
		}
	}
}

// TestDialErrorsAreTyped dials from one stack to another through a wire.
func TestDialErrorsAreTyped(t *testing.T) {
	devA, netA := newTestTUN(t, "10.33.0.1")
	devB, _ := newTestTUN(t, "10.33.0.5")
	var wg sync.WaitGroup
	wg.Go(func() { wire(devA, devB) })
	wg.Go(func() { wire(devB, devA) })
	t.Cleanup(func() {
		assert.NoError(t, devA.Close())
		assert.NoError(t, devB.Close())
		wg.Wait()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := netA.DialContextTCPAddrPort(ctx, netip.MustParseAddrPort("10.33.0.5:8080"))
	require.ErrorIs(t, err, ErrRefused, "nothing listens on 10.33.0.5:8080")
	assert.ErrorContains(t, err, "10.33.0.5:8080")

	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = netA.DialContextTCPAddrPort(ctx, netip.MustParseAddrPort("10.33.0.9:80"))
	require.ErrorIs(t, err, context.DeadlineExceeded, "nobody has 10.33.0.9")

	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	_, err = netA.DialContextTCPAddrPort(ctx, netip.MustParseAddrPort("10.33.0.5:8080"))
	require.ErrorIs(t, err, context.Canceled)
}
