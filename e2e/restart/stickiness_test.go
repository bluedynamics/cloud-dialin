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
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/wait"
)

// moveWindow is how long traceMove samples a moved remote (C79).
const moveWindow = 120 * time.Second

// TestMoveByEndpointChange moves remote A from worker-1 to worker-2, in the
// same zone, by a live change of its gateway peer's endpoint with wg set
// (C79). The spec expects the gateway to pull the remote back to worker-1
// with a bounded number of endpoint changes. The test prints what happened
// in a measure: line and asserts only the end state (C78).
func TestMoveByEndpointChange(t *testing.T) {
	h := setup(t)
	defer h.dumpIfFailed(t)
	h.measureMove(t, "endpoint-change", func(endpoint string) {
		out, err := siteExec(t.Context(), h.remoteA.name,
			"wg", "set", "wg0", "peer", h.gatewayPub.String(), "endpoint", endpoint)
		require.NoError(t, err, "set remote A's gateway endpoint to %s: %s", endpoint, out)
	})
}

// TestMoveByInterfaceRestart moves remote A from worker-1 to worker-2 by a
// restart of its interface with the new endpoint, as wg-quick down and up
// with a changed Endpoint do: /reconnect.sh creates wg0 again with the same
// key and no fixed listen port (C79). The spec expects the remote to settle
// on worker-2 with one endpoint change. The test prints what happened in a
// measure: line and asserts only the end state (C78).
func TestMoveByInterfaceRestart(t *testing.T) {
	h := setup(t)
	defer h.dumpIfFailed(t)
	h.measureMove(t, "interface-restart", func(endpoint string) {
		out, err := docker(t.Context(), "exec", h.remoteA.name, "/reconnect.sh", endpoint)
		require.NoError(t, err, "restart remote A's wg0 with the gateway endpoint %s: %s", endpoint, out)
	})
}

// measureMove calls acme from the caller pod while move moves remote A to
// worker-2's endpoint, traces the move, and prints the measure: line of the
// move kind. Then it asserts the end state: acme answers through remote A
// within 240 s, and exactly one pod holds remote A (C78).
func (h *harness) measureMove(t *testing.T, kind string, move func(endpoint string)) {
	t.Helper()
	h.waitSiteSlices(t)
	to := netip.AddrPortFrom(h.nodeIP(t, h.worker2), nodePort).String()
	calls := h.startCallsTo(t, siteURL)
	tr := h.traceMove(t, h.remoteA, func() { move(to) }, moveWindow)
	_, failed, _ := calls()
	t.Logf("measure: move=%s from=%s to=%s remote_endpoints=%s holders=%s "+
		"gateway_endpoint_changes=%v released=%v settled_after=%s failed_calls=%d",
		kind, h.worker1, h.worker2, strings.Join(tr.remoteEndpoints, ">"), strings.Join(tr.holders, ">"),
		tr.gatewayEndpointChanges, tr.released, tr.settledAfter.Round(time.Second), failed)
	// C78: the end state only
	h.waitAnswer(t, siteURL, h.remoteA.body, 240*time.Second)
	require.Len(t, h.podsHolding(t, h.remoteA.pub), 1, "exactly one pod holds remote A")
}

// moveTrace is what traceMove saw of a remote's move.
type moveTrace struct {
	// remoteEndpoints lists the gateway endpoint in the remote's wg0, as
	// remoteEndpoint names it, and holders the nodes whose pods hold the
	// remote's peer, joined with "+", or "(none)". Each starts with the
	// state before the move and adds every change in order.
	remoteEndpoints, holders []string
	// gatewayEndpointChanges and released are the rises of
	// dialin_peer_endpoint_changes_total and dialin_peer_released_total for
	// the remote's peer over the live gateway pods, from before the move to
	// the end of the window.
	gatewayEndpointChanges, released float64
	// settledAfter is the time from the end of the move to the last change
	// of either list, 0 when neither changed after the move.
	settledAfter time.Duration
}

// traceMove samples the remote r of the site acme once before it calls
// move, and every 2 s after move returned until window has passed: the
// gateway endpoint in r's wg0 and the nodes whose pods hold r's peer. It
// logs every change.
func (h *harness) traceMove(t *testing.T, r *remote, move func(), window time.Duration) moveTrace {
	t.Helper()
	nodes := map[netip.Addr]string{} // gateway node address → name
	for _, node := range []string{h.worker1, h.worker2, h.worker3, h.worker4} {
		nodes[h.nodeIP(t, node)] = node
	}
	const (
		endpointChangesMetric = "dialin_peer_endpoint_changes_total"
		releasedMetric        = "dialin_peer_released_total"
	)
	var (
		tr          moveTrace
		moved, last time.Time // when move returned, and of the last change after that
	)
	sample := func() {
		at := time.Now()
		endpoint := remoteEndpoint(t, r, nodes)
		holders := "(none)"
		if held := h.podsHolding(t, r.pub); len(held) > 0 {
			holders = strings.Join(held, "+")
		}
		endpointChanged := addChange(&tr.remoteEndpoints, endpoint)
		if !addChange(&tr.holders, holders) && !endpointChanged {
			return
		}
		when := "before the move"
		if !moved.IsZero() {
			last = at
			when = at.Sub(moved).Round(100*time.Millisecond).String() + " after the move"
		}
		t.Logf("move: %s: %s's gateway endpoint %s, held by %s", when, r.name, endpoint, holders)
	}

	changesBefore := h.peerCounter(t, endpointChangesMetric, siteName, r.address)
	releasedBefore := h.peerCounter(t, releasedMetric, siteName, r.address)
	sample()
	move()
	moved = time.Now()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		sample()
		if time.Since(moved) >= window {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal("test ended while tracing the move")
		case <-tick.C:
		}
	}
	tr.gatewayEndpointChanges = h.peerCounter(t, endpointChangesMetric, siteName, r.address) - changesBefore
	tr.released = h.peerCounter(t, releasedMetric, siteName, r.address) - releasedBefore
	if !last.IsZero() {
		tr.settledAfter = last.Sub(moved)
	}
	return tr
}

