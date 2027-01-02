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

package render_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/render"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// gateway is the gateway main in namespace connectors as the API server
// returns it: every default of the CRD filled in.
func gateway() *v1alpha1.DialinGateway {
	d := func(v time.Duration) *metav1.Duration { return &metav1.Duration{Duration: v} }
	return &v1alpha1.DialinGateway{
		Namespace: "connectors", Name: "main",
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:  map[string]string{"dialin.bluedynamics.eu/gateway": "main"},
			ZoneLabel:     new("topology.kubernetes.io/zone"),
			TunnelAddress: "10.33.0.1/24",
			Service: v1alpha1.GatewayService{
				Type:     new(corev1.ServiceTypeNodePort),
				NodePort: new(int32(31820)),
			},
			ForwardPortRange: v1alpha1.PortRange{From: new(int32(20000)), To: new(int32(29999))},
			PeerIdleTimeout:  d(45 * time.Second),
			Probe: v1alpha1.ProbeSpec{
				Interval:         d(5 * time.Second),
				Timeout:          d(2 * time.Second),
				FailureThreshold: new(int32(2)),
			},
			MemberLease:   v1alpha1.MemberLeaseSpec{Duration: d(10 * time.Second), RenewInterval: d(2 * time.Second)},
			NetworkPolicy: v1alpha1.GatewayNetworkPolicy{Enabled: new(true)},
			Metrics:       v1alpha1.GatewayMetrics{PeerDetail: new(true)},
		},
	}
}

func inputs(gw *v1alpha1.DialinGateway) render.GatewayInputs {
	return render.GatewayInputs{
		Gateway:   gw,
		Image:     "ghcr.io/bluedynamics/cloud-dialin-gateway:dev",
		KeySecret: "main-key",
		PublicKey: "pub/key=",
	}
}

func TestDaemonSet(t *testing.T) {
	ds := render.DaemonSet(inputs(gateway()))

	assert.Equal(t, "main-gateway", ds.Name)
	assert.Equal(t, "connectors", ds.Namespace)
	assert.Equal(t, map[string]string{
		"dialin.bluedynamics.eu/gateway": "main",
		"app.kubernetes.io/managed-by":   "cloud-dialin",
	}, ds.Labels)
	selector := map[string]string{
		"app.kubernetes.io/name":     "cloud-dialin-gateway",
		"app.kubernetes.io/instance": "main",
	}
	assert.Equal(t, &metav1.LabelSelector{MatchLabels: selector}, ds.Spec.Selector)
	assert.Equal(t, appsv1.DaemonSetUpdateStrategy{
		Type: appsv1.RollingUpdateDaemonSetStrategyType,
		RollingUpdate: &appsv1.RollingUpdateDaemonSet{
			MaxUnavailable: new(intstr.FromInt32(1)),
		},
	}, ds.Spec.UpdateStrategy)

	tpl := ds.Spec.Template
	assert.Equal(t, map[string]string{
		"app.kubernetes.io/name":         "cloud-dialin-gateway",
		"app.kubernetes.io/instance":     "main",
		"dialin.bluedynamics.eu/gateway": "main",
		"app.kubernetes.io/managed-by":   "cloud-dialin",
	}, tpl.Labels)
	assert.Equal(t, map[string]string{"dialin.bluedynamics.eu/public-key": "pub/key="}, tpl.Annotations)

	pod := tpl.Spec
	assert.Equal(t, "main-gateway", pod.ServiceAccountName)
	assert.Equal(t, map[string]string{"dialin.bluedynamics.eu/gateway": "main"}, pod.NodeSelector)
	assert.Equal(t, new(int64(30)), pod.TerminationGracePeriodSeconds)
	assert.False(t, pod.HostNetwork)
	assert.Equal(t, &corev1.PodSecurityContext{
		RunAsNonRoot:   new(true),
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}, pod.SecurityContext)
	assert.Empty(t, pod.Volumes, "the pod reads its key from the API")

	require.Len(t, pod.Containers, 1)
	c := pod.Containers[0]
	assert.Equal(t, "ghcr.io/bluedynamics/cloud-dialin-gateway:dev", c.Image)
	assert.Equal(t, []string{
		"--gateway-name=main",
		"--namespace=connectors",
		"--node-name=$(NODE_NAME)",
		"--pod-name=$(POD_NAME)",
		"--pod-ip=$(POD_IP)",
		"--private-key-secret=main-key",
		"--tunnel-address=10.33.0.1/24",
		"--state-key=address",
		"--peer-idle-timeout=45s",
		"--probe-interval=5s",
		"--probe-timeout=2s",
		"--probe-failure-threshold=2",
		"--lease-duration=10s",
		"--lease-renew-interval=2s",
		"--metrics-peer-detail=true",
	}, c.Args)
	field := func(name, path string) corev1.EnvVar {
		return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: path}}}
	}
	assert.Equal(t, []corev1.EnvVar{
		field("NODE_NAME", "spec.nodeName"),
		field("POD_NAME", "metadata.name"),
		field("POD_IP", "status.podIP"),
	}, c.Env)
	assert.Equal(t, []corev1.ContainerPort{
		{Name: "wireguard", ContainerPort: 51820, Protocol: corev1.ProtocolUDP},
		{Name: "status", ContainerPort: 8080, Protocol: corev1.ProtocolTCP},
		{Name: "metrics", ContainerPort: 9090, Protocol: corev1.ProtocolTCP},
	}, c.Ports)
	httpGet := func(path string) corev1.ProbeHandler {
		return corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: intstr.FromInt32(8080)}}
	}
	require.NotNil(t, c.ReadinessProbe)
	assert.Equal(t, httpGet("/readyz"), c.ReadinessProbe.ProbeHandler)
	require.NotNil(t, c.LivenessProbe)
	assert.Equal(t, httpGet("/healthz"), c.LivenessProbe.ProbeHandler)
	assert.Equal(t, &corev1.SecurityContext{
		AllowPrivilegeEscalation: new(false),
		ReadOnlyRootFilesystem:   new(true),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}, c.SecurityContext)
}

