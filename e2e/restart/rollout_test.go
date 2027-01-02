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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/bluedynamics/cloud-dialin/internal/epslices"
)

// rolloutProbeInterval is the probe interval the rollout tests set instead
// of the setup's 3 s (probeInterval), a change that rolls the DaemonSet (C74).
const rolloutProbeInterval = 4 * time.Second

// TestRolloutLosesNoCall changes the gateway's probe interval from 3 s to
// 4 s, as a user changes a setting, under a steady stream of calls to acme
// and to other (C74). The controller renders the change into the DaemonSet's
// template (K30), and the DaemonSet replaces one pod at a time. Acme, with a
// peer on worker-1 and one on worker-3, must lose no call. The DaemonSet
// waits for a new pod's readiness, and a pod is Ready only when its sites'
// endpoints are written with their first probe results (C96), so a lost call
// is a finding, whatever the logged hand-over says (C99). Other, whose one
// peer dials worker-4, has no second server: its failures are logged, not
// bounded.
func TestRolloutLosesNoCall(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	h.waitSiteSlices(t)
	before := h.gatewayPodUIDs(t)
	require.Len(t, before, gatewayNodes, "live gateway pods before the rollout")
	acme := h.startCallsTo(t, siteURL)
	other := h.startCallsTo(t, otherURL)
	stopLog := h.startRolloutLog(t)
	logHandover := h.startHandoverLog(t)

	changedAt := time.Now()
	h.setProbeInterval(t, rolloutProbeInterval)
	if err := h.waitRollout(ctx); err != nil {
		h.dumpDiagnostics(t)
		t.Fatal(err)
	}
	t.Logf("rollout: done %.1fs after the setting change", time.Since(changedAt).Seconds())
	after := h.gatewayPodUIDs(t)
	require.Len(t, after, gatewayNodes, "live gateway pods after the rollout")
	for node, uid := range before {
		require.NotEqual(t, uid, after[node], "the gateway pod on %s after the rollout", node)
	}
	h.requireProbeInterval(t, rolloutProbeInterval)
	sleep(t, 30*time.Second)

	ok, failed, _ := acme()
	other() // logged only
	stopLog()
	logHandover(changedAt, failed)
	assert.Zero(t, failed, "site acme, with peers on two servers, loses no call during the rollout (%d ok)", ok)
}

