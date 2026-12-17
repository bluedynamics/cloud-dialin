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
	"encoding/base64"
	"math/rand/v2"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/envtestutil"
	"github.com/bluedynamics/cloud-dialin/internal/source"
)

// The bounds of the site-update measurement (C43): about 8 status patches
// per second follow from lastHandshake changing at each rekey, and one
// Translate of the 500 sites took 26 ms and 7.3 MB, so the limits are about
// 4 and 2 times that, room for a shared CI runner.
const (
	patchesPerSecond = 8
	patchCount       = 30 * patchesPerSecond
	translateLimit   = 100 * time.Millisecond
	translateBytes   = 16 << 20
	servedLimit      = 2 * time.Second
	sourceNamespace  = "dialin-system"
)

// TestSiteUpdatesAtTheTarget measures what the served-change filter saves at
// the capacity target: one Translate of 500 sites, then 30 s of status-only
// patches at 8 per second, which must not reach Changed, then one served
// change of each kind, which must.
func TestSiteUpdatesAtTheTarget(t *testing.T) {
	env, err := envtestutil.Start(envtestutil.Options{})
	require.NoError(t, err, "start envtest's API server; make test-capacity sets KUBEBUILDER_ASSETS")
	t.Cleanup(func() { assert.NoError(t, env.Stop()) })
	// The default client limits (5 per second) would stretch the setup of
	// 1,000 writes and the pacing of 8 patches per second; a negative QPS
	// switches the limiter off on this copy.
	cfg := rest.CopyConfig(env.Config)
	cfg.QPS, cfg.Burst = -1, 0
	c, err := client.New(cfg, client.Options{Scheme: env.Scheme})
	require.NoError(t, err)
	ctx := t.Context()

	require.NoError(t, c.Create(ctx, &corev1.Namespace{Name: sourceNamespace}))
	gw := &v1alpha1.DialinGateway{
		Namespace: sourceNamespace, Name: "main",
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:  map[string]string{"dialin": "true"},
			TunnelAddress: tunnel.String(),
		},
	}
	require.NoError(t, c.Create(ctx, gw))
	created := make([]*v1alpha1.DialinSite, siteCount)
	for i := range created {
		created[i] = createTargetSite(ctx, t, c, i)
	}

	src, err := source.New(source.Options{Config: cfg, Namespace: sourceNamespace, Gateway: "main", Node: node})
	require.NoError(t, err)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	started := make(chan error, 1)
	go func() { started <- src.Start(runCtx) }()
	select {
	case err := <-started:
		require.NoError(t, err)
	case <-time.After(firstSyncLimit):
		t.Fatalf("the source did not sync within %v", firstSyncLimit)
	}
	changed := src.Changed()
	// A skipped site would make the measurement wrong.
	require.Len(t, src.Sites().Sites, siteCount, "every site is served after the first sync")

	// 1. One Translate of the 500 sites.
	var list v1alpha1.DialinSiteList
	require.NoError(t, c.List(ctx, &list, client.InNamespace(sourceNamespace)))
	require.Len(t, list.Items, siteCount)
	var served int
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			cfg, _ := source.Translate(gw, list.Items)
			served = len(cfg.Sites)
		}
	})
	require.Equal(t, siteCount, served)
	perOp, bytesPerOp := time.Duration(result.NsPerOp()), result.AllocedBytesPerOp()
	t.Logf("source.Translate of %d sites: %v and %d B per op (limits %v and %d B)",
		siteCount, perOp, bytesPerOp, translateLimit, int64(translateBytes))
	t.Logf("what the filter saves at %d patches per second: %v of CPU and %d B of garbage per second per pod",
		patchesPerSecond, patchesPerSecond*perOp, patchesPerSecond*bytesPerOp)
	assert.Less(t, perOp, translateLimit)
	assert.Less(t, bytesPerOp, int64(translateBytes))

	// 2. 30 s of status-only patches over random sites.
	drain(changed)
	ticker := time.NewTicker(time.Second / patchesPerSecond)
	defer ticker.Stop()
	start := time.Now()
	for i := range patchCount {
		<-ticker.C
		site := created[rand.IntN(siteCount)]
		patchStatus(ctx, t, c, site, func(s *v1alpha1.DialinSite) {
			handshake := metav1.NewTime(time.Now().Truncate(time.Second).Add(time.Duration(i) * time.Second))
			s.Status.Peers = []v1alpha1.SitePeerStatus{{
				PublicKey: s.Spec.Peers[0].PublicKey, Address: s.Spec.Peers[0].Address,
				State: v1alpha1.PeerConnected, LastHandshake: &handshake,
			}}
			s.Status.ReadyPeers = int32(i % 2)
		})
	}
	// An informer delivers an event a moment after its write.
	require.Never(t, func() bool { return received(changed) }, time.Second, 20*time.Millisecond,
		"a status-only patch reached Changed")
	t.Logf("%d status-only patches in %v: 0 notifications", patchCount, time.Since(start).Round(time.Second))

	// 3. The served changes reach Changed (the positive control).
	for n, step := range []struct {
		name   string
		change func(ctx context.Context, t *testing.T, site *v1alpha1.DialinSite)
	}{
		{"a spec change", func(ctx context.Context, t *testing.T, site *v1alpha1.DialinSite) {
			patch := client.MergeFrom(site.DeepCopy())
			site.Spec.Ports[0].TargetPort = 9090
			require.NoError(t, c.Patch(ctx, site, patch))
		}},
		{"Accepted True to False", func(ctx context.Context, t *testing.T, site *v1alpha1.DialinSite) {
			patchStatus(ctx, t, c, site, func(s *v1alpha1.DialinSite) {
				meta.SetStatusCondition(&s.Status.Conditions, metav1.Condition{
					Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonConflict,
				})
			})
		}},
		{"a gateway port change", func(ctx context.Context, t *testing.T, site *v1alpha1.DialinSite) {
			patchStatus(ctx, t, c, site, func(s *v1alpha1.DialinSite) { s.Status.Ports[0].GatewayPort = 30000 })
		}},
	} {
		drain(changed)
		site := created[n] // a site of its own, so each step starts from the stored state
		begin := time.Now()
		step.change(ctx, t, site)
		require.Eventually(t, func() bool { return received(changed) }, servedLimit, 10*time.Millisecond,
			"%s did not reach Changed within %v", step.name, servedLimit)
		t.Logf("%s reached Changed after %v (limit %v)", step.name, time.Since(begin).Round(time.Millisecond), servedLimit)
	}
}

