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
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/controller"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/ports"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/source"
)

// setupSites creates a namespace for one test and runs a SitesReconciler for
// it, without a GatewayReconciler: the sites need only the gateway object.
func setupSites(t *testing.T) string {
	t.Helper()
	ns := newNamespace(t)
	startSites(t, ns)
	return ns
}

// startSites runs a SitesReconciler, with memory of its own, for namespace
// ns; see startManager.
func startSites(t *testing.T, ns string) (stop func()) {
	t.Helper()
	return startManager(t, ns, func(mgr ctrl.Manager) error {
		return (&controller.SitesReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme()}).SetupWithManager(mgr)
	})
}

// peerKey is a WireGuard public key of 32 bytes b.
func peerKey(b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))
}

// newSite is the site name of gateway main in ns with the ports http (80 →
// 8080) and alt (81 → 8081), and one peer at 10.33.0.<host> with a key of
// its own.
func newSite(ns, name string, host byte) *v1alpha1.DialinSite {
	return &v1alpha1.DialinSite{
		Namespace: ns, Name: name,
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: "main"},
			Peers:      []v1alpha1.SitePeer{{PublicKey: peerKey(host), Address: fmt.Sprintf("10.33.0.%d", host)}},
			Ports: []v1alpha1.SitePort{
				{Name: "http", Port: 80, TargetPort: 8080},
				{Name: "alt", Port: 81, TargetPort: 8081},
			},
		},
	}
}

func siteOf(c assert.TestingT, ns, name string) *v1alpha1.DialinSite {
	var site v1alpha1.DialinSite
	get(c, ns, name, &site)
	return &site
}

func updateSite(t *testing.T, ns, name string, change func(*v1alpha1.DialinSite)) {
	t.Helper()
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		site := siteOf(t, ns, name)
		change(site)
		return env.Client.Update(t.Context(), site)
	}))
}

func deleteSite(t *testing.T, ns, name string) {
	t.Helper()
	require.NoError(t, env.Client.Delete(t.Context(), siteOf(t, ns, name)))
}

// acceptance asserts that site has the condition Accepted with status and
// reason, for its current generation, and returns it.
func acceptance(c assert.TestingT, site *v1alpha1.DialinSite, status metav1.ConditionStatus, reason string) *metav1.Condition {
	cond := meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionAccepted)
	if !assert.NotNilf(c, cond, "site %s: Accepted in %v", site.Name, site.Status.Conditions) {
		return nil
	}
	assert.Equal(c, status, cond.Status, site.Name)
	assert.Equal(c, reason, cond.Reason, site.Name)
	assert.Equal(c, site.Generation, cond.ObservedGeneration, site.Name)
	return cond
}

// gatewayPorts returns the site's status.ports as port name → gateway port.
func gatewayPorts(site *v1alpha1.DialinSite) map[string]int32 {
	out := map[string]int32{}
	for _, p := range site.Status.Ports {
		out[p.Name] = p.GatewayPort
	}
	return out
}

// waitAccepted waits until site name in ns is accepted with the gateway
// ports want, and has its Service.
func waitAccepted(t *testing.T, ns, name string, want map[string]int32) {
	t.Helper()
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, name)
		acceptance(c, site, metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		assert.Equal(c, want, gatewayPorts(site), name)
		var svc corev1.Service
		get(c, ns, name, &svc)
	})
}

func siteOwns(c assert.TestingT, site *v1alpha1.DialinSite, obj metav1.Object) {
	ref := metav1.GetControllerOf(obj)
	if assert.NotNilf(c, ref, "%s has no controller", obj.GetName()) {
		assert.Equal(c, site.UID, ref.UID, obj.GetName())
		assert.Equal(c, "DialinSite", ref.Kind)
	}
}

