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
package sites_test

import (
	"encoding/base64"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

var tunnel = netip.MustParsePrefix("10.33.0.1/24")

// key returns a distinct valid base64 key for n.
func key(n byte) string {
	var b [32]byte
	b[0] = n
	return base64.StdEncoding.EncodeToString(b[:])
}

func wgKey(t *testing.T, n byte) wgdev.Key {
	t.Helper()
	k, err := wgdev.ParseKey(key(n))
	require.NoError(t, err)
	return k
}

func TestAllowedIPs(t *testing.T) {
	p := sites.Peer{Address: netip.MustParseAddr("10.33.0.5")}
	assert.Equal(t, netip.MustParsePrefix("10.33.0.5/32"), p.AllowedIPs())
}

// port, peer, site and config build configurations for the tests.
func port(name string, gw, target uint16) sites.Port {
	return sites.Port{Name: name, GatewayPort: gw, TargetPort: target}
}

func peer(t *testing.T, k byte, addr string) sites.Peer {
	t.Helper()
	return sites.Peer{PublicKey: wgKey(t, k), Address: netip.MustParseAddr(addr)}
}

func site(name, service string, ports []sites.Port, peers ...sites.Peer) sites.Site {
	return sites.Site{Name: name, ServiceName: service, Ports: ports, Peers: peers}
}

func config(ss ...sites.Site) sites.Config { return sites.Config{Sites: ss} }

func TestValidate(t *testing.T) {
	okPort := []sites.Port{port("http", 20001, 8080)}
	okPeer := peer(t, 1, "10.33.0.5")
	acme := func(ports []sites.Port, peers ...sites.Peer) sites.Site { return site("acme", "acme", ports, peers...) }
	two := func(ports2 []sites.Port, peers2 ...sites.Peer) sites.Config {
		return config(acme(okPort, okPeer), site("other", "other", ports2, peers2...))
	}
	tests := []struct {
		name string
		cfg  sites.Config
		want string // substring of the error; empty means valid
	}{
		{"no sites", config(), ""},
		{"site name upper case", config(site("Acme", "acme", okPort, okPeer)), `site "Acme": name`},
		{"service name invalid", config(site("acme", "ac_me", okPort, okPeer)), `site "acme": serviceName`},
		{"port name invalid", config(acme([]sites.Port{port("HTTP", 20001, 8080)}, okPeer)), `site "acme": ports[0].name`},
		{"port name too long", config(acme([]sites.Port{port("abcdefghijklmnop", 20001, 8080)}, okPeer)), `site "acme": ports[0].name`},
		{"duplicate port name", config(acme(append(okPort, port("http", 20002, 8081)), okPeer)), `site "acme": ports[1].name "http" is used twice`},
		{"no ports", config(acme(nil, okPeer)), `site "acme": ports is empty`},
		{"no peers", config(acme(okPort)), `site "acme": peers is empty`},
		{"gateway port zero", config(acme([]sites.Port{port("http", 0, 8080)}, okPeer)), `site "acme": ports[0].gatewayPort`},
		{"target port zero", config(acme([]sites.Port{port("http", 20001, 0)}, okPeer)), `site "acme": ports[0].targetPort`},
		{"gateway port twice in a site", config(acme(append(okPort, port("alt", 20001, 8081)), okPeer)), `site "acme": ports[1].gatewayPort 20001 is used twice`},
		{"gateway port in two sites", two(okPort, peer(t, 2, "10.33.0.6")), `site "other": ports[0].gatewayPort 20001 is used twice`},
		{"duplicate site name", config(acme(okPort, okPeer), acme(okPort, okPeer)), `site "acme": name is used twice`},
		{"key twice in a site", config(acme(okPort, okPeer, peer(t, 1, "10.33.0.6"))), `site "acme": peers[1].publicKey is used twice`},
		{"key in two sites", two([]sites.Port{port("http", 20002, 8080)}, peer(t, 1, "10.33.0.6")), `site "other": peers[0].publicKey is used twice`},
		{"address in two sites", two([]sites.Port{port("http", 20002, 8080)}, peer(t, 2, "10.33.0.5")), `site "other": peers[0].address 10.33.0.5 is used twice`},
		{"address outside subnet", config(acme(okPort, peer(t, 1, "10.34.0.5"))), `site "acme": peers[0].address 10.34.0.5 is not in 10.33.0.1/24`},
		{"address is gateway", config(acme(okPort, okPeer, peer(t, 2, "10.33.0.1"))), `site "acme": peers[1].address 10.33.0.1 is the gateway's address`},
		{"address is network", config(acme(okPort, peer(t, 1, "10.33.0.0"))), `peers[0].address 10.33.0.0 is the network address`},
		{"address is broadcast", config(acme(okPort, peer(t, 1, "10.33.0.255"))), `peers[0].address 10.33.0.255 is the broadcast address`},
		{"address is IPv6", config(acme(okPort, peer(t, 1, "fd00::5"))), `peers[0].address fd00::5 is not an IPv4 address`},
		{"address has a zone", config(acme(okPort, peer(t, 1, "fe80::1%eth0"))), `peers[0].address fe80::1%eth0 is not an IPv4 address`},
		{"service name in two sites", config(site("a", "svc", okPort, okPeer),
			site("b", "svc", []sites.Port{port("http", 20002, 8080)}, peer(t, 2, "10.33.0.6"))), `site "b": serviceName "svc" is used twice`},
		{"address is IPv4-mapped", config(acme(okPort, peer(t, 1, "::ffff:10.33.0.5"))), `is not an IPv4 address`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate(tunnel)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestPeers(t *testing.T) {
	cfg := config(
		site("a", "a", []sites.Port{port("http", 20001, 80)}, peer(t, 1, "10.33.0.5"), peer(t, 2, "10.33.0.6")),
		site("b", "b", []sites.Port{port("http", 20002, 80)}, peer(t, 3, "10.33.0.7")),
	)

	got := cfg.Peers()
	require.Len(t, got, 3)
	assert.Equal(t, "a", got[0].Site)
	assert.Equal(t, "a", got[1].Site)
	assert.Equal(t, "b", got[2].Site)
	assert.Equal(t, wgKey(t, 1), got[0].PublicKey)
	assert.Equal(t, wgKey(t, 2), got[1].PublicKey)
	assert.Equal(t, netip.MustParseAddr("10.33.0.7"), got[2].Address)
}