// createTargetSite creates site number i with its three peers and ports,
// accepted, with the status the controller would have written.
func createTargetSite(ctx context.Context, t *testing.T, c client.Client, i int) *v1alpha1.DialinSite {
	t.Helper()
	site := &v1alpha1.DialinSite{
		Namespace: sourceNamespace, Name: siteName(i),
		Spec: v1alpha1.DialinSiteSpec{GatewayRef: v1alpha1.GatewayReference{Name: "main"}},
	}
	for j := range peersPerSite {
		n := i*peersPerSite + j
		site.Spec.Peers = append(site.Spec.Peers, v1alpha1.SitePeer{PublicKey: targetPeerKey(n), Address: targetPeerAddress(n)})
	}
	for j, p := range sitePorts {
		site.Spec.Ports = append(site.Spec.Ports, v1alpha1.SitePort{Name: p.Name, Port: int32(80 + j), TargetPort: int32(p.TargetPort)})
	}
	require.NoError(t, c.Create(ctx, site))
	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonAccepted,
		ObservedGeneration: site.Generation,
	})
	site.Status.ServiceName = site.Name
	for j, p := range sitePorts {
		site.Status.Ports = append(site.Status.Ports,
			v1alpha1.SitePortStatus{Name: p.Name, GatewayPort: int32(firstGatewayPt + i*len(sitePorts) + j)})
	}
	require.NoError(t, c.Status().Update(ctx, site))
	return site
}

// patchStatus applies change to site and sends the difference as a merge
// patch of the status, which does not conflict with the other patches.
func patchStatus(ctx context.Context, t *testing.T, c client.Client, site *v1alpha1.DialinSite, change func(*v1alpha1.DialinSite)) {
	t.Helper()
	patch := client.MergeFrom(site.DeepCopy())
	change(site)
	require.NoError(t, c.Status().Patch(ctx, site, patch))
}

// targetPeerKey is the public key of peer n; the keys differ in their first
// two bytes.
func targetPeerKey(n int) string {
	key := make([]byte, 32)
	key[0], key[1] = byte(n>>8), byte(n)
	key[2] = 1
	return base64.StdEncoding.EncodeToString(key)
}

// targetPeerAddress is the tunnel address of peer n, from 10.33.0.2 on; the
// 1,500 peers fit the /21.
func targetPeerAddress(n int) string {
	base := tunnel.Masked().Addr().As4()
	host := n + 2
	base[2] += byte(host >> 8)
	base[3] = byte(host)
	return netip.AddrFrom4(base).String()
}

// received takes a value from ch if there is one.
func received(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// drain takes the values off ch.
func drain(ch <-chan struct{}) {
	for received(ch) {
	}
}
