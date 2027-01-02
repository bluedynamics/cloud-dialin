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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// The site of host D, and its ports as callers in the cluster reach them.
const (
	dualSiteName = "dual"
	dualURL      = "http://" + dualSiteName + "/"
	dualAltURL   = "http://" + dualSiteName + ":81/"
)

// The site of hosts E and F, and its port 80 as callers in the cluster reach
// it.
const (
	crosswiseSiteName = "crosswise"
	crosswiseURL      = "http://" + crosswiseSiteName + "/"
)

// TestTwoInterfacesSurviveAZone runs host D, one remote host with two
// WireGuard interfaces from the wg-quick template (C75): wg0 dials worker-1
// in zone-a, wg1 worker-3 in zone-b (C76). Site dual must turn zone-redundant
// within 30 s. Calls to port 80 must reach both interfaces' servers, and
// calls to port 81, whose server listens on the wildcard address, must not
// fail through either interface: the source policy routing sends each reply
// back through the interface its call came in on (Review Focus 1). After a
// restart of wg1 with wg-quick down and up, its rule must exist once and its
// server must answer again within 60 s (Review Focus 2). When zone-b is
// frozen, worker-3's slice of dual must be gone within 15 s of the pause and
// the calls must settle on wg0 within 5 s of that (C73).
func TestTwoInterfacesSurviveAZone(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	d := newHost("dialin-remote-d", "remote-d",
		newIface(t, "wg0", h.worker1, "10.33.0.20", "120"),
		newIface(t, "wg1", h.worker3, "10.33.0.21", "121")) // C76
	wg0, wg1 := d.ifaces[0], d.ifaces[1]
	h.addHostSite(t, dualSiteName, d)
	// Until the zone outage a failure dumps the diagnostics here; during it,
	// failPaused unpauses zone-b first, as the diagnostics read its pods.
	outage := false
	defer func() {
		if t.Failed() && !outage {
			h.logSite(ctx, t, dualSiteName)
			logHost(ctx, t, d)
			h.dumpDiagnostics(t)
		}
	}()

	redundantAt := time.Now()
	redundant := siteCondition(dualSiteName, v1alpha1.ConditionZoneRedundant, metav1.ConditionTrue,
		v1alpha1.ReasonMultipleZones)
	first, err := h.waitStatus(ctx, redundantAt, 30*time.Second, redundant)
	logStatusTimes(t, "two interfaces", redundantAt, []statusCheck{redundant}, first)
	require.NoError(t, err)

	calls := h.startCallsTo(t, dualURL)
	alt := h.startCallsTo(t, dualAltURL) // Review Focus 1
	sleep(t, 20*time.Second)
	ok, failed, bodies := calls()
	okAlt, failedAlt, bodiesAlt := alt()
	t.Logf("two interfaces: port 80: %d ok, %d failed, by body %v; port 81: %d ok, %d failed, by body %v",
		ok, failed, bodies, okAlt, failedAlt, bodiesAlt)
	assert.Zero(t, failed, "calls to %s through both interfaces", dualURL)
	assert.Positive(t, bodies[d.ifaceBody(wg0)], "calls to %s answered by %s's server", dualURL, wg0.name)
	assert.Positive(t, bodies[d.ifaceBody(wg1)], "calls to %s answered by %s's server", dualURL, wg1.name)
	assert.Zero(t, failedAlt, "the wildcard server answers through both interfaces")
	assert.Len(t, bodiesAlt, 1, "the bodies of the calls to %s: only %q", dualAltURL, d.body)
	assert.Positive(t, bodiesAlt[d.body], "calls to %s answered %q", dualAltURL, d.body)
	if t.Failed() {
		t.FailNow()
	}

	// Review Focus 2: wg-quick finds wg1's configuration in /etc/wireguard.
	downAt := time.Now()
	for _, action := range []string{"down", "up"} {
		out, err := siteExec(ctx, d.name, "wg-quick", action, wg1.name)
		require.NoError(t, err, "wg-quick %s %s on %s: %s", action, wg1.name, d.name, out)
	}
	upAt := time.Now()
	out, err := siteExec(ctx, d.name, "ip", "rule")
	require.NoError(t, err, "ip rule on %s: %s", d.name, out)
	t.Logf("interface restart: ip rule in netns site of %s after wg-quick down and up %s:\n%s", d.name, wg1.name, out)
	rule := fmt.Sprintf("from %s lookup %s", wg1.address, wg1.table)
	rules := 0
	for line := range strings.Lines(string(out)) {
		if strings.Contains(line, rule) {
			rules++
		}
	}
	require.Equal(t, 1, rules, "rules %q of %s after the restart of %s", rule, d.name, wg1.name)
	answered := h.waitAnswer(t, dualURL, d.ifaceBody(wg1), 60*time.Second)
	t.Logf("interface restart: %s answered again %.1fs after wg-quick up, %.1fs after wg-quick down",
		d.ifaceBody(wg1), answered.Sub(upAt).Seconds(), answered.Sub(downAt).Seconds())

	zoneB := []string{h.worker3, h.worker4}
	failPaused := h.failPaused(t, zoneB, func() { logHost(ctx, t, d) })
	outage = true
	paused := h.pauseNodes(t, zoneB...)
	// The steps of C73 and C85: worker-3's slice of dual is gone within 15 s
	// of the pause, the caller's node drops worker-3's pod within 3 s of
	// that, and the calls settle on wg0 within 5 s of it.
	_, err = h.awaitFailover(t, "zone outage", failover{
		site: dualSiteName, url: dualURL, since: paused,
		nodes: []string{h.worker3}, gone: sliceAbsent,
		want: []string{d.ifaceBody(wg0)}, settle: 3, calls: 20,
	})
	if err != nil {
		failPaused("%v", err)
	}
}

