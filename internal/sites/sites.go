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
// Package sites holds the configuration a gateway pod serves: its sites, with
// their ports and peers.
package sites

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// Peer is one remote of a site.
type Peer struct {
	PublicKey wgdev.Key
	Address   netip.Addr // the peer's tunnel address
}

// AllowedIPs is the peer's address as a /32.
func (p Peer) AllowedIPs() netip.Prefix {
	return netip.PrefixFrom(p.Address, p.Address.BitLen())
}

// Port maps a listener in the pod to a port at the remote peers.
type Port struct {
	Name        string // as in the site Service
	GatewayPort uint16 // the listener in the pod
	TargetPort  uint16 // the port at the remote peers
}

// DefaultMaxConnections is the limit of a site whose MaxConnections is 0.
const DefaultMaxConnections = 200

// Site is a group of peers that serve the same ports.
type Site struct {
	Name           string
	ServiceName    string // the name of the site's Service
	Ports          []Port
	Peers          []Peer
	MaxConnections int    // the site's open connections; 0 means DefaultMaxConnections
	UID            string // the DialinSite's UID, for the owner references of its slices; "" in tests
}

// Config is the configuration a gateway pod serves.
type Config struct{ Sites []Site }

// SitePeer is a peer together with the name of its site.
type SitePeer struct {
	Site string
	Peer
}

// Validate returns the first violation, naming the site and the field.
// tunnel is the gateway's address with its subnet.
func (c Config) Validate(tunnel netip.Prefix) error {
	siteNames := map[string]bool{}
	serviceNames := map[string]bool{}
	gatewayPorts := map[uint16]bool{}
	keys := map[wgdev.Key]bool{}
	addrs := map[netip.Addr]bool{}

	for _, s := range c.Sites {
		fail := func(format string, args ...any) error {
			return fmt.Errorf("site %q: %s", s.Name, fmt.Sprintf(format, args...))
		}
		if msgs := validation.IsDNS1123Label(s.Name); len(msgs) > 0 {
			return fail("name is not a DNS label: %s", strings.Join(msgs, "; "))
		}
		if siteNames[s.Name] {
			return fail("name is used twice")
		}
		siteNames[s.Name] = true
		if msgs := validation.IsDNS1123Label(s.ServiceName); len(msgs) > 0 {
			return fail("serviceName %q is not a DNS label: %s", s.ServiceName, strings.Join(msgs, "; "))
		}
		if serviceNames[s.ServiceName] {
			return fail("serviceName %q is used twice", s.ServiceName)
		}
		serviceNames[s.ServiceName] = true

		if len(s.Ports) == 0 {
			return fail("ports is empty")
		}
		portNames := map[string]bool{}
		for i, p := range s.Ports {
			if msgs := validation.IsValidPortName(p.Name); len(msgs) > 0 {
				return fail("ports[%d].name %q is not a port name: %s", i, p.Name, strings.Join(msgs, "; "))
			}
			if portNames[p.Name] {
				return fail("ports[%d].name %q is used twice", i, p.Name)
			}
			portNames[p.Name] = true
			if p.GatewayPort == 0 {
				return fail("ports[%d].gatewayPort is 0", i)
			}
			if p.TargetPort == 0 {
				return fail("ports[%d].targetPort is 0", i)
			}
			if gatewayPorts[p.GatewayPort] {
				return fail("ports[%d].gatewayPort %d is used twice", i, p.GatewayPort)
			}
			gatewayPorts[p.GatewayPort] = true
		}

		if len(s.Peers) == 0 {
			return fail("peers is empty")
		}
		for i, p := range s.Peers {
			if keys[p.PublicKey] {
				return fail("peers[%d].publicKey is used twice", i)
			}
			keys[p.PublicKey] = true
			if err := checkAddress(p.Address, tunnel); err != nil {
				return fail("peers[%d].address %s %v", i, p.Address, err)
			}
			if addrs[p.Address] {
				return fail("peers[%d].address %s is used twice", i, p.Address)
			}
			addrs[p.Address] = true
		}
	}
	return nil
}

// checkAddress returns the reason, as the rest of a sentence, why addr cannot
// be a peer's tunnel address.
func checkAddress(addr netip.Addr, tunnel netip.Prefix) error {
	// Is4 is false for an address with a zone and for an IPv4-mapped one.
	if !addr.Is4() {
		return errors.New("is not an IPv4 address")
	}
	if !tunnel.Contains(addr) {
		return fmt.Errorf("is not in %s", tunnel)
	}
	if addr == tunnel.Addr() {
		return errors.New("is the gateway's address")
	}
	network := tunnel.Masked().Addr()
	if addr == network {
		return errors.New("is the network address")
	}
	if addr == broadcast(tunnel) {
		return errors.New("is the broadcast address")
	}
	return nil
}

// broadcast is the last address of the prefix.
func broadcast(prefix netip.Prefix) netip.Addr {
	b := prefix.Masked().Addr().As4()
	for bit := prefix.Bits(); bit < 32; bit++ {
		b[bit/8] |= 0x80 >> (bit % 8)
	}
	return netip.AddrFrom4(b)
}

// Peers returns every peer with its site, in the order of the configuration.
func (c Config) Peers() []SitePeer {
	var out []SitePeer
	for _, s := range c.Sites {
		for _, p := range s.Peers {
			out = append(out, SitePeer{Site: s.Name, Peer: p})
		}
	}
	return out
}
