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

package controller_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/member"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

const (
	selectorLabel = "dialin.bluedynamics.eu/gateway"
	zoneLabel     = "topology.kubernetes.io/zone"
	addressAnno   = "dialin.bluedynamics.eu/public-address"
)

// newGateway is the gateway main in ns with only the required fields and
// the given node port; its nodeSelector selects the nodes labelled with ns.
// nodePort 0 keeps the default, 31820.
func newGateway(ns string, nodePort int32) *v1alpha1.DialinGateway {
	gw := &v1alpha1.DialinGateway{
		Namespace: ns, Name: "main",
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:  map[string]string{selectorLabel: ns},
			TunnelAddress: "10.33.0.1/24",
		},
	}
	if nodePort != 0 {
		gw.Spec.Service.NodePort = new(nodePort)
	}
	return gw
}

func itoa(port int32) string { return strconv.Itoa(int(port)) }

func create(t *testing.T, obj client.Object) {
	t.Helper()
	require.NoError(t, env.Client.Create(t.Context(), obj))
}

func get(c assert.TestingT, ns, name string, obj client.Object) bool {
	return assert.NoError(c, env.Client.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, obj))
}

func absent(t assert.TestingT, ns, name string, obj client.Object) {
	err := env.Client.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, obj)
	assert.Truef(t, apierrors.IsNotFound(err), "%T %s: want NotFound, got %v", obj, name, err)
}

func gatewayOf(c assert.TestingT, ns string) *v1alpha1.DialinGateway {
	var gw v1alpha1.DialinGateway
	get(c, ns, "main", &gw)
	return &gw
}

// condition asserts that gw has the condition of type typ with status and
// reason, for its current generation, and returns it.
func condition(c assert.TestingT, gw *v1alpha1.DialinGateway, typ string, status metav1.ConditionStatus, reason string) *metav1.Condition {
	cond := meta.FindStatusCondition(gw.Status.Conditions, typ)
	if !assert.NotNilf(c, cond, "condition %s in %v", typ, gw.Status.Conditions) {
		return nil
	}
	assert.Equal(c, status, cond.Status, typ)
	assert.Equal(c, reason, cond.Reason, typ)
	assert.Equal(c, gw.Generation, cond.ObservedGeneration, typ)
	return cond
}

// createNode creates a node with labels, annotations and ExternalIPs, and
// deletes it when the test ends. Its name starts with ns.
func createNode(t *testing.T, ns, name string, labels, annotations map[string]string, externalIPs ...string) *corev1.Node {
	t.Helper()
	n := &corev1.Node{Name: ns + "-" + name, Labels: labels, Annotations: annotations}
	create(t, n)
	t.Cleanup(func() { assert.NoError(t, client.IgnoreNotFound(env.Client.Delete(context.Background(), n))) })
	if len(externalIPs) > 0 {
		for _, ip := range externalIPs {
			n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: ip})
		}
		require.NoError(t, env.Client.Status().Update(t.Context(), n))
	}
	return n
}

// gatewayNode returns the labels of a node of the gateway in ns, in zone
// unless zone is empty.
func gatewayNode(ns, zone string) map[string]string {
	l := map[string]string{selectorLabel: ns}
	if zone != "" {
		l[zoneLabel] = zone
	}
	return l
}

// updateNode changes node name with change, retrying on conflicts.
func updateNode(t *testing.T, name string, change func(*corev1.Node)) {
	t.Helper()
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var n corev1.Node
		if err := env.Client.Get(t.Context(), types.NamespacedName{Name: name}, &n); err != nil {
			return err
		}
		change(&n)
		return env.Client.Update(t.Context(), &n)
	}))
}

func updateGateway(t *testing.T, ns string, change func(*v1alpha1.DialinGateway)) {
	t.Helper()
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		gw := gatewayOf(t, ns)
		change(gw)
		return env.Client.Update(t.Context(), gw)
	}))
}

// stateConfigMapNames returns the resourceNames of the Role's ConfigMap get
// and update rule, nil when it has none.
func stateConfigMapNames(c assert.TestingT, ns string) []string {
	var role rbacv1.Role
	if !get(c, ns, "main-gateway", &role) {
		return nil
	}
	for _, r := range role.Rules {
		if slices.Equal(r.Resources, []string{"configmaps"}) && slices.Contains(r.Verbs, "get") {
			return r.ResourceNames
		}
	}
	return nil
}

// memberLeaseNames returns the resourceNames of the Role's Lease update rule,
// nil when it has none.
func memberLeaseNames(c assert.TestingT, ns string) []string {
	var role rbacv1.Role
	if !get(c, ns, "main-gateway", &role) {
		return nil
	}
	for _, r := range role.Rules {
		if slices.Equal(r.Resources, []string{"leases"}) && slices.Contains(r.Verbs, "update") {
			return r.ResourceNames
		}
	}
	return nil
}

