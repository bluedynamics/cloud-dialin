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

// Package render builds the objects the controller creates, as pure
// functions of their inputs. The functions expect a gateway as the API
// server returns it, with the CRD's defaults filled in; an unset field
// renders as its zero value.
package render

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

const (
	// AnnotationPublicKey on the gateway pods' template holds the gateway's
	// public key, so that a new key rolls the pods (C29).
	AnnotationPublicKey = "dialin.bluedynamics.eu/public-key"
	// AnnotationPublicAddress on a Node is the IP address remotes dial to
	// reach it; without it, its first ExternalIP is.
	AnnotationPublicAddress = "dialin.bluedynamics.eu/public-address"
	// PrivateKeyData is the data key of a key Secret: the private key in
	// base64, as `wg genkey` prints it.
	PrivateKeyData = "privateKey"

	// wireGuardPort is the gateway pod's WireGuard port, and the port of the
	// UDP Service.
	wireGuardPort = 51820

	statusPort    = 8080
	metricsPort   = 9090
	containerName = "gateway"
	// gracePeriod holds the pod's drain: 5 s delay, up to 20 s for running
	// connections, the last state save.
	gracePeriod = 30
	// readinessPeriod is how often the kubelet asks /readyz, in seconds; a
	// rollout moves on to the next server once a pod reports ready.
	readinessPeriod = 2

	labelManagedBy = "app.kubernetes.io/managed-by"
	managedBy      = "cloud-dialin"
	labelName      = "app.kubernetes.io/name"
	gatewayApp     = "cloud-dialin-gateway"
	labelInstance  = "app.kubernetes.io/instance"

	// stateKeyAddress and stateKeyNode are the gateway's --state-key values:
	// the address state is kept per public address, or per node behind a
	// load balancer, where all nodes share one address.
	stateKeyAddress = "address"
	stateKeyNode    = "node"
)

// GatewayInputs are what the gateway's DaemonSet and Role are built from.
type GatewayInputs struct {
	Gateway         *v1alpha1.DialinGateway
	Image           string   // --gateway-image of the controller
	KeySecret       string   // the generated or referenced Secret
	PublicKey       string   // base64; goes into the pod template's annotation dialin.bluedynamics.eu/public-key
	StateConfigMaps []string // the address-state ConfigMap names the Role allows
	MemberLeases    []string // sorted; the member Lease names the Role allows to update
}

// KeySecretName is the name of the Secret the controller generates the
// gateway's key into.
func KeySecretName(gateway string) string { return gateway + "-key" }

// podsName is the name of the gateway's DaemonSet, ServiceAccount, Role and
// RoleBinding (C32).
func podsName(gateway string) string { return gateway + "-gateway" }

// DaemonSetName is the name of the gateway's DaemonSet.
func DaemonSetName(gateway string) string { return podsName(gateway) }

// objectMeta names an object of gw and gives it the gateway's labels.
func objectMeta(gw *v1alpha1.DialinGateway, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: gw.Namespace, Labels: gatewayLabels(gw)}
}

// gatewayLabels are the labels of every object the controller creates for gw.
func gatewayLabels(gw *v1alpha1.DialinGateway) map[string]string {
	return map[string]string{epslices.LabelGateway: gw.Name, labelManagedBy: managedBy}
}

// podSelector selects the gateway's pods.
func podSelector(gw *v1alpha1.DialinGateway) map[string]string {
	return map[string]string{labelName: gatewayApp, labelInstance: gw.Name}
}

func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

func isLoadBalancer(gw *v1alpha1.DialinGateway) bool {
	return deref(gw.Spec.Service.Type) == corev1.ServiceTypeLoadBalancer
}

