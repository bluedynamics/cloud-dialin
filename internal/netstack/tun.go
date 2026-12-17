/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2017-2025 WireGuard LLC. All Rights Reserved.
 * Trimmed copy of golang.zx2c4.com/wireguard/tun/netstack with a close-safe packet channel (see Close),
 * a stack that takes only TCP, pings and ICMP errors about the sender's own connections (see accepted)
 * and typed dial errors (see DialContextTCPAddrPort).
 */

// Package netstack provides a WireGuard TUN device backed by a gVisor
// userspace network stack, and TCP dialing and listening through that stack.
package netstack

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"sync"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// ErrRefused is the dial error when the remote answered the SYN with a reset.
var ErrRefused = errors.New("connection refused")

// quotedPayloadSize is how much of the packet's payload an ICMP error quotes
// at least after its IP header: the first 8 bytes, which hold the ports (RFC
// 792, RFC 4443).
const quotedPayloadSize = 8

type netTun struct {
	ep             *channel.Endpoint
	stack          *stack.Stack
	events         chan wgtun.Event
	notifyHandle   *channel.NotificationHandle
	incomingPacket chan *buffer.View
	closed         chan struct{}
	closeOnce      sync.Once
	mtu            int
	hasV4, hasV6   bool
	// addrs are the stack's own addresses, the only sources an ICMP error
	// may quote.
	addrs []tcpip.Address
}

// Net dials and listens on TCP through the netstack of a TUN device created
// by CreateNetTUN.
type Net netTun

// CreateNetTUN creates a TUN device backed by a gVisor netstack that owns
// localAddresses, and the Net to dial and listen through it. Closing the
// device closes the netstack.
func CreateNetTUN(localAddresses []netip.Addr, mtu int) (wgtun.Device, *Net, error) {
	opts := stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		// TCP alone: the network layer answers echo requests and hands ICMP
		// errors to the TCP endpoint they quote; the ICMP transport serves
		// only ping sockets, which nothing here opens.
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol},
		HandleLocal:        true,
	}
	dev := &netTun{
		ep:             channel.New(1024, uint32(mtu), ""),
		stack:          stack.New(opts),
		events:         make(chan wgtun.Event, 10),
		incomingPacket: make(chan *buffer.View),
		closed:         make(chan struct{}),
		mtu:            mtu,
	}
	sackEnabledOpt := tcpip.TCPSACKEnabled(true) // TCP SACK is disabled by default
	tcpipErr := dev.stack.SetTransportProtocolOption(tcp.ProtocolNumber, &sackEnabledOpt)
	if tcpipErr != nil {
		return nil, nil, fmt.Errorf("could not enable TCP SACK: %v", tcpipErr)
	}
	dev.notifyHandle = dev.ep.AddNotify(dev)
	tcpipErr = dev.stack.CreateNIC(1, dev.ep)
	if tcpipErr != nil {
		return nil, nil, fmt.Errorf("CreateNIC: %v", tcpipErr)
	}
	for _, ip := range localAddresses {
		var protoNumber tcpip.NetworkProtocolNumber
		if ip.Is4() {
			protoNumber = ipv4.ProtocolNumber
		} else if ip.Is6() {
			protoNumber = ipv6.ProtocolNumber
		}
		protoAddr := tcpip.ProtocolAddress{
			Protocol:          protoNumber,
			AddressWithPrefix: tcpip.AddrFromSlice(ip.AsSlice()).WithPrefix(),
		}
		tcpipErr := dev.stack.AddProtocolAddress(1, protoAddr, stack.AddressProperties{})
		if tcpipErr != nil {
			return nil, nil, fmt.Errorf("AddProtocolAddress(%v): %v", ip, tcpipErr)
		}
		dev.addrs = append(dev.addrs, protoAddr.AddressWithPrefix.Address)
		if ip.Is4() {
			dev.hasV4 = true
		} else if ip.Is6() {
			dev.hasV6 = true
		}
	}
	if dev.hasV4 {
		dev.stack.AddRoute(tcpip.Route{Destination: header.IPv4EmptySubnet, NIC: 1})
	}
	if dev.hasV6 {
		dev.stack.AddRoute(tcpip.Route{Destination: header.IPv6EmptySubnet, NIC: 1})
	}

	dev.events <- wgtun.EventUp
	return dev, (*Net)(dev), nil
}

func (tun *netTun) Name() (string, error) {
	return "go", nil
}

func (tun *netTun) File() *os.File {
	return nil
}

func (tun *netTun) Events() <-chan wgtun.Event {
	return tun.events
}

