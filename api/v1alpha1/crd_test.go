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

package v1alpha1_test

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/envtestutil"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
)

var env *envtestutil.Env

func TestMain(m *testing.M) {
	var err error
	env, err = envtestutil.Start(envtestutil.Options{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	if err := env.Stop(); err != nil {
		fmt.Fprintln(os.Stderr, "stop envtest:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}

// namespace creates a namespace for one test and returns its name.
func namespace(t *testing.T) string {
	t.Helper()
	ns := &corev1.Namespace{GenerateName: "crd-"}
	require.NoError(t, env.Client.Create(t.Context(), ns))
	return ns.Name
}

// key returns a valid WireGuard public key, a different one for each i.
func key(i int) string {
	b := make([]byte, 32)
	b[0] = byte(i)
	return base64.StdEncoding.EncodeToString(b)
}

// newGateway is a gateway with only the required fields.
func newGateway(ns, name string) *v1alpha1.DialinGateway {
	return &v1alpha1.DialinGateway{
		Namespace: ns, Name: name,
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:  map[string]string{"dialin.bluedynamics.eu/gateway": "main"},
			TunnelAddress: "10.33.0.1/24",
		},
	}
}

// newSite is a site with only the required fields.
func newSite(ns, name string) *v1alpha1.DialinSite {
	return &v1alpha1.DialinSite{
		Namespace: ns, Name: name,
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: "main"},
			Peers:      []v1alpha1.SitePeer{{PublicKey: key(1), Address: "10.33.0.5"}},
			Ports:      []v1alpha1.SitePort{{Name: "http", Port: 80, TargetPort: 8080}},
		},
	}
}

func duration(d time.Duration) *metav1.Duration { return &metav1.Duration{Duration: d} }

func TestGatewayDefaults(t *testing.T) {
	ns := namespace(t)
	require.NoError(t, env.Client.Create(t.Context(), newGateway(ns, "main")))

	var got v1alpha1.DialinGateway
	require.NoError(t, env.Client.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "main"}, &got))
	assert.Equal(t, v1alpha1.DialinGatewaySpec{
		NodeSelector:  map[string]string{"dialin.bluedynamics.eu/gateway": "main"},
		ZoneLabel:     new("topology.kubernetes.io/zone"),
		TunnelAddress: "10.33.0.1/24",
		Service: v1alpha1.GatewayService{
			Type:     new(corev1.ServiceTypeNodePort),
			NodePort: new(int32(31820)),
		},
		ForwardPortRange: v1alpha1.PortRange{From: new(int32(20000)), To: new(int32(29999))},
		PeerIdleTimeout:  duration(45 * time.Second),
		Probe: v1alpha1.ProbeSpec{
			Interval:         duration(5 * time.Second),
			Timeout:          duration(2 * time.Second),
			FailureThreshold: new(int32(2)),
		},
		MemberLease: v1alpha1.MemberLeaseSpec{
			Duration:      duration(10 * time.Second),
			RenewInterval: duration(2 * time.Second),
		},
		NetworkPolicy: v1alpha1.GatewayNetworkPolicy{Enabled: new(true)},
		Metrics:       v1alpha1.GatewayMetrics{PeerDetail: new(true)},
	}, got.Spec)
}

func TestSiteDefaults(t *testing.T) {
	ns := namespace(t)
	s := newSite(ns, "acme")
	s.Spec.Ports = append(s.Spec.Ports, v1alpha1.SitePort{Name: "alt", Port: 81, TargetPort: 8081})
	require.NoError(t, env.Client.Create(t.Context(), s))

	var got v1alpha1.DialinSite
	require.NoError(t, env.Client.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "acme"}, &got))
	assert.Equal(t, new(int32(200)), got.Spec.MaxConnections)
	assert.Equal(t, new(int32(sites.DefaultMaxConnections)), got.Spec.MaxConnections,
		"the CRD default is the gateway's default")
	for _, p := range got.Spec.Ports {
		assert.Equal(t, new(corev1.ProtocolTCP), p.Protocol, "port %s", p.Name)
	}
}