// DaemonSet runs a gateway pod on every node of the gateway. Its pod
// template changes only with the gateway's settings, which it passes as
// flags, and with the public key (C29), so each change rolls the pods one
// server at a time.
func DaemonSet(in GatewayInputs) *appsv1.DaemonSet {
	gw := in.Gateway
	spec := gw.Spec.DeepCopy()
	podLabels := podSelector(gw)
	maps.Copy(podLabels, gatewayLabels(gw))
	field := func(name, path string) corev1.EnvVar {
		return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: path},
		}}
	}
	httpGet := func(path string) corev1.ProbeHandler {
		return corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: intstr.FromInt32(statusPort)}}
	}
	container := corev1.Container{
		Name:  containerName,
		Image: in.Image,
		Args:  gatewayArgs(in),
		Env: []corev1.EnvVar{
			field("NODE_NAME", "spec.nodeName"),
			field("POD_NAME", "metadata.name"),
			field("POD_IP", "status.podIP"),
		},
		Ports: []corev1.ContainerPort{
			{Name: epslices.GatewayPortName, ContainerPort: wireGuardPort, Protocol: corev1.ProtocolUDP},
			{Name: "status", ContainerPort: statusPort, Protocol: corev1.ProtocolTCP},
			{Name: "metrics", ContainerPort: metricsPort, Protocol: corev1.ProtocolTCP},
		},
		ReadinessProbe: &corev1.Probe{ProbeHandler: httpGet("/readyz"), PeriodSeconds: readinessPeriod},
		LivenessProbe:  &corev1.Probe{ProbeHandler: httpGet("/healthz")},
		Resources:      spec.PodTemplate.Resources,
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			ReadOnlyRootFilesystem:   new(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
	}
	return &appsv1.DaemonSet{
		ObjectMeta: objectMeta(gw, podsName(gw.Name)),
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: podSelector(gw)},
			UpdateStrategy: appsv1.DaemonSetUpdateStrategy{
				Type:          appsv1.RollingUpdateDaemonSetStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDaemonSet{MaxUnavailable: new(intstr.FromInt32(1))},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      podLabels,
					Annotations: map[string]string{AnnotationPublicKey: in.PublicKey},
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:            podsName(gw.Name),
					NodeSelector:                  spec.NodeSelector,
					Tolerations:                   spec.Tolerations,
					PriorityClassName:             spec.PodTemplate.PriorityClassName,
					TerminationGracePeriodSeconds: new(int64(gracePeriod)),
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   new(true),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{container},
				},
			},
		},
	}
}

const keySecretFlag = "--private-key-secret=" //nolint:gosec // G101: the name of a flag, not a credential

// KeySecretOf returns the name of the Secret the gateway container of ds
// reads its key from, "" when ds has no such container or flag.
func KeySecretOf(ds *appsv1.DaemonSet) string {
	for _, c := range ds.Spec.Template.Spec.Containers {
		if c.Name != containerName {
			continue
		}
		for _, a := range c.Args {
			if v, ok := strings.CutPrefix(a, keySecretFlag); ok {
				return v
			}
		}
	}
	return ""
}

// gatewayArgs are the gateway's flags (cmd/gateway). The pod's node, name and
// IP come from the downward API through the environment.
func gatewayArgs(in GatewayInputs) []string {
	gw := in.Gateway
	spec := &gw.Spec
	stateKey := stateKeyAddress
	if isLoadBalancer(gw) {
		stateKey = stateKeyNode
	}
	return []string{
		"--gateway-name=" + gw.Name,
		"--namespace=" + gw.Namespace,
		"--node-name=$(NODE_NAME)",
		"--pod-name=$(POD_NAME)",
		"--pod-ip=$(POD_IP)",
		keySecretFlag + in.KeySecret,
		"--tunnel-address=" + spec.TunnelAddress,
		"--state-key=" + stateKey,
		"--peer-idle-timeout=" + deref(spec.PeerIdleTimeout).Duration.String(),
		"--probe-interval=" + deref(spec.Probe.Interval).Duration.String(),
		"--probe-timeout=" + deref(spec.Probe.Timeout).Duration.String(),
		fmt.Sprintf("--probe-failure-threshold=%d", deref(spec.Probe.FailureThreshold)),
		"--lease-duration=" + deref(spec.MemberLease.Duration).Duration.String(),
		"--lease-renew-interval=" + deref(spec.MemberLease.RenewInterval).Duration.String(),
		fmt.Sprintf("--metrics-peer-detail=%t", deref(spec.Metrics.PeerDetail)),
	}
}