func TestSiteIsAccepted(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))

	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "acme")
		acceptance(c, site, metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		assert.Equal(c, "acme", site.Status.ServiceName)
		assert.Equal(c, []v1alpha1.SitePortStatus{
			{Name: "http", GatewayPort: 20000},
			{Name: "alt", GatewayPort: 20001},
		}, site.Status.Ports)

		var svc corev1.Service
		if !get(c, ns, "acme", &svc) {
			return
		}
		assert.Equal(c, corev1.ServiceTypeClusterIP, svc.Spec.Type)
		assert.Nil(c, svc.Spec.Selector)
		assert.Equal(c, []corev1.ServicePort{
			{Name: "http", Protocol: corev1.ProtocolTCP, Port: 80, TargetPort: intstr.FromInt32(20000)},
			{Name: "alt", Protocol: corev1.ProtocolTCP, Port: 81, TargetPort: intstr.FromInt32(20001)},
		}, svc.Spec.Ports)
		assert.Equal(c, "acme", svc.Labels[epslices.LabelSite])
		assert.Equal(c, "main", svc.Labels[epslices.LabelGateway])
		siteOwns(c, site, &svc)
	})

	// A reconcile that changes nothing writes nothing, so the site's own
	// events do not keep it busy.
	settled := siteOf(t, ns, "acme").ResourceVersion
	require.Never(t, func() bool { return siteOf(t, ns, "acme").ResourceVersion != settled },
		time.Second, 100*time.Millisecond)
}

func TestPortsStayStable(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	create(t, newSite(ns, "other", 6))
	waitAccepted(t, ns, "other", map[string]int32{"http": 20002, "alt": 20003})

	extra := v1alpha1.SitePort{Name: "extra", Port: 82, TargetPort: 8082}
	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.Ports = append(s.Spec.Ports, extra) })
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001, "extra": 20004})

	// A removed port frees its gateway port.
	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.Ports = s.Spec.Ports[:2] })
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	updateSite(t, ns, "other", func(s *v1alpha1.DialinSite) { s.Spec.Ports = append(s.Spec.Ports, extra) })
	waitAccepted(t, ns, "other", map[string]int32{"http": 20002, "alt": 20003, "extra": 20004})

	// A deleted site frees its ports; the others keep theirs. Envtest
	// collects no garbage, so the new site needs a Service name of its own.
	deleteSite(t, ns, "acme")
	create(t, newSite(ns, "third", 7))
	waitAccepted(t, ns, "third", map[string]int32{"http": 20000, "alt": 20001})
	// The reconcile that served third wrote other's status before.
	assert.Equal(t, map[string]int32{"http": 20002, "alt": 20003, "extra": 20004}, gatewayPorts(siteOf(t, ns, "other")))
}

func TestOlderSiteWins(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "a", 5))
	waitAccepted(t, ns, "a", map[string]int32{"http": 20000, "alt": 20001})

	// The webhook is off, so b can take a's key.
	b := newSite(ns, "b", 6)
	b.Spec.Peers[0].PublicKey = peerKey(5)
	create(t, b)
	eventually(t, func(c *assert.CollectT) {
		cond := acceptance(c, siteOf(c, ns, "b"), metav1.ConditionFalse, v1alpha1.ReasonConflict)
		if cond != nil {
			assert.Contains(c, cond.Message, `site "a"`)
			assert.Contains(c, cond.Message, "publicKey")
		}
		absent(c, ns, "b", &corev1.Service{})
	})
	acceptance(t, siteOf(t, ns, "a"), metav1.ConditionTrue, v1alpha1.ReasonAccepted)

	deleteSite(t, ns, "a")
	waitAccepted(t, ns, "b", map[string]int32{"http": 20000, "alt": 20001})
}