// specExamples are the two example objects of the spec's API section,
// without their status and with valid keys.
const specExamples = `
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinGateway
metadata:
  name: main
  namespace: connectors
spec:
  nodeSelector:
    dialin.bluedynamics.eu/gateway: main
  tolerations: []
  zoneLabel: topology.kubernetes.io/zone
  tunnelAddress: 10.33.0.1/24
  service:
    type: NodePort
    nodePort: 31820
    annotations: {}
  privateKeySecretRef:
    name: main-key
  forwardPortRange:
    from: 20000
    to: 29999
  peerIdleTimeout: 45s
  probe:
    interval: 5s
    timeout: 2s
    failureThreshold: 2
  memberLease:
    duration: 10s
    renewInterval: 2s
  networkPolicy:
    enabled: true
    metricsFrom: []
  podTemplate:
    resources: {}
    priorityClassName: ""
---
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinSite
metadata:
  name: acme
  namespace: connectors
spec:
  gatewayRef:
    name: main
  peers:
    - publicKey: "KEY1"
      address: 10.33.0.5
    - publicKey: "KEY2"
      address: 10.33.0.6
  ports:
    - name: http
      port: 80
      targetPort: 8080
      protocol: TCP
  allowedFrom:
    - podSelector:
        matchLabels:
          app: builder
  service:
    name: ""
    annotations: {}
    labels: {}
`

func TestSpecExamplesAccepted(t *testing.T) {
	ns := namespace(t)
	docs := strings.NewReplacer("KEY1", key(1), "KEY2", key(2)).Replace(specExamples)
	for doc := range strings.SplitSeq(docs, "\n---\n") {
		u := &unstructured.Unstructured{}
		require.NoError(t, yaml.Unmarshal([]byte(doc), &u.Object))
		u.SetNamespace(ns)
		require.NoError(t, env.Client.Create(t.Context(), u), "create %s", u.GetKind())
	}
}

// object builds the object of a case in namespace ns.
type object func(t *testing.T, ns string) client.Object

// gateway is a valid gateway named main, changed by change.
func gateway(change func(*v1alpha1.DialinGateway)) object {
	return func(_ *testing.T, ns string) client.Object {
		gw := newGateway(ns, "main")
		change(gw)
		return gw
	}
}

// site is a valid site named acme, changed by change.
func site(change func(*v1alpha1.DialinSite)) object {
	return func(_ *testing.T, ns string) client.Object {
		s := newSite(ns, "acme")
		change(s)
		return s
	}
}

// raw sets the field at path of the object of o to value, which the Go
// types cannot hold or would leave out.
func raw(o object, value any, path ...string) object {
	return func(t *testing.T, ns string) client.Object {
		obj := o(t, ns)
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		require.NoError(t, err)
		u := &unstructured.Unstructured{Object: m}
		gvks, _, err := env.Scheme.ObjectKinds(obj)
		require.NoError(t, err)
		u.SetGroupVersionKind(gvks[0])
		require.NoError(t, unstructured.SetNestedField(u.Object, value, path...))
		return u
	}
}

func peers(n int) []v1alpha1.SitePeer {
	out := make([]v1alpha1.SitePeer, n)
	for i := range out {
		out[i] = v1alpha1.SitePeer{PublicKey: key(i + 1), Address: fmt.Sprintf("10.33.0.%d", i+5)}
	}
	return out
}

func ports(n int) []v1alpha1.SitePort {
	out := make([]v1alpha1.SitePort, n)
	for i := range out {
		out[i] = v1alpha1.SitePort{Name: fmt.Sprintf("p%d", i), Port: int32(80 + i), TargetPort: 8080}
	}
	return out
}

func allowedFrom(n int) []networkingv1.NetworkPolicyPeer {
	out := make([]networkingv1.NetworkPolicyPeer, n)
	for i := range out {
		out[i] = networkingv1.NetworkPolicyPeer{PodSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"app": fmt.Sprintf("caller-%d", i)},
		}}
	}
	return out
}

// rejectCase is an object the API server must reject, and its error.
type rejectCase struct {
	name  string
	obj   object
	field string // the field path the error names; empty for a rule at the root
	msg   string // the substring of the rule's message
}

