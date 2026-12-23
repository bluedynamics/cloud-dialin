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

	http := h.startCallsTo(t, dualURL)
	alt := h.startCallsTo(t, dualAltURL) // Review Focus 1
	sleep(t, 20*time.Second)
	ok, failed, bodies := http()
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
	// failPaused unpauses zone-b before the diagnostics, which read its pods'
	// logs and status.
	failPaused := func(format string, args ...any) {
		t.Helper()
		for _, node := range zoneB {
			if err := unpauseNode(context.Background(), node); err != nil {
				t.Logf("%v", err)
			}
		}
		logHost(ctx, t, d)
		h.dumpDiagnostics(t)
		t.Fatalf(format, args...)
	}
	outage = true
	paused := h.pauseNodes(t, zoneB...)
	// C73's two steps: worker-3's slice of dual is gone within 15 s of the
	// pause, and then the calls settle on wg0 within 5 s.
	gone, name, err := h.waitSiteSlice(ctx, dualSiteName, h.worker3, 250*time.Millisecond,
		time.Until(paused.Add(15*time.Second)), "deleted", sliceAbsent)
	if err != nil {
		failPaused("zone outage: %v", err)
	}
	t.Logf("zone outage: slice %s of %s deleted %.1fs after the pause", name, dualSiteName, gone.Sub(paused).Seconds())
	const settleCalls, settleLimit = 3, 5 * time.Second
	settled, misses, err := h.callsSettle(ctx, dualURL, d.ifaceBody(wg0), settleCalls, gone.Add(settleLimit))
	if err != nil {
		h.logSiteBackends(ctx, t, dualSiteName)
		failPaused("zone outage: %s does not answer through %s within %s of the slice deletion: %v",
			dualSiteName, wg0.name, settleLimit, err)
	}
	t.Logf("zone outage: the calls settled %.1fs after the pause, %.1fs after the slice deletion: "+
		"%d calls in a row reached %s after %d that did not",
		settled.Sub(paused).Seconds(), settled.Sub(gone).Seconds(), settleCalls, wg0.name, len(misses))
	if len(misses) > 0 {
		t.Logf("zone outage: the calls that did not reach %s: %s", wg0.name, strings.Join(misses, "; "))
	}
	for i := 1; i <= 20; i++ {
		body, err := h.call(ctx, dualURL)
		if err != nil || body != d.ifaceBody(wg0) {
			h.logSiteBackends(ctx, t, dualSiteName)
			failPaused("call %d of 20 during the zone outage: body %q, error %v; want %q",
				i, body, err, d.ifaceBody(wg0))
		}
	}
	t.Logf("zone outage: 20 calls reached %s, %.1fs after the pause", wg0.name, time.Since(paused).Seconds())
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
	// failPaused unpauses zone-b before the diagnostics, which read its pods'
	// logs and status.
	failPaused := func(format string, args ...any) {
		t.Helper()
		for _, node := range zoneB {
			if err := unpauseNode(context.Background(), node); err != nil {
				t.Logf("%v", err)
			}
		}
		for _, ho := range live {
			logHost(ctx, t, ho)
		}
		h.dumpDiagnostics(t)
		t.Fatalf(format, args...)
	}
	const zoneSettleCalls, killSettleCalls, settleLimit = 5, 3, 5 * time.Second
	paused := h.pauseNodes(t, zoneB...)
	left := []string{e.ifaceBody(eWg0), f.ifaceBody(fWg1)}
	// C73's two steps: the slices of crosswise of worker-3 and worker-4 are
	// gone within 15 s of the pause, and then the calls settle on the two
	// interfaces left within 5 s of the later deletion.
	var gone time.Time
	for _, node := range zoneB {
		deleted, name, err := h.waitSiteSlice(ctx, crosswiseSiteName, node, 250*time.Millisecond,
			time.Until(paused.Add(15*time.Second)), "deleted", sliceAbsent)
		if err != nil {
			failPaused("zone outage: %v", err)
		}
		// A slice already gone when its wait starts is seen as deleted then,
		// and its name as "(none seen)".
		t.Logf("zone outage: slice %s of %s for %s deleted %.1fs after the pause",
			name, node, crosswiseSiteName, deleted.Sub(paused).Seconds())
		if deleted.After(gone) {
			gone = deleted
		}
	}
	settled, misses, err := h.callsSettleIn(ctx, crosswiseURL, left, zoneSettleCalls, gone.Add(settleLimit))
	if err != nil {
		h.logSiteBackends(ctx, t, crosswiseSiteName)
		failPaused("zone outage: %s does not answer through %s of %s and %s of %s only within %s "+
			"of the slice deletions: %v", crosswiseSiteName, eWg0.name, e.name, fWg1.name, f.name, settleLimit, err)
	}
	t.Logf("zone outage: the calls settled %.1fs after the pause, %.1fs after the later slice deletion: "+
		"%d calls in a row answered one of %q after %d that did not",
		settled.Sub(paused).Seconds(), settled.Sub(gone).Seconds(), zoneSettleCalls, left, len(misses))
	if len(misses) > 0 {
		t.Logf("zone outage: the calls that did not answer one of %q: %s", left, strings.Join(misses, "; "))
	}
	answered := map[string]int{}
	for i := 1; i <= 20; i++ {
		body, err := h.call(ctx, crosswiseURL)
		if err != nil || !slices.Contains(left, body) {
			h.logSiteBackends(ctx, t, crosswiseSiteName)
			failPaused("call %d of 20 during the zone outage: body %q, error %v; want one of %q",
				i, body, err, left)
		}
		answered[body]++
	}
	for _, body := range left {
		if answered[body] == 0 {
			h.logSiteBackends(ctx, t, crosswiseSiteName)
			failPaused("zone outage: none of 20 calls answered %q; by body %v", body, answered)
		}
	}
	t.Logf("zone outage: 20 calls answered by body %v, %.1fs after the pause",
		answered, time.Since(paused).Seconds())

	killed := time.Now()
	killContainer(t, e.name) // Review Focus 5
	live = []*host{f}
	t.Logf("host kill: %s killed %.1fs after the pause", e.name, killed.Sub(paused).Seconds())
	// C73's two steps again: worker-1's slice of crosswise is not ready within
	// 15 s of the kill, as its pod's probes of E's wg0 fail (K29), and then
	// the calls settle on F's wg1 within 5 s.
	notReady, name, err := h.waitSiteSlice(ctx, crosswiseSiteName, h.worker1, 250*time.Millisecond,
		time.Until(killed.Add(15*time.Second)), "not ready", sliceNotReady)
	if err != nil {
		failPaused("host kill: %v", err)
	}
	t.Logf("host kill: slice %s of %s not ready %.1fs after the kill",
		name, crosswiseSiteName, notReady.Sub(killed).Seconds())
	settled, misses, err = h.callsSettle(ctx, crosswiseURL, f.ifaceBody(fWg1), killSettleCalls,
		notReady.Add(settleLimit))
	if err != nil {
		h.logSiteBackends(ctx, t, crosswiseSiteName)
		failPaused("host kill: %s does not answer through %s of %s within %s of the slice turning not ready: %v",
			crosswiseSiteName, fWg1.name, f.name, settleLimit, err)
	}
	t.Logf("host kill: the calls settled %.1fs after the kill, %.1fs after the slice turned not ready: "+
		"%d calls in a row answered %q after %d that did not",
		settled.Sub(killed).Seconds(), settled.Sub(notReady).Seconds(), killSettleCalls, f.ifaceBody(fWg1),
		len(misses))
	if len(misses) > 0 {
		t.Logf("host kill: the calls that did not answer %q: %s", f.ifaceBody(fWg1), strings.Join(misses, "; "))
	}
	for i := 1; i <= 20; i++ {
		body, err := h.call(ctx, crosswiseURL)
		if err != nil || body != f.ifaceBody(fWg1) {
			h.logSiteBackends(ctx, t, crosswiseSiteName)
			failPaused("call %d of 20 after the host kill: body %q, error %v; want %q",
				i, body, err, f.ifaceBody(fWg1))
		}
	}
	t.Logf("host kill: 20 calls answered %q, %.1fs after the kill", f.ifaceBody(fWg1), time.Since(killed).Seconds())

	// The calls in the background are logged, not asserted: the settles above
	// are the bounds.
	ok, failed, bodies := calls()
	t.Logf("crosswise: the calls in the background: %d ok, %d failed, by body %v", ok, failed, bodies)
}