func TestLostAcceptanceKeepsPortsAndService(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "a", 5))
	waitAccepted(t, ns, "a", map[string]int32{"http": 20000, "alt": 20001})
	create(t, newSite(ns, "b", 6))
	waitAccepted(t, ns, "b", map[string]int32{"http": 20002, "alt": 20003})

	// The older site a takes b's address, so b loses.
	updateSite(t, ns, "a", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.6" })
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "b")
		cond := acceptance(c, site, metav1.ConditionFalse, v1alpha1.ReasonConflict)
		if cond != nil {
			assert.Contains(c, cond.Message, `site "a"`)
		}
		assert.Equal(c, map[string]int32{"http": 20002, "alt": 20003}, gatewayPorts(site))
	})
	var svc corev1.Service
	get(t, ns, "b", &svc)

	// b's ports stay reserved.
	create(t, newSite(ns, "c", 7))
	waitAccepted(t, ns, "c", map[string]int32{"http": 20004, "alt": 20005})
}

func TestForeignServiceName(t *testing.T) {
	ns := setupSites(t)
	foreign := &corev1.Service{
		Namespace: ns, Name: "acme",
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
	}
	create(t, foreign)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))

	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "acme")
		acceptance(c, site, metav1.ConditionFalse, v1alpha1.ReasonServiceNameConflict)
		assert.Empty(c, site.Status.Ports)
	})
	var svc corev1.Service
	get(t, ns, "acme", &svc)
	assert.Empty(t, svc.OwnerReferences, "the foreign Service is left alone")

	require.NoError(t, env.Client.Delete(t.Context(), foreign))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	eventually(t, func(c *assert.CollectT) {
		var svc corev1.Service
		if get(c, ns, "acme", &svc) {
			siteOwns(c, siteOf(c, ns, "acme"), &svc)
		}
	})
}

func TestRenamedServiceIsDeleted(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})

	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.Service.Name = "acme-api" })
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "acme")
		assert.Equal(c, "acme-api", site.Status.ServiceName)
		var svc corev1.Service
		if get(c, ns, "acme-api", &svc) {
			siteOwns(c, site, &svc)
		}
		absent(c, ns, "acme", &corev1.Service{})
	})

	// A person takes the old name; the controller leaves that Service alone,
	// and a site that wants the name meets it.
	create(t, &corev1.Service{
		Namespace: ns, Name: "acme",
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
	})
	late := newSite(ns, "late", 6)
	late.Spec.Service.Name = "acme"
	create(t, late)
	eventually(t, func(c *assert.CollectT) {
		acceptance(c, siteOf(c, ns, "late"), metav1.ConditionFalse, v1alpha1.ReasonServiceNameConflict)
	})
	var foreign corev1.Service
	get(t, ns, "acme", &foreign)
	assert.Empty(t, foreign.OwnerReferences)
}

func TestPortRangeExhausted(t *testing.T) {
	ns := setupSites(t)
	gw := newGateway(ns, 0)
	gw.Spec.ForwardPortRange = v1alpha1.PortRange{From: new(int32(20000)), To: new(int32(20001))}
	create(t, gw)
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})

	other := newSite(ns, "other", 6)
	other.Spec.Ports = other.Spec.Ports[:1]
	create(t, other)
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "other")
		acceptance(c, site, metav1.ConditionFalse, v1alpha1.ReasonPortRangeExhausted)
		assert.Empty(c, site.Status.Ports)
		absent(c, ns, "other", &corev1.Service{})
	})
	acceptance(t, siteOf(t, ns, "acme"), metav1.ConditionTrue, v1alpha1.ReasonAccepted)
}

func TestPortsComeBackFromSlices(t *testing.T) {
	ns := newNamespace(t)
	stop := startSites(t, ns)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	stop()

	// The gateway pods serve acme on ports a fresh allocation would not
	// give, so only the slices can bring them back.
	slice := epslices.Build(epslices.Desired{
		Site:        "acme",
		ServiceName: "acme",
		Ports:       []sites.Port{{Name: "http", GatewayPort: 20005}, {Name: "alt", GatewayPort: 20006}},
		Ready:       true,
	}, epslices.Options{
		Namespace: ns, Gateway: "main", Node: "node-a", Identity: "pod-a", PodIP: netip.MustParseAddr("10.244.0.10"),
	})
	create(t, slice)
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		site := siteOf(t, ns, "acme")
		site.Status.Ports = nil
		return env.Client.Status().Update(t.Context(), site)
	}))
	require.Empty(t, siteOf(t, ns, "acme").Status.Ports)

	startSites(t, ns)
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20005, "alt": 20006})
}