func ownedBy(c assert.TestingT, gw *v1alpha1.DialinGateway, obj client.Object) {
	ref := metav1.GetControllerOf(obj)
	if assert.NotNilf(c, ref, "%T %s has no controller", obj, obj.GetName()) {
		assert.Equal(c, gw.UID, ref.UID, "%T %s", obj, obj.GetName())
		assert.Equal(c, "DialinGateway", ref.Kind)
	}
}

func defaultArgs(ns string) []string {
	return []string{
		"--gateway-name=main",
		"--namespace=" + ns,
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
	}
}

func TestGatewayCreatesItsObjects(t *testing.T) {
	ns := setup(t)
	create(t, newGateway(ns, 0))

	var (
		gw     *v1alpha1.DialinGateway
		secret corev1.Secret
		sa     corev1.ServiceAccount
		role   rbacv1.Role
		rb     rbacv1.RoleBinding
		svc    corev1.Service
		ds     appsv1.DaemonSet
	)
	eventually(t, func(c *assert.CollectT) {
		gw = gatewayOf(c, ns)
		require.True(c, get(c, ns, "main-key", &secret))
		require.True(c, get(c, ns, "main-gateway", &sa))
		require.True(c, get(c, ns, "main-gateway", &role))
		require.True(c, get(c, ns, "main-gateway", &rb))
		require.True(c, get(c, ns, "main-wireguard", &svc))
		require.True(c, get(c, ns, "main-gateway", &ds))
		require.NotEmpty(c, gw.Status.PublicKey)
	})

	key, err := wgdev.ParsePrivateKey(string(secret.Data["privateKey"]))
	require.NoError(t, err)
	assert.Equal(t, key.PublicKey().String(), gw.Status.PublicKey)
	assert.Equal(t, gw.Generation, gw.Status.ObservedGeneration)
	condition(t, gw, v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
	condition(t, gw, v1alpha1.ConditionDegraded, metav1.ConditionFalse, v1alpha1.ReasonAsExpected)
	for _, obj := range []client.Object{&secret, &sa, &role, &rb, &svc, &ds} {
		ownedBy(t, gw, obj)
		assert.Equal(t, "main", obj.GetLabels()["dialin.bluedynamics.eu/gateway"], "%T", obj)
		assert.Equal(t, "cloud-dialin", obj.GetLabels()["app.kubernetes.io/managed-by"], "%T", obj)
	}

	assert.Equal(t, corev1.ServiceTypeNodePort, svc.Spec.Type)
	assert.Equal(t, corev1.ServiceExternalTrafficPolicyLocal, svc.Spec.ExternalTrafficPolicy)
	assert.True(t, svc.Spec.PublishNotReadyAddresses)
	assert.Equal(t, []corev1.ServicePort{{
		Name: "wireguard", Protocol: corev1.ProtocolUDP, Port: 51820,
		TargetPort: intstr.FromInt32(51820), NodePort: 31820,
	}}, svc.Spec.Ports)
	require.NotEmpty(t, svc.Spec.Selector)
	for k, v := range svc.Spec.Selector {
		assert.Equal(t, v, ds.Spec.Template.Labels[k], "the Service selects the gateway's pods: label %s", k)
	}

	assert.Equal(t, []rbacv1.Subject{{Kind: "ServiceAccount", Name: "main-gateway", Namespace: ns}}, rb.Subjects)
	assert.Equal(t, rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "main-gateway"}, rb.RoleRef)
	assert.Contains(t, role.Rules, rbacv1.PolicyRule{
		APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{"main-key"}, Verbs: []string{"get"},
	})
	assert.Nil(t, stateConfigMapNames(t, ns), "no node, no state ConfigMap")

	require.Len(t, ds.Spec.Template.Spec.Containers, 1)
	assert.Equal(t, testImage, ds.Spec.Template.Spec.Containers[0].Image)
	assert.Equal(t, defaultArgs(ns), ds.Spec.Template.Spec.Containers[0].Args)
	assert.Equal(t, "main-gateway", ds.Spec.Template.Spec.ServiceAccountName)
	assert.Equal(t, gw.Status.PublicKey, ds.Spec.Template.Annotations["dialin.bluedynamics.eu/public-key"])

	// A reconcile that changes the status and the Role leaves the template,
	// and so the DaemonSet's generation, alone.
	createNode(t, ns, "n1", gatewayNode(ns, "a"), map[string]string{addressAnno: "203.0.113.11"})
	eventually(t, func(c *assert.CollectT) {
		assert.Len(c, gatewayOf(c, ns).Status.Endpoints, 1)
		assert.Equal(c, []string{"main-addr-203.0.113.11"}, stateConfigMapNames(c, ns))
	})
	var after appsv1.DaemonSet
	require.True(t, get(t, ns, "main-gateway", &after))
	assert.Equal(t, ds.Generation, after.Generation)
	assert.Equal(t, ds.Spec.Template, after.Spec.Template)
}

