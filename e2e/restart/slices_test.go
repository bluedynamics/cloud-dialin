//go:build restart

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

package restart

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/bluedynamics/cloud-dialin/internal/epslices"
)

const (
	// copySliceName names the slice TestTwoSlicesForOnePod adds.
	copySliceName = siteName + ".e2e-copy"
	// copyManagedBy keeps the pods and the controller from deleting the copy:
	// they select slices by the value epslices.ManagedBy.
	copyManagedBy = "e2e.dialin.bluedynamics.eu"
	managedByKey  = "endpointslice.kubernetes.io/managed-by"
)

// withAddress returns the slices of list with address among their endpoints.
func withAddress(list []discoveryv1.EndpointSlice, address string) []string {
	var names []string
	for _, s := range list {
		for _, ep := range s.Endpoints {
			if slices.Contains(ep.Addresses, address) {
				names = append(names, s.Name)
				break
			}
		}
	}
	return names
}

// share returns the part of the successful calls that bodies counts for body.
func share(bodies map[string]int, body string) float64 {
	total := 0
	for _, n := range bodies {
		total += n
	}
	if total == 0 {
		return 0
	}
	return float64(bodies[body]) / float64(total)
}

// worker1Slice returns worker-1's slice of acme.
func (h *harness) worker1Slice(ctx context.Context) (*discoveryv1.EndpointSlice, error) {
	return h.worker1SliceOf(ctx, siteName)
}

// worker1SliceOf returns the one slice of service for worker-1 that the labels
// find.
func (h *harness) worker1SliceOf(ctx context.Context, service string) (*discoveryv1.EndpointSlice, error) {
	list, err := h.cs.DiscoveryV1().EndpointSlices(namespace).List(ctx,
		metav1.ListOptions{LabelSelector: sliceSelector(service, h.worker1)})
	if err != nil {
		return nil, err
	}
	if len(list.Items) != 1 {
		return nil, fmt.Errorf("%d slices of %s for %s, want 1", len(list.Items), service, h.worker1)
	}
	return &list.Items[0], nil
}

// sliceVersion names the object s and its version: two equal ones mean that
// nobody wrote the slice in between, nor deleted and created it.
func sliceVersion(s *discoveryv1.EndpointSlice) string {
	return fmt.Sprintf("%s, UID %s, resource version %s", s.Name, s.UID, s.ResourceVersion)
}

// waitRestartReady waits up to 60 s until the gateway container of pod has
// restarted since pod was read and is ready.
func (h *harness) waitRestartReady(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	const timeout = 60 * time.Second
	was := gatewayContainer(pod).RestartCount
	var last corev1.ContainerStatus
	err := wait.PollUntilContextTimeout(t.Context(), 500*time.Millisecond, timeout, true,
		func(ctx context.Context) (bool, error) {
			p, err := h.cs.CoreV1().Pods(namespace).Get(ctx, pod.Name, metav1.GetOptions{})
			if err != nil {
				return false, nil
			}
			last = gatewayContainer(p)
			return last.RestartCount > was && last.Ready, nil
		})
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("the gateway container of pod %s, which had restarted %d times, is not ready again within %s: %v (last %+v)",
			pod.Name, was, timeout, err, last)
	}
}