// A gateway pod's slice of the WireGuard Service has the gateway's label as
// well, but serves no site: its port is no allocation.
func TestWireGuardSliceGivesNoPort(t *testing.T) {
	ns := newNamespace(t)
	create(t, testSlice(ns, "acme", "node-a", "pod-a"))
	create(t, wireGuardSlice(ns, "node-a"))

	r := &controller.SitesReconciler{Client: env.Client, Scheme: env.Scheme}
	got, err := r.SlicePorts(t.Context(), client.ObjectKey{Namespace: ns, Name: "main"})
	require.NoError(t, err)
	assert.Equal(t, ports.Allocation{{Site: "acme", Port: "http"}: 20000}, got)
}

func TestPortsComeBackFromStatus(t *testing.T) {
	ns := newNamespace(t)
	stop := startSites(t, ns)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	create(t, newSite(ns, "other", 6))
	waitAccepted(t, ns, "other", map[string]int32{"http": 20002, "alt": 20003})
	stop()

	// acme goes while no controller runs; a new one starts with empty
	// memory and must not give other's ports to it.
	deleteSite(t, ns, "acme")
	startSites(t, ns)
	create(t, newSite(ns, "third", 7))
	waitAccepted(t, ns, "third", map[string]int32{"http": 20000, "alt": 20001})
	assert.Equal(t, map[string]int32{"http": 20002, "alt": 20003}, gatewayPorts(siteOf(t, ns, "other")))
}

func TestMovedSiteSharesNoGatewayPort(t *testing.T) {
	ns := newNamespace(t)
	stop := startSites(t, ns)
	create(t, newGateway(ns, 0))
	second := newGateway(ns, 0)
	second.Name = "second"
	create(t, second)
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	mover := newSite(ns, "mover", 6)
	mover.Spec.GatewayRef.Name = "second"
	create(t, mover)
	waitAccepted(t, ns, "mover", map[string]int32{"http": 20000, "alt": 20001})
	stop()

	// mover joins main while no controller runs, its status still holding
	// second's ports, which acme, the older site, has at main.
	updateSite(t, ns, "mover", func(s *v1alpha1.DialinSite) { s.Spec.GatewayRef.Name = "main" })
	startSites(t, ns)
	waitAccepted(t, ns, "mover", map[string]int32{"http": 20002, "alt": 20003})
	assert.Equal(t, map[string]int32{"http": 20000, "alt": 20001}, gatewayPorts(siteOf(t, ns, "acme")))
}

func TestSiteWaitsForItsGateway(t *testing.T) {
	ns := setupSites(t)
	create(t, newSite(ns, "acme", 5))
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "acme")
		cond := acceptance(c, site, metav1.ConditionFalse, v1alpha1.ReasonGatewayNotFound)
		if cond != nil {
			assert.Contains(c, cond.Message, `"main"`)
		}
		assert.Empty(c, site.Status.Ports)
		absent(c, ns, "acme", &corev1.Service{})
	})

	create(t, newGateway(ns, 0))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})

	// A gateway that turns invalid revokes the acceptance; the site keeps
	// its ports and its Service.
	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) {
		gw.Spec.MemberLease.RenewInterval = &metav1.Duration{Duration: 4 * time.Second}
	})
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, "acme")
		cond := acceptance(c, site, metav1.ConditionFalse, v1alpha1.ReasonGatewayInvalid)
		if cond != nil {
			assert.Contains(c, cond.Message, "spec.memberLease.renewInterval")
		}
		assert.Equal(c, map[string]int32{"http": 20000, "alt": 20001}, gatewayPorts(site))
	})
	var svc corev1.Service
	get(t, ns, "acme", &svc)
}