func TestReferencedKeyIsNotTouched(t *testing.T) {
	ns := setup(t)
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	own := &corev1.Secret{Namespace: ns, Name: "own-key", Data: map[string][]byte{"privateKey": []byte(key.Base64() + "\n")}}
	create(t, own)
	gw := newGateway(ns, nextNodePort())
	gw.Spec.PrivateKeySecretRef = &corev1.LocalObjectReference{Name: "own-key"}
	create(t, gw)

	var ds appsv1.DaemonSet
	eventually(t, func(c *assert.CollectT) {
		gw := gatewayOf(c, ns)
		assert.Equal(c, key.PublicKey().String(), gw.Status.PublicKey)
		condition(c, gw, v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
		assert.True(c, get(c, ns, "main-gateway", &ds))
	})

	absent(t, ns, "main-key", &corev1.Secret{})
	var after corev1.Secret
	require.True(t, get(t, ns, "own-key", &after))
	assert.Equal(t, own.ResourceVersion, after.ResourceVersion)
	assert.Contains(t, ds.Spec.Template.Spec.Containers[0].Args, "--private-key-secret=own-key")
	var role rbacv1.Role
	require.True(t, get(t, ns, "main-gateway", &role))
	assert.Contains(t, role.Rules, rbacv1.PolicyRule{
		APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{"own-key"}, Verbs: []string{"get"},
	})
}

func TestMissingKeySecret(t *testing.T) {
	ns := setup(t)
	gw := newGateway(ns, nextNodePort())
	gw.Spec.PrivateKeySecretRef = &corev1.LocalObjectReference{Name: "absent"}
	create(t, gw)

	eventually(t, func(c *assert.CollectT) {
		gw := gatewayOf(c, ns)
		condition(c, gw, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonSecretNotFound)
		condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonKeyNotReady)
	})
	absent(t, ns, "main-gateway", &appsv1.DaemonSet{})
	absent(t, ns, "main-key", &corev1.Secret{})

	// The Secret is not watched; the controller reads it again until it exists.
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	create(t, &corev1.Secret{Namespace: ns, Name: "absent", Data: map[string][]byte{"privateKey": []byte(key.Base64())}})
	eventuallyWithin(t, 20*time.Second, func(c *assert.CollectT) {
		gw := gatewayOf(c, ns)
		condition(c, gw, v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
		condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoMemberAlive)
		assert.True(c, get(c, ns, "main-gateway", &appsv1.DaemonSet{}))
	})
}

func TestInvalidKeySecret(t *testing.T) {
	ns := setup(t)
	create(t, &corev1.Secret{Namespace: ns, Name: "bad-key", Data: map[string][]byte{"privateKey": []byte("c2hvcnQ=")}})
	gw := newGateway(ns, nextNodePort())
	gw.Spec.PrivateKeySecretRef = &corev1.LocalObjectReference{Name: "bad-key"}
	create(t, gw)

	eventually(t, func(c *assert.CollectT) {
		gw := gatewayOf(c, ns)
		cond := condition(c, gw, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonInvalidKey)
		if cond != nil {
			assert.NotContains(c, cond.Message, "c2hvcnQ=")
		}
		condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonKeyNotReady)
	})
	absent(t, ns, "main-gateway", &appsv1.DaemonSet{})
}