// TestCrosswiseHostsSurviveAZoneAndAHost runs hosts E and F, two remote hosts
// with two WireGuard interfaces each, crosswise over the zones (C76): E's wg0
// dials worker-1 and its wg1 worker-3, F's wg0 dials worker-4 and its wg1
// worker-2, so every gateway server holds one peer of site crosswise. When
// zone-b is frozen, the slices of worker-3 and worker-4 must be gone within
// 15 s of the pause, and the calls must settle on E's wg0 and F's wg1 within
// 5 s of that and reach both (C73). When host E is killed during the outage
// (C77, Review Focus 5), worker-1's slice must turn not ready within 15 s of
// the kill, and the calls must settle on F's wg1 within 5 s of that. Zone-b
// stays frozen until the test ends.
func TestCrosswiseHostsSurviveAZoneAndAHost(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	e := newHost("dialin-remote-e", "remote-e",
		newIface(t, "wg0", h.worker1, "10.33.0.30", "120"),
		newIface(t, "wg1", h.worker3, "10.33.0.31", "121"))
	f := newHost("dialin-remote-f", "remote-f",
		newIface(t, "wg0", h.worker4, "10.33.0.40", "120"),
		newIface(t, "wg1", h.worker2, "10.33.0.41", "121")) // C76
	eWg0, fWg1 := e.ifaces[0], f.ifaces[1]
	h.addHostSite(t, crosswiseSiteName, e, f)
	calls := h.startCallsTo(t, crosswiseURL)

	zoneB := []string{h.worker3, h.worker4}
	live := []*host{e, f} // the hosts failPaused logs; a killed one has nothing to show
	failPaused := h.failPaused(t, zoneB, func() {
		for _, ho := range live {
			logHost(ctx, t, ho)
		}
	})
	paused := h.pauseNodes(t, zoneB...)
	// The steps of C73 and C85: the slices of crosswise of worker-3 and
	// worker-4 are gone within 15 s of the pause, the caller's node drops
	// their pods within 3 s of the later deletion, and the calls settle on
	// the two interfaces left within 5 s of it and reach both.
	_, err := h.awaitFailover(t, "zone outage", failover{
		site: crosswiseSiteName, url: crosswiseURL, since: paused,
		nodes: zoneB, gone: sliceAbsent,
		want: []string{e.ifaceBody(eWg0), f.ifaceBody(fWg1)}, settle: 5, calls: 20,
	})
	if err != nil {
		failPaused("%v", err)
	}

	killed := time.Now()
	killContainer(t, e.name) // Review Focus 5
	live = []*host{f}
	t.Logf("host kill: %s killed %.1fs after the pause", e.name, killed.Sub(paused).Seconds())
	// The steps again: worker-1's slice of crosswise is not ready within 15 s
	// of the kill, as its pod's probes of E's wg0 fail (K29), the caller's
	// node drops worker-1's pod within 3 s of that, and the calls settle on
	// F's wg1 within 5 s of it.
	_, err = h.awaitFailover(t, "host kill", failover{
		site: crosswiseSiteName, url: crosswiseURL, since: killed,
		nodes: []string{h.worker1}, gone: sliceNotReady,
		want: []string{f.ifaceBody(fWg1)}, settle: 3, calls: 20,
	})
	if err != nil {
		failPaused("%v", err)
	}

	// The calls in the background are logged, not asserted: the settles above
	// are the bounds.
	ok, failed, bodies := calls()
	t.Logf("crosswise: the calls in the background: %d ok, %d failed, by body %v", ok, failed, bodies)
}
