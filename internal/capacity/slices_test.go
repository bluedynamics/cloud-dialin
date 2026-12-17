//go:build capacity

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

package capacity_test

import (
	"context"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
)

// The gateway's client limits (apiQPS and apiBurst in cmd/gateway) and the
// thresholds of the slice check (Review Focus 4).
const (
	gatewayQPS     = 50
	gatewayBurst   = 100
	firstSyncLimit = 15 * time.Second
	deleteLimit    = 3 * time.Second
	sliceNamespace = "dialin-system"
	firstGatewayPt = 20000
)

// TestSliceCallsAtTheTarget writes and deletes the slices of a pod at the
// capacity target against envtest's API server, through a client with the
// gateway's limits, and logs the three times.
func TestSliceCallsAtTheTarget(t *testing.T) {
	env := &envtest.Environment{}
	cfg, err := env.Start()
	require.NoError(t, err, "start envtest's API server; make test-capacity sets KUBEBUILDER_ASSETS")
	t.Cleanup(func() { assert.NoError(t, env.Stop()) })
	cfg.QPS, cfg.Burst = gatewayQPS, gatewayBurst
	client, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)
	ctx := t.Context()
	_, err = client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{Name: sliceNamespace}, metav1.CreateOptions{})
	require.NoError(t, err)
	desired := targetSlices()

	own := sliceOptions(t, client, "worker-1", "gw-a")
	w := epslices.NewWriter(own)
	start := time.Now()
	require.NoError(t, w.Sync(ctx, desired))
	took := time.Since(start)
	t.Logf("the first Writer.Sync of %d sites: %v (limit %v)", len(desired), took, firstSyncLimit)
	assert.LessOrEqual(t, took, firstSyncLimit)
	require.Equal(t, siteCount, countSlices(ctx, t, client, "gw-a"))

	start = time.Now()
	require.NoError(t, w.DeleteAll(ctx))
	took = time.Since(start)
	t.Logf("Writer.DeleteAll of %d slices: %v (limit %v)", siteCount, took, deleteLimit)
	assert.LessOrEqual(t, took, deleteLimit)
	assert.Zero(t, countSlices(ctx, t, client, "gw-a"))

	require.NoError(t, epslices.NewWriter(sliceOptions(t, client, "worker-2", "gw-b")).Sync(ctx, desired))
	require.Equal(t, siteCount, countSlices(ctx, t, client, "gw-b"))
	start = time.Now()
	require.NoError(t, epslices.DeletePod(ctx, own, "gw-b"))
	took = time.Since(start)
	t.Logf("epslices.DeletePod of another pod's %d slices: %v (limit %v)", siteCount, took, deleteLimit)
	assert.LessOrEqual(t, took, deleteLimit)
	assert.Zero(t, countSlices(ctx, t, client, "gw-b"))
}

// targetSlices returns one ready slice per site of the capacity target, with
// the sites' three ports on gateway ports the API server accepts.
func targetSlices() []epslices.Desired {
	out := make([]epslices.Desired, 0, siteCount)
	for i := range siteCount {
		ports := make([]sites.Port, len(sitePorts))
		for j, p := range sitePorts {
			p.GatewayPort = uint16(firstGatewayPt + i*len(sitePorts) + j)
			ports[j] = p
		}
		out = append(out, epslices.Desired{Site: siteName(i), ServiceName: siteName(i), Ports: ports, Ready: true})
	}
	return out
}

// sliceOptions returns the slice options of the pod named pod on node.
func sliceOptions(t *testing.T, client kubernetes.Interface, node, pod string) epslices.Options {
	return epslices.Options{
		Client: client, Namespace: sliceNamespace, Gateway: "main", Node: node, Identity: pod, Zone: "zone-a",
		PodIP:  netip.MustParseAddr("10.244.1.7"),
		Logger: slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
}

// countSlices returns the number of slices labelled with pod.
func countSlices(ctx context.Context, t *testing.T, client kubernetes.Interface, pod string) int {
	t.Helper()
	list, err := client.DiscoveryV1().EndpointSlices(sliceNamespace).List(ctx,
		metav1.ListOptions{LabelSelector: epslices.LabelPod + "=" + pod})
	require.NoError(t, err)
	return len(list.Items)
}
