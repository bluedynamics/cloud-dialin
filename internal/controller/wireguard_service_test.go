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
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/controller"
)

// Envtest runs no control plane, so the tests write what the Endpoints
// controller does: the object it keeps for a Service with a selector, and the
// Service's labels it copies to it.

const (
	skipMirror  = "endpointslice.kubernetes.io/skip-mirror"
	formerImage = "ghcr.io/bluedynamics/cloud-dialin-gateway:former"
)

// formerSelector is the selector an earlier version gave the WireGuard
// Service.
func formerSelector() map[string]string {
	return map[string]string{"app.kubernetes.io/name": "cloud-dialin-gateway", "app.kubernetes.io/instance": "main"}
}

// stepper runs single reconciles of gateway main in ns and records which
// kinds each of them wrote, in order, how often it read an Endpoints object,
// and what it logged.
type stepper struct {
	ns     string
	r      *controller.GatewayReconciler
	writes []string
	reads  int
	lines  []string
	err    error // what a read of an Endpoints object fails with, if set
}

func isEndpoints(obj client.Object) bool {
	return obj.GetObjectKind().GroupVersionKind() == corev1.SchemeGroupVersion.WithKind("Endpoints")
}

// newStepper creates gateway main in a namespace of the test.
func newStepper(t *testing.T) *stepper {
	t.Helper()
	s := &stepper{ns: newNamespace(t)}
	direct, err := client.NewWithWatch(env.Config, client.Options{Scheme: env.Scheme})
	require.NoError(t, err)
	wrote := func(obj client.Object) { s.writes = append(s.writes, reflect.TypeOf(obj).Elem().Name()) }
	s.r = &controller.GatewayReconciler{
		Client: interceptor.NewClient(direct, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if isEndpoints(obj) {
					return errors.New("the cached client would watch every Endpoints object of the cluster")
				}
				return c.Get(ctx, key, obj, opts...)
			},
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				wrote(obj)
				return c.Create(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				wrote(obj)
				return c.Update(ctx, obj, opts...)
			},
		}),
		Reader: interceptor.NewClient(direct, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if isEndpoints(obj) {
					s.reads++
					if s.err != nil {
						return s.err
					}
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}),
		Scheme: env.Scheme,
		Image:  testImage,
	}
	create(t, newGateway(s.ns, nextNodePort()))
	return s
}

// formerVersion is newStepper with the objects as an earlier version left
// them: the WireGuard Service with a selector and without the label, and a
// DaemonSet with that version's image.
func formerVersion(t *testing.T) *stepper {
	t.Helper()
	s := newStepper(t)
	s.r.Image = formerImage
	_, err := s.reconcile(t)
	require.NoError(t, err)
	svc := s.service(t)
	svc.Spec.Selector = formerSelector()
	svc.Spec.PublishNotReadyAddresses = true
	delete(svc.Labels, skipMirror)
	svc.Annotations = map[string]string{
		"dialin.bluedynamics.eu/applied-labels": "app.kubernetes.io/managed-by,dialin.bluedynamics.eu/gateway",
	}
	require.NoError(t, env.Client.Update(t.Context(), svc))
	s.r.Image = testImage
	return s
}

// reconcile runs one reconcile and forgets what the one before it did.
func (s *stepper) reconcile(t *testing.T) (ctrl.Result, error) {
	t.Helper()
	s.writes, s.reads, s.lines = nil, 0, nil
	ctx := logr.NewContext(t.Context(), funcr.New(func(prefix, args string) {
		s.lines = append(s.lines, prefix+" "+args)
	}, funcr.Options{}))
	return s.r.Reconcile(ctx, ctrl.Request{Namespace: s.ns, Name: "main"})
}

func (s *stepper) service(t *testing.T) *corev1.Service {
	t.Helper()
	var svc corev1.Service
	require.True(t, get(t, s.ns, "main-wireguard", &svc))
	return &svc
}

// labelService gives the Service of the earlier version the label, as the first
// of the two steps does.
func (s *stepper) labelService(t *testing.T) {
	t.Helper()
	svc := s.service(t)
	svc.Labels[skipMirror] = "true"
	require.NoError(t, env.Client.Update(t.Context(), svc))
}

func (s *stepper) daemonSet(t *testing.T) *appsv1.DaemonSet {
	t.Helper()
	var ds appsv1.DaemonSet
	require.True(t, get(t, s.ns, "main-gateway", &ds))
	return &ds
}

