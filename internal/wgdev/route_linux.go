//go:build linux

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
	"fmt"
	"net"
	"net/netip"

	"golang.org/x/sys/unix"
)

// RouteMTU returns the MTU of the route the kernel takes to dst: the size
// above which it fragments a datagram to dst.
func RouteMTU(dst netip.Addr) (int, error) {
	network, level, option := "udp4", unix.IPPROTO_IP, unix.IP_MTU
	if dst.Is6() {
		network, level, option = "udp6", unix.IPPROTO_IPV6, unix.IPV6_MTU
	}
	// Connecting a UDP socket looks up the route and sends nothing; the
	// port does not matter.
	c, err := net.DialUDP(network, nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(dst, 9)))
	if err != nil {
		return 0, fmt.Errorf("route to %s: %w", dst, err)
	}
	defer c.Close() //nolint:errcheck // nothing was sent
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("route to %s: %w", dst, err)
	}
	var mtu int
	var mtuErr error
	if err := raw.Control(func(fd uintptr) { mtu, mtuErr = unix.GetsockoptInt(int(fd), level, option) }); err != nil {
		return 0, fmt.Errorf("route to %s: %w", dst, err)
	}
	if mtuErr != nil {
		return 0, fmt.Errorf("MTU of the route to %s: %w", dst, mtuErr)
	}
	return mtu, nil
}