// callerRule is a site rule of the callers' policy: the gateway ports it
// opens, and to whom.
type callerRule struct {
	Ports []int32
	From  []networkingv1.NetworkPolicyPeer
}

// callerRules returns the ingress rules of gateway main's callers' policy
// after the two fixed ones (WireGuard and metrics).
func callerRules(c assert.TestingT, ns string) []callerRule {
	var pol networkingv1.NetworkPolicy
	if !get(c, ns, "main-callers", &pol) || !assert.GreaterOrEqual(c, len(pol.Spec.Ingress), 2) {
		return nil
	}
	var out []callerRule
	for _, rule := range pol.Spec.Ingress[2:] {
		r := callerRule{From: rule.From}
		for _, p := range rule.Ports {
			r.Ports = append(r.Ports, p.Port.IntVal)
		}
		out = append(out, r)
	}
	return out
}

var allPods = []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}}

func TestPolicyFollowsSites(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})

	var gw v1alpha1.DialinGateway
	eventually(t, func(c *assert.CollectT) {
		var pol networkingv1.NetworkPolicy
		if !get(c, ns, "main-callers", &pol) {
			return
		}
		get(c, ns, "main", &gw)
		ownedBy(c, &gw, &pol)
		assert.Equal(c, []callerRule{{Ports: []int32{20000, 20001}, From: allPods}}, callerRules(c, ns))
	})

	create(t, newSite(ns, "other", 6))
	waitAccepted(t, ns, "other", map[string]int32{"http": 20002, "alt": 20003})
	eventually(t, func(c *assert.CollectT) {
		assert.Equal(c, []callerRule{
			{Ports: []int32{20000, 20001}, From: allPods},
			{Ports: []int32{20002, 20003}, From: allPods},
		}, callerRules(c, ns))
	})

	from := []networkingv1.NetworkPolicyPeer{
		{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "caller"}}},
	}
	updateSite(t, ns, "other", func(s *v1alpha1.DialinSite) { s.Spec.AllowedFrom = from })
	eventually(t, func(c *assert.CollectT) {
		assert.Equal(c, []callerRule{
			{Ports: []int32{20000, 20001}, From: allPods},
			{Ports: []int32{20002, 20003}, From: from},
		}, callerRules(c, ns))
	})

	deleteSite(t, ns, "acme")
	eventually(t, func(c *assert.CollectT) {
		assert.Equal(c, []callerRule{{Ports: []int32{20002, 20003}, From: from}}, callerRules(c, ns))
	})

	// A reconcile that changes nothing writes nothing: the site's generation
	// changes, which the status reports after the reconcile has passed the
	// policy step, and the policy stays as it is.
	var pol networkingv1.NetworkPolicy
	get(t, ns, "main-callers", &pol)
	reconcileAfter(t, ns, "other")
	var after networkingv1.NetworkPolicy
	get(t, ns, "main-callers", &after)
	assert.Equal(t, pol.ResourceVersion, after.ResourceVersion)
}

func TestLostAcceptanceLeavesThePolicy(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "a", 5))
	waitAccepted(t, ns, "a", map[string]int32{"http": 20000, "alt": 20001})
	create(t, newSite(ns, "b", 6))
	waitAccepted(t, ns, "b", map[string]int32{"http": 20002, "alt": 20003})

	updateSite(t, ns, "a", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.6" })
	eventually(t, func(c *assert.CollectT) {
		acceptance(c, siteOf(c, ns, "b"), metav1.ConditionFalse, v1alpha1.ReasonConflict)
		assert.Equal(c, []callerRule{{Ports: []int32{20000, 20001}, From: allPods}}, callerRules(c, ns))
	})
}

