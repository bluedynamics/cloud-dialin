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

package validate_test

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/validate"
)

// key returns a valid WireGuard public key, a different one for each i.
func key(i int) string {
	b := make([]byte, 32)
	b[0] = byte(i)
	return base64.StdEncoding.EncodeToString(b)
}

// gateway is a valid gateway with every default filled in, as the API
// server hands it to the webhook.
func gateway() *v1alpha1.DialinGateway {
	return &v1alpha1.DialinGateway{
		Namespace: "ns", Name: "gw",
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:     map[string]string{"role": "gateway"},
			ZoneLabel:        new("topology.kubernetes.io/zone"),
			TunnelAddress:    "10.33.0.1/24",
			Service:          v1alpha1.GatewayService{Type: new(corev1.ServiceTypeNodePort), NodePort: new(int32(31820))},
			ForwardPortRange: v1alpha1.PortRange{From: new(int32(20000)), To: new(int32(29999))},
			PeerIdleTimeout:  &metav1.Duration{Duration: 45 * time.Second},
			Probe: v1alpha1.ProbeSpec{
				Interval: &metav1.Duration{Duration: 5 * time.Second}, Timeout: &metav1.Duration{Duration: 2 * time.Second}, FailureThreshold: new(int32(2)),
			},
			MemberLease: v1alpha1.MemberLeaseSpec{Duration: &metav1.Duration{Duration: 10 * time.Second}, RenewInterval: &metav1.Duration{Duration: 2 * time.Second}},
		},
	}
}

// site is a valid site "acme" of gateway "gw" with the peers 10.33.0.5 and .6.
func site() *v1alpha1.DialinSite {
	return &v1alpha1.DialinSite{
		Namespace: "ns", Name: "acme",
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: "gw"},
			Peers: []v1alpha1.SitePeer{
				{PublicKey: key(1), Address: "10.33.0.5"},
				{PublicKey: key(2), Address: "10.33.0.6"},
			},
			Ports: []v1alpha1.SitePort{
				{Name: "http", Port: 80, TargetPort: 8080, Protocol: new(corev1.ProtocolTCP)},
				{Name: "alt", Port: 81, TargetPort: 8081, Protocol: new(corev1.ProtocolTCP)},
			},
			MaxConnections: new(int32(200)),
		},
	}
}

// requireErrors asserts that errs has exactly one error at each path of want,
// of the type the map gives.
func requireErrors(t *testing.T, want map[string]field.ErrorType, errs field.ErrorList) {
	t.Helper()
	if want == nil {
		want = map[string]field.ErrorType{}
	}
	got := map[string]field.ErrorType{}
	for _, e := range errs {
		got[e.Field] = e.Type
	}
	assert.Equal(t, want, got, "errors: %v", errs)
	assert.Len(t, errs, len(want), "errors: %v", errs)
}

func TestValidObjects(t *testing.T) {
	assert.Empty(t, validate.Gateway(gateway()))
	assert.Empty(t, validate.Site(site(), nil))
	assert.Empty(t, validate.Site(site(), gateway()))
}

