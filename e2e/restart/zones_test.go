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
	failPaused := h.failPaused(t, zoneB)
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
	// from then for the calls to settle (C73), of which the caller's node may
	// take 3 s to drop worker-3's pod from the Service's backends (C85).
	_, err := h.awaitFailover(t, "zone outage", failover{
		site: siteName, url: siteURL, since: pausedAt,
		nodes: []string{h.worker3}, gone: sliceAbsent,
		want: []string{h.remoteA.body}, settle: 3, calls: 20,
	})
	if err != nil {
		failPaused("%v", err)
	}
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