// TestRolloutWaitsForADownNode changes the probe interval while worker-4 is
// frozen with docker pause, under a steady stream of calls to acme (Review
// Focus 3). Worker-4's old pod, not ready, uses up the rollout's
// maxUnavailable of 1, and so does worker-4 while that pod terminates without
// a new one (K28). The test shows two things. The rollout replaces no pod on
// worker-1, worker-2 or worker-3 for 60 s after the change. And acme, which
// has no peer on the down node, loses no call until the rollout has ended
// after the unpause, with the new argument on all four pods.
//
// It does not show that never more than one server is out. When the node
// returns, the DaemonSet can take the next node's pod while the returned node
// has no ready pod yet (K42). That alone cannot cost acme a call, because
// worker-4 is not one of its two servers, worker-1 and worker-3. The rollout
// log prints the most gateway nodes without a ready pod that one sample saw,
// and for how long; the number is logged, not asserted.
//
// So a failed call of acme counts as the returning node's only when the log
// shows that the DaemonSet took one of acme's servers while the other had no
// ready pod, after the line that says "unpaused" (C99). Either of two lines
// shows it. The rollout log names each node's pod and its readiness: its first
// line without the old pod of one server has no ready pod on the other. The
// hand-over's line has a negative pod_ready_to_delete_ms: the pod on the
// server that came second was deleted before the new pod on the first one was
// Ready. Any other failure is a finding.
func TestRolloutWaitsForADownNode(t *testing.T) {
	h := setup(t)
	ctx := t.Context()
	h.waitSiteSlices(t)
	calls := h.startCallsTo(t, siteURL)
	stopLog := h.startRolloutLog(t)
	logHandover := h.startHandoverLog(t)

	failPaused := h.failPaused(t, []string{h.worker4})
	down := h.gatewayPodOn(t, h.worker4)
	pausedAt := h.pauseNodes(t, h.worker4)
	notReady, err := h.waitPodNotReady(ctx, down, 120*time.Second)
	if err != nil {
		failPaused("down node: %v", err)
	}
	t.Logf("down node: the API shows pod %s on %s with Ready false %.1fs after the pause",
		down.Name, h.worker4, notReady.Sub(pausedAt).Seconds())

	// Worker-4's pod is not ready, but it is live: nothing has deleted it yet.
	before := h.gatewayPodUIDs(t)
	require.Len(t, before, gatewayNodes, "live gateway pods before the setting change")
	changedAt := time.Now()
	h.setProbeInterval(t, rolloutProbeInterval)
	healthy := []string{h.worker1, h.worker2, h.worker3}
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); {
		uids := h.gatewayPodUIDs(t)
		for _, node := range healthy {
			if uids[node] != before[node] {
				failPaused("down node: %.1fs after the setting change the live gateway pod on %s is %q, "+
					"was %q: the rollout replaced a healthy node's pod while %s was down",
					time.Since(changedAt).Seconds(), node, uids[node], before[node], h.worker4)
			}
		}
		sleep(t, 2*time.Second)
	}
	t.Logf("down node: the pods on %s kept their UIDs for 60 s after the setting change",
		strings.Join(healthy, ", "))

	require.NoError(t, unpauseNode(ctx, h.worker4))
	unpausedAt := time.Now()
	t.Logf("down node: %s unpaused after %.1fs", h.worker4, unpausedAt.Sub(pausedAt).Seconds())
	if err := h.waitRollout(ctx); err != nil {
		h.dumpDiagnostics(t)
		t.Fatal(err)
	}
	t.Logf("down node: rollout done %.1fs after the unpause", time.Since(unpausedAt).Seconds())
	h.requireProbeInterval(t, rolloutProbeInterval)

	ok, failed, _ := calls()
	stopLog()
	logHandover(changedAt, failed)
	assert.Zero(t, failed, "site acme, which has no peer on the down node, loses no call "+
		"while a rollout waits for that node (%d ok)", ok)
}

// TestRolloutOfTheControllerLosesNoCall restarts the controller, as every
// chart upgrade does, under a steady stream of calls to acme (Review Focus 4).
// The new controller renders the same DaemonSet, so the DaemonSet's
// generation stays, no gateway pod is replaced, and acme loses no call. The
// test compares 30 s after the new controller took the lead: a controller
// that does not lead yet changes nothing, whatever it would render.
func TestRolloutOfTheControllerLosesNoCall(t *testing.T) {
	h := setup(t)
	h.waitSiteSlices(t)
	before := h.gatewayPodUIDs(t)
	require.Len(t, before, gatewayNodes, "live gateway pods before the controller's restart")
	generation := h.daemonSetGeneration(t)
	calls := h.startCallsTo(t, siteURL)

	restartedAt := time.Now()
	h.restartController(t)
	t.Logf("controller: restarted and leading after %.1fs", time.Since(restartedAt).Seconds())
	sleep(t, 30*time.Second)

	ok, failed, _ := calls()
	assert.Zero(t, failed, "site acme loses no call while the controller restarts (%d ok)", ok)
	assert.Equal(t, generation, h.daemonSetGeneration(t),
		"the generation of DaemonSet %s: the controller's restart does not change it", daemonSetName)
	assert.Equal(t, before, h.gatewayPodUIDs(t), "the gateway pods' UIDs by node: the controller's restart replaces none")
}