func TestGateway(t *testing.T) {
	invalid := field.ErrorTypeInvalid
	tests := []struct {
		name   string
		mutate func(*v1alpha1.DialinGateway)
		want   map[string]field.ErrorType
	}{
		{"name too long", func(g *v1alpha1.DialinGateway) { g.Name = "a123456789012345678901234567890123456789012345678901234" },
			map[string]field.ErrorType{"metadata.name": invalid}},
		{"name not a DNS-1035 label", func(g *v1alpha1.DialinGateway) { g.Name = "1gw" },
			map[string]field.ErrorType{"metadata.name": invalid}},
		{"empty node selector", func(g *v1alpha1.DialinGateway) { g.Spec.NodeSelector = nil },
			map[string]field.ErrorType{"spec.nodeSelector": field.ErrorTypeRequired}},
		{"tunnel address not CIDR", func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.33.0.1" },
			map[string]field.ErrorType{"spec.tunnelAddress": invalid}},
		{"tunnel address IPv6", func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "fd00::1/64" },
			map[string]field.ErrorType{"spec.tunnelAddress": invalid}},
		{"tunnel prefix above 30", func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.33.0.1/31" },
			map[string]field.ErrorType{"spec.tunnelAddress": invalid}},
		{"tunnel address is the network address", func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.33.0.0/24" },
			map[string]field.ErrorType{"spec.tunnelAddress": invalid}},
		{"tunnel address is the broadcast address", func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.33.0.255/24" },
			map[string]field.ErrorType{"spec.tunnelAddress": invalid}},
		{"service type", func(g *v1alpha1.DialinGateway) { g.Spec.Service.Type = new(corev1.ServiceTypeClusterIP) },
			map[string]field.ErrorType{"spec.service.type": field.ErrorTypeNotSupported}},
		{"node port zero", func(g *v1alpha1.DialinGateway) { g.Spec.Service.NodePort = new(int32(0)) },
			map[string]field.ErrorType{"spec.service.nodePort": invalid}},
		{"port range from below 1024", func(g *v1alpha1.DialinGateway) { g.Spec.ForwardPortRange.From = new(int32(1023)) },
			map[string]field.ErrorType{"spec.forwardPortRange.from": invalid}},
		{"port range to above 65535", func(g *v1alpha1.DialinGateway) { g.Spec.ForwardPortRange.To = new(int32(65536)) },
			map[string]field.ErrorType{"spec.forwardPortRange.to": invalid}},
		{"port range from above to", func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(3000)), To: new(int32(2000))}
		},
			map[string]field.ErrorType{"spec.forwardPortRange": invalid}},
		{"port range holds 8080", func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(8000)), To: new(int32(8100))}
		},
			map[string]field.ErrorType{"spec.forwardPortRange": invalid}},
		{"port range holds 9090", func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(9090)), To: new(int32(9100))}
		},
			map[string]field.ErrorType{"spec.forwardPortRange": invalid}},
		{"peerIdleTimeout zero", func(g *v1alpha1.DialinGateway) { g.Spec.PeerIdleTimeout = &metav1.Duration{Duration: 0} },
			map[string]field.ErrorType{"spec.peerIdleTimeout": invalid}},
		{"peerIdleTimeout below 3 probe intervals", func(g *v1alpha1.DialinGateway) { g.Spec.PeerIdleTimeout = &metav1.Duration{Duration: 14 * time.Second} },
			map[string]field.ErrorType{"spec.peerIdleTimeout": invalid}},
		{"peerIdleTimeout of exactly 3 intervals is fine", func(g *v1alpha1.DialinGateway) { g.Spec.PeerIdleTimeout = &metav1.Duration{Duration: 15 * time.Second} },
			nil},
		{"probe interval negative", func(g *v1alpha1.DialinGateway) { g.Spec.Probe.Interval = &metav1.Duration{Duration: -time.Second} },
			map[string]field.ErrorType{"spec.probe.interval": invalid}},
		{"probe interval below 1s", func(g *v1alpha1.DialinGateway) {
			g.Spec.Probe = v1alpha1.ProbeSpec{Interval: &metav1.Duration{Duration: 999 * time.Millisecond}, Timeout: &metav1.Duration{Duration: 500 * time.Millisecond}}
		},
			map[string]field.ErrorType{"spec.probe.interval": invalid}},
		{"probe interval of 1s is fine", func(g *v1alpha1.DialinGateway) {
			g.Spec.Probe = v1alpha1.ProbeSpec{Interval: &metav1.Duration{Duration: time.Second}, Timeout: &metav1.Duration{Duration: 500 * time.Millisecond}}
		}, nil},
		{"probe timeout zero", func(g *v1alpha1.DialinGateway) { g.Spec.Probe.Timeout = &metav1.Duration{Duration: 0} },
			map[string]field.ErrorType{"spec.probe.timeout": invalid}},
		{"probe timeout equal to interval", func(g *v1alpha1.DialinGateway) { g.Spec.Probe.Timeout = &metav1.Duration{Duration: 5 * time.Second} },
			map[string]field.ErrorType{"spec.probe.timeout": invalid}},
		{"failureThreshold zero", func(g *v1alpha1.DialinGateway) { g.Spec.Probe.FailureThreshold = new(int32(0)) },
			map[string]field.ErrorType{"spec.probe.failureThreshold": invalid}},
		{"lease duration zero", func(g *v1alpha1.DialinGateway) { g.Spec.MemberLease.Duration = &metav1.Duration{Duration: 0} },
			map[string]field.ErrorType{"spec.memberLease.duration": invalid}},
		{"lease duration below 1s", func(g *v1alpha1.DialinGateway) {
			g.Spec.MemberLease.Duration = &metav1.Duration{Duration: 500 * time.Millisecond}
		},
			map[string]field.ErrorType{"spec.memberLease.duration": invalid, "spec.memberLease.renewInterval": invalid}},
		{"lease duration not whole seconds", func(g *v1alpha1.DialinGateway) {
			g.Spec.MemberLease.Duration = &metav1.Duration{Duration: 10500 * time.Millisecond}
		},
			map[string]field.ErrorType{"spec.memberLease.duration": invalid}},
		{"renew interval zero", func(g *v1alpha1.DialinGateway) { g.Spec.MemberLease.RenewInterval = &metav1.Duration{Duration: 0} },
			map[string]field.ErrorType{"spec.memberLease.renewInterval": invalid}},
		{"renew interval below 1s", func(g *v1alpha1.DialinGateway) {
			g.Spec.MemberLease.RenewInterval = &metav1.Duration{Duration: 999 * time.Millisecond}
		},
			map[string]field.ErrorType{"spec.memberLease.renewInterval": invalid}},
		{"renew interval of 1s is fine", func(g *v1alpha1.DialinGateway) {
			g.Spec.MemberLease = v1alpha1.MemberLeaseSpec{Duration: &metav1.Duration{Duration: 3 * time.Second}, RenewInterval: &metav1.Duration{Duration: time.Second}}
		}, nil},
		{"renew interval above a third", func(g *v1alpha1.DialinGateway) {
			g.Spec.MemberLease.RenewInterval = &metav1.Duration{Duration: 4 * time.Second}
		},
			map[string]field.ErrorType{"spec.memberLease.renewInterval": invalid}},
		{"renew interval of exactly a third is fine", func(g *v1alpha1.DialinGateway) {
			g.Spec.MemberLease = v1alpha1.MemberLeaseSpec{Duration: &metav1.Duration{Duration: 9 * time.Second}, RenewInterval: &metav1.Duration{Duration: 3 * time.Second}}
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := gateway()
			tt.mutate(g)
			requireErrors(t, tt.want, validate.Gateway(g))
		})
	}
}