func TestEndpointsFollowNodes(t *testing.T) {
	ns := setup(t)
	port := nextNodePort()
	n1 := createNode(t, ns, "n1", gatewayNode(ns, "a"), map[string]string{addressAnno: "203.0.113.11"})
	n2 := createNode(t, ns, "n2", map[string]string{zoneLabel: "b"}, nil, "203.0.113.12")
	create(t, newGateway(ns, port))

	endpointsAre := func(want []v1alpha1.GatewayEndpoint, names []string) {
		t.Helper()
		eventually(t, func(c *assert.CollectT) {
			gw := gatewayOf(c, ns)
			assert.Equal(c, want, gw.Status.Endpoints)
			assert.Equal(c, names, stateConfigMapNames(c, ns))
			// No member observer runs, so every member counts as down.
			degraded := condition(c, gw, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonMemberDown)
			if degraded != nil {
				for _, ep := range want {
					assert.Contains(c, degraded.Message, ep.Node)
				}
			}
		})
	}
	endpointsAre([]v1alpha1.GatewayEndpoint{
		{Node: n1.Name, Address: "203.0.113.11:" + itoa(port), Zone: "a"},
	}, []string{"main-addr-203.0.113.11"})

	updateNode(t, n1.Name, func(n *corev1.Node) { n.Annotations[addressAnno] = "203.0.113.21" })
	endpointsAre([]v1alpha1.GatewayEndpoint{
		{Node: n1.Name, Address: "203.0.113.21:" + itoa(port), Zone: "a"},
	}, []string{"main-addr-203.0.113.21"})

	// A node that comes to match the selector maps to the gateway after the
	// change, one that stops matching before it.
	updateNode(t, n2.Name, func(n *corev1.Node) { n.Labels[selectorLabel] = ns })
	endpointsAre([]v1alpha1.GatewayEndpoint{
		{Node: n1.Name, Address: "203.0.113.21:" + itoa(port), Zone: "a"},
		{Node: n2.Name, Address: "203.0.113.12:" + itoa(port), Zone: "b"},
	}, []string{"main-addr-203.0.113.12", "main-addr-203.0.113.21"})

	updateNode(t, n1.Name, func(n *corev1.Node) { delete(n.Labels, selectorLabel) })
	endpointsAre([]v1alpha1.GatewayEndpoint{
		{Node: n2.Name, Address: "203.0.113.12:" + itoa(port), Zone: "b"},
	}, []string{"main-addr-203.0.113.12"})
}

// TestRoleFollowsTheNodes checks C50: the Role names a node's member Lease
// no later than the status lists the node, because a joining node's pod
// starts when it sees its entry and then needs to update its Lease.
func TestRoleFollowsTheNodes(t *testing.T) {
	ns := setup(t)
	n1 := createNode(t, ns, "n1", gatewayNode(ns, "a"), map[string]string{addressAnno: "203.0.113.11"})
	n2 := createNode(t, ns, "n2", map[string]string{zoneLabel: "b"}, nil, "203.0.113.12")
	create(t, newGateway(ns, nextNodePort()))

	leases := func(nodes ...*corev1.Node) []string {
		names := make([]string, 0, len(nodes))
		for _, n := range nodes {
			names = append(names, member.LeaseName("main", n.Name))
		}
		slices.Sort(names)
		return names
	}
	eventually(t, func(c *assert.CollectT) { assert.Equal(c, leases(n1), memberLeaseNames(c, ns)) })

	updateNode(t, n2.Name, func(n *corev1.Node) { n.Labels[selectorLabel] = ns })
	want := member.LeaseName("main", n2.Name)
	eventually(t, func(c *assert.CollectT) {
		// Read the status first: a node in it must already be in the Role.
		listed := slices.ContainsFunc(gatewayOf(c, ns).Status.Endpoints, func(ep v1alpha1.GatewayEndpoint) bool { return ep.Node == n2.Name })
		names := memberLeaseNames(c, ns)
		if listed {
			assert.Contains(t, names, want, "the status lists the node before the Role names its Lease (C50)")
		}
		assert.Equal(c, leases(n1, n2), names)
	})
}

func TestLoadBalancerEndpoints(t *testing.T) {
	ns := setup(t)
	n1 := createNode(t, ns, "n1", gatewayNode(ns, "a"), map[string]string{addressAnno: "203.0.113.11"})
	gw := newGateway(ns, nextNodePort())
	gw.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer)
	create(t, gw)

	eventually(t, func(c *assert.CollectT) {
		var svc corev1.Service
		require.True(c, get(c, ns, "main-wireguard", &svc))
		assert.Equal(c, corev1.ServiceTypeLoadBalancer, svc.Spec.Type)
		assert.Equal(c, []v1alpha1.GatewayEndpoint{{Node: n1.Name, Zone: "a"}}, gatewayOf(c, ns).Status.Endpoints)
	})
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var svc corev1.Service
		if err := env.Client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "main-wireguard"}, &svc); err != nil {
			return err
		}
		svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "198.51.100.7"}}
		return env.Client.Status().Update(t.Context(), &svc)
	}))

	eventually(t, func(c *assert.CollectT) {
		assert.Equal(c, []v1alpha1.GatewayEndpoint{{Node: n1.Name, Address: "198.51.100.7:51820", Zone: "a"}},
			gatewayOf(c, ns).Status.Endpoints)
		assert.Equal(c, []string{"main-node-" + n1.Name}, stateConfigMapNames(c, ns))
	})
	var ds appsv1.DaemonSet
	require.True(t, get(t, ns, "main-gateway", &ds))
	assert.Contains(t, ds.Spec.Template.Spec.Containers[0].Args, "--state-key=node")
}