func TestPolicyRepairsAHandEdit(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	eventually(t, func(c *assert.CollectT) {
		assert.Len(c, callerRules(c, ns), 1)
	})

	var pol networkingv1.NetworkPolicy
	get(t, ns, "main-callers", &pol)
	pol.Spec.Ingress = pol.Spec.Ingress[:2]
	require.NoError(t, env.Client.Update(t.Context(), &pol))
	eventually(t, func(c *assert.CollectT) {
		assert.Equal(c, []callerRule{{Ports: []int32{20000, 20001}, From: allPods}}, callerRules(c, ns))
	})

	require.NoError(t, env.Client.Delete(t.Context(), &pol))
	eventually(t, func(c *assert.CollectT) {
		assert.Len(c, callerRules(c, ns), 1)
	})
}

func TestPolicyDisabledDeletesItOnlyWhenOwned(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	eventually(t, func(c *assert.CollectT) {
		assert.Len(c, callerRules(c, ns), 1)
	})

	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) { gw.Spec.NetworkPolicy.Enabled = new(false) })
	eventually(t, func(c *assert.CollectT) {
		absent(c, ns, "main-callers", &networkingv1.NetworkPolicy{})
	})

	// A policy of that name that the gateway does not own stays, whether the
	// policies are on or off. It has no owner reference, so it triggers no
	// reconcile itself; reconcileAfter makes one run and waits for it.
	foreign := &networkingv1.NetworkPolicy{
		Namespace: ns, Name: "main-callers",
		Spec: networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{}},
	}
	create(t, foreign)
	reconcileAfter(t, ns, "acme")
	assertUntouched(t, foreign)

	// Enabled, the reconcile fails and the request is retried, which the
	// controller's error counter shows.
	errorsBefore := reconcileErrors(t)
	updateGateway(t, ns, func(gw *v1alpha1.DialinGateway) { gw.Spec.NetworkPolicy.Enabled = new(true) })
	reconcileAfter(t, ns, "acme")
	eventually(t, func(c *assert.CollectT) {
		assert.Greater(c, reconcileErrors(c), errorsBefore)
	})
	assertUntouched(t, foreign)
}

// reconcileAfter changes the site's spec without a change to the policy and
// waits until the site's status reports that generation. The status is
// written after the policy step, so that reconcile has been past it.
func reconcileAfter(t *testing.T, ns, name string) {
	t.Helper()
	updateSite(t, ns, name, func(s *v1alpha1.DialinSite) {
		s.Spec.MaxConnections = new(deref(s.Spec.MaxConnections) + 1)
	})
	eventually(t, func(c *assert.CollectT) {
		acceptance(c, siteOf(c, ns, name), metav1.ConditionTrue, v1alpha1.ReasonAccepted)
	})
}

func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// assertUntouched asserts that the policy foreign, as created, still exists
// unchanged.
func assertUntouched(t *testing.T, foreign *networkingv1.NetworkPolicy) {
	t.Helper()
	var pol networkingv1.NetworkPolicy
	require.NoError(t, env.Client.Get(t.Context(), client.ObjectKeyFromObject(foreign), &pol))
	assert.Equal(t, foreign.UID, pol.UID)
	assert.Equal(t, foreign.ResourceVersion, pol.ResourceVersion)
}