// GatewayUpdate refuses what the CRD's transition rules refuse: a changed
// tunnelAddress or service.type, where an unset type counts as NodePort.
func TestGatewayUpdate(t *testing.T) {
	forbidden := field.ErrorTypeForbidden
	unset := func(g *v1alpha1.DialinGateway) { g.Spec.Service.Type = nil }
	loadBalancer := func(g *v1alpha1.DialinGateway) { g.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer) }
	tests := []struct {
		name        string
		old, mutate func(*v1alpha1.DialinGateway)
		want        map[string]field.ErrorType
	}{
		{"nothing changed", func(*v1alpha1.DialinGateway) {}, func(*v1alpha1.DialinGateway) {}, nil},
		{"other fields changed", func(*v1alpha1.DialinGateway) {}, func(g *v1alpha1.DialinGateway) {
			g.Spec.Service.NodePort = new(int32(31821))
			g.Spec.Probe.Interval = &metav1.Duration{Duration: 10 * time.Second}
		}, nil},
		{"tunnel address changed", func(*v1alpha1.DialinGateway) {},
			func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.34.0.1/24" },
			map[string]field.ErrorType{"spec.tunnelAddress": forbidden}},
		{"NodePort to LoadBalancer", func(*v1alpha1.DialinGateway) {}, loadBalancer,
			map[string]field.ErrorType{"spec.service.type": forbidden}},
		{"unset to LoadBalancer", unset, loadBalancer,
			map[string]field.ErrorType{"spec.service.type": forbidden}},
		{"LoadBalancer to unset", loadBalancer, unset,
			map[string]field.ErrorType{"spec.service.type": forbidden}},
		{"unset to NodePort", unset, func(*v1alpha1.DialinGateway) {}, nil},
		{"NodePort to unset", func(*v1alpha1.DialinGateway) {}, unset, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := gateway()
			tt.old(old)
			g := old.DeepCopy()
			tt.mutate(g)
			errs := validate.GatewayUpdate(old, g)
			requireErrors(t, tt.want, errs)
			for _, e := range errs {
				assert.Contains(t, e.Detail, "delete the gateway and create it again", "how to change it")
				assert.Contains(t, e.Detail, "To keep a generated key, restore its Secret from a backup before the create.",
					"how a generated key survives")
			}
		})
	}
}