func TestDuplicateAddressIsDegraded(t *testing.T) {
	ns := setup(t)
	port := nextNodePort()
	n1 := createNode(t, ns, "n1", gatewayNode(ns, "a"), map[string]string{addressAnno: "203.0.113.11"})
	n2 := createNode(t, ns, "n2", gatewayNode(ns, "b"), nil, "203.0.113.11")
	create(t, newGateway(ns, port))

	eventually(t, func(c *assert.CollectT) {
		gw := gatewayOf(c, ns)
		addr := "203.0.113.11:" + itoa(port)
		assert.Equal(c, []v1alpha1.GatewayEndpoint{
			{Node: n1.Name, Address: addr, Zone: "a", DuplicateAddress: true},
			{Node: n2.Name, Address: addr, Zone: "b", DuplicateAddress: true},
		}, gw.Status.Endpoints)
		cond := condition(c, gw, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonDuplicateAddress)
		if cond != nil {
			assert.Contains(c, cond.Message, n1.Name)
			assert.Contains(c, cond.Message, n2.Name)
		}
	})

	// Without the duplicate, MemberDown is left: no member observer runs, so
	// every member counts as down.
	updateNode(t, n1.Name, func(n *corev1.Node) { n.Annotations[addressAnno] = "203.0.113.21" })
	eventually(t, func(c *assert.CollectT) {
		condition(c, gatewayOf(c, ns), v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonMemberDown)
	})
}

func TestZoneLabelMissingIsDegraded(t *testing.T) {
	ns := setup(t)
	createNode(t, ns, "n1", gatewayNode(ns, "a"), map[string]string{addressAnno: "203.0.113.11"})
	n2 := createNode(t, ns, "n2", gatewayNode(ns, ""), map[string]string{addressAnno: "203.0.113.12"})
	create(t, newGateway(ns, nextNodePort()))

	eventually(t, func(c *assert.CollectT) {
		cond := condition(c, gatewayOf(c, ns), v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonZoneLabelMissing)
		if cond != nil {
			assert.Contains(c, cond.Message, n2.Name)
			assert.Contains(c, cond.Message, zoneLabel)
		}
	})
}

func TestSpecChangeRollsTheTemplate(t *testing.T) {
	ns := setup(t)
	create(t, newGateway(ns, nextNodePort()))
	var before appsv1.DaemonSet
	eventually(t, func(c *assert.CollectT) { assert.True(c, get(c, ns, "main-gateway", &before)) })

	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) {
		gw.Spec.PeerIdleTimeout = &metav1.Duration{Duration: 60 * time.Second}
	})

	eventually(t, func(c *assert.CollectT) {
		var ds appsv1.DaemonSet
		require.True(c, get(c, ns, "main-gateway", &ds))
		assert.Contains(c, ds.Spec.Template.Spec.Containers[0].Args, "--peer-idle-timeout=1m0s")
		assert.Greater(c, ds.Generation, before.Generation)
		gw := gatewayOf(c, ns)
		assert.Equal(c, gw.Generation, gw.Status.ObservedGeneration)
	})
}

func TestInvalidGatewayChangesNothing(t *testing.T) {
	ns := setup(t)
	gw := newGateway(ns, nextNodePort())
	// The schema admits it; validate.Gateway does not: the renew interval is
	// above a third of the duration.
	gw.Spec.MemberLease = v1alpha1.MemberLeaseSpec{
		Duration:      &metav1.Duration{Duration: 10 * time.Second},
		RenewInterval: &metav1.Duration{Duration: 4 * time.Second},
	}
	create(t, gw)

	eventually(t, func(c *assert.CollectT) {
		gw := gatewayOf(c, ns)
		cond := condition(c, gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonInvalidSpec)
		if cond != nil {
			assert.Contains(c, cond.Message, "spec.memberLease.renewInterval")
		}
		assert.Equal(c, gw.Generation, gw.Status.ObservedGeneration)
	})
	absent(t, ns, "main-gateway", &appsv1.DaemonSet{})
	absent(t, ns, "main-key", &corev1.Secret{})
	absent(t, ns, "main-gateway", &corev1.ServiceAccount{})
	absent(t, ns, "main-gateway", &rbacv1.Role{})
	absent(t, ns, "main-gateway", &rbacv1.RoleBinding{})
	absent(t, ns, "main-wireguard", &corev1.Service{})
}