// durationRejects has, for each duration field of a gateway, a value that is
// no duration, a negative one and zero, and for the two intervals with a
// floor of 1s a value just below it.
func durationRejects() []rejectCase {
	positive := []struct{ value, msg string }{
		{"5x", "should match"},
		{"-5s", "should match"},
		{"0s", "must be a positive duration"},
	}
	floor := []struct{ value, msg string }{
		{"5x", "should match"},
		{"-5s", "should match"},
		{"0s", "must be at least 1s"},
		{"999ms", "must be at least 1s"},
	}
	fields := []struct {
		path   []string
		values []struct{ value, msg string }
	}{
		{[]string{"spec", "peerIdleTimeout"}, positive},
		{[]string{"spec", "probe", "interval"}, floor},
		{[]string{"spec", "probe", "timeout"}, positive},
		{[]string{"spec", "memberLease", "duration"}, positive},
		{[]string{"spec", "memberLease", "renewInterval"}, floor},
	}
	var out []rejectCase
	for _, f := range fields {
		field := strings.Join(f.path, ".")
		for _, v := range f.values {
			out = append(out, rejectCase{field + " " + v.value,
				raw(gateway(func(*v1alpha1.DialinGateway) {}), v.value, f.path...), field, v.msg})
		}
	}
	return out
}

