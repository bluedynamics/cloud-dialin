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

package source_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/source"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// created is the creation time of the first test site; the others follow a
// minute apart.
var created = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// peerKey is a WireGuard public key of 32 bytes b.
func peerKey(b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))
}

func wgKey(t *testing.T, b byte) wgdev.Key {
	t.Helper()
	k, err := wgdev.ParseKey(peerKey(b))
	require.NoError(t, err)
	return k
}

func testGateway(ns string) *v1alpha1.DialinGateway {
	return &v1alpha1.DialinGateway{
		Namespace: ns, Name: "main", UID: "gateway-uid",
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:  map[string]string{"dialin": "true"},
			TunnelAddress: "10.33.0.1/24",
		},
	}
}

// testSite is the site name of gateway main, created order minutes after
// created, with the ports http (80 → 8080) and alt (81 → 8081) and one
// peer at 10.33.0.<host> with a key of its own. It is accepted, with the
// gateway ports 20000+2*order and 20001+2*order.
func testSite(ns, name string, order int, host byte) v1alpha1.DialinSite {
	site := v1alpha1.DialinSite{
		Namespace: ns, Name: name, UID: types.UID(name + "-uid"),
		CreationTimestamp: metav1.NewTime(created.Add(time.Duration(order) * time.Minute)),
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: "main"},
			Peers:      []v1alpha1.SitePeer{{PublicKey: peerKey(host), Address: fmt.Sprintf("10.33.0.%d", host)}},
			Ports: []v1alpha1.SitePort{
				{Name: "http", Port: 80, TargetPort: 8080},
				{Name: "alt", Port: 81, TargetPort: 8081},
			},
		},
	}
	accept(&site, int32(20000+2*order), int32(20001+2*order))
	return site
}

// accept sets Accepted=True on site, confirms its Service name and
// allocates the gateway ports to its ports in spec order, as the controller
// does.
func accept(site *v1alpha1.DialinSite, gatewayPorts ...int32) {
	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonAccepted,
		ObservedGeneration: site.Generation,
	})
	site.Status.ServiceName = site.Spec.Service.Name
	if site.Status.ServiceName == "" {
		site.Status.ServiceName = site.Name
	}
	site.Status.Ports = nil
	for i, p := range gatewayPorts {
		site.Status.Ports = append(site.Status.Ports,
			v1alpha1.SitePortStatus{Name: site.Spec.Ports[i].Name, GatewayPort: p})
	}
}

func names(cfg sites.Config) []string {
	out := make([]string, 0, len(cfg.Sites))
	for _, s := range cfg.Sites {
		out = append(out, s.Name)
	}
	return out
}

func TestTranslate(t *testing.T) {
	gw := testGateway("ns")
	t.Run("accepted", func(t *testing.T) {
		site := testSite("ns", "acme", 0, 5)
		site.Spec.MaxConnections = new(int32(50))
		cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{site})
		assert.Empty(t, skips)
		assert.Equal(t, sites.Config{Sites: []sites.Site{{
			Name:        "acme",
			ServiceName: "acme",
			UID:         "acme-uid",
			Ports: []sites.Port{
				{Name: "http", GatewayPort: 20000, TargetPort: 8080},
				{Name: "alt", GatewayPort: 20001, TargetPort: 8081},
			},
			Peers:          []sites.Peer{{PublicKey: wgKey(t, 5), Address: netip.MustParseAddr("10.33.0.5")}},
			MaxConnections: 50,
		}}}, cfg)
	})
	t.Run("service name and default limit", func(t *testing.T) {
		site := testSite("ns", "acme", 0, 5)
		site.Spec.Service.Name = "acme-web"
		accept(&site, 20000, 20001)
		cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{site})
		assert.Empty(t, skips)
		require.Len(t, cfg.Sites, 1)
		assert.Equal(t, "acme-web", cfg.Sites[0].ServiceName)
		assert.Zero(t, cfg.Sites[0].MaxConnections, "0 means sites.DefaultMaxConnections")
	})
	t.Run("the Service name the controller confirmed", func(t *testing.T) {
		// A rename that raced the webhook names a foreign Service in the
		// spec, while the stale Accepted still stands for the old name.
		site := testSite("ns", "acme", 0, 5)
		site.Spec.Service.Name = "foreign"
		cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{site})
		assert.Empty(t, skips)
		require.Len(t, cfg.Sites, 1)
		assert.Equal(t, "acme", cfg.Sites[0].ServiceName, "the name in the status, not the spec's")
	})
	t.Run("a Service name confirmed for an older site", func(t *testing.T) {
		older, newer := testSite("ns", "older", 0, 5), testSite("ns", "newer", 1, 6)
		newer.Status.ServiceName = "older"
		cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{newer, older})
		assert.Equal(t, []string{"older"}, names(cfg))
		require.Len(t, skips, 1)
		assert.Equal(t, "newer", skips[0].Site)
		assert.Contains(t, skips[0].Reason, `the Service name "older" in its status is used by site "older"`)
	})

	for _, tc := range []struct {
		name   string
		change func(*v1alpha1.DialinSite)
		reason string
	}{
		{"no Accepted condition", func(s *v1alpha1.DialinSite) { s.Status.Conditions = nil }, "not accepted"},
		{"Accepted False", func(s *v1alpha1.DialinSite) {
			meta.SetStatusCondition(&s.Status.Conditions, metav1.Condition{
				Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonConflict,
			})
		}, "not accepted"},
		{"no port allocated", func(s *v1alpha1.DialinSite) { s.Status.Ports = nil }, "no port has a gateway port"},
		{"no Service name in the status", func(s *v1alpha1.DialinSite) { s.Status.ServiceName = "" },
			"no Service name in its status"},
		{"every port allocated 0", func(s *v1alpha1.DialinSite) {
			s.Status.Ports[0].GatewayPort, s.Status.Ports[1].GatewayPort = 0, 0
		}, "no port has a gateway port"},
		{"another gateway", func(s *v1alpha1.DialinSite) { s.Spec.GatewayRef.Name = "other" },
			`belongs to gateway "other"`},
		{"an address outside the tunnel", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.34.0.5" },
			"spec.peers[0].address"},
		{"the gateway's own address", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.1" },
			"spec.peers[0].address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := testSite("ns", "acme", 0, 5)
			tc.change(&site)
			cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{site})
			assert.Empty(t, cfg.Sites)
			require.Len(t, skips, 1)
			assert.Equal(t, "acme", skips[0].Site)
			assert.Contains(t, skips[0].Reason, tc.reason)
		})
	}
}