func TestGatewayUnsetFieldsUseDefaults(t *testing.T) {
	g := &v1alpha1.DialinGateway{
		Name: "gw",
		Spec: v1alpha1.DialinGatewaySpec{NodeSelector: map[string]string{"a": "b"}, TunnelAddress: "10.33.0.1/24"},
	}
	assert.Empty(t, validate.Gateway(g))
}

func TestSite(t *testing.T) {
	invalid, dup := field.ErrorTypeInvalid, field.ErrorTypeDuplicate
	tests := []struct {
		name   string
		mutate func(*v1alpha1.DialinSite)
		gw     *v1alpha1.DialinGateway
		want   map[string]field.ErrorType
	}{
		{"address outside the subnet", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.34.0.5" }, gateway(),
			map[string]field.ErrorType{"spec.peers[0].address": invalid}},
		{"address of the gateway", func(s *v1alpha1.DialinSite) { s.Spec.Peers[1].Address = "10.33.0.1" }, gateway(),
			map[string]field.ErrorType{"spec.peers[1].address": invalid}},
		{"network address", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.0" }, gateway(),
			map[string]field.ErrorType{"spec.peers[0].address": invalid}},
		{"broadcast address", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.255" }, gateway(),
			map[string]field.ErrorType{"spec.peers[0].address": invalid}},
		{"last usable address is fine", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.254" }, gateway(), nil},
		{"outside address without a gateway is not checked", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.34.0.5" }, nil, nil},
		{"invalid gateway address leaves the subnet unchecked", func(s *v1alpha1.DialinSite) {}, func() *v1alpha1.DialinGateway {
			g := gateway()
			g.Spec.TunnelAddress = "garbage"
			return g
		}(), nil},
		{"empty gateway name", func(s *v1alpha1.DialinSite) { s.Spec.GatewayRef.Name = "" }, nil,
			map[string]field.ErrorType{"spec.gatewayRef.name": field.ErrorTypeRequired}},
		{"no peers", func(s *v1alpha1.DialinSite) { s.Spec.Peers = nil }, nil,
			map[string]field.ErrorType{"spec.peers": field.ErrorTypeRequired}},
		{"17 peers", func(s *v1alpha1.DialinSite) {
			s.Spec.Peers = nil
			for i := range 17 {
				s.Spec.Peers = append(s.Spec.Peers, v1alpha1.SitePeer{PublicKey: key(i + 1), Address: fmt.Sprintf("10.33.0.%d", i+5)})
			}
		}, nil, map[string]field.ErrorType{"spec.peers": field.ErrorTypeTooMany}},
		{"key malformed", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].PublicKey = "nope" }, nil,
			map[string]field.ErrorType{"spec.peers[0].publicKey": invalid}},
		{"key twice", func(s *v1alpha1.DialinSite) { s.Spec.Peers[1].PublicKey = key(1) }, nil,
			map[string]field.ErrorType{"spec.peers[1].publicKey": dup}},
		{"address twice", func(s *v1alpha1.DialinSite) { s.Spec.Peers[1].Address = "10.33.0.5" }, nil,
			map[string]field.ErrorType{"spec.peers[1].address": dup}},
		{"address IPv6", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "fd00::5" }, nil,
			map[string]field.ErrorType{"spec.peers[0].address": invalid}},
		{"no ports", func(s *v1alpha1.DialinSite) { s.Spec.Ports = nil }, nil,
			map[string]field.ErrorType{"spec.ports": field.ErrorTypeRequired}},
		{"33 ports", func(s *v1alpha1.DialinSite) {
			s.Spec.Ports = nil
			for i := range 33 {
				s.Spec.Ports = append(s.Spec.Ports, v1alpha1.SitePort{Name: "p" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Port: int32(100 + i), TargetPort: 80})
			}
		}, nil, map[string]field.ErrorType{"spec.ports": field.ErrorTypeTooMany}},
		{"port name empty", func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Name = "" }, nil,
			map[string]field.ErrorType{"spec.ports[0].name": invalid}},
		{"port name too long", func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Name = "abcdefghijklmnop" }, nil,
			map[string]field.ErrorType{"spec.ports[0].name": invalid}},
		{"port name without a letter", func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Name = "8080" }, nil,
			map[string]field.ErrorType{"spec.ports[0].name": invalid}},
		{"port name with --", func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Name = "a--b" }, nil,
			map[string]field.ErrorType{"spec.ports[0].name": invalid}},
		{"port name ends with -", func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Name = "web-" }, nil,
			map[string]field.ErrorType{"spec.ports[0].name": invalid}},
		{"port name twice", func(s *v1alpha1.DialinSite) { s.Spec.Ports[1].Name = "http" }, nil,
			map[string]field.ErrorType{"spec.ports[1].name": dup}},
		{"Service port twice", func(s *v1alpha1.DialinSite) { s.Spec.Ports[1].Port = 80 }, nil,
			map[string]field.ErrorType{"spec.ports[1].port": dup}},
		{"Service port zero", func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Port = 0 }, nil,
			map[string]field.ErrorType{"spec.ports[0].port": invalid}},
		{"target port above 65535", func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].TargetPort = 65536 }, nil,
			map[string]field.ErrorType{"spec.ports[0].targetPort": invalid}},
		{"protocol UDP", func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Protocol = new(corev1.ProtocolUDP) }, nil,
			map[string]field.ErrorType{"spec.ports[0].protocol": field.ErrorTypeNotSupported}},
		{"empty allowedFrom", func(s *v1alpha1.DialinSite) { s.Spec.AllowedFrom = []networkingv1.NetworkPolicyPeer{} }, nil,
			map[string]field.ErrorType{"spec.allowedFrom": field.ErrorTypeRequired}},
		{"33 allowedFrom", func(s *v1alpha1.DialinSite) { s.Spec.AllowedFrom = make([]networkingv1.NetworkPolicyPeer, 33) }, nil,
			map[string]field.ErrorType{"spec.allowedFrom": field.ErrorTypeTooMany}},
		{"maxConnections zero", func(s *v1alpha1.DialinSite) { s.Spec.MaxConnections = new(int32(0)) }, nil,
			map[string]field.ErrorType{"spec.maxConnections": invalid}},
		{"Service name with upper case", func(s *v1alpha1.DialinSite) { s.Spec.Service.Name = "Web" }, nil,
			map[string]field.ErrorType{"spec.service.name": invalid}},
		{"Service name too long", func(s *v1alpha1.DialinSite) {
			s.Spec.Service.Name = "a123456789012345678901234567890123456789012345678901234567890123"
		}, nil, map[string]field.ErrorType{"spec.service.name": invalid}},
		{"name not a DNS-1035 label without a Service name", func(s *v1alpha1.DialinSite) { s.Name = "1acme" }, nil,
			map[string]field.ErrorType{"metadata.name": invalid}},
		{"name not a DNS-1035 label with a Service name", func(s *v1alpha1.DialinSite) {
			s.Name = "1acme"
			s.Spec.Service.Name = "web"
		}, nil, nil},
		{"name not a DNS-1123 label with a Service name", func(s *v1alpha1.DialinSite) {
			s.Name = "acme.prod"
			s.Spec.Service.Name = "web"
		}, nil, map[string]field.ErrorType{"metadata.name": invalid}},
		{"name of 64 characters with a Service name", func(s *v1alpha1.DialinSite) {
			s.Name = strings.Repeat("a", 64)
			s.Spec.Service.Name = "web"
		}, nil, map[string]field.ErrorType{"metadata.name": invalid}},
		{"name of 63 characters with a Service name", func(s *v1alpha1.DialinSite) {
			s.Name = strings.Repeat("a", 63)
			s.Spec.Service.Name = "web"
		}, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := site()
			tt.mutate(s)
			requireErrors(t, tt.want, validate.Site(s, tt.gw))
		})
	}
}