// TestContainerRestartInPlace kills worker-1's gateway container, so that the
// kubelet starts it again in the same pod (C46). The calls through acme's
// Service run every 100 ms. Polled every 100 ms, acme never has two slices
// with the pod's IP. Within 60 s of the kill, worker-1's slice has a new name
// and the new start's identity (the member Lease's holder), is ready, and the
// old name is gone; a call reaches remote A again. The failed calls and their
// time span are logged, not bounded: nothing drains a killed container, and
// milestone 1's restart bounds stay with TestRestartRecovery.
//
// worker-1's slice of the WireGuard Service is the same object in the same
// version when the new start is ready: the pod keeps its address, and a slice
// that goes and comes back could cost the remotes' flows in between (C111).
func TestContainerRestartInPlace(t *testing.T) {
	h := setup(t)
	defer h.dumpIfFailed(t)
	h.waitSiteSlices(t)
	pod := h.gatewayPodOn(t, h.worker1)
	before, err := h.worker1Slice(t.Context())
	require.NoError(t, err)
	oldHolder, err := h.memberHolder(t.Context(), h.worker1)
	require.NoError(t, err)
	require.Equal(t, epslices.LabelValue(oldHolder), before.Labels[epslices.LabelPod],
		"the slice carries the identity of the start that holds the Lease")
	wireGuardService := epslices.GatewayServiceName(h.gateway)
	tunnels, err := h.worker1SliceOf(t.Context(), wireGuardService)
	require.NoError(t, err)
	t.Logf("before the kill: slice %s of identity %s, pod %s at %s", before.Name, oldHolder, pod.Name, pod.Status.PodIP)
	t.Logf("before the kill: slice of %s: %s", wireGuardService, sliceVersion(tunnels))
	// A new peer is saved at the next 5 s check, and a kill skips the save at shutdown: wait until remote A is listed.
	p := h.waitHandshakeYoungerThan(t, 10*time.Second, 130*time.Second)
	h.waitAddressStateListsPeer(t, p)
	t.Logf("before the kill: remote A listed in the address state with handshake %s", clock(p.LastHandshake))

	stop := h.startCalls(t)
	killedAt := time.Now()
	h.killGatewayContainer(t, h.worker1)

	const deadline = 60 * time.Second
	var (
		renamed       time.Time
		after         *discoveryv1.EndpointSlice
		newHolder     string
		twoSlicesSeen []string
		last          string
	)
	// After the rename the poll goes on for 5 s, to see a second slice late.
	for time.Since(killedAt) < deadline && (renamed.IsZero() || time.Since(renamed) < 5*time.Second) {
		time.Sleep(100 * time.Millisecond)
		list, err := h.siteSlices(t.Context(), siteName)
		if err != nil {
			continue
		}
		if names := withAddress(list, pod.Status.PodIP); len(names) > 1 {
			twoSlicesSeen = names
			break
		}
		if !renamed.IsZero() {
			continue
		}
		holder, err := h.memberHolder(t.Context(), h.worker1)
		if err != nil || holder == oldHolder {
			continue
		}
		for i := range list {
			s := &list[i]
			last = fmt.Sprintf("%s (identity %s, ready %v)", s.Name, s.Labels[epslices.LabelPod], sliceReady(s))
			if s.Labels[epslices.LabelNode] == epslices.LabelValue(h.worker1) && s.Name != before.Name &&
				s.Labels[epslices.LabelPod] == epslices.LabelValue(holder) && sliceReady(s) {
				if slices.ContainsFunc(list, func(o discoveryv1.EndpointSlice) bool { return o.Name == before.Name }) {
					continue
				}
				renamed, after, newHolder = time.Now(), s, holder
			}
		}
	}
	require.Empty(t, twoSlicesSeen, "acme had two slices with the pod's IP %s", pod.Status.PodIP)
	if renamed.IsZero() {
		h.dumpDiagnostics(t)
		t.Fatalf("worker-1's slice did not get a new name, the new identity and ready within %s of the kill "+
			"(old %s, last seen %s)", deadline, before.Name, last)
	}
	t.Logf("after the kill: slice %s of identity %s, ready, %.1fs after the kill; old slice %s gone",
		after.Name, newHolder, renamed.Sub(killedAt).Seconds(), before.Name)

	answered := h.waitAnswer(t, siteURL, h.remoteA.body, max(time.Second, time.Until(killedAt.Add(deadline))))
	t.Logf("after the kill: a call reached remote A %.1fs after the kill", answered.Sub(killedAt).Seconds())
	ok, failed, bodies := stop()
	t.Logf("the kill: %d of %d calls through %s failed (logged, not bounded); successes per body %v",
		failed, ok+failed, siteName, bodies)
	require.Positive(t, bodies[h.remoteA.body], "no call reached remote A")

	h.waitRestartReady(t, pod)
	kept, err := h.worker1SliceOf(t.Context(), wireGuardService)
	require.NoError(t, err)
	t.Logf("the new start is ready %.1fs after the kill: slice of %s: %s", time.Since(killedAt).Seconds(),
		wireGuardService, sliceVersion(kept))
	require.Equal(t, sliceVersion(tunnels), sliceVersion(kept), "the restart in place wrote worker-1's slice of %s",
		wireGuardService)
}