func TestDaemonSetTakesThePodSettingsOfTheSpec(t *testing.T) {
	gw := gateway()
	gw.Spec.Tolerations = []corev1.Toleration{{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "gateway"}}
	gw.Spec.PodTemplate = v1alpha1.GatewayPodTemplate{
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
		},
		PriorityClassName: "system-node-critical",
	}
	gw.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer)
	gw.Spec.Metrics.PeerDetail = new(false)

	pod := render.DaemonSet(inputs(gw)).Spec.Template.Spec

	assert.Equal(t, gw.Spec.Tolerations, pod.Tolerations)
	assert.Equal(t, "system-node-critical", pod.PriorityClassName)
	require.Len(t, pod.Containers, 1)
	assert.Equal(t, gw.Spec.PodTemplate.Resources, pod.Containers[0].Resources)
	assert.Contains(t, pod.Containers[0].Args, "--state-key=node")
	assert.Contains(t, pod.Containers[0].Args, "--metrics-peer-detail=false")
}

func TestRoleOmitsEmptyNames(t *testing.T) {
	rule := func(group, res string, names []string, verbs ...string) rbacv1.PolicyRule {
		return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: []string{res}, ResourceNames: names, Verbs: verbs}
	}
	common := []rbacv1.PolicyRule{
		rule("dialin.bluedynamics.eu", "dialinsites", nil, "get", "list", "watch"),
		rule("dialin.bluedynamics.eu", "dialingateways", []string{"main"}, "get", "list", "watch"),
		rule("", "secrets", []string{"main-key"}, "get"),
		rule("discovery.k8s.io", "endpointslices", nil, "get", "list", "create", "update", "delete", "deletecollection"),
		rule("coordination.k8s.io", "leases", nil, "get", "list", "create"),
		rule("", "configmaps", nil, "create"),
	}

	in := inputs(gateway())
	role := render.Role(in)
	assert.Equal(t, "main-gateway", role.Name)
	assert.Equal(t, "connectors", role.Namespace)
	assert.Equal(t, common, role.Rules, "an empty resourceNames list would allow every ConfigMap or Lease (K1)")

	in.StateConfigMaps = []string{"main-addr-203.0.113.11", "main-addr-203.0.113.12"}
	assert.Equal(t, slices.Concat(common, []rbacv1.PolicyRule{
		rule("", "configmaps", []string{"main-addr-203.0.113.11", "main-addr-203.0.113.12"}, "get", "update"),
	}), render.Role(in).Rules)
}