func TestServiceAnnotationsFollowTheSpec(t *testing.T) {
	ns := setup(t)
	gw := newGateway(ns, nextNodePort())
	gw.Spec.Service.Annotations = map[string]string{"example.com/changed": "1", "example.com/dropped": "1"}
	create(t, gw)
	service := func(c assert.TestingT) *corev1.Service {
		var svc corev1.Service
		get(c, ns, "main-wireguard", &svc)
		return &svc
	}
	eventually(t, func(c *assert.CollectT) {
		svc := service(c)
		assert.Equal(c, "1", svc.Annotations["example.com/changed"])
		assert.Equal(c, "1", svc.Annotations["example.com/dropped"])
	})

	// A person or a cloud controller adds an annotation and a label.
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		svc := service(t)
		svc.Annotations["example.com/by-hand"] = "x"
		svc.Labels["example.com/by-hand"] = "x"
		return env.Client.Update(t.Context(), svc)
	}))
	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) {
		gw.Spec.Service.Annotations = map[string]string{"example.com/changed": "2"}
	})
	eventually(t, func(c *assert.CollectT) {
		svc := service(c)
		assert.Equal(c, "2", svc.Annotations["example.com/changed"])
		assert.NotContains(c, svc.Annotations, "example.com/dropped")
		assert.Equal(c, "x", svc.Annotations["example.com/by-hand"])
		assert.Equal(c, "x", svc.Labels["example.com/by-hand"])
		assert.Equal(c, "main", svc.Labels["dialin.bluedynamics.eu/gateway"])
	})

	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) { gw.Spec.Service.Annotations = nil })
	eventually(t, func(c *assert.CollectT) {
		svc := service(c)
		assert.NotContains(c, svc.Annotations, "example.com/changed")
		assert.Equal(c, "x", svc.Annotations["example.com/by-hand"])
	})
}

// poke makes the controller reconcile main in ns now: it does not watch
// Secrets, so a change of the key Secret waits for the next reconcile.
func poke(t *testing.T, ns, value string) {
	t.Helper()
	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) {
		if gw.Annotations == nil {
			gw.Annotations = map[string]string{}
		}
		gw.Annotations["test/poke"] = value
	})
}

// readyWithGeneratedKey runs a manager with an event recorder, creates main
// without privateKeySecretRef and waits until it has its key and DaemonSet.
// It returns the gateway, the DaemonSet and the private key.
func readyWithGeneratedKey(t *testing.T) (ns string, gw *v1alpha1.DialinGateway, ds appsv1.DaemonSet, key wgdev.PrivateKey) {
	t.Helper()
	ns = newNamespace(t)
	startStatus(t, ns, nil)
	create(t, newGateway(ns, nextNodePort()))
	var secret corev1.Secret
	eventually(t, func(c *assert.CollectT) {
		gw = gatewayOf(c, ns)
		require.True(c, get(c, ns, "main-key", &secret))
		require.True(c, get(c, ns, "main-gateway", &ds))
		require.NotEmpty(c, gw.Status.PublicKey)
		condition(c, gw, v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
	})
	var err error
	key, err = wgdev.ParsePrivateKey(string(secret.Data["privateKey"]))
	require.NoError(t, err)
	return ns, gw, ds, key
}

const publicKeyAnno = "dialin.bluedynamics.eu/public-key"

// untouched asserts for 3 s that main's DaemonSet and status.publicKey stay
// as they were and that no Secret main-key exists when gone.
func untouched(t *testing.T, ns string, ds appsv1.DaemonSet, publicKey string, gone bool) {
	t.Helper()
	require.Never(t, func() bool {
		var now appsv1.DaemonSet
		if err := env.Client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "main-gateway"}, &now); err != nil {
			return true
		}
		var gw v1alpha1.DialinGateway
		if err := env.Client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "main"}, &gw); err != nil {
			return true
		}
		var s corev1.Secret
		exists := env.Client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "main-key"}, &s) == nil
		return now.Generation != ds.Generation || now.Spec.Template.Annotations[publicKeyAnno] != publicKey ||
			gw.Status.PublicKey != publicKey || (gone && exists)
	}, 3*time.Second, 100*time.Millisecond)
}

func keyData(key wgdev.PrivateKey) map[string][]byte {
	return map[string][]byte{"privateKey": []byte(key.Base64())}
}

func TestFreshGatewayGeneratesItsKey(t *testing.T) {
	ns, gw, ds, key := readyWithGeneratedKey(t)
	var secret corev1.Secret
	require.True(t, get(t, ns, "main-key", &secret))
	ownedBy(t, gw, &secret)
	assert.Equal(t, key.PublicKey().String(), gw.Status.PublicKey)
	assert.Equal(t, gw.Status.PublicKey, ds.Spec.Template.Annotations[publicKeyAnno])
}