// ServiceAccount is the identity of the gateway's pods.
func ServiceAccount(gw *v1alpha1.DialinGateway) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{ObjectMeta: objectMeta(gw, podsName(gw.Name))}
}

// Role grants the gateway's pods what they read and write in the namespace.
// RBAC cannot restrict create by name, and an empty resourceNames list
// allows every name (K1), so the rule that names the address-state
// ConfigMaps is left out while there are none. The controller holds every
// permission granted here, as RBAC requires of whoever writes a Role (K2).
func Role(in GatewayInputs) *rbacv1.Role {
	gw := in.Gateway
	rule := func(group, resource string, names []string, verbs ...string) rbacv1.PolicyRule {
		return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: []string{resource}, ResourceNames: names, Verbs: verbs}
	}
	dialin := v1alpha1.GroupVersion.Group
	rules := []rbacv1.PolicyRule{
		rule(dialin, "dialinsites", nil, "get", "list", "watch"),
		rule(dialin, "dialingateways", []string{gw.Name}, "get", "list", "watch"),
		rule(corev1.GroupName, "secrets", []string{in.KeySecret}, "get"),
		rule(discoveryv1.GroupName, "endpointslices", nil, "get", "list", "create", "update", "delete", "deletecollection"),
		rule(coordinationv1.GroupName, "leases", nil, "get", "list", "create"),
		rule(corev1.GroupName, "configmaps", nil, "create"),
	}
	// An empty resourceNames list allows every name (K1), so no nodes means
	// no update rule.
	if len(in.MemberLeases) > 0 {
		rules = append(rules, rule(coordinationv1.GroupName, "leases", slices.Clone(in.MemberLeases), "update"))
	}
	if len(in.StateConfigMaps) > 0 {
		rules = append(rules, rule(corev1.GroupName, "configmaps", slices.Clone(in.StateConfigMaps), "get", "update"))
	}
	return &rbacv1.Role{ObjectMeta: objectMeta(gw, podsName(gw.Name)), Rules: rules}
}

// RoleBinding binds the gateway's Role to its ServiceAccount.
func RoleBinding(gw *v1alpha1.DialinGateway) *rbacv1.RoleBinding {
	name := podsName(gw.Name)
	return &rbacv1.RoleBinding{
		ObjectMeta: objectMeta(gw, name),
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: name, Namespace: gw.Namespace}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name},
	}
}

// WireGuardService is the UDP Service remote sites dial. With
// externalTrafficPolicy Local a datagram that reaches a node goes to the pod
// on that node only, so a remote stays with the pod it dialled. It has no
// selector: each gateway pod writes an EndpointSlice of its own, which keeps
// the pod's endpoint serving while the pod is not ready, so that kube-proxy
// leaves its tunnels alone. The label keeps the control plane from mirroring
// the Endpoints object that is left when the Service of an earlier version
// loses its selector: the slice made from it would name the pods a second time.
func WireGuardService(gw *v1alpha1.DialinGateway) *corev1.Service {
	meta := objectMeta(gw, epslices.GatewayServiceName(gw.Name))
	meta.Labels[discoveryv1.LabelSkipMirror] = "true"
	meta.Annotations = maps.Clone(gw.Spec.Service.Annotations)
	return &corev1.Service{
		ObjectMeta: meta,
		Spec: corev1.ServiceSpec{
			Type:                  deref(gw.Spec.Service.Type),
			ExternalTrafficPolicy: corev1.ServiceExternalTrafficPolicyLocal,
			Ports: []corev1.ServicePort{{
				Name:       epslices.GatewayPortName,
				Protocol:   corev1.ProtocolUDP,
				Port:       wireGuardPort,
				TargetPort: intstr.FromInt32(wireGuardPort),
				NodePort:   deref(gw.Spec.Service.NodePort),
			}},
		},
	}
}

