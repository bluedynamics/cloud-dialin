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
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// TestZoneOutageKeepsRedundantSites freezes zone-b, worker-3 and worker-4,
// with docker pause under a steady stream of calls to acme. Zone-b, because
// the caller pod runs on worker-2 in zone-a (C73). Acme, with a peer in each
// zone, must answer through remote A within 20 s of the pause, and the
// controller must report within 30 s that acme stays ready without its zone
// redundancy, that site other, whose only peer dials worker-4, has no
// gateway server left, and that the gateway is degraded. After the outage
// both sites and the gateway must recover within 60 s.
func TestZoneOutageKeepsRedundantSites(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	h.waitSiteSlices(t)
	// The status follows the address state, which lags behind the slices; the
	// outage's checks below must see the status change, not its start.
	healthy := append(h.healthyChecks(),
		siteCondition(otherSiteName, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable))
	if _, err := h.waitStatus(ctx, time.Now(), 60*time.Second, healthy...); err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("before the zone outage: %v", err)
	}
	stop := h.startCallsTo(t, siteURL)

	zoneB := []string{h.worker3, h.worker4}
	// failPaused unpauses zone-b before the diagnostics, which read its pods'
	// logs and status.
	failPaused := func(format string, args ...any) {
		t.Helper()
		for _, node := range zoneB {
			if err := unpauseNode(context.Background(), node); err != nil {
				t.Logf("%v", err)
			}
		}
		h.dumpDiagnostics(t)
		t.Fatalf(format, args...)
	}
	pausedAt := h.pauseNodes(t, zoneB...)
	outageChecks := []statusCheck{
		peerState(siteName, h.remoteB.address, v1alpha1.PeerServerDown),
		siteCondition(siteName, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable),
		siteCondition(siteName, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonPeerMissing),
		siteCondition(siteName, v1alpha1.ConditionZoneRedundant, metav1.ConditionFalse, v1alpha1.ReasonSingleZone),
		peerState(otherSiteName, h.remoteC.address, v1alpha1.PeerServerDown),
		siteCondition(otherSiteName, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGatewayUnavailable),
		gatewayCondition(v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonMemberDown),
	}
	outageStatus := h.startStatusWait(ctx, pausedAt, 30*time.Second, outageChecks...)
	// Acme answers through remote A within 20 s of the pause: 15 s for the
	// other pods to find worker-3's member dead and delete its slice, and 5 s
	// for the caller's node to drop worker-3's pod from the Service's backends
	// (C73). The calls settle only after the deletion: before it, calls that
	// happen to reach remote A three times in a row prove nothing, and a later
	// call still reaches the paused pod.
	gone, name, err := h.waitSlice(ctx, h.worker3, 250*time.Millisecond, time.Until(pausedAt.Add(15*time.Second)),
		"deleted", sliceAbsent)
	if err != nil {
		failPaused("zone outage: %v", err)
	}
	t.Logf("zone outage: slice %s deleted %.1fs after the pause", name, gone.Sub(pausedAt).Seconds())
	const settleCalls, settleLimit = 3, 5 * time.Second
	settled, misses, err := h.callsSettle(ctx, siteURL, h.remoteA.body, settleCalls, gone.Add(settleLimit))
	if err != nil {
		h.logCallerBackends(ctx, t)
		failPaused("zone outage: acme does not answer through remote A within %s of the slice deletion: %v",
			settleLimit, err)
	}
	t.Logf("zone outage: the calls settled %.1fs after the pause, %.1fs after the slice deletion: "+
		"%d calls in a row reached remote A after %d that did not",
		settled.Sub(pausedAt).Seconds(), settled.Sub(gone).Seconds(), settleCalls, len(misses))
	if len(misses) > 0 {
		t.Logf("zone outage: the calls that did not reach remote A: %s", strings.Join(misses, "; "))
	}
	for i := 1; i <= 20; i++ {
		body, err := h.call(ctx, siteURL)
		if err != nil || body != h.remoteA.body {
			h.logCallerBackends(ctx, t)
			failPaused("call %d of 20 during the zone outage: body %q, error %v; want %q", i, body, err, h.remoteA.body)
		}
	}
	t.Logf("zone outage: 20 calls reached remote A, %.1fs after the pause", time.Since(pausedAt).Seconds())
	first, err := outageStatus()
	logStatusTimes(t, "zone outage", pausedAt, outageChecks, first)
	if err != nil {
		failPaused("zone outage: %v", err)
	}

	sleep(t, time.Until(pausedAt.Add(25*time.Second)))
	for _, node := range zoneB {
		if err := unpauseNode(ctx, node); err != nil {
			t.Fatal(err)
		}
	}
	unpausedAt := time.Now()
	t.Logf("zone outage: %s unpaused after %.1fs", strings.Join(zoneB, " and "), unpausedAt.Sub(pausedAt).Seconds())
	recoveryChecks := []statusCheck{
		peerState(siteName, h.remoteB.address, v1alpha1.PeerConnected),
		peerState(otherSiteName, h.remoteC.address, v1alpha1.PeerConnected),
		siteCondition(siteName, v1alpha1.ConditionZoneRedundant, metav1.ConditionTrue, v1alpha1.ReasonMultipleZones),
		siteCondition(otherSiteName, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable),
		gatewayCondition(v1alpha1.ConditionDegraded, metav1.ConditionFalse, ""),
	}
	first, err = h.waitStatus(ctx, unpausedAt, 60*time.Second, recoveryChecks...)
	logStatusTimes(t, "after the zone outage", unpausedAt, recoveryChecks, first)
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("after the zone outage: %v", err)
	}

	// stop logs the calls in order. Their failures are not asserted: the
	// settle above is the bound.
	stop()
}