func TestMissingGeneratedKeyIsNotReplaced(t *testing.T) { // Review Focus 3
	ns, gw, ds, key := readyWithGeneratedKey(t)
	p := key.PublicKey().String()

	require.NoError(t, env.Client.Delete(t.Context(), &corev1.Secret{Namespace: ns, Name: "main-key"}))
	poke(t, ns, "1")
	eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
		cur := gatewayOf(c, ns)
		cond := condition(c, cur, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonGeneratedKeyMissing)
		if cond != nil {
			assert.Contains(c, cond.Message, "Secret main-key is missing")
			assert.Contains(c, cond.Message, "public key "+p)
			assert.Contains(c, cond.Message, "Restore the Secret from a backup")
			assert.Contains(c, cond.Message, "delete the gateway and create it again")
		}
		condition(c, cur, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonKeyNotReady)
	})
	untouched(t, ns, ds, p, true)
	eventually(t, func(c *assert.CollectT) {
		counts := eventCounts(eventsAbout(c, ns, "DialinGateway", "main"))
		assert.EqualValues(c, 1, counts[eventKey{corev1.EventTypeWarning, v1alpha1.ConditionKeyReady, v1alpha1.ReasonGeneratedKeyMissing}])
	})

	// A restored Secret without owner is adopted; the DaemonSet is not rolled.
	create(t, &corev1.Secret{Namespace: ns, Name: "main-key", Data: keyData(key)})
	poke(t, ns, "2")
	eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
		condition(c, gatewayOf(c, ns), v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
	})
	var secret corev1.Secret
	require.True(t, get(t, ns, "main-key", &secret))
	ownedBy(t, gw, &secret)
	var after appsv1.DaemonSet
	require.True(t, get(t, ns, "main-gateway", &after))
	assert.Equal(t, ds.Generation, after.Generation)
}

// A gateway that has a key and finds its Secret controlled by another object
// waits for the Secret to go and then reports it missing: the message says to
// restore it, and names the key's public key.
func TestForeignKeySecretOfAGatewayWithAKey(t *testing.T) {
	ns, _, _, key := readyWithGeneratedKey(t)
	p := key.PublicKey().String()
	require.NoError(t, env.Client.Delete(t.Context(), &corev1.Secret{Namespace: ns, Name: "main-key"}))
	other := true
	create(t, &corev1.Secret{Namespace: ns, Name: "main-key", Data: keyData(key),
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: v1alpha1.GroupVersion.String(), Kind: "DialinGateway", Name: "main",
			UID: "00000000-0000-0000-0000-00000000dead", Controller: &other,
		}}})
	poke(t, ns, "1")

	eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
		cond := condition(c, gatewayOf(c, ns), v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonSecretNotOwned)
		if cond != nil {
			assert.Contains(c, cond.Message, "garbage collector deletes the Secret")
			assert.Contains(c, cond.Message, "restore the Secret with the gateway's key, public key "+p+", from a backup")
			assert.NotContains(c, cond.Message, "generates a new key")
		}
	})
}

func TestForeignKeySecretIsNotUsed(t *testing.T) {
	ns := setup(t)
	other := true
	secret := &corev1.Secret{Namespace: ns, Name: "main-key", Data: keyData(mustKey(t)),
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: v1alpha1.GroupVersion.String(), Kind: "DialinGateway", Name: "main",
			UID: "00000000-0000-0000-0000-00000000dead", Controller: &other,
		}}}
	create(t, secret)
	create(t, newGateway(ns, nextNodePort()))

	eventually(t, func(c *assert.CollectT) {
		cond := condition(c, gatewayOf(c, ns), v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonSecretNotOwned)
		if cond != nil {
			assert.Contains(c, cond.Message, "DialinGateway main")
			assert.Contains(c, cond.Message, "00000000-0000-0000-0000-00000000dead")
			assert.Contains(c, cond.Message, "garbage collector")
			// A gateway without status.publicKey generates a new key once the
			// Secret is gone: the message must say so and how to keep the old key.
			assert.Contains(c, cond.Message, "this gateway then generates a new key")
			assert.Contains(c, cond.Message, "delete this gateway, wait until the Secret is gone, restore it from a backup, and create the gateway again")
		}
	})
	absent(t, ns, "main-gateway", &appsv1.DaemonSet{})
	var after corev1.Secret
	require.True(t, get(t, ns, "main-key", &after))
	assert.Equal(t, secret.ResourceVersion, after.ResourceVersion)

	// The garbage collector, which envtest lacks (K12), removes the Secret.
	require.NoError(t, env.Client.Delete(t.Context(), &corev1.Secret{Namespace: ns, Name: "main-key"}))
	eventuallyWithin(t, 10*time.Second+5*time.Second, func(c *assert.CollectT) {
		gw := gatewayOf(c, ns)
		condition(c, gw, v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
		var s corev1.Secret
		if get(c, ns, "main-key", &s) {
			ownedBy(c, gw, &s)
		}
	})
}