// remoteEndpoint returns the gateway endpoint in r's wg0: the name of the
// gateway node in nodes whose address it is, else its ip:port, or "(none)"
// while it has none.
func remoteEndpoint(t *testing.T, r *remote, nodes map[netip.Addr]string) string {
	t.Helper()
	out, err := siteExec(t.Context(), r.name, "wg", "show", "wg0", "endpoints")
	if err != nil {
		t.Fatalf("wg show wg0 endpoints on %s: %v: %s", r.name, err, out)
	}
	// One line: the gateway's public key and the endpoint.
	fields := strings.Fields(string(out))
	if len(fields) != 2 {
		t.Fatalf("wg show wg0 endpoints on %s: %q, want the gateway peer alone", r.name, out)
	}
	endpoint := fields[1]
	if ap, err := netip.ParseAddrPort(endpoint); err == nil {
		if node, ok := nodes[ap.Addr()]; ok {
			return node
		}
	}
	return endpoint
}

// addChange appends v to list unless it equals the list's last entry, and
// reports whether it did.
func addChange(list *[]string, v string) bool {
	if n := len(*list); n > 0 && (*list)[n-1] == v {
		return false
	}
	*list = append(*list, v)
	return true
}

// TestPacketLossLetsGoAndRecovers drops the UDP datagrams between remote A
// and worker-1's NodePort, both ways, until worker-1's pod has let go of
// remote A, and heals then (C80). The loss outlasts the peer idle timeout on
// purpose: a loss of exactly that long races the timer. Acme's calls must
// settle on remote B within 20 s of the start, in the two steps of C73, the
// pod must let go within 60 s, and acme must answer through remote A within
// 240 s of the heal. The test prints the timings in a measure: line and
// asserts that exactly one pod holds remote A in the end (C78).
func TestPacketLossLetsGoAndRecovers(t *testing.T) {
	h := setup(t)
	defer h.dumpIfFailed(t)
	ctx := t.Context()
	h.waitSiteSlices(t)
	calls := h.startCallsTo(t, siteURL)
	const releasedMetric = "dialin_peer_released_total"
	releasedBefore := h.peerCounter(t, releasedMetric, siteName, h.remoteA.address)
	start := time.Now()
	heal := h.dropBetween(t, h.remoteA, h.worker1)
	// On a failure the drop heals before the diagnostics of dumpIfFailed.
	defer heal()

	// Worker-1's pod withdraws from acme once its prober finds remote A
	// silent (K29); then the caller's node needs up to 5 s to drop the pod
	// from the Service's backends (C73).
	notReady, name, err := h.waitSlice(ctx, h.worker1, 250*time.Millisecond, time.Until(start.Add(15*time.Second)),
		"not ready", sliceNotReady)
	if err != nil {
		t.Fatalf("packet loss: %v", err)
	}
	t.Logf("packet loss: slice %s not ready %.1fs after the start", name, notReady.Sub(start).Seconds())
	const settleCalls, settleLimit = 3, 5 * time.Second
	settled, misses, err := h.callsSettle(ctx, siteURL, h.remoteB.body, settleCalls, notReady.Add(settleLimit))
	if err != nil {
		h.logCallerBackends(ctx, t)
		t.Fatalf("packet loss: acme does not answer through remote B within %s of the slice turning not ready: %v",
			settleLimit, err)
	}
	t.Logf("packet loss: the calls settled %.1fs after the start, %.1fs after the slice turned not ready: "+
		"%d calls in a row reached remote B after %d that did not",
		settled.Sub(start).Seconds(), settled.Sub(notReady).Seconds(), settleCalls, len(misses))
	if len(misses) > 0 {
		t.Logf("packet loss: the calls that did not reach remote B: %s", strings.Join(misses, "; "))
	}

	var released float64
	err = wait.PollUntilContextTimeout(ctx, time.Second, time.Until(start.Add(60*time.Second)), true,
		func(context.Context) (bool, error) {
			released = h.peerCounter(t, releasedMetric, siteName, h.remoteA.address)
			return released > releasedBefore, nil
		})
	if err != nil {
		t.Fatalf("packet loss: no pod let go of remote A within 60 s of the start: %s %v, %v before: %v",
			releasedMetric, released, releasedBefore, err)
	}
	letGo := time.Now()
	t.Logf("packet loss: a pod let go of remote A %.1fs after the start", letGo.Sub(start).Seconds())
	heal()
	back := h.waitAnswer(t, siteURL, h.remoteA.body, 240*time.Second)
	t.Logf("packet loss: acme answered through remote A %.1fs after the heal", back.Sub(letGo).Seconds())
	_, failed, _ := calls()
	holders := h.podsHolding(t, h.remoteA.pub)
	t.Logf("measure: loss=%s settle_after=%s recovery_after_heal=%s holders=%s failed_calls=%d",
		letGo.Sub(start).Round(time.Second), settled.Sub(start).Round(time.Second),
		back.Sub(letGo).Round(time.Second), strings.Join(holders, ","), failed)
	require.Len(t, holders, 1, "exactly one pod holds remote A")
}
