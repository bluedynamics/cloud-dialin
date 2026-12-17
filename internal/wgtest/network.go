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
	"bytes"
	"fmt"
	"net"
	"net/netip"
	"sync"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
)

// defaultInboxSize is the number of datagrams a socket of NewNetwork holds
// before it loses the next one, as a full UDP receive buffer does.
const defaultInboxSize = 4096

// Network is an in-memory UDP network. Every host gets its socket with Bind.
// A datagram reaches the bind that is open at its destination address, and
// is lost when none is. The endpoints are *conn.StdNetEndpoint, so they print
// as "ip:port" in DstToString and take the same paths in wgdev as the
// endpoints of real sockets.
type Network struct {
	inboxSize int

	mu        sync.Mutex
	open      map[netip.AddrPort]*socket
	drop      map[link]bool
	sent      map[link]Counts
	overflows int
}

// Counts are the datagrams sent on one link, by WireGuard message type: the
// first byte of a datagram, 1 to 4.
type Counts struct{ Initiation, Response, Cookie, Transport int }

type link struct{ from, to netip.AddrPort }

// NewNetwork returns an empty network whose sockets hold 4,096 datagrams.
func NewNetwork() *Network {
	return NewNetworkWithInbox(defaultInboxSize)
}

// NewNetworkWithInbox returns an empty network whose sockets hold size
// datagrams each before they lose the next one. A load test whose numbers
// must not depend on the harness takes an inbox deeper than NewNetwork's,
// so that a host busy for a moment does not cost it datagrams. A size of 0 or
// less is the default size: an unbuffered inbox would lose every datagram.
// Memory: a datagram slot takes about 48 bytes, so an inbox of 64 Ki costs
// about 3 MB per socket.
func NewNetworkWithInbox(size int) *Network {
	if size <= 0 {
		size = defaultInboxSize
	}
	return &Network{
		inboxSize: size,
		open:      map[netip.AddrPort]*socket{},
		drop:      map[link]bool{},
		sent:      map[link]Counts{},
	}
}

// Bind returns a host's socket at addr. Open serves addr whatever port it is
// asked for, and fails while another bind is open at addr; a later Bind for
// addr therefore replaces a closed one.
func (n *Network) Bind(addr netip.AddrPort) conn.Bind {
	return &socket{n: n, addr: addr}
}

// Drop loses the datagrams from one address to another while on is true.
// The other direction is not affected.
func (n *Network) Drop(from, to netip.AddrPort, on bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if on {
		n.drop[link{from, to}] = true
	} else {
		delete(n.drop, link{from, to})
	}
}

// Move gives the bind open at from the address to, as a NAT that rebinds the
// host does: the host now sends from, and receives at, to. Datagrams to from
// are lost afterwards. It panics when no bind is open at from, or one is open
// at to.
func (n *Network) Move(from, to netip.AddrPort) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s, ok := n.open[from]
	if !ok {
		panic(fmt.Sprintf("wgtest: move from %s: no open bind there", from))
	}
	if _, taken := n.open[to]; taken {
		panic(fmt.Sprintf("wgtest: move to %s: a bind is open there", to))
	}
	delete(n.open, from)
	n.open[to] = s
	s.addr = to
}

// Sent returns the datagrams sent from one address to another, the lost ones
// included.
func (n *Network) Sent(from, to netip.AddrPort) Counts {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sent[link{from, to}]
}

// Overflows returns the number of datagrams lost to a full inbox. Datagrams
// lost to Drop or to an address without an open bind do not count.
func (n *Network) Overflows() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.overflows
}

// deliver counts a datagram and, unless it is lost, puts a copy into the
// inbox of the bind open at to. Callers hold n.mu.
func (n *Network) deliver(from, to netip.AddrPort, b []byte) {
	l := link{from, to}
	c := n.sent[l]
	c.count(b)
	n.sent[l] = c
	dst, ok := n.open[to]
	if !ok || n.drop[l] {
		return
	}
	select {
	case dst.inbox <- datagram{from: from, data: bytes.Clone(b)}:
	default: // a full inbox loses the datagram
		n.overflows++
	}
}

func (c *Counts) count(b []byte) {
	if len(b) == 0 {
		return
	}
	switch b[0] {
	case device.MessageInitiationType:
		c.Initiation++
	case device.MessageResponseType:
		c.Response++
	case device.MessageCookieReplyType:
		c.Cookie++
	case device.MessageTransportType:
		c.Transport++
	}
}

type datagram struct {
	from netip.AddrPort
	data []byte
}

// socket is a host's conn.Bind on a Network. Its fields are guarded by n.mu.
type socket struct {
	n      *Network
	addr   netip.AddrPort
	isOpen bool
	inbox  chan datagram // of the current Open
	closed chan struct{} // of the current Open, closed by Close
}

// Open registers the socket at its address. It ignores port: the address
// given to Bind decides.
func (s *socket) Open(uint16) ([]conn.ReceiveFunc, uint16, error) {
	s.n.mu.Lock()
	defer s.n.mu.Unlock()
	if s.isOpen {
		return nil, 0, conn.ErrBindAlreadyOpen
	}
	if _, taken := s.n.open[s.addr]; taken {
		return nil, 0, fmt.Errorf("listen on %s: address in use", s.addr)
	}
	s.isOpen = true
	s.inbox = make(chan datagram, s.n.inboxSize)
	s.closed = make(chan struct{})
	s.n.open[s.addr] = s
	return []conn.ReceiveFunc{receive(s.inbox, s.closed)}, s.addr.Port(), nil
}

// receive returns the receive function of one Open.
func receive(inbox <-chan datagram, closed <-chan struct{}) conn.ReceiveFunc {
	return func(bufs [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		select {
		case <-closed:
			return 0, net.ErrClosed
		default:
		}
		select {
		case <-closed:
			return 0, net.ErrClosed
		case d := <-inbox:
			sizes[0] = copy(bufs[0], d.data)
			eps[0] = &conn.StdNetEndpoint{AddrPort: d.from}
			return 1, nil
		}
	}
}

// Close unregisters the socket; its receive functions return net.ErrClosed.
func (s *socket) Close() error {
	s.n.mu.Lock()
	defer s.n.mu.Unlock()
	if !s.isOpen {
		return nil
	}
	s.isOpen = false
	close(s.closed)
	delete(s.n.open, s.addr)
	return nil
}

// Send sends bufs, one datagram each, from the socket's current address.
func (s *socket) Send(bufs [][]byte, ep conn.Endpoint) error {
	dst, ok := ep.(*conn.StdNetEndpoint)
	if !ok {
		return conn.ErrWrongEndpointType
	}
	s.n.mu.Lock()
	defer s.n.mu.Unlock()
	if !s.isOpen {
		return net.ErrClosed
	}
	for _, b := range bufs {
		s.n.deliver(s.addr, dst.AddrPort, b)
	}
	return nil
}

func (s *socket) ParseEndpoint(str string) (conn.Endpoint, error) {
	ap, err := netip.ParseAddrPort(str)
	if err != nil {
		return nil, err
	}
	return &conn.StdNetEndpoint{AddrPort: ap}, nil
}

func (s *socket) SetMark(uint32) error { return nil }

func (s *socket) BatchSize() int { return 1 }