func TestSchemaRejects(t *testing.T) {
	// A case with the field "" (the root rules on metadata.name and the like)
	// has no field path to check: ErrorContains("") passes for any error, so
	// the message substring carries the assertion.
	cases := []rejectCase{
		// DialinGateway
		{"gateway name of 54 characters", gateway(func(g *v1alpha1.DialinGateway) { g.Name = strings.Repeat("a", 54) }),
			"", "metadata.name must be a DNS-1035 label of at most 53 characters"},
		{"gateway name 1main", gateway(func(g *v1alpha1.DialinGateway) { g.Name = "1main" }),
			"", "metadata.name must be a DNS-1035 label of at most 53 characters"},
		{"nodeSelector missing", gateway(func(g *v1alpha1.DialinGateway) { g.Spec.NodeSelector = nil }),
			"spec.nodeSelector", "Required value"},
		{"nodeSelector empty", gateway(func(g *v1alpha1.DialinGateway) { g.Spec.NodeSelector = map[string]string{} }),
			"spec.nodeSelector", "should have at least 1 properties"},
		{"tunnelAddress missing", raw(gateway(func(*v1alpha1.DialinGateway) {}), nil, "spec", "tunnelAddress"),
			"spec.tunnelAddress", "Required value"},
		{"tunnelAddress empty", gateway(func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "" }),
			"spec.tunnelAddress", "must be an IPv4 CIDR with a prefix length of at most 30"},
		{"tunnelAddress /31", gateway(func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.33.0.1/31" }),
			"spec.tunnelAddress", "must be an IPv4 CIDR with a prefix length of at most 30"},
		{"tunnelAddress IPv6", gateway(func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "fd00::1/64" }),
			"spec.tunnelAddress", "must be an IPv4 CIDR with a prefix length of at most 30"},
		{"tunnelAddress of 19 characters", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.TunnelAddress = "100.100.100.100/100"
		}), "spec.tunnelAddress", "Too long"},
		{"service type ClusterIP", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.Service.Type = new(corev1.ServiceTypeClusterIP)
		}), "spec.service.type", `Unsupported value: "ClusterIP"`},
		{"service nodePort 0", gateway(func(g *v1alpha1.DialinGateway) { g.Spec.Service.NodePort = new(int32(0)) }),
			"spec.service.nodePort", "should be greater than or equal to 1"},
		{"service nodePort 65536", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.Service.NodePort = new(int32(65536))
		}), "spec.service.nodePort", "should be less than or equal to 65535"},
		{"range from 1023", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(1023)), To: new(int32(2000))}
		}), "spec.forwardPortRange.from", "should be greater than or equal to 1024"},
		{"range to 65536", gateway(func(g *v1alpha1.DialinGateway) { g.Spec.ForwardPortRange.To = new(int32(65536)) }),
			"spec.forwardPortRange.to", "should be less than or equal to 65535"},
		{"range from above to", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(25000)), To: new(int32(24999))}
		}), "spec.forwardPortRange", "from must not be greater than to"},
		{"range 8000-8100", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(8000)), To: new(int32(8100))}
		}), "spec.forwardPortRange", "must contain neither 8080 nor 9090"},
		{"range 9000-9100", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(9000)), To: new(int32(9100))}
		}), "spec.forwardPortRange", "must contain neither 8080 nor 9090"},
		{"probe failureThreshold 0", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.Probe.FailureThreshold = new(int32(0))
		}), "spec.probe.failureThreshold", "should be greater than or equal to 1"},

		// DialinSite
		{"site name 1acme without service.name", site(func(s *v1alpha1.DialinSite) { s.Name = "1acme" }),
			"", "metadata.name must be a DNS-1035 label when spec.service.name is empty"},
		{"site name of 64 characters without service.name", site(func(s *v1alpha1.DialinSite) {
			s.Name = strings.Repeat("a", 64)
		}), "", "metadata.name must be a DNS-1035 label when spec.service.name is empty"},
		{"site name of 64 characters with service.name", site(func(s *v1alpha1.DialinSite) {
			s.Name = strings.Repeat("a", 64)
			s.Spec.Service.Name = "acme"
		}), "", "metadata.name must be a DNS-1123 label of at most 63 characters"},
		{"site name acme.prod with service.name", site(func(s *v1alpha1.DialinSite) {
			s.Name = "acme.prod"
			s.Spec.Service.Name = "acme"
		}), "", "metadata.name must be a DNS-1123 label of at most 63 characters"},
		{"gatewayRef name empty", site(func(s *v1alpha1.DialinSite) { s.Spec.GatewayRef.Name = "" }),
			"spec.gatewayRef.name", "should be at least 1 chars long"},
		{"no peers", site(func(s *v1alpha1.DialinSite) { s.Spec.Peers = []v1alpha1.SitePeer{} }),
			"spec.peers", "should have at least 1 items"},
		{"17 peers", site(func(s *v1alpha1.DialinSite) { s.Spec.Peers = peers(17) }),
			"spec.peers", "must have at most 16 items"},
		{"key of 43 characters", site(func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].PublicKey = key(1)[1:] }),
			"spec.peers[0].publicKey", "should match"},
		{"key with a non-zero padding bit", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Peers[0].PublicKey = key(1)[:42] + "B="
		}), "spec.peers[0].publicKey", "should match"},
		{"two peers with one key", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Peers = peers(2)
			s.Spec.Peers[1].PublicKey = s.Spec.Peers[0].PublicKey
		}), "spec.peers[1]", "Duplicate value"},
		{"address 10.33.0.256", site(func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.256" }),
			"spec.peers[0].address", "must be an IPv4 address"},
		{"address IPv6", site(func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "fd00::5" }),
			"spec.peers[0].address", "must be an IPv4 address"},
		{"address of 16 characters", site(func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "010.033.000.0005" }),
			"spec.peers[0].address", "Too long"},
		{"two peers with one address", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Peers = peers(2)
			s.Spec.Peers[1].Address = s.Spec.Peers[0].Address
		}), "spec.peers", "peer addresses must be unique"},
		{"no ports", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports = []v1alpha1.SitePort{} }),
			"spec.ports", "should have at least 1 items"},
		{"33 ports", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports = ports(33) }),
			"spec.ports", "must have at most 32 items"},
		{"port name HTTP", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Name = "HTTP" }),
			"spec.ports[0].name", "should match"},
		{"port name a--b", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Name = "a--b" }),
			"spec.ports[0].name", "must contain a letter and no '--'"},
		{"port name without a letter", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Name = "80" }),
			"spec.ports[0].name", "must contain a letter and no '--'"},
		{"port name of 16 characters", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Ports[0].Name = strings.Repeat("a", 16)
		}), "spec.ports[0].name", "Too long"},
		{"two ports with one name", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Ports = ports(2)
			s.Spec.Ports[1].Name = s.Spec.Ports[0].Name
		}), "spec.ports[1]", "Duplicate value"},
		{"port 0", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Port = 0 }),
			"spec.ports[0].port", "should be greater than or equal to 1"},
		{"port 65536", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Port = 65536 }),
			"spec.ports[0].port", "should be less than or equal to 65535"},
		{"targetPort 0", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].TargetPort = 0 }),
			"spec.ports[0].targetPort", "should be greater than or equal to 1"},
		{"targetPort 65536", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].TargetPort = 65536 }),
			"spec.ports[0].targetPort", "should be less than or equal to 65535"},
		{"protocol UDP", site(func(s *v1alpha1.DialinSite) { s.Spec.Ports[0].Protocol = new(corev1.ProtocolUDP) }),
			"spec.ports[0].protocol", `Unsupported value: "UDP"`},
		{"two ports with Service port 80", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Ports = ports(2)
			s.Spec.Ports[1].Port = s.Spec.Ports[0].Port
		}), "spec.ports", "Service ports must be unique"},
		{"allowedFrom []", raw(site(func(*v1alpha1.DialinSite) {}), []any{}, "spec", "allowedFrom"),
			"spec.allowedFrom", "should have at least 1 items"},
		{"33 allowedFrom entries", site(func(s *v1alpha1.DialinSite) { s.Spec.AllowedFrom = allowedFrom(33) }),
			"spec.allowedFrom", "must have at most 32 items"},
		{"service name Acme", site(func(s *v1alpha1.DialinSite) { s.Spec.Service.Name = "Acme" }),
			"spec.service.name", "should match"},
		{"service name of 64 characters", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Service.Name = strings.Repeat("a", 64)
		}), "spec.service.name", "Too long"},
		{"maxConnections 0", site(func(s *v1alpha1.DialinSite) { s.Spec.MaxConnections = new(int32(0)) }),
			"spec.maxConnections", "should be greater than or equal to 1"},
	}
	for _, tc := range append(cases, durationRejects()...) {
		t.Run(tc.name, func(t *testing.T) {
			err := env.Client.Create(t.Context(), tc.obj(t, namespace(t)))
			require.Error(t, err, "the API server accepts the object")
			assert.True(t, apierrors.IsInvalid(err), "not an Invalid error: %v", err)
			assert.ErrorContains(t, err, tc.field)
			assert.ErrorContains(t, err, tc.msg)
		})
	}
}