// waitingLines returns the log lines that say that the Service keeps its
// selector. The client logs one more at each read of an Endpoints object: the
// API server's warning that the type is deprecated.
func (s *stepper) waitingLines() []string {
	return slices.DeleteFunc(slices.Clone(s.lines), func(l string) bool {
		return !strings.Contains(l, "main-wireguard") || !strings.Contains(l, "keeps its selector")
	})
}

// requireOwnEndpoints requires that the Service's only endpoints are the
// gateway pods' slices, that the control plane mirrors none beside them, and
// that the DaemonSet of this version was written after the Service.
func (s *stepper) requireOwnEndpoints(t *testing.T) {
	t.Helper()
	svc := s.service(t)
	assert.Empty(t, svc.Spec.Selector)
	assert.False(t, svc.Spec.PublishNotReadyAddresses)
	assert.Equal(t, "true", svc.Labels[skipMirror])
	assert.Equal(t, testImage, s.daemonSet(t).Spec.Template.Spec.Containers[0].Image)
	service, daemonSet := slices.Index(s.writes, "Service"), slices.Index(s.writes, "DaemonSet")
	assert.GreaterOrEqual(t, service, 0, "writes %v", s.writes)
	assert.Greater(t, daemonSet, service, "the Service before the DaemonSet: writes %v", s.writes)
	assert.Empty(t, s.waitingLines())
}

// createEndpoints creates the Endpoints object that the control plane keeps
// for the WireGuard Service, with the labels the Service has.
func createEndpoints(t *testing.T, ns string) {
	t.Helper()
	ep := endpoints()
	ep.SetNamespace(ns)
	ep.SetName("main-wireguard")
	ep.SetLabels(map[string]string{
		"dialin.bluedynamics.eu/gateway": "main", "app.kubernetes.io/managed-by": "cloud-dialin",
	})
	create(t, ep)
}

func endpoints() *unstructured.Unstructured {
	ep := &unstructured.Unstructured{}
	ep.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Endpoints"))
	return ep
}

// copyLabels gives the Endpoints object the WireGuard Service's labels, as the
// control plane does while the Service has a selector.
func copyLabels(t *testing.T, ns string) *unstructured.Unstructured {
	t.Helper()
	var svc corev1.Service
	require.True(t, get(t, ns, "main-wireguard", &svc))
	require.NotEmpty(t, svc.Spec.Selector, "the control plane leaves the object of a Service without a selector")
	ep := endpoints()
	require.True(t, get(t, ns, "main-wireguard", ep))
	ep.SetLabels(svc.Labels)
	require.NoError(t, env.Client.Update(t.Context(), ep))
	return ep
}

func TestNewWireGuardServiceHasNoSelector(t *testing.T) {
	s := newStepper(t)
	res, err := s.reconcile(t)
	require.NoError(t, err)
	assert.Zero(t, res)
	s.requireOwnEndpoints(t)
	assert.Zero(t, s.reads, "there is no Endpoints object to wait for")

	// Nor is there one later on.
	res, err = s.reconcile(t)
	require.NoError(t, err)
	assert.Zero(t, res)
	assert.Zero(t, s.reads)
	assert.NotContains(t, s.writes, "Service")
}

// A WireGuard Service with a selector, from an earlier version, loses it only
// once the Endpoints object has the label that keeps the control plane from
// mirroring it (C110). Until then the former version's pods stay its
// endpoints, and no pod of this version, which names itself, is rolled out.
func TestSelectorGoesAfterTheEndpointsObjectHasTheLabel(t *testing.T) {
	s := formerVersion(t)
	createEndpoints(t, s.ns)
	updateGateway(t, s.ns, func(gw *v1alpha1.DialinGateway) {
		gw.Spec.Service.Annotations = map[string]string{"example.com/lb": "1"}
	})
	before, ds := gatewayOf(t, s.ns).Status, s.daemonSet(t)

	res, err := s.reconcile(t)
	require.NoError(t, err)
	assert.Equal(t, time.Second, res.RequeueAfter)
	assert.Equal(t, []string{"Service"}, s.writes)
	waiting := s.service(t)
	assert.Equal(t, "true", waiting.Labels[skipMirror])
	assert.Equal(t, formerSelector(), waiting.Spec.Selector)
	assert.True(t, waiting.Spec.PublishNotReadyAddresses)
	assert.Equal(t, "1", waiting.Annotations["example.com/lb"], "the rest of the Service follows the gateway")
	assert.Equal(t, ds.ResourceVersion, s.daemonSet(t).ResourceVersion)
	assert.Len(t, s.waitingLines(), 1)
	now := gatewayOf(t, s.ns).Status
	for _, typ := range []string{v1alpha1.ConditionReady, v1alpha1.ConditionDegraded} {
		assert.Equal(t, meta.FindStatusCondition(before.Conditions, typ), meta.FindStatusCondition(now.Conditions, typ))
	}
	assert.Equal(t, before.Endpoints, now.Endpoints)

	// The control plane has not copied the label yet.
	res, err = s.reconcile(t)
	require.NoError(t, err)
	assert.Equal(t, time.Second, res.RequeueAfter)
	assert.Empty(t, s.writes)
	assert.Equal(t, waiting.ResourceVersion, s.service(t).ResourceVersion)

	ep := copyLabels(t, s.ns)
	res, err = s.reconcile(t)
	require.NoError(t, err)
	assert.Zero(t, res)
	s.requireOwnEndpoints(t)
	left := endpoints()
	require.True(t, get(t, s.ns, "main-wireguard", left))
	assert.Equal(t, ep.GetResourceVersion(), left.GetResourceVersion(), "the Endpoints object stays as it is")
}