func mustKey(t *testing.T) wgdev.PrivateKey {
	t.Helper()
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return key
}

func TestChangedGeneratedKeyIsNotUsed(t *testing.T) { // Review Focus 3, the maintainer's review
	ns, _, ds, key := readyWithGeneratedKey(t)
	p, q := key.PublicKey().String(), mustKey(t)
	qPublic := q.PublicKey().String()

	updateSecret := func(change func(*corev1.Secret)) {
		require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var s corev1.Secret
			if err := env.Client.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: "main-key"}, &s); err != nil {
				return err
			}
			change(&s)
			return env.Client.Update(t.Context(), &s)
		}))
	}
	changed := func(round string) {
		poke(t, ns, round)
		eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
			cond := condition(c, gatewayOf(c, ns), v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonGeneratedKeyChanged)
			if cond != nil {
				assert.Contains(c, cond.Message, "public key "+qPublic)
				assert.Contains(c, cond.Message, "public key "+p)
				assert.NotContains(c, cond.Message, q.Base64())
				assert.NotContains(c, cond.Message, key.Base64())
			}
		})
		untouched(t, ns, ds, p, false)
	}

	updateSecret(func(s *corev1.Secret) { s.Data = keyData(q) })
	changed("1")

	// Restored from a wrong backup, without owner: neither used nor adopted.
	require.NoError(t, env.Client.Delete(t.Context(), &corev1.Secret{Namespace: ns, Name: "main-key"}))
	create(t, &corev1.Secret{Namespace: ns, Name: "main-key", Data: keyData(q)})
	changed("2")
	var s corev1.Secret
	require.True(t, get(t, ns, "main-key", &s))
	assert.Empty(t, s.OwnerReferences)

	updateSecret(func(s *corev1.Secret) { s.Data = keyData(key) })
	poke(t, ns, "3")
	eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
		condition(c, gatewayOf(c, ns), v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
	})
}

func TestRemovedSecretRefGeneratesAKey(t *testing.T) {
	ns := newNamespace(t)
	startStatus(t, ns, nil)
	r := mustKey(t)
	create(t, &corev1.Secret{Namespace: ns, Name: "own-key", Data: keyData(r)})
	gw := newGateway(ns, nextNodePort())
	gw.Spec.PrivateKeySecretRef = &corev1.LocalObjectReference{Name: "own-key"}
	create(t, gw)
	eventually(t, func(c *assert.CollectT) {
		cur := gatewayOf(c, ns)
		assert.Equal(c, r.PublicKey().String(), cur.Status.PublicKey)
		assert.True(c, get(c, ns, "main-gateway", &appsv1.DaemonSet{}))
	})

	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) { gw.Spec.PrivateKeySecretRef = nil })
	var secret corev1.Secret
	eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
		cur := gatewayOf(c, ns)
		condition(c, cur, v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
		require.True(c, get(c, ns, "main-key", &secret))
		ownedBy(c, cur, &secret)
		q, err := wgdev.ParsePrivateKey(string(secret.Data["privateKey"]))
		require.NoError(c, err)
		assert.NotEqual(c, r.PublicKey().String(), q.PublicKey().String())
		assert.Equal(c, q.PublicKey().String(), cur.Status.PublicKey)
		var ds appsv1.DaemonSet
		require.True(c, get(c, ns, "main-gateway", &ds))
		assert.Contains(c, ds.Spec.Template.Spec.Containers[0].Args, "--private-key-secret=main-key")
	})
}

func TestRestoredSecretRefSwitchesBack(t *testing.T) {
	ns, _, _, p := readyWithGeneratedKey(t)
	r := mustKey(t)
	create(t, &corev1.Secret{Namespace: ns, Name: "own-key", Data: keyData(r)})

	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) {
		gw.Spec.PrivateKeySecretRef = &corev1.LocalObjectReference{Name: "own-key"}
	})
	eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
		assert.Equal(c, r.PublicKey().String(), gatewayOf(c, ns).Status.PublicKey)
		var ds appsv1.DaemonSet
		require.True(c, get(c, ns, "main-gateway", &ds))
		assert.Contains(c, ds.Spec.Template.Spec.Containers[0].Args, "--private-key-secret=own-key")
	})

	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) { gw.Spec.PrivateKeySecretRef = nil })
	eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
		cur := gatewayOf(c, ns)
		condition(c, cur, v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady)
		assert.Equal(c, p.PublicKey().String(), cur.Status.PublicKey)
	})
}