// TestRolloutHandsOverBetweenASitesServers forces what a rollout does in one
// order of two (K38): it takes acme's two servers one right after the other
// (C98). The order of a rollout is random, so the other rollout tests do not
// show this hand-over in every run. With the controller scaled to 0 and the
// update strategy OnDelete, each of four rounds deletes the gateway pod on
// one of acme's servers, waits until the API shows the new pod Ready, and
// deletes the pod on the other server at once, as the DaemonSet does (K33);
// the order is swapped each round. In every round acme must lose no call, on
// port 80 and on port 81, and the API must show a ready endpoint of acme all
// the time: the line's api_gap_ms is 0. A round whose line cannot be computed
// fails the test.
//
// TestMeasureHandover measures the same rounds and reads the caller's node
// too. Like TestRolloutLosesNoCall and TestRolloutWaitsForADownNode (C91),
// this test does not read it: on a loaded runner the reader can go without a
// sample for so long that a round has no line, and the assertions need the
// API watch and the call loops only. The line prints node_empty_ms=-.
func TestRolloutHandsOverBetweenASitesServers(t *testing.T) {
	h := setup(t)
	for i, r := range h.forceHandovers(t, 4, waitPodReady, 0, h.tryRecorder) {
		assert.Zero(t, r.failed80, "round %d: site acme loses no call on port 80 when its two servers are replaced "+
			"one right after the other", i+1)
		assert.Zero(t, r.failed81, "round %d: site acme loses no call on port 81 when its two servers are replaced "+
			"one right after the other", i+1)
		assert.Zero(t, r.apiGap.Milliseconds(), "round %d: api_gap_ms, the longest time in which the API shows "+
			"no ready endpoint of site acme", i+1)
	}
}

// startHandoverLog starts a recorder of the API. The function it returns
// logs, for the rollout since from, how the rollout handed acme from one of
// its servers to the other, with the keys of TestMeasureRollout's line and
// the number of acme's failed calls (C91): the rollout log samples once a
// second and cannot show a time without a ready endpoint. The test does not
// read the caller's node, so the line's node_empty_ms has no value. The line
// never changes the test's verdict: when the recorder cannot start or the
// line cannot be computed, the function logs why.
func (h *harness) startHandoverLog(t *testing.T) (log func(from time.Time, failed int)) {
	t.Helper()
	rec, err := h.tryRecorder(t)
	return func(from time.Time, failed int) {
		t.Helper()
		if err == nil {
			stats := rec.handover(siteName, from, time.Now())
			rec.stop()
			if err = stats.err; err == nil {
				t.Logf("measure: rollout test=%s %s failed=%d", t.Name(), stats, failed)
				return
			}
		}
		t.Logf("measure: rollout test=%s unavailable: %v", t.Name(), err)
	}
}

// requireProbeInterval fails the test unless every live gateway pod's
// container gateway has the argument --probe-interval=<d>.
func (h *harness) requireProbeInterval(t *testing.T, d time.Duration) {
	t.Helper()
	want := probeIntervalArg(d)
	for _, pod := range h.livePods(t) {
		if args := gatewayArgs(&pod.Spec); !slices.Contains(args, want) {
			h.dumpDiagnostics(t)
			t.Fatalf("gateway pod %s on %s has the arguments %v, want %s among them",
				pod.Name, pod.Spec.NodeName, args, want)
		}
	}
}

// daemonSetGeneration returns the gateway DaemonSet's metadata.generation.
func (h *harness) daemonSetGeneration(t *testing.T) int64 {
	t.Helper()
	ds, err := h.cs.AppsV1().DaemonSets(namespace).Get(t.Context(), daemonSetName, metav1.GetOptions{})
	require.NoError(t, err, "get DaemonSet %s", daemonSetName)
	return ds.Generation
}