// TestSchemaAcceptsBoundaries creates objects at the edges of the rules,
// which the rules must let through.
func TestSchemaAcceptsBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		obj  object
	}{
		{"gateway name of 53 characters", gateway(func(g *v1alpha1.DialinGateway) { g.Name = strings.Repeat("a", 53) })},
		{"LoadBalancer", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer)
		})},
		{"tunnelAddress /30", gateway(func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.33.0.1/30" })},
		{"range between 8080 and 9090", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(8081)), To: new(int32(9089))}
		})},
		{"range of one port", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(65535)), To: new(int32(65535))}
		})},
		{"compound, fractional and microsecond durations", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.PeerIdleTimeout = duration(90 * time.Second)                  // 1m30s
			g.Spec.MemberLease.RenewInterval = duration(1500 * time.Millisecond) // 1.5s
			g.Spec.Probe.Timeout = duration(2 * time.Microsecond)                // 2µs
		})},
		{"intervals of 1s", gateway(func(g *v1alpha1.DialinGateway) {
			g.Spec.Probe.Interval = duration(time.Second)
			g.Spec.MemberLease.RenewInterval = duration(time.Second)
		})},
		{"site name 1acme with service.name", site(func(s *v1alpha1.DialinSite) {
			s.Name = "1acme"
			s.Spec.Service.Name = "acme"
		})},
		{"site name of 63 characters", site(func(s *v1alpha1.DialinSite) { s.Name = strings.Repeat("a", 63) })},
		{"16 peers, 32 ports, 32 allowedFrom entries", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Peers = peers(16)
			s.Spec.Ports = ports(32)
			s.Spec.AllowedFrom = allowedFrom(32)
		})},
		{"port name a-1 of 15 characters", site(func(s *v1alpha1.DialinSite) {
			s.Spec.Ports[0].Name = "a-1" + strings.Repeat("0", 12)
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, env.Client.Create(t.Context(), tc.obj(t, namespace(t))))
		})
	}
}

// keepKey is the part of the immutability messages that tells how a
// generated key survives deleting the gateway and creating it again.
const keepKey = "To keep a generated key, restore its Secret from a backup before the create."