// KeySecret holds a generated private key of gw under PrivateKeyData.
func KeySecret(gw *v1alpha1.DialinGateway, key wgdev.PrivateKey) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: objectMeta(gw, KeySecretName(gw.Name)),
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{PrivateKeyData: []byte(key.Base64())},
	}
}

// Endpoints lists the gateway's servers as remote sites reach them (C30):
// one entry per node that matches the nodeSelector, sorted by node name. With
// NodePort the address is the node's public address with the node port, and
// nodes that share an address are marked duplicateAddress. With LoadBalancer
// it is the Service's first ingress IP with the WireGuard port, the same for
// every node. The zone is the node's zoneLabel value. Ready stays false; the
// caller knows which members are alive.
func Endpoints(gw *v1alpha1.DialinGateway, nodes []corev1.Node, svc *corev1.Service) []v1alpha1.GatewayEndpoint {
	selector := labels.SelectorFromSet(gw.Spec.NodeSelector)
	zoneLabel := deref(gw.Spec.ZoneLabel)
	lb := isLoadBalancer(gw)
	address := func(n *corev1.Node) string {
		if ip, ok := publicAddress(n); ok {
			return netip.AddrPortFrom(ip, uint16(deref(gw.Spec.Service.NodePort))).String()
		}
		return ""
	}
	if lb {
		lbAddress := ""
		if ip, ok := ingressIP(svc); ok {
			lbAddress = netip.AddrPortFrom(ip, wireGuardPort).String()
		}
		address = func(*corev1.Node) string { return lbAddress }
	}
	var eps []v1alpha1.GatewayEndpoint
	for i := range nodes {
		n := &nodes[i]
		if selector.Matches(labels.Set(n.Labels)) {
			eps = append(eps, v1alpha1.GatewayEndpoint{Node: n.Name, Address: address(n), Zone: n.Labels[zoneLabel]})
		}
	}
	slices.SortFunc(eps, func(a, b v1alpha1.GatewayEndpoint) int { return strings.Compare(a.Node, b.Node) })
	if !lb {
		markDuplicates(eps)
	}
	return eps
}

// publicAddress is the address remotes dial to reach node n: its annotation
// AnnotationPublicAddress or else its first ExternalIP. An annotation that is
// no IP address gives none rather than the ExternalIP it was set to replace.
func publicAddress(n *corev1.Node) (netip.Addr, bool) {
	if a, ok := n.Annotations[AnnotationPublicAddress]; ok {
		ip, err := netip.ParseAddr(a)
		return ip.Unmap(), err == nil
	}
	for _, a := range n.Status.Addresses {
		if a.Type != corev1.NodeExternalIP {
			continue
		}
		if ip, err := netip.ParseAddr(a.Address); err == nil {
			return ip.Unmap(), true
		}
	}
	return netip.Addr{}, false
}

// ingressIP is the first IP address among svc's load balancer ingress points.
func ingressIP(svc *corev1.Service) (netip.Addr, bool) {
	if svc == nil {
		return netip.Addr{}, false
	}
	for _, in := range svc.Status.LoadBalancer.Ingress {
		if ip, err := netip.ParseAddr(in.IP); err == nil {
			return ip.Unmap(), true
		}
	}
	return netip.Addr{}, false
}

// markDuplicates marks the endpoints whose address another endpoint has.
func markDuplicates(eps []v1alpha1.GatewayEndpoint) {
	count := map[string]int{}
	for _, ep := range eps {
		if ep.Address != "" {
			count[ep.Address]++
		}
	}
	for i := range eps {
		eps[i].DuplicateAddress = count[eps[i].Address] > 1
	}
}