func TestRoleUpdatesOnlyMemberLeases(t *testing.T) {
	rule := func(names []string, verbs ...string) rbacv1.PolicyRule {
		return rbacv1.PolicyRule{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, ResourceNames: names, Verbs: verbs}
	}
	leaseRules := func(role *rbacv1.Role) (rules []rbacv1.PolicyRule) {
		for _, r := range role.Rules {
			if slices.Equal(r.Resources, []string{"leases"}) {
				rules = append(rules, r)
			}
		}
		return rules
	}

	in := inputs(gateway())
	assert.Equal(t, []rbacv1.PolicyRule{rule(nil, "get", "list", "create")}, leaseRules(render.Role(in)),
		"an empty resourceNames list would allow every Lease (K1), so no nodes means no update rule")

	in.MemberLeases = []string{"main-member-worker-1", "main-member-worker-2"}
	assert.Equal(t, []rbacv1.PolicyRule{
		rule(nil, "get", "list", "create"),
		rule([]string{"main-member-worker-1", "main-member-worker-2"}, "update"),
	}, leaseRules(render.Role(in)))
}

func TestRoleBinding(t *testing.T) {
	rb := render.RoleBinding(gateway())
	assert.Equal(t, "main-gateway", rb.Name)
	assert.Equal(t, []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "main-gateway", Namespace: "connectors"}}, rb.Subjects)
	assert.Equal(t, rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "main-gateway"}, rb.RoleRef)
	assert.Equal(t, "main-gateway", render.ServiceAccount(gateway()).Name)
}

func TestWireGuardService(t *testing.T) {
	gw := gateway()
	gw.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer)
	gw.Spec.Service.Annotations = map[string]string{"lb.example.com/type": "external"}

	svc := render.WireGuardService(gw)

	assert.Equal(t, "main-wireguard", svc.Name)
	assert.Equal(t, gw.Spec.Service.Annotations, svc.Annotations)
	assert.Equal(t, map[string]string{
		"dialin.bluedynamics.eu/gateway":          "main",
		"app.kubernetes.io/managed-by":            "cloud-dialin",
		"endpointslice.kubernetes.io/skip-mirror": "true",
	}, svc.Labels)
	// No selector: the gateway pods' own EndpointSlices are its endpoints.
	assert.Equal(t, corev1.ServiceSpec{
		Type:                  corev1.ServiceTypeLoadBalancer,
		ExternalTrafficPolicy: corev1.ServiceExternalTrafficPolicyLocal,
		Ports: []corev1.ServicePort{{
			Name: "wireguard", Protocol: corev1.ProtocolUDP, Port: 51820,
			TargetPort: intstr.FromInt32(51820), NodePort: 31820,
		}},
	}, svc.Spec)
}

func TestKeySecret(t *testing.T) {
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)

	s := render.KeySecret(gateway(), key)

	assert.Equal(t, "main-key", s.Name)
	assert.Equal(t, "connectors", s.Namespace)
	assert.Equal(t, corev1.SecretTypeOpaque, s.Type)
	got, err := wgdev.ParsePrivateKey(string(s.Data["privateKey"]))
	require.NoError(t, err)
	assert.Equal(t, key, got)
}