// TestImmutableGatewayFields updates a stored gateway: tunnelAddress and
// service.type must stay as created, also when service.type is added or
// removed, while the rest of the spec may change.
func TestImmutableGatewayFields(t *testing.T) {
	loadBalancer := func(g *v1alpha1.DialinGateway) { g.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer) }
	for _, tc := range []struct {
		name   string
		create func(*v1alpha1.DialinGateway)
		update func(*v1alpha1.DialinGateway)
		field  string // empty when the update is accepted
		msg    string
	}{
		{"tunnelAddress changed", func(*v1alpha1.DialinGateway) {},
			func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.34.0.1/24" },
			"spec.tunnelAddress", "tunnelAddress is immutable"},
		{"tunnelAddress prefix changed", func(*v1alpha1.DialinGateway) {},
			func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.33.0.1/16" },
			"spec.tunnelAddress", "tunnelAddress is immutable"},
		{"service type NodePort to LoadBalancer", func(g *v1alpha1.DialinGateway) {
			g.Spec.Service.Type = new(corev1.ServiceTypeNodePort)
		}, loadBalancer, "spec.service.type", "service.type is immutable"},
		{"service type unset to LoadBalancer", func(*v1alpha1.DialinGateway) {},
			loadBalancer, "spec.service.type", "service.type is immutable"},
		{"service type LoadBalancer to NodePort", loadBalancer,
			func(g *v1alpha1.DialinGateway) { g.Spec.Service.Type = new(corev1.ServiceTypeNodePort) },
			"spec.service.type", "service.type is immutable"},
		{"service type LoadBalancer removed", loadBalancer,
			func(g *v1alpha1.DialinGateway) { g.Spec.Service.Type = nil },
			"spec.service.type", "service.type is immutable"},
		{"service type unset to NodePort", func(*v1alpha1.DialinGateway) {},
			func(g *v1alpha1.DialinGateway) { g.Spec.Service.Type = new(corev1.ServiceTypeNodePort) }, "", ""},
		{"LoadBalancer gateway with other changes", loadBalancer, func(g *v1alpha1.DialinGateway) {
			g.Spec.Service.Annotations = map[string]string{"example.com/lb": "internal"}
			g.Spec.Service.NodePort = new(int32(31821))
			g.Spec.Probe.Interval = duration(10 * time.Second)
		}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := namespace(t)
			gw := newGateway(ns, "main")
			tc.create(gw)
			require.NoError(t, env.Client.Create(t.Context(), gw))
			require.NoError(t, env.Client.Get(t.Context(), client.ObjectKeyFromObject(gw), gw))
			tc.update(gw)
			err := env.Client.Update(t.Context(), gw)
			if tc.field == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err, "the API server accepts the update")
			assert.True(t, apierrors.IsInvalid(err), "not an Invalid error: %v", err)
			assert.ErrorContains(t, err, tc.field)
			assert.ErrorContains(t, err, tc.msg)
			assert.ErrorContains(t, err, keepKey, "the message says how to keep a generated key")
		})
	}
}

// TestCRDNames checks the names, columns and subresource each kind is
// installed with.
func TestCRDNames(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, apiextensionsv1.AddToScheme(scheme))
	c, err := client.New(env.Config, client.Options{Scheme: scheme})
	require.NoError(t, err)
	for _, tc := range []struct {
		crd       string
		shortName string
		columns   []string
	}{
		{"dialingateways.dialin.bluedynamics.eu", "dgw", []string{"Sites", "Ready", "Age"}},
		{"dialinsites.dialin.bluedynamics.eu", "dsite", []string{"Gateway", "Ready Peers", "Zones", "Ready", "Age"}},
	} {
		t.Run(tc.crd, func(t *testing.T) {
			var crd apiextensionsv1.CustomResourceDefinition
			require.NoError(t, c.Get(t.Context(), client.ObjectKey{Name: tc.crd}, &crd))
			assert.Equal(t, apiextensionsv1.NamespaceScoped, crd.Spec.Scope)
			assert.Equal(t, []string{tc.shortName}, crd.Spec.Names.ShortNames)
			assert.Equal(t, []string{"dialin"}, crd.Spec.Names.Categories)
			require.Len(t, crd.Spec.Versions, 1)
			v := crd.Spec.Versions[0]
			assert.Equal(t, "v1alpha1", v.Name)
			assert.NotNil(t, v.Subresources.Status, "status subresource")
			columns := make([]string, 0, len(v.AdditionalPrinterColumns))
			for _, col := range v.AdditionalPrinterColumns {
				columns = append(columns, col.Name)
			}
			assert.Equal(t, tc.columns, columns)
		})
	}
}