func (tun *netTun) Read(buf [][]byte, sizes []int, offset int) (int, error) {
	var view *buffer.View
	select {
	case view = <-tun.incomingPacket:
	case <-tun.closed:
		return 0, os.ErrClosed
	}

	n, err := view.Read(buf[0][offset:])
	if err != nil {
		return 0, err
	}
	sizes[0] = n
	return 1, nil
}

func (tun *netTun) Write(buf [][]byte, offset int) (int, error) {
	for _, buf := range buf {
		packet := buf[offset:]
		if len(packet) == 0 {
			continue
		}

		proto, ok := tun.accepted(packet)
		if !ok {
			// Dropped, but reported as written: wireguard-go logs every
			// failed write as an error.
			continue
		}
		pkb := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(packet)})
		tun.ep.InjectInbound(proto, pkb)
	}
	return len(buf), nil
}

// accepted reports whether packet goes to the stack, and as which network
// protocol. No IPv4 fragment goes: TCP on both ends sizes its segments by the
// tunnel MTU and sets "don't fragment", so a fragment comes from a broken or
// hostile remote, and the stack's reassembly memory is shared by all peers.
// (An IPv6 fragment has a fragment extension header, so its transport
// protocol is not TCP or ICMPv6 and it is dropped below.) Only TCP and ICMP go: the stack has no other transport, and
// would answer a UDP datagram with an ICMP protocol unreachable. Of ICMP only
// echo requests and errors about the sender's own connections go (see
// acceptedICMPv4 and acceptedICMPv6).
func (tun *netTun) accepted(packet []byte) (tcpip.NetworkProtocolNumber, bool) {
	switch packet[0] >> 4 {
	case 4:
		if len(packet) < header.IPv4MinimumSize {
			return 0, false
		}
		ip := header.IPv4(packet)
		if ip.More() || ip.FragmentOffset() != 0 {
			return 0, false
		}
		switch ip.TransportProtocol() {
		case header.TCPProtocolNumber:
			return header.IPv4ProtocolNumber, true
		case header.ICMPv4ProtocolNumber:
			return header.IPv4ProtocolNumber, tun.acceptedICMPv4(ip)
		}
	case 6:
		if len(packet) < header.IPv6MinimumSize {
			return 0, false
		}
		ip := header.IPv6(packet)
		switch ip.TransportProtocol() {
		case header.TCPProtocolNumber:
			return header.IPv6ProtocolNumber, true
		case header.ICMPv6ProtocolNumber:
			return header.IPv6ProtocolNumber, tun.acceptedICMPv6(ip)
		}
	}
	return 0, false
}

// acceptedICMPv4 reports whether an ICMP packet goes to the stack: an echo
// request, so the gateway address answers a ping, or an error (destination
// unreachable, time exceeded, parameter problem) that quotes a packet from
// the stack to the error's source (see acceptedError).
//
// accepted has dropped every fragment already, so the decision here never
// depends on how the stack reassembles packets. The cost is that a ping whose
// packet does not fit into one tunnel packet gets no answer; a normal ping
// fits.
func (tun *netTun) acceptedICMPv4(ip header.IPv4) bool {
	if !ip.IsValid(len(ip)) {
		return false
	}
	msg := header.ICMPv4(ip.Payload())
	if len(msg) < header.ICMPv4MinimumSize {
		return false
	}
	switch msg.Type() {
	case header.ICMPv4Echo:
		return true
	case header.ICMPv4DstUnreachable, header.ICMPv4TimeExceeded, header.ICMPv4ParamProblem:
		q := header.IPv4(msg.Payload())
		if len(q) < header.IPv4MinimumSize || header.IPVersion(q) != header.IPv4Version ||
			q.HeaderLength() < header.IPv4MinimumSize || len(q) < int(q.HeaderLength())+quotedPayloadSize {
			return false
		}
		return tun.acceptedError(ip.SourceAddress(), q.SourceAddress(), q.DestinationAddress())
	}
	return false
}

// acceptedICMPv6 is acceptedICMPv4 for ICMPv6: echo requests, and errors
// (destination unreachable, packet too big, time exceeded, parameter
// problem) about a packet from the stack to the error's source. An IPv6
// fragment carries a fragment extension header, so its transport protocol is
// not ICMPv6 and it never gets here: the filter drops it with every other
// packet that has extension headers.
func (tun *netTun) acceptedICMPv6(ip header.IPv6) bool {
	if !ip.IsValid(len(ip)) {
		return false
	}
	msg := header.ICMPv6(ip.Payload())
	if len(msg) < header.ICMPv6MinimumSize {
		return false
	}
	switch msg.Type() {
	case header.ICMPv6EchoRequest:
		return true
	case header.ICMPv6DstUnreachable, header.ICMPv6PacketTooBig, header.ICMPv6TimeExceeded,
		header.ICMPv6ParamProblem:
		q := header.IPv6(msg[header.ICMPv6ErrorHeaderSize:])
		if len(q) < header.IPv6MinimumSize+quotedPayloadSize || header.IPVersion(q) != header.IPv6Version {
			return false
		}
		return tun.acceptedError(ip.SourceAddress(), q.SourceAddress(), q.DestinationAddress())
	}
	return false
}