// TestTwoSlicesForOnePod documents how each datapath treats two slices that
// name one pod. The code never leaves two slices of a site for one pod (a
// start deletes its node's site slices before it writes, C46, and
// TestContainerRestartInPlace pins that no poll sees two), nor two of the
// WireGuard Service (each start takes the node's one slice over in place), so
// this test only records the datapath's behaviour; on Cilium a duplicate that
// goes away takes the pod out of the Service. It adds a copy of worker-1's
// slice of acme, named "acme.e2e-copy", that neither the pods nor the
// controller own, so that two slices name one pod (C46). For 20 s of calls
// every 100 ms none fails; remote A's share is logged against its share in the
// 20 s before the copy (a datapath that does not merge the two slices gives
// worker-1's pod double weight). With the copy deleted, every call of 10 s
// succeeds. With kube-proxy remote A keeps at least 20% of the calls; on
// Cilium its share is only logged, because Cilium drops the endpoint with the
// copy. Cilium tracks that as a bug,
// https://github.com/cilium/cilium/issues/49077; once it is fixed, the bound
// can hold on Cilium as well.
func TestTwoSlicesForOnePod(t *testing.T) {
	h := setup(t)
	defer h.dumpIfFailed(t)
	h.waitSiteSlices(t)
	// Both remotes answer through the tunnels before any share is measured.
	h.waitAnswer(t, siteURL, h.remoteA.body, 60*time.Second)
	h.waitAnswer(t, siteURL, h.remoteB.body, 60*time.Second)

	calls := func(d time.Duration) (ok, failed int, bodies map[string]int) {
		stop := h.startCalls(t)
		sleep(t, d)
		return stop()
	}
	ok, failed, bodies := calls(20 * time.Second)
	require.Zero(t, failed, "%d of %d calls failed before the copy", failed, ok+failed)
	shareBefore := share(bodies, h.remoteA.body)

	orig, err := h.worker1Slice(t.Context())
	require.NoError(t, err)
	cp := orig.DeepCopy()
	cp.ObjectMeta = metav1.ObjectMeta{
		Name:   copySliceName,
		Labels: map[string]string{discoveryv1.LabelServiceName: siteName, managedByKey: copyManagedBy},
	}
	_, err = h.cs.DiscoveryV1().EndpointSlices(namespace).Create(t.Context(), cp, metav1.CreateOptions{})
	require.NoError(t, err)
	deleteCopy := func(ctx context.Context) error {
		err := h.cs.DiscoveryV1().EndpointSlices(namespace).Delete(ctx, copySliceName, metav1.DeleteOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	// Registered before the delete below, so it runs after it (cleanups run
	// last in, first out). On Cilium, deleting the copy leaves worker-1's
	// backend dropped until that node's remaining EndpointSlice changes
	// again; touching the original makes it change, so that no later test
	// depends on the order of the files. On kindnet this changes nothing.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		remaining, err := h.worker1Slice(ctx)
		if err != nil {
			t.Logf("touch worker-1's slice: %v", err)
			return
		}
		patch := fmt.Sprintf(`{"metadata":{"annotations":{"dialin.bluedynamics.eu/e2e-touched":%q}}}`,
			time.Now().Format(time.RFC3339Nano))
		_, err = h.cs.DiscoveryV1().EndpointSlices(namespace).Patch(ctx, remaining.Name,
			types.MergePatchType, []byte(patch), metav1.PatchOptions{})
		if err != nil {
			t.Logf("touch worker-1's slice: %v", err)
		}
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := deleteCopy(ctx); err != nil {
			t.Logf("delete the copy slice: %v", err)
		}
	})
	list, err := h.siteSlices(t.Context(), siteName)
	require.NoError(t, err)
	ip := orig.Endpoints[0].Addresses[0]
	t.Logf("copy: slices %v name worker-1's pod at %s (original %s)", withAddress(list, ip), ip, orig.Name)
	require.Len(t, withAddress(list, ip), 2)

	ok, failed, bodies = calls(20 * time.Second)
	require.Zero(t, failed, "%d of %d calls failed with two slices for one pod", failed, ok+failed)
	shareWith := share(bodies, h.remoteA.body)

	require.NoError(t, deleteCopy(t.Context()))
	// The original must still be there: the pods do not own the copy and the
	// copy's deletion is no reason to touch it.
	still, err := h.worker1Slice(t.Context())
	require.NoError(t, err)
	require.Equal(t, orig.Name, still.Name)
	ok, failed, bodies = calls(10 * time.Second)
	require.Zero(t, failed, "%d of %d calls failed after the copy was deleted", failed, ok+failed)
	shareAfter := share(bodies, h.remoteA.body)
	t.Logf("remote A's share of the calls: %.0f%% before the copy, %.0f%% with it, %.0f%% after it was deleted",
		100*shareBefore, 100*shareWith, 100*shareAfter)
	if h.cilium {
		h.logCallerBackends(t.Context(), t)
		t.Logf("known behaviour on Cilium (cilium/cilium#49077): deleting one of two EndpointSlices that name "+
			"the same pod IP drops that backend until the remaining slice changes; remote A got %d of %d calls",
			bodies[h.remoteA.body], ok)
		return
	}
	// kube-proxy keeps the endpoint: the remaining slice still names it.
	require.GreaterOrEqual(t, shareAfter, 0.2, "remote A's share after the copy was deleted: %v", bodies)
}