// reconcileErrors is the number of failed reconciles of the sites controller
// so far, over all tests.
func reconcileErrors(t assert.TestingT) float64 {
	families, err := metrics.Registry.Gather()
	assert.NoError(t, err)
	for _, f := range families {
		if f.GetName() != "controller_runtime_reconcile_errors_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "controller" && l.GetValue() == "dialinsite" {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

// The peers' status writes come at every rekey; the sites reconciler writes
// them itself and must not be woken by them.
func TestSitesReconcilerSkipsStatusOnlyUpdates(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	// The reconciles that follow its own writes end.
	var settled float64
	require.Eventually(t, func() bool {
		before := reconciles(t, "dialinsite")
		time.Sleep(500 * time.Millisecond)
		settled = reconciles(t, "dialinsite")
		return settled == before
	}, 10*time.Second, 10*time.Millisecond)

	for i := range 10 {
		site := siteOf(t, ns, "acme")
		before := site.DeepCopy()
		handshake := metav1.NewTime(time.Date(2026, 12, 17, 9, 0, i, 0, time.UTC))
		site.Status.Peers = []v1alpha1.SitePeerStatus{{
			PublicKey: peerKey(5), Address: "10.33.0.5", State: v1alpha1.PeerConnected, LastHandshake: &handshake,
		}}
		require.NoError(t, env.Client.Status().Patch(t.Context(), site, client.MergeFrom(before)))
	}
	require.Never(t, func() bool { return reconciles(t, "dialinsite") != settled }, 2*time.Second, 50*time.Millisecond)

	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.MaxConnections = new(int32(9)) })
	eventuallyWithin(t, 2*time.Second, func(c *assert.CollectT) { assert.Greater(c, reconciles(c, "dialinsite"), settled) })
}

// A status write that meets a conflict is not brought back by a watch event
// of the newer version, because status-only updates are filtered out. The
// refused write follows a change of maxConnections, which leaves the
// Service as it is, so that no other event reconciles the gateway again.
func TestSiteStatusConflictIsRetried(t *testing.T) {
	ns := newNamespace(t)
	var armed, refused atomic.Bool
	startManager(t, ns, func(mgr ctrl.Manager) error {
		direct, err := client.NewWithWatch(mgr.GetConfig(), client.Options{Scheme: mgr.GetScheme()})
		if err != nil {
			return err
		}
		c := interceptor.NewClient(direct, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object,
				patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if _, ok := obj.(*v1alpha1.DialinSite); ok && armed.Load() && refused.CompareAndSwap(false, true) {
					return apierrors.NewConflict(schema.GroupResource{Group: "dialin.bluedynamics.eu", Resource: "dialinsites"},
						obj.GetName(), errors.New("the object has been modified"))
				}
				return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			},
		})
		return (&controller.SitesReconciler{Client: c, Scheme: mgr.GetScheme()}).SetupWithManager(mgr)
	})
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})

	armed.Store(true)
	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.MaxConnections = new(int32(9)) })
	eventuallyWithin(t, 3*time.Second, func(c *assert.CollectT) {
		site := siteOf(c, ns, "acme")
		acceptance(c, site, metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		assert.Equal(c, int64(2), site.Generation)
	})
	assert.True(t, refused.Load(), "a write was refused")
}

// storedConfig translates the stored sites of gateway main in ns, as a pod does.
func storedConfig(t *testing.T, ns string) []sites.Site {
	t.Helper()
	var gw v1alpha1.DialinGateway
	get(t, ns, "main", &gw)
	var list v1alpha1.DialinSiteList
	require.NoError(t, env.Client.List(t.Context(), &list, client.InNamespace(ns)))
	cfg, _ := source.Translate(&gw, list.Items)
	return cfg.Sites
}