func TestEndpoints(t *testing.T) {
	node := func(name string, labels, annotations map[string]string, externalIPs ...string) corev1.Node {
		n := corev1.Node{Name: name, Labels: labels, Annotations: annotations}
		n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "10.0.0.9"})
		for _, ip := range externalIPs {
			n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: ip})
		}
		return n
	}
	member := func(zone string) map[string]string {
		l := map[string]string{"dialin.bluedynamics.eu/gateway": "main"}
		if zone != "" {
			l["topology.kubernetes.io/zone"] = zone
		}
		return l
	}
	public := func(addr string) map[string]string {
		return map[string]string{"dialin.bluedynamics.eu/public-address": addr}
	}
	lbService := &corev1.Service{Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{
		Ingress: []corev1.LoadBalancerIngress{{Hostname: "lb.example.com"}, {IP: "198.51.100.7"}, {IP: "198.51.100.8"}},
	}}}

	for _, tc := range []struct {
		name  string
		lb    bool
		svc   *corev1.Service
		nodes []corev1.Node
		want  []v1alpha1.GatewayEndpoint
	}{
		{
			name: "annotation before ExternalIP",
			nodes: []corev1.Node{
				node("n2", member("b"), nil, "203.0.113.12", "203.0.113.99"),
				node("n1", member("a"), public("203.0.113.11"), "203.0.113.98"),
			},
			want: []v1alpha1.GatewayEndpoint{
				{Node: "n1", Address: "203.0.113.11:31820", Zone: "a"},
				{Node: "n2", Address: "203.0.113.12:31820", Zone: "b"},
			},
		},
		{
			name:  "a node without either has no address",
			nodes: []corev1.Node{node("n1", member("a"), nil)},
			want:  []v1alpha1.GatewayEndpoint{{Node: "n1", Zone: "a"}},
		},
		{
			name:  "an annotation that is no IP address gives no address, not the ExternalIP",
			nodes: []corev1.Node{node("n1", member("a"), public("gw1.example.com"), "203.0.113.12")},
			want:  []v1alpha1.GatewayEndpoint{{Node: "n1", Zone: "a"}},
		},
		{
			name: "two nodes with one address are both duplicateAddress",
			nodes: []corev1.Node{
				node("n1", member("a"), public("203.0.113.11")),
				node("n2", member("b"), nil, "203.0.113.11"),
				node("n3", member("b"), nil, "203.0.113.13"),
				node("n4", member("b"), nil),
				node("n5", member("b"), nil),
			},
			want: []v1alpha1.GatewayEndpoint{
				{Node: "n1", Address: "203.0.113.11:31820", Zone: "a", DuplicateAddress: true},
				{Node: "n2", Address: "203.0.113.11:31820", Zone: "b", DuplicateAddress: true},
				{Node: "n3", Address: "203.0.113.13:31820", Zone: "b"},
				{Node: "n4", Zone: "b"},
				{Node: "n5", Zone: "b"},
			},
		},
		{
			name: "only nodes that match the nodeSelector, the zone empty without the label",
			nodes: []corev1.Node{
				node("n1", member(""), public("203.0.113.11")),
				node("other", map[string]string{"dialin.bluedynamics.eu/gateway": "other"}, public("203.0.113.12")),
			},
			want: []v1alpha1.GatewayEndpoint{{Node: "n1", Address: "203.0.113.11:31820"}},
		},
		{
			name: "LoadBalancer: the Service's first ingress IP with port 51820 on every node",
			lb:   true,
			svc:  lbService,
			nodes: []corev1.Node{
				node("n1", member("a"), public("203.0.113.11")),
				node("n2", member("b"), nil, "203.0.113.11"),
			},
			want: []v1alpha1.GatewayEndpoint{
				{Node: "n1", Address: "198.51.100.7:51820", Zone: "a"},
				{Node: "n2", Address: "198.51.100.7:51820", Zone: "b"},
			},
		},
		{
			name:  "LoadBalancer without an ingress IP has no address",
			lb:    true,
			svc:   &corev1.Service{},
			nodes: []corev1.Node{node("n1", member("a"), public("203.0.113.11"))},
			want:  []v1alpha1.GatewayEndpoint{{Node: "n1", Zone: "a"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw := gateway()
			if tc.lb {
				gw.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer)
			}
			assert.Equal(t, tc.want, render.Endpoints(gw, tc.nodes, tc.svc))
		})
	}
}

func TestKeySecretOf(t *testing.T) {
	ds := render.DaemonSet(render.GatewayInputs{Gateway: gateway(), KeySecret: "own-key"})
	assert.Equal(t, "own-key", render.KeySecretOf(ds))
	ds.Spec.Template.Spec.Containers[0].Name = "other"
	assert.Empty(t, render.KeySecretOf(ds))
	ds.Spec.Template.Spec.Containers[0].Name = "gateway"
	ds.Spec.Template.Spec.Containers[0].Args = []string{"--gateway-name=main"}
	assert.Empty(t, render.KeySecretOf(ds))
}