func TestConflicts(t *testing.T) {
	other := func(name, gw string, peers ...v1alpha1.SitePeer) v1alpha1.DialinSite {
		s := site()
		s.Name = name
		s.Spec.GatewayRef.Name = gw
		s.Spec.Peers = peers
		return *s
	}
	invalid := field.ErrorTypeInvalid
	tests := []struct {
		name   string
		others []v1alpha1.DialinSite
		want   map[string]field.ErrorType
	}{
		{"no others", nil, nil},
		{"key used by another site of the gateway",
			[]v1alpha1.DialinSite{other("o", "gw", v1alpha1.SitePeer{PublicKey: key(2), Address: "10.33.0.9"})},
			map[string]field.ErrorType{"spec.peers[1].publicKey": invalid}},
		{"address used by another site of the gateway",
			[]v1alpha1.DialinSite{other("o", "gw", v1alpha1.SitePeer{PublicKey: key(9), Address: "10.33.0.5"})},
			map[string]field.ErrorType{"spec.peers[0].address": invalid}},
		{"the same key at another gateway is no conflict",
			[]v1alpha1.DialinSite{other("o", "gw2", v1alpha1.SitePeer{PublicKey: key(1), Address: "10.33.0.5"})},
			nil},
		{"the site itself is no conflict",
			[]v1alpha1.DialinSite{other("acme", "gw", v1alpha1.SitePeer{PublicKey: key(1), Address: "10.33.0.5"})},
			nil},
		{"Service name of another site",
			[]v1alpha1.DialinSite{func() v1alpha1.DialinSite {
				o := other("o", "gw", v1alpha1.SitePeer{PublicKey: key(9), Address: "10.33.0.9"})
				o.Spec.Service.Name = "acme"
				return o
			}()},
			map[string]field.ErrorType{"spec.service.name": invalid}},
		{"Service name of another site's own name",
			[]v1alpha1.DialinSite{func() v1alpha1.DialinSite {
				o := other("web", "gw", v1alpha1.SitePeer{PublicKey: key(9), Address: "10.33.0.9"})
				return o
			}()},
			nil},
		{"all three at once",
			[]v1alpha1.DialinSite{func() v1alpha1.DialinSite {
				o := other("acme2", "gw",
					v1alpha1.SitePeer{PublicKey: key(1), Address: "10.33.0.6"})
				o.Spec.Service.Name = "acme"
				return o
			}()},
			map[string]field.ErrorType{"spec.peers[0].publicKey": invalid, "spec.peers[1].address": invalid, "spec.service.name": invalid}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireErrors(t, tt.want, validate.Conflicts(site(), tt.others))
		})
	}
}