func TestFailedServiceApplyKeepsTheOldService(t *testing.T) {
	ns := newNamespace(t)
	var failing atomic.Bool
	failing.Store(true)
	startManager(t, ns, func(mgr ctrl.Manager) error {
		direct, err := client.NewWithWatch(mgr.GetConfig(), client.Options{Scheme: mgr.GetScheme()})
		if err != nil {
			return err
		}
		c := interceptor.NewClient(direct, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*corev1.Service); ok && obj.GetName() == "acme-new" && failing.Load() {
					return errors.New("the API refuses the new Service")
				}
				return c.Create(ctx, obj, opts...)
			},
		})
		return (&controller.SitesReconciler{Client: c, Scheme: mgr.GetScheme()}).SetupWithManager(mgr)
	})
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	var old corev1.Service
	get(t, ns, "acme", &old)

	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.Service.Name = "acme-new" })
	require.Never(t, func() bool {
		var svc corev1.Service
		if err := env.Client.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "acme"}, &svc); err != nil || svc.UID != old.UID {
			return true
		}
		site := siteOf(t, ns, "acme")
		cond := meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionAccepted)
		if site.Status.ServiceName != "acme" || cond == nil || cond.Status != metav1.ConditionTrue {
			return true
		}
		cfg := storedConfig(t, ns)
		return len(cfg) != 1 || cfg[0].ServiceName != "acme" || len(cfg[0].Peers) != 1 || len(cfg[0].Ports) != 2
	}, 3*time.Second, 100*time.Millisecond)

	failing.Store(false)
	// The failed applies put the request on controller-runtime's error backoff,
	// which doubles and may wait seconds. The test checks the outcome, not the
	// backoff, so an event on the gateway reconciles at once.
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var gw v1alpha1.DialinGateway
		if err := env.Client.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "main"}, &gw); err != nil {
			return err
		}
		gw.Annotations = map[string]string{"test/poke": "1"}
		return env.Client.Update(t.Context(), &gw)
	}))
	eventuallyWithin(t, 5*time.Second, func(c *assert.CollectT) {
		site := siteOf(c, ns, "acme")
		assert.Equal(c, "acme-new", site.Status.ServiceName)
		var svc corev1.Service
		if get(c, ns, "acme-new", &svc) {
			siteOwns(c, site, &svc)
		}
		absent(c, ns, "acme", &corev1.Service{})
	})
}

func TestRejectedRenameKeepsTheOldService(t *testing.T) {
	ns := setupSites(t)
	create(t, newGateway(ns, 0))
	create(t, newSite(ns, "acme", 5))
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	other := newSite(ns, "other", 6)
	other.Spec.Service.Name = "shared"
	create(t, other)
	waitAcceptedAs(t, ns, "other", "shared")
	// The older acme takes other's address, so other loses acceptance and keeps
	// its Service; the name shared then belongs to a Service of a site that
	// is not accepted.
	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.Peers[0].Address = "10.33.0.6" })
	eventually(t, func(c *assert.CollectT) {
		acceptance(c, siteOf(c, ns, "other"), metav1.ConditionFalse, v1alpha1.ReasonConflict)
	})
	var old corev1.Service
	get(t, ns, "acme", &old)

	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.Service.Name = "shared" })
	eventually(t, func(c *assert.CollectT) {
		acceptance(c, siteOf(c, ns, "acme"), metav1.ConditionFalse, v1alpha1.ReasonServiceNameConflict)
	})
	require.Never(t, func() bool {
		var svc corev1.Service
		err := env.Client.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "acme"}, &svc)
		return err != nil || svc.UID != old.UID || siteOf(t, ns, "acme").Status.ServiceName != "acme"
	}, 2*time.Second, 100*time.Millisecond)

	updateSite(t, ns, "acme", func(s *v1alpha1.DialinSite) { s.Spec.Service.Name = "" })
	waitAccepted(t, ns, "acme", map[string]int32{"http": 20000, "alt": 20001})
	var again corev1.Service
	get(t, ns, "acme", &again)
	assert.Equal(t, old.UID, again.UID, "the Service was never recreated")
	assert.Equal(t, "acme", siteOf(t, ns, "acme").Status.ServiceName)
}

// waitAcceptedAs waits until site name in ns is accepted and serves through
// Service service.
func waitAcceptedAs(t *testing.T, ns, name, service string) {
	t.Helper()
	eventually(t, func(c *assert.CollectT) {
		site := siteOf(c, ns, name)
		acceptance(c, site, metav1.ConditionTrue, v1alpha1.ReasonAccepted)
		assert.Equal(c, service, site.Status.ServiceName)
	})
}