// acceptedError reports whether an ICMP error from source that quotes a
// packet from quotedSrc to quotedDst goes to the stack. The stack hands an
// error to the TCP connection that the quote names, and checks neither that
// the error comes from the quoted destination nor the quoted sequence
// number. So a peer could end or slow down the gateway's connections to
// another peer: a host unreachable ends a dial, a fragmentation needed with
// MTU 0 shrinks every segment to one byte. WireGuard guarantees that source
// is the sending peer's own address (W12), so an error goes only when it
// quotes a packet from the stack to that address: a peer can then affect
// only its own connections.
func (tun *netTun) acceptedError(source, quotedSrc, quotedDst tcpip.Address) bool {
	return quotedDst == source && slices.Contains(tun.addrs, quotedSrc)
}

func (tun *netTun) WriteNotify() {
	pkt := tun.ep.Read()
	if pkt == nil {
		return
	}

	view := pkt.ToView()
	pkt.DecRef()

	select {
	case tun.incomingPacket <- view:
	case <-tun.closed:
		view.Release()
	}
}

// Close never closes incomingPacket, unlike upstream: the channel endpoint
// calls WriteNotify outside its lock, so RemoveNotify does not wait for a
// WriteNotify in flight, and closing the channel under its send races and
// can panic. Closing closed first releases every blocked WriteNotify and
// Read. It must come before stack.Close: a goroutine blocked in WriteNotify
// can hold its TCP endpoint's lock, which the endpoint's Abort waits for.
func (tun *netTun) Close() error {
	tun.closeOnce.Do(func() {
		close(tun.closed)
		tun.stack.RemoveNIC(1)
		tun.stack.Close()
		tun.ep.RemoveNotify(tun.notifyHandle)
		tun.ep.Close()
		close(tun.events)
	})
	return nil
}

func (tun *netTun) MTU() (int, error) {
	return tun.mtu, nil
}

func (tun *netTun) BatchSize() int {
	return 1
}

func convertToFullAddr(endpoint netip.AddrPort) (tcpip.FullAddress, tcpip.NetworkProtocolNumber) {
	var protoNumber tcpip.NetworkProtocolNumber
	if endpoint.Addr().Is4() {
		protoNumber = ipv4.ProtocolNumber
	} else {
		protoNumber = ipv6.ProtocolNumber
	}
	return tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFromSlice(endpoint.Addr().AsSlice()),
		Port: endpoint.Port(),
	}, protoNumber
}

// DialContextTCPAddrPort opens a TCP connection to addr through the netstack.
// Its error wraps ErrRefused when the remote answered with a reset, and is
// the context's error when ctx ends first.
//
// It follows gonet.DialTCPWithBind, which turns every dial error into a
// string, so a caller could not tell a closed port from a host that is down.
func (net *Net) DialContextTCPAddrPort(ctx context.Context, addr netip.AddrPort) (*gonet.TCPConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fa, pn := convertToFullAddr(addr)
	var wq waiter.Queue
	ep, tcpErr := net.stack.NewEndpoint(tcp.ProtocolNumber, pn, &wq)
	if tcpErr != nil {
		return nil, fmt.Errorf("dial %s: %s", addr, tcpErr)
	}
	// Connect always returns an error, so the entry is registered before it.
	waitEntry, notifyCh := waiter.NewChannelEntry(waiter.WritableEvents)
	wq.EventRegister(&waitEntry)
	defer wq.EventUnregister(&waitEntry)

	tcpErr = ep.Connect(fa)
	if _, ok := tcpErr.(*tcpip.ErrConnectStarted); ok {
		select {
		case <-ctx.Done():
			ep.Close()
			return nil, ctx.Err()
		case <-notifyCh:
		}
		tcpErr = ep.LastError()
	}
	if tcpErr != nil {
		ep.Close()
		if _, ok := tcpErr.(*tcpip.ErrConnectionRefused); ok {
			return nil, fmt.Errorf("dial %s: %w", addr, ErrRefused)
		}
		return nil, fmt.Errorf("dial %s: %s", addr, tcpErr)
	}
	return gonet.NewTCPConn(&wq, ep), nil
}

// ListenTCPAddrPort listens for TCP connections on addr in the netstack.
func (net *Net) ListenTCPAddrPort(addr netip.AddrPort) (*gonet.TCPListener, error) {
	fa, pn := convertToFullAddr(addr)
	return gonet.ListenTCP(net.stack, fa, pn)
}