func TestConflictsNamesTheOtherSite(t *testing.T) {
	o := site()
	o.Name = "older"
	errs := validate.Conflicts(site(), []v1alpha1.DialinSite{*o})
	require.NotEmpty(t, errs)
	assert.Contains(t, errs.ToAggregate().Error(), `"older"`)
}

func TestServiceName(t *testing.T) {
	s := site()
	assert.Equal(t, "acme", validate.ServiceName(s))
	s.Spec.Service.Name = "web"
	assert.Equal(t, "web", validate.ServiceName(s))
}

func TestOlder(t *testing.T) {
	t0 := metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	t1 := metav1.NewTime(t0.Add(time.Second))
	mk := func(name string, ts metav1.Time) *v1alpha1.DialinSite {
		return &v1alpha1.DialinSite{Name: name, CreationTimestamp: ts}
	}
	assert.True(t, validate.Older(mk("b", t0), mk("a", t1)), "earlier creation wins over name")
	assert.False(t, validate.Older(mk("a", t1), mk("b", t0)))
	assert.True(t, validate.Older(mk("a", t0), mk("b", t0)), "same time: name order")
	assert.False(t, validate.Older(mk("b", t0), mk("a", t0)))
	assert.False(t, validate.Older(mk("a", t0), mk("a", t0)), "a site is not older than itself")
}
