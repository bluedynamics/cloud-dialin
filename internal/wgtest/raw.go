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

package wgtest

import (
	"math"
	"net/netip"
	"sync"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/tuntest"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
)

// rawBacklog is the number of packets out of the tunnel a RawRemote holds
// for Receive before the device waits for the test to read.
const rawBacklog = 256

var anyIPv4 = netip.MustParsePrefix("0.0.0.0/0")

// RawRemote is a remote with a raw TUN: the test writes and reads whole IP
// packets, such as packets a netstack would never send. It is configured
// like Remote, but routes every IPv4 address to the gateway, as a client
// with AllowedIPs = 0.0.0.0/0 does: a packet reaches the gateway whatever
// its destination, and every packet the gateway sends back reaches the test
// whatever its source. RemoteConfig.Address and GatewayAddress are not used,
// because the packets carry their own addresses.
type RawRemote struct {
	t        testing.TB
	dev      *device.Device
	tun      *tuntest.ChannelTUN
	received chan []byte
	done     chan struct{}
	drained  chan struct{}
	once     sync.Once
}

// NewRawRemote starts a raw remote on bind and registers its cleanup with t.
func NewRawRemote(t testing.TB, bind conn.Bind, cfg RemoteConfig) *RawRemote {
	t.Helper()
	ipc := cfg.ipc(t, anyIPv4)
	tun := tuntest.NewChannelTUN()
	r := &RawRemote{
		t:        t,
		dev:      startDevice(t, tun.TUN(), bind, ipc),
		tun:      tun,
		received: make(chan []byte, rawBacklog),
		done:     make(chan struct{}),
		drained:  make(chan struct{}),
	}
	// The device writes to the TUN in the peer's receive routine, which also
	// runs the peer's receive timers; draining the TUN keeps a test that does
	// not read every packet from stalling the peer.
	go r.drain()
	t.Cleanup(r.Close)
	return r
}

func (r *RawRemote) drain() {
	defer close(r.drained)
	for {
		select {
		case p := <-r.tun.Inbound:
			select {
			case r.received <- p:
			case <-r.done:
				return
			}
		case <-r.done:
			return
		}
	}
}

// Send puts one IP packet into the tunnel. The test fails when the device
// does not take it within SessionTimeout.
func (r *RawRemote) Send(packet []byte) {
	select {
	case r.tun.Outbound <- packet:
	case <-time.After(SessionTimeout):
		r.t.Errorf("raw remote: the device took no packet within %v", SessionTimeout)
	}
}

// Receive returns the next IP packet out of the tunnel, or false when none
// arrives within d.
func (r *RawRemote) Receive(d time.Duration) ([]byte, bool) {
	select {
	case p := <-r.received:
		return p, true
	case <-time.After(d):
		return nil, false
	}
}

// Close stops the raw remote's device. It is safe to call more than once.
func (r *RawRemote) Close() {
	r.once.Do(func() {
		r.dev.Close()
		close(r.done)
		<-r.drained
	})
}

// SYN returns a TCP SYN from src to dst as an IPv4 packet.
func SYN(src, dst netip.AddrPort) []byte {
	pkt := ipv4Packet(addr4(src), addr4(dst), header.TCPProtocolNumber, header.TCPMinimumSize)
	tcp := header.TCP(pkt[header.IPv4MinimumSize:])
	tcp.Encode(&header.TCPFields{
		SrcPort:    src.Port(),
		DstPort:    dst.Port(),
		SeqNum:     1,
		DataOffset: header.TCPMinimumSize,
		Flags:      header.TCPFlagSyn,
		WindowSize: math.MaxUint16,
	})
	xsum := header.PseudoHeaderChecksum(header.TCPProtocolNumber, addr4(src), addr4(dst), header.TCPMinimumSize)
	tcp.SetChecksum(^tcp.CalculateChecksum(xsum))
	return pkt
}

// UDP returns a UDP datagram from src to dst with payload as an IPv4 packet.
func UDP(src, dst netip.AddrPort, payload []byte) []byte {
	length := header.UDPMinimumSize + len(payload)
	pkt := ipv4Packet(addr4(src), addr4(dst), header.UDPProtocolNumber, length)
	udp := header.UDP(pkt[header.IPv4MinimumSize:])
	udp.Encode(&header.UDPFields{SrcPort: src.Port(), DstPort: dst.Port(), Length: uint16(length)})
	copy(udp.Payload(), payload)
	xsum := header.PseudoHeaderChecksum(header.UDPProtocolNumber, addr4(src), addr4(dst), uint16(length))
	xsum = udp.CalculateChecksum(checksum.Checksum(payload, xsum))
	// RFC 768: a computed checksum of zero is sent as all ones, because a
	// zero checksum means that none was computed.
	if xsum != math.MaxUint16 {
		xsum = ^xsum
	}
	udp.SetChecksum(xsum)
	return pkt
}

// Ping returns an ICMP echo request from src to dst as an IPv4 packet.
// tuntest.Ping is no substitute: its IP and ICMP checksums are wrong, and
// gVisor drops such a packet unanswered.
func Ping(src, dst netip.Addr) []byte {
	pkt := ipv4Packet(tcpip.AddrFrom4(src.As4()), tcpip.AddrFrom4(dst.As4()), header.ICMPv4ProtocolNumber,
		header.ICMPv4MinimumSize)
	icmp := header.ICMPv4(pkt[header.IPv4MinimumSize:])
	icmp.SetType(header.ICMPv4Echo)
	icmp.SetIdent(1)
	icmp.SetSequence(1)
	icmp.SetChecksum(^checksum.Checksum(icmp, 0))
	return pkt
}

// Unreachable returns the ICMP "host unreachable" message that the
// destination of quoted, an IPv4 packet, sends back to its source. It quotes
// the IP header and the first 8 bytes of the payload of quoted.
func Unreachable(quoted []byte) []byte {
	q := header.IPv4(quoted)
	n := min(len(quoted), int(q.HeaderLength())+header.ICMPv4MinimumErrorPayloadSize)
	pkt := ipv4Packet(q.DestinationAddress(), q.SourceAddress(), header.ICMPv4ProtocolNumber, header.ICMPv4MinimumSize+n)
	icmp := header.ICMPv4(pkt[header.IPv4MinimumSize:])
	icmp.SetType(header.ICMPv4DstUnreachable)
	icmp.SetCode(header.ICMPv4HostUnreachable)
	copy(icmp.Payload(), quoted[:n])
	icmp.SetChecksum(^checksum.Checksum(icmp, 0))
	return pkt
}

// ipv4Packet returns a packet with an IPv4 header and room for a payload of
// payloadLen bytes.
func ipv4Packet(src, dst tcpip.Address, proto tcpip.TransportProtocolNumber, payloadLen int) []byte {
	pkt := make([]byte, header.IPv4MinimumSize+payloadLen)
	ip := header.IPv4(pkt)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(pkt)),
		TTL:         64,
		Protocol:    uint8(proto),
		SrcAddr:     src,
		DstAddr:     dst,
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	return pkt
}

func addr4(ap netip.AddrPort) tcpip.Address {
	return tcpip.AddrFrom4(ap.Addr().As4())
}