// Without an Endpoints object the Service gets the label first, too: the
// control plane may be writing the object at that moment, and once the selector
// is gone it copies no label to it any more.
func TestServiceGetsTheLabelBeforeItLosesItsSelector(t *testing.T) {
	s := formerVersion(t)
	ds := s.daemonSet(t)

	res, err := s.reconcile(t)
	require.NoError(t, err)
	assert.Equal(t, time.Second, res.RequeueAfter)
	assert.Equal(t, []string{"Service"}, s.writes)
	waiting := s.service(t)
	assert.Equal(t, "true", waiting.Labels[skipMirror])
	assert.Equal(t, formerSelector(), waiting.Spec.Selector)
	assert.True(t, waiting.Spec.PublishNotReadyAddresses)
	assert.Equal(t, ds.ResourceVersion, s.daemonSet(t).ResourceVersion)
	assert.Len(t, s.waitingLines(), 1)
	assert.Zero(t, s.reads, "the object says nothing while the Service has no label to copy")

	res, err = s.reconcile(t)
	require.NoError(t, err)
	assert.Zero(t, res)
	s.requireOwnEndpoints(t)
	assert.Equal(t, 1, s.reads)
}

func TestSelectorGoesAtOnceWithTheLabelAndNoEndpointsObject(t *testing.T) {
	s := formerVersion(t)
	s.labelService(t)

	res, err := s.reconcile(t)
	require.NoError(t, err)
	assert.Zero(t, res)
	s.requireOwnEndpoints(t)
}

// An Endpoints object that cannot be read may lack the label.
func TestSelectorStaysWhenTheEndpointsObjectCannotBeRead(t *testing.T) {
	s := formerVersion(t)
	s.labelService(t)
	svc, ds := s.service(t), s.daemonSet(t)
	s.err = errors.New("the API refuses the read")

	_, err := s.reconcile(t)
	require.ErrorIs(t, err, s.err)
	assert.Empty(t, s.writes)
	assert.Equal(t, svc.ResourceVersion, s.service(t).ResourceVersion)
	assert.Equal(t, ds.ResourceVersion, s.daemonSet(t).ResourceVersion)
}

// A running controller comes back by itself: nothing tells it that the
// Endpoints object got the label, as it does not watch it.
func TestControllerWaitsForTheLabel(t *testing.T) {
	ns := newNamespace(t)
	svc := &corev1.Service{
		Namespace: ns, Name: "main-wireguard",
		Spec: corev1.ServiceSpec{
			Selector: formerSelector(), PublishNotReadyAddresses: true,
			Ports: []corev1.ServicePort{{Name: "wireguard", Protocol: corev1.ProtocolUDP, Port: 51820}},
		},
	}
	create(t, svc)
	createEndpoints(t, ns)
	startGateways(t, ns)
	create(t, newGateway(ns, nextNodePort()))

	service := func(c assert.TestingT) *corev1.Service {
		var svc corev1.Service
		get(c, ns, "main-wireguard", &svc)
		return &svc
	}
	eventually(t, func(c *assert.CollectT) { assert.Equal(c, "true", service(c).Labels[skipMirror]) })
	require.Never(t, func() bool {
		return len(service(t).Spec.Selector) == 0 || exists(ns, "main-gateway", &appsv1.DaemonSet{})
	}, 2500*time.Millisecond, 50*time.Millisecond)

	copyLabels(t, ns)
	eventually(t, func(c *assert.CollectT) {
		assert.Empty(c, service(c).Spec.Selector)
		assert.True(c, get(c, ns, "main-gateway", &appsv1.DaemonSet{}))
	})
}