// waitPodNotReady polls pod every second until the API shows its Ready
// condition false, and returns when it saw that.
func (h *harness) waitPodNotReady(ctx context.Context, pod *corev1.Pod, timeout time.Duration) (time.Time, error) {
	var (
		seen    time.Time
		last    []corev1.PodCondition
		lastErr error
	)
	err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		p, err := h.cs.CoreV1().Pods(namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			lastErr = err
			return false, nil
		}
		last, lastErr = p.Status.Conditions, nil
		if podReady(p) {
			return false, nil
		}
		seen = time.Now()
		return true, nil
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("the API does not show pod %s on %s with Ready false within %s: %w "+
			"(last conditions %+v, last error %v)", pod.Name, pod.Spec.NodeName, timeout, err, last, lastErr)
	}
	return seen, nil
}

// podReady reports whether pod's Ready condition is true.
func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// startRolloutLog logs once a second, when it has changed, what a lost call
// is placed against (C74): per gateway node the UID, the address and the
// readiness of its live gateway pod, and acme's slice of the node with its
// endpoint's address and readiness. When it ends, it logs the most gateway
// nodes without a ready live pod that one sample saw, and for how long the
// samples showed that many: a number to read, not a bound. stop ends the log
// after its last line; a cleanup ends it too, because a goroutine must not
// log after its test.
func (h *harness) startRolloutLog(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		var (
			last     string
			worst    int           // the most nodes without a ready live pod at one sample
			worstFor time.Duration // how long the samples showed that many
			prev     int           // the number at the sample before
			prevAt   time.Time     // zero before the first sample
		)
		// count adds the time since the sample before to worstFor when that
		// sample showed the worst number.
		count := func(now time.Time) {
			if !prevAt.IsZero() && prev == worst {
				worstFor += now.Sub(prevAt)
			}
		}
		defer func() {
			count(time.Now())
			t.Logf("rollout log: at most %d of %d gateway nodes without a ready live pod at one sample, "+
				"for %.0fs in all (sampled once a second; logged, not asserted)", worst, gatewayNodes, worstFor.Seconds())
		}()
		for {
			line, down, err := h.rolloutState(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				line = err.Error()
			} else {
				now := time.Now()
				count(now)
				if down > worst {
					worst, worstFor = down, 0
				}
				prev, prevAt = down, now
			}
			if line != last {
				t.Logf("rollout log %s: %s", clock(time.Now()), line)
				last = line
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

// rolloutState describes, per gateway node, its live gateway pod by the
// first 8 characters of its UID, its address and its readiness, and acme's
// slices of the node by their endpoints' addresses and readiness. down is
// the number of gateway nodes without a ready live pod.
func (h *harness) rolloutState(ctx context.Context) (line string, down int, err error) {
	pods, err := h.cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(podLabels).String(),
	})
	if err != nil {
		return "", 0, fmt.Errorf("list the gateway pods: %w", err)
	}
	acmeSlices, err := h.siteSlices(ctx, siteName)
	if err != nil {
		return "", 0, err
	}
	nodes := h.workers()
	parts := make([]string, 0, len(nodes))
	for _, node := range nodes {
		var b strings.Builder
		b.WriteString(h.shortNode(node) + ":")
		live, ready := 0, false
		for j := range pods.Items {
			p := &pods.Items[j]
			if p.Spec.NodeName != node || p.DeletionTimestamp != nil {
				continue
			}
			live++
			ready = ready || podReady(p)
			fmt.Fprintf(&b, " pod %s %s ready=%t", string(p.UID)[:8], p.Status.PodIP, podReady(p))
		}
		if live == 0 {
			b.WriteString(" no live pod")
		}
		if !ready {
			down++
		}
		found := 0
		for _, s := range acmeSlices {
			if s.Labels[epslices.LabelNode] != epslices.LabelValue(node) {
				continue
			}
			found++
			b.WriteString(", slice")
			for _, ep := range s.Endpoints {
				fmt.Fprintf(&b, " %v ready=%s", ep.Addresses, orUnset(ep.Conditions.Ready))
			}
		}
		if found == 0 {
			b.WriteString(", no slice")
		}
		parts = append(parts, b.String())
	}
	return strings.Join(parts, "; "), down, nil
}
