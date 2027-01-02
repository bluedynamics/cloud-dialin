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
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/bluedynamics/cloud-dialin/internal/controller"
	"github.com/bluedynamics/cloud-dialin/internal/envtestutil"
)

// testImage is the gateway image the tests' reconcilers render.
const testImage = "ghcr.io/bluedynamics/cloud-dialin-gateway:dev"

var env *envtestutil.Env

// TestMain starts the API server with the CRDs and without webhooks, so the
// tests can create objects the webhooks would refuse. Envtest runs no
// kube-controller-manager: nothing collects garbage, and no DaemonSet gets
// pods.
func TestMain(m *testing.M) {
	ctrl.SetLogger(zap.New(zap.WriteTo(io.Discard)))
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

// setup creates a namespace for one test and runs a GatewayReconciler for
// it; see newNamespace and startManager.
func setup(t *testing.T) string {
	t.Helper()
	ns := newNamespace(t)
	startGateways(t, ns)
	return ns
}

// startGateways runs a GatewayReconciler for ns; see startManager.
func startGateways(t *testing.T, ns string) {
	t.Helper()
	startManager(t, ns, func(mgr ctrl.Manager) error {
		return (&controller.GatewayReconciler{
			Client: mgr.GetClient(),
			Reader: mgr.GetAPIReader(),
			Scheme: mgr.GetScheme(),
			Image:  testImage,
		}).SetupWithManager(mgr)
	})
}

// newNamespace creates a namespace for one test. When the test ends, every
// Service of the namespace is deleted, which frees its node port.
func newNamespace(t *testing.T) string {
	t.Helper()
	ns := &corev1.Namespace{GenerateName: "gw-"}
	require.NoError(t, env.Client.Create(t.Context(), ns))
	t.Cleanup(func() { deleteServices(t, ns.Name) })
	return ns.Name
}

// startManager runs a manager of the test's own, whose cache sees namespace
// ns and the Nodes, with the reconcilers add registers. It returns a func
// that stops the manager; it stops at the latest when the test ends, before
// newNamespace's cleanup.
func startManager(t *testing.T, ns string, add func(ctrl.Manager) error) (stop func()) {
	t.Helper()
	mgr, err := ctrl.NewManager(env.Config, ctrl.Options{
		Scheme:     env.Scheme,
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Cache:      cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
		Controller: config.Controller{SkipNameValidation: new(true)},
	})
	require.NoError(t, err)
	require.NoError(t, add(mgr))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		assert.NoError(t, <-done, "stop manager")
	})
	t.Cleanup(stop)
	return stop
}

// deleteServices deletes the Services of namespace ns. Envtest has no
// garbage collector, and a node port stays taken while its Service exists.
func deleteServices(t *testing.T, ns string) {
	t.Helper()
	var list corev1.ServiceList
	require.NoError(t, env.Client.List(context.Background(), &list, client.InNamespace(ns)))
	for i := range list.Items {
		assert.NoError(t, client.IgnoreNotFound(env.Client.Delete(context.Background(), &list.Items[i])))
	}
}

// nextNodePort hands out node ports from the bottom of the default range,
// the band the API server keeps for ports given explicitly, so they meet
// no port it allocates by itself.
var lastNodePort atomic.Int32

func init() { lastNodePort.Store(29999) }

func nextNodePort() int32 { return lastNodePort.Add(1) }

// eventually waits up to 10 s for f to pass.
func eventually(t *testing.T, f func(c *assert.CollectT)) {
	t.Helper()
	eventuallyWithin(t, 10*time.Second, f)
}

func eventuallyWithin(t *testing.T, d time.Duration, f func(c *assert.CollectT)) {
	t.Helper()
	require.EventuallyWithT(t, f, d, 50*time.Millisecond)
}