// A port the controller has not allocated yet, as when a pod reads a site's
// new spec before the status that allocates its new port, is left out alone:
// the site stays served with its other ports, so its peers keep their device
// peers and sessions (R54).
func TestTranslateLeavesOutAnUnallocatedPort(t *testing.T) {
	gw := testGateway("ns")
	for _, tc := range []struct {
		name   string
		change func(*v1alpha1.DialinSite)
	}{
		{"without allocation", func(s *v1alpha1.DialinSite) { s.Status.Ports = s.Status.Ports[:1] }},
		{"allocated 0", func(s *v1alpha1.DialinSite) { s.Status.Ports[1].GatewayPort = 0 }},
		{"allocated above 65535", func(s *v1alpha1.DialinSite) { s.Status.Ports[1].GatewayPort = 70000 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := testSite("ns", "acme", 0, 5)
			tc.change(&site)
			cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{site})
			require.Equal(t, []string{"acme"}, names(cfg))
			assert.Equal(t, []sites.Port{{Name: "http", GatewayPort: 20000, TargetPort: 8080}}, cfg.Sites[0].Ports)
			assert.Equal(t, []sites.Peer{{PublicKey: wgKey(t, 5), Address: netip.MustParseAddr("10.33.0.5")}},
				cfg.Sites[0].Peers)
			assert.Equal(t, []source.Skip{{Site: "acme", Port: "alt", Reason: "has no gateway port"}}, skips)
		})
	}
	t.Run("a later site may use the unallocated port's number", func(t *testing.T) {
		older, newer := testSite("ns", "older", 0, 5), testSite("ns", "newer", 1, 6)
		older.Status.Ports = older.Status.Ports[:1]
		accept(&newer, 20001, 20002)
		cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{newer, older})
		assert.Equal(t, []string{"older", "newer"}, names(cfg))
		assert.Equal(t, []source.Skip{{Site: "older", Port: "alt", Reason: "has no gateway port"}}, skips)
	})
}

// Two sites that both carry Accepted=True, as a stale status can after a
// conflict the controller has not yet seen: only the older one is
// configured, so no pod configures a key, an address or a gateway port
// twice (Review Focus 1).
func TestTranslateOlderWins(t *testing.T) {
	gw := testGateway("ns")
	t.Run("in age order", func(t *testing.T) {
		older, newer := testSite("ns", "zeta", 0, 5), testSite("ns", "alpha", 1, 6)
		cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{newer, older})
		assert.Empty(t, skips)
		assert.Equal(t, []string{"zeta", "alpha"}, names(cfg))
	})
	for _, tc := range []struct {
		name   string
		change func(newer *v1alpha1.DialinSite)
		reason string
	}{
		{"same key", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].PublicKey = peerKey(5) },
			`already used by site "older"`},
		{"same address", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.5" },
			`already used by site "older"`},
		{"same Service name", func(s *v1alpha1.DialinSite) { s.Spec.Service.Name = "older" },
			`already used by site "older"`},
		{"same gateway port", func(s *v1alpha1.DialinSite) { s.Status.Ports[1].GatewayPort = 20000 },
			`gateway port 20000 is already used by site "older"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			older, newer := testSite("ns", "older", 0, 5), testSite("ns", "newer", 1, 6)
			tc.change(&newer)
			cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{newer, older})
			assert.Equal(t, []string{"older"}, names(cfg))
			require.Len(t, skips, 1)
			assert.Equal(t, "newer", skips[0].Site)
			assert.Contains(t, skips[0].Reason, tc.reason)
		})
	}
	t.Run("same creation time", func(t *testing.T) {
		a, b := testSite("ns", "a", 0, 5), testSite("ns", "b", 0, 6)
		accept(&b, 20010, 20011)
		b.Spec.Peers[0].PublicKey = peerKey(5)
		cfg, skips := source.Translate(gw, []v1alpha1.DialinSite{b, a})
		assert.Equal(t, []string{"a"}, names(cfg), "the name decides")
		require.Len(t, skips, 1)
		assert.Equal(t, "b", skips[0].Site)
	})
}
