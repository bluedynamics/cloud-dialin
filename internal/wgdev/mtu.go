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
	"errors"
	"fmt"
	"net/netip"
)

const (
	// wireGuardOverhead is what WireGuard adds to a tunnel packet over IPv6:
	// 40 bytes of IPv6 header, 8 of UDP and 32 of WireGuard. Over IPv4 it is
	// 20 bytes less, so the tunnel MTU fits both.
	wireGuardOverhead = 80
	// maxTunnelMTU keeps a datagram between the gateway and a remote at 1360
	// bytes over IPv6 and 1340 over IPv4. Common internet paths carry that
	// whole, consumer lines with PPPoE or DS-Lite and most mobile networks
	// among them. WireGuard does not set "don't fragment", so a larger
	// datagram is fragmented on a smaller path, and the internet loses
	// fragments too often to rely on them.
	maxTunnelMTU = 1280
	// minTunnelMTU is the IPv4 datagram size every host must accept; the
	// tunnel carries IPv4 only.
	minTunnelMTU = 576
)

// internetProbes stand for any address on the internet. They are reserved
// for documentation, so a pod reaches them by its default route, the route
// it reaches the remotes by.
var internetProbes = []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")}

// TunnelMTU returns the tunnel MTU for a pod whose route to the internet
// carries routeMTU bytes per datagram: routeMTU less WireGuard's overhead,
// at most maxTunnelMTU. The netstack announces the matching MSS, so TCP on
// both ends sends segments whose datagrams leave the pod and cross the
// internet unfragmented, whatever MTU the remote's interface has.
func TunnelMTU(routeMTU int) (int, error) {
	mtu := min(routeMTU-wireGuardOverhead, maxTunnelMTU)
	if mtu < minTunnelMTU {
		return 0, fmt.Errorf("route MTU %d leaves %d bytes for the tunnel, less than the %d IPv4 needs",
			routeMTU, mtu, minTunnelMTU)
	}
	return mtu, nil
}

// InternetRouteMTU returns the smaller MTU of the pod's routes to the
// internet over IPv4 and over IPv6, as routeMTU reports them. A family the
// pod has no such route for is left out.
func InternetRouteMTU(routeMTU func(netip.Addr) (int, error)) (int, error) {
	mtu := 0
	var errs []error
	for _, probe := range internetProbes {
		m, err := routeMTU(probe)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if mtu == 0 || m < mtu {
			mtu = m
		}
	}
	if mtu == 0 {
		return 0, fmt.Errorf("no route to the internet: %w", errors.Join(errs...))
	}
	return mtu, nil
}
