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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
)

// The measurements below run on demand, with make test-measure, and are no
// part of a gate. They assert the end state of each round and nothing else
// about the gateway (C90): each prints one line "measure: ..." per round
// with the round's numbers, computed from the API watch and from the reader
// of the caller's node (see recorder). A round whose line cannot be computed
// fails the measurement.
//
//	E2E_MEASURE_ROUNDS  the rounds of a measurement, at least 1
//	E2E_MEASURE_DIR     a directory for the raw events of every source, one
//	                    file per measurement

const (
	// measureRoundsEnv names the variable that sets the rounds of every
	// measurement.
	measureRoundsEnv = "E2E_MEASURE_ROUNDS"
	// measureDirEnv names the directory that a recorder writes its events
	// file to. Without it a recorder computes its numbers and keeps no raw
	// events.
	measureDirEnv = "E2E_MEASURE_DIR"
)

// measureRounds returns the rounds of a measurement: E2E_MEASURE_ROUNDS,
// def when it is unset. A value below 1 fails the measurement: it would
// pass with nothing measured.
func measureRounds(t *testing.T, def int) int {
	t.Helper()
	rounds := envInt(t, measureRoundsEnv, def)
	if rounds < 1 {
		t.Fatalf("%s=%d: a measurement needs at least 1 round", measureRoundsEnv, rounds)
	}
	return rounds
}

// measureDir returns the directory that E2E_MEASURE_DIR names, created, and
// "" when the variable is not set.
func measureDir() (string, error) {
	dir := os.Getenv(measureDirEnv)
	if dir == "" {
		return "", nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("%s=%q: %w", measureDirEnv, dir, err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return "", fmt.Errorf("%s=%q: %w", measureDirEnv, dir, err)
	}
	return abs, nil
}

const siteAltURL = "http://" + siteName + ":81/"

// runName returns the name of a run's event file: the test's kind, the CNI
// and the time of day.
func (h *harness) runName(kind string) string {
	cni := "kindnet"
	if h.cilium {
		cni = "cilium"
	}
	return fmt.Sprintf("%s-%s-%s", kind, cni, time.Now().Format("150405"))
}

// TestMeasureRollout measures E2E_MEASURE_ROUNDS rollouts of the gateway's
// DaemonSet (default 3), each started as TestRolloutLosesNoCall starts its
// one: by a change of the probe interval. Two call loops run against acme:
// one every 100 ms on port 80, as the test's, and one every 20 ms on port 81
// for a finer view of a gap. Per rollout it prints
//
//	measure: rollout round=<i> min_ready=<n|-> <hand-over> failed_80=<n> failed_81=<n> errors=<error=count,...>
//
// with the hand-over of acme as handoverStats prints it, and the calls of
// the two loops that failed in the round.
//
// E2E_MEASURE_MIN_READY, when set, is written into the DaemonSet's
// spec.minReadySeconds before the first rollout and taken out afterwards: the
// controller does not own that field. It is an experiment, not a setting of
// the product.
func TestMeasureRollout(t *testing.T) {
	rounds := measureRounds(t, 3)
	minReady := envInt(t, "E2E_MEASURE_MIN_READY", -1)
	h := setup(t)
	ctx := t.Context()
	h.waitSiteSlices(t)
	minReadyText := "-"
	if minReady >= 0 {
		minReadyText = strconv.Itoa(minReady)
		h.setMinReadySeconds(t, int32(minReady))
		t.Cleanup(func() { h.setMinReadySeconds(t, 0) })
	}
	rec := h.startRecorder(t, h.runName("rollout"), siteName, otherSiteName)
	slow := rec.startCalls("acme80", siteURL, "0.1")
	fast := rec.startCalls("acme81", siteAltURL, "0.02")
	// A round lasts from its change of the setting to its end, after the
	// round's quiet 15 s. The deferred tail prints the lines of the rounds
	// done, also when a later round fails the test.
	var done []handoverRound
	begun := 0
	defer func() {
		rec.finishHandovers(t, done, fmt.Sprintf("rollouts=%d min_ready=%s", begun, minReadyText), slow, fast)
	}()
	sleep(t, 5*time.Second)

	interval := probeInterval
	for i := 1; i <= rounds; i++ {
		if interval == probeInterval {
			interval = rolloutProbeInterval
		} else {
			interval = probeInterval
		}
		before := h.gatewayPodUIDs(t)
		from := rec.mark("rollout %d: set the probe interval to %s (minReadySeconds %s)", i, interval, minReadyText)
		begun++
		h.setProbeInterval(t, interval)
		if err := h.waitRollout(ctx); err != nil {
			rec.stop()
			h.dumpDiagnostics(t)
			t.Fatal(err)
		}
		rec.mark("rollout %d: done", i)
		after := h.gatewayPodUIDs(t)
		for node, uid := range before {
			if after[node] == uid {
				t.Errorf("rollout %d: the gateway pod on %s was not replaced", i, node)
			}
		}
		// The next rollout starts from the state a first one starts from: both
		// servers of acme ready, and the address states saved.
		h.waitSiteSlices(t)
		sleep(t, 15*time.Second)
		done = append(done, handoverRound{
			head: fmt.Sprintf("rollout round=%d min_ready=%s", i, minReadyText), from: from, to: time.Now(),
		})
	}
}

// handoverRound is a round of TestMeasureRollout or of forceHandovers that is
// done: the head of its line, and its time.
type handoverRound struct {
	head     string
	from, to time.Time
}

// handoverResult holds what the line of a round says: the hand-over of acme,
// and how many calls of the loops on port 80 and on port 81 failed in the
// round.
type handoverResult struct {
	handoverStats
	failed80, failed81 int
}

// finishHandovers ends TestMeasureRollout and forceHandovers, which defer it:
// by C90 the lines are the record, and a round that fails the test must not
// take the lines of the rounds done with it. It collects the two call loops
// against acme, prints the line of each of rounds (logRound), stops the
// recorder, and logs the loops' totals after totals and the spans of their
// failed calls. It returns the result of each of rounds.
func (r *recorder) finishHandovers(t *testing.T, rounds []handoverRound, totals string,
	slow, fast *callLoopRec) []handoverResult {
	t.Helper()
	slow.collect(r)
	fast.collect(r)
	results := make([]handoverResult, 0, len(rounds))
	for _, rd := range rounds {
		results = append(results, r.logRound(t, rd.head, rd.from, rd.to, slow, fast))
	}
	r.stop()
	t.Logf("measure: %s acme80_ok=%d acme80_failed=%d acme81_ok=%d acme81_failed=%d", totals, slow.ok,
		slow.failed, fast.ok, fast.failed)
	logFailSpans(t, slow)
	logFailSpans(t, fast)
	return results
}

// logRound prints the line of one round: head, the hand-over of acme from
// from to to, and the calls of the two loops that failed in it. It returns
// the same. A round whose line cannot be computed fails the test.
func (r *recorder) logRound(t *testing.T, head string, from, to time.Time, slow, fast *callLoopRec) handoverResult {
	t.Helper()
	stats := r.handover(siteName, from, to)
	failed80, total80, errs80 := slow.failedIn(from, to)
	failed81, total81, errs81 := fast.failedIn(from, to)
	switch {
	case stats.err != nil:
		t.Errorf("no measure line for %s: %v", head, stats.err)
	case total80 == 0 || total81 == 0:
		t.Errorf("no measure line for %s: the two loops made %d and %d calls in the round", head, total80, total81)
	default:
		t.Logf("measure: %s %s failed_80=%d failed_81=%d errors=%s", head, stats, failed80, failed81,
			errorCounts(errs80, errs81))
	}
	return handoverResult{handoverStats: stats, failed80: failed80, failed81: failed81}
}

// logFailSpans logs the failed calls of a loop as spans: failed calls less
// than 2 s apart belong to one span.
func logFailSpans(t *testing.T, c *callLoopRec) {
	t.Helper()
	var first, last time.Time
	n := 0
	errs := map[string]int{}
	flush := func() {
		if n == 0 {
			return
		}
		t.Logf("measure: %s: %d failed calls from %s to %s (%.0f ms), by error %v", c.label, n,
			first.Format("15:04:05.000"), last.Format("15:04:05.000"), ms(last.Sub(first)), errs)
		n, errs = 0, map[string]int{}
	}
	for _, call := range c.all {
		if call.ok {
			continue
		}
		if n > 0 && call.start.Sub(last) > 2*time.Second {
			flush()
		}
		if n == 0 {
			first = call.start
		}
		last = call.end
		n++
		errs[call.err]++
	}
	flush()
}

// setMinReadySeconds sets the DaemonSet's spec.minReadySeconds.
func (h *harness) setMinReadySeconds(t *testing.T, seconds int32) {
	t.Helper()
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"minReadySeconds": seconds}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.cs.AppsV1().DaemonSets(namespace).Patch(context.Background(), daemonSetName, types.MergePatchType,
		patch, metav1.PatchOptions{})
	if err != nil {
		t.Fatalf("set minReadySeconds of DaemonSet %s to %d: %v", daemonSetName, seconds, err)
	}
	t.Logf("measure: DaemonSet %s has spec.minReadySeconds %d", daemonSetName, seconds)
}

// The signs of a new pod that forceHandovers can wait for.
const (
	waitPodReady   = "pod-ready"
	waitSliceReady = "slice-ready"
)

// TestMeasureHandover replaces acme's two servers by hand, one right after
// the other, E2E_MEASURE_ROUNDS times (default 3), with forceHandovers, which
// prints a line per round. E2E_MEASURE_HANDOVER_WAIT names the new pod's sign
// that a round waits for (default pod-ready) before it deletes the second
// pod, and E2E_MEASURE_HANDOVER_DELAY_MS the time that it waits more. It is
// an experiment on the cause of a rollout's lost calls: the product's rollout
// is TestMeasureRollout's.
func TestMeasureHandover(t *testing.T) {
	rounds := measureRounds(t, 3)
	delay := time.Duration(envInt(t, "E2E_MEASURE_HANDOVER_DELAY_MS", 0)) * time.Millisecond
	waitFor := os.Getenv("E2E_MEASURE_HANDOVER_WAIT")
	if waitFor == "" {
		waitFor = waitPodReady
	}
	if waitFor != waitPodReady && waitFor != waitSliceReady {
		t.Fatalf("E2E_MEASURE_HANDOVER_WAIT=%q, want %s or %s", waitFor, waitPodReady, waitSliceReady)
	}
	h := setup(t)
	h.forceHandovers(t, rounds, waitFor, delay, func(t *testing.T) (*recorder, error) {
		t.Helper()
		return h.startRecorder(t, h.runName(fmt.Sprintf("handover-%s-%dms", waitFor, delay.Milliseconds())), siteName), nil
	})
}

// forceHandovers replaces acme's two servers by hand, one right after the
// other, rounds times, under two call loops against acme as
// TestMeasureRollout runs them. It scales the controller to 0 and sets the
// DaemonSet's update strategy to OnDelete, so that the order and the moment
// of each delete are the test's. It deletes worker-1's pod, waits for the new
// pod's sign waitFor, waits delay more, and deletes worker-3's pod; the next
// round takes the two in the other order. A round ends 15 s after both
// servers are ready again. start starts the recorder of the rounds: one that
// reads the caller's node too (startRecorder), or one of the API alone
// (tryRecorder), whose lines have no node_empty_ms. Its error fails the test.
//
//	pod-ready    the API shows the new pod Ready (what the DaemonSet waits for)
//	slice-ready  the API shows the new pod's endpoint of acme ready
//
// It returns the result of each round, and per round it prints
//
//	measure: handover round=<i> wait=<pod-ready|slice-ready> delay_ms=<n> <hand-over> failed_80=<n> ...
//
// with the keys of TestMeasureRollout's line. The loops run through all
// rounds and their calls are read when they have ended, so the lines and the
// results come after the last round. A round whose line cannot be computed
// fails the test. The controller and the update strategy are set back when
// the test ends.
func (h *harness) forceHandovers(t *testing.T, rounds int, waitFor string, delay time.Duration,
	start func(*testing.T) (*recorder, error)) (results []handoverResult) {
	t.Helper()
	ctx := t.Context()
	h.waitSiteSlices(t)

	if err := h.scaleController(ctx, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// The controller sets the update strategy back when it reconciles.
		if err := h.scaleController(context.Background(), controllerReplicas); err != nil {
			t.Errorf("scale the controller back: %v", err)
		}
	})
	h.patchDaemonSet(t, map[string]any{"spec": map[string]any{
		"updateStrategy": map[string]any{"type": string(appsv1.OnDeleteDaemonSetStrategyType), "rollingUpdate": nil},
	}})

	rec, err := start(t)
	if err != nil {
		t.Fatal(err)
	}
	slow := rec.startCalls("acme80", siteURL, "0.1")
	fast := rec.startCalls("acme81", siteAltURL, "0.02")
	// A round lasts from its first delete to its end, after the round's quiet
	// 15 s. The deferred tail prints the lines of the rounds done, also when a
	// later round fails the test.
	var done []handoverRound
	begun := 0
	defer func() {
		results = rec.finishHandovers(t, done,
			fmt.Sprintf("handovers=%d wait=%s delay=%s", begun, waitFor, delay), slow, fast)
	}()
	sleep(t, 5*time.Second)

	for i := 1; i <= rounds; i++ {
		first, second := h.worker1, h.worker3
		if i%2 == 0 {
			first, second = second, first
		}
		old := h.gatewayPodOn(t, first)
		from := rec.mark("handover %d: delete the pod %s on %s", i, old.Name, h.shortNode(first))
		begun++
		h.deletePodNow(t, old)
		fresh := h.waitNewPod(t, first, old.UID, 60*time.Second)
		var seen time.Time
		switch waitFor {
		case waitPodReady:
			seen = h.waitPodReadyFast(t, fresh.Name, 90*time.Second)
		case waitSliceReady:
			seen, _, err = h.waitSiteSlice(ctx, siteName, first, 20*time.Millisecond, 90*time.Second, "ready",
				func(s *discoveryv1.EndpointSlice) bool {
					return sliceReady(s) && s.Endpoints[0].Addresses[0] != old.Status.PodIP
				})
			if err != nil {
				t.Fatal(err)
			}
		}
		rec.add(seen, "test", "handover %d: saw %s of the new pod on %s", i, waitFor, h.shortNode(first))
		time.Sleep(time.Until(seen.Add(delay)))
		next := h.gatewayPodOn(t, second)
		rec.mark("handover %d: delete the pod %s on %s, %s after %s", i, next.Name, h.shortNode(second), delay, waitFor)
		h.deletePodNow(t, next)
		h.waitNewPod(t, second, next.UID, 60*time.Second)
		// Both servers ready again, and their address states saved, before
		// the next round.
		h.waitSiteSlices(t)
		rec.mark("handover %d: both servers of acme ready again", i)
		sleep(t, 15*time.Second)
		done = append(done, handoverRound{
			head: fmt.Sprintf("handover round=%d wait=%s delay_ms=%d", i, waitFor, delay.Milliseconds()),
			from: from, to: time.Now(),
		})
	}
	return results // set by the deferred tail
}

// patchDaemonSet merges patch into the gateway's DaemonSet.
func (h *harness) patchDaemonSet(t *testing.T, patch map[string]any) {
	t.Helper()
	raw, err := json.Marshal(patch)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.cs.AppsV1().DaemonSets(namespace).Patch(t.Context(), daemonSetName, types.MergePatchType, raw,
		metav1.PatchOptions{})
	if err != nil {
		t.Fatalf("patch DaemonSet %s with %s: %v", daemonSetName, raw, err)
	}
}

// deletePodNow deletes pod with its own grace period, as the DaemonSet
// controller does.
func (h *harness) deletePodNow(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	if err := h.cs.CoreV1().Pods(namespace).Delete(t.Context(), pod.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete pod %s: %v", pod.Name, err)
	}
}

// waitNewPod waits until node has a live gateway pod with another UID than
// old, and returns it.
func (h *harness) waitNewPod(t *testing.T, node string, old types.UID, timeout time.Duration) *corev1.Pod {
	t.Helper()
	var fresh *corev1.Pod
	err := wait.PollUntilContextTimeout(t.Context(), 50*time.Millisecond, timeout, true,
		func(ctx context.Context) (bool, error) {
			pods, err := h.gatewayPods(ctx, node)
			if err != nil {
				return false, nil
			}
			for i := range pods {
				if pods[i].DeletionTimestamp == nil && pods[i].UID != old {
					fresh = &pods[i]
					return true, nil
				}
			}
			return false, nil
		})
	if err != nil {
		t.Fatalf("no new gateway pod on %s within %s: %v", node, timeout, err)
	}
	return fresh
}

// waitPodReadyFast polls the pod every 20 ms until the API shows it Ready,
// and returns when it saw that.
func (h *harness) waitPodReadyFast(t *testing.T, name string, timeout time.Duration) time.Time {
	t.Helper()
	var seen time.Time
	err := wait.PollUntilContextTimeout(t.Context(), 20*time.Millisecond, timeout, true,
		func(ctx context.Context) (bool, error) {
			p, err := h.cs.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil || !podReady(p) {
				return false, nil
			}
			seen = time.Now()
			return true, nil
		})
	if err != nil {
		t.Fatalf("pod %s not ready within %s: %v", name, timeout, err)
	}
	return seen
}

const (
	// lagService names the Service of TestMeasureDataplaneLag and the prefix
	// of its slices.
	lagService = "lagprobe"
	// lagAddress is the address of the endpoint that the test changes. It
	// belongs to no pod.
	lagAddress = "10.244.250.2"
)

// TestMeasureDataplaneLag measures how long the caller's node takes to
// follow a change of an EndpointSlice, with nothing of the gateway involved:
// a Service without selector and two slices written by the test, one that
// stays ready and one that the test changes E2E_MEASURE_ROUNDS times (default
// 10) through the four changes a gateway pod's slice goes through: not ready
// (a pod withdraws), ready (a new pod's endpoint turns ready), deleted (a
// drain, or a dead member's slice) and created. The pauses between the
// changes are random, 1.5 s to 3 s, so that the changes fall on every phase
// of a periodic sync. The endpoints' addresses belong to no pod: no call is
// made. Per round the test prints
//
//	measure: lag round=<i> precede_ms=<n|-> not_ready_ms=<lo>..<hi> ready_ms=<lo>..<hi>
//	    deleted_ms=<lo>..<hi> created_ms=<lo>..<hi>
//
// on one line. The lag of a change counts from its watch event, and its
// bounds are strict (see nodeSample): lo to the start of the last sample of
// the node that showed the state before, hi to the end of the first sample
// that shows the change. A change that the node does not show before the next
// one fails the measurement, and so does a round in which a watch of the API
// listed again: the changes of that time carry the time of the list.
//
// E2E_MEASURE_LAG_PRECEDE_MS, when set, makes the test change a third slice
// of the Service that many milliseconds before each measured change: a node
// that applies changes at a limited rate has then just applied one.
func TestMeasureDataplaneLag(t *testing.T) {
	rounds := measureRounds(t, 10)
	precede := time.Duration(envInt(t, "E2E_MEASURE_LAG_PRECEDE_MS", -1)) * time.Millisecond
	h := newHarness(t)
	ctx := t.Context()
	h.recreateNamespace(t, namespace)
	svc := &corev1.Service{
		Name: lagService, Namespace: namespace,
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
			Name: portHTTP, Port: 80, Protocol: corev1.ProtocolTCP,
		}}},
	}
	if _, err := h.cs.CoreV1().Services(namespace).Create(ctx, svc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	slice := func(name, ip string, ready bool) *discoveryv1.EndpointSlice {
		return &discoveryv1.EndpointSlice{
			Name: name, Namespace: namespace,
			Labels:      map[string]string{discoveryv1.LabelServiceName: lagService},
			AddressType: discoveryv1.AddressTypeIPv4,
			Endpoints: []discoveryv1.Endpoint{{
				Addresses: []string{ip},
				Conditions: discoveryv1.EndpointConditions{
					Ready: new(ready), Serving: new(ready), Terminating: new(false),
				},
			}},
			Ports: []discoveryv1.EndpointPort{{
				Name: new(portHTTP), Port: new(int32(20000)), Protocol: new(corev1.ProtocolTCP),
			}},
		}
	}
	sl := h.cs.DiscoveryV1().EndpointSlices(namespace)
	const stays, changes, precedes = lagService + "-stays", lagService + "-changes", lagService + "-precedes"
	if _, err := sl.Create(ctx, slice(stays, "10.244.250.1", true), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := sl.Create(ctx, slice(changes, lagAddress, true), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	precedeText := "-"
	if precede >= 0 {
		precedeText = strconv.FormatInt(precede.Milliseconds(), 10)
		if _, err := sl.Create(ctx, slice(precedes, "10.244.250.3", true), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	rec := h.startRecorder(t, h.runName("lag"), lagService)
	sleep(t, 3*time.Second)

	// The four changes of a round, in their order: the key of the change's
	// lag in the round's line, whether the node holds the endpoint
	// afterwards, the watch event that shows the change, and the change.
	steps := []struct {
		key   string
		held  bool
		event func(apiEvent) bool
		apply func() error
	}{
		{"not_ready_ms", false, func(e apiEvent) bool { return e.verb == string(watch.Modified) && !e.ready },
			func() error {
				_, err := sl.Update(ctx, slice(changes, lagAddress, false), metav1.UpdateOptions{})
				return err
			}},
		{"ready_ms", true, func(e apiEvent) bool { return e.verb == string(watch.Modified) && e.ready },
			func() error {
				_, err := sl.Update(ctx, slice(changes, lagAddress, true), metav1.UpdateOptions{})
				return err
			}},
		{"deleted_ms", false, apiEvent.gone,
			func() error { return sl.Delete(ctx, changes, metav1.DeleteOptions{}) }},
		{"created_ms", true, func(e apiEvent) bool { return e.verb == string(watch.Added) },
			func() error {
				_, err := sl.Create(ctx, slice(changes, lagAddress, true), metav1.CreateOptions{})
				return err
			}},
	}
	precedesReady := true
	pause := func() {
		// 1.5 s to 3.0 s, from the clock's nanoseconds: no seed to keep.
		sleep(t, 1500*time.Millisecond+time.Duration(time.Now().UnixNano()%1500)*time.Millisecond)
		if precede < 0 {
			return
		}
		precedesReady = !precedesReady
		if _, err := sl.Update(ctx, slice(precedes, "10.244.250.3", precedesReady), metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		rec.mark("lag: changed the slice %s, %s before the next change", precedes, precede)
		time.Sleep(precede)
	}
	// A change's time lasts from its mark to the next change's.
	marks := make([]time.Time, 0, len(steps)*rounds+1)
	for i := 1; i <= rounds; i++ {
		for _, step := range steps {
			pause()
			marks = append(marks, rec.mark("lag %d: the change of %s", i, step.key))
			if err := step.apply(); err != nil {
				t.Fatal(err)
			}
		}
	}
	sleep(t, 3*time.Second)
	marks = append(marks, time.Now())

	key := lagService + ":" + portHTTP
	for i := range rounds {
		if err := rec.apiWatched(marks[len(steps)*i], marks[len(steps)*(i+1)]); err != nil {
			t.Errorf("no measure line for the lag's round %d: %v", i+1, err)
			continue
		}
		var line strings.Builder
		fmt.Fprintf(&line, "measure: lag round=%d precede_ms=%s", i+1, precedeText)
		complete := true
		for j, step := range steps {
			from, to := marks[len(steps)*i+j], marks[len(steps)*i+j+1]
			event, inAPI := rec.firstEvent(from, to, func(e apiEvent) bool {
				return e.kind == kindSlice && e.name == changes && step.event(e)
			})
			sample, onNode := rec.nodeShows(key, lagAddress, step.held, from, to)
			if !inAPI || !onNode {
				t.Errorf("no measure line for the lag's round %d: before the next change, the watch showed the "+
					"change of %s: %t, and the node: %t", i+1, step.key, inAPI, onNode)
				complete = false
				continue
			}
			fmt.Fprintf(&line, " %s=%d..%d", step.key, sample.prevStart.Sub(event.at).Milliseconds(),
				sample.end.Sub(event.at).Milliseconds())
		}
		if complete {
			t.Log(line.String())
		}
	}
	rec.stop()
}

// returningSite is a site of TestMeasureReturningNode: its name, its port 80
// as callers in the cluster reach it, its servers as shortNode names them,
// and the bodies of its peers.
type returningSite struct {
	name, url string
	servers   []string
	bodies    []string
}

// returningRound holds the times of a round of TestMeasureReturningNode: the
// pause of worker-4, its return, and the round's end, when every peer of the
// five sites had answered.
type returningRound struct{ paused, returned, end time.Time }

// TestMeasureReturningNode measures what a rollout of the gateway's
// DaemonSet costs a site whose two servers are a node that returns during the
// rollout and the node that the rollout takes next (K42). Each of its
// E2E_MEASURE_ROUNDS rounds (default 3) repeats TestRolloutWaitsForADownNode:
// it freezes worker-4 with docker pause, waits up to 120 s until the API
// shows worker-4's gateway pod with Ready false (K28), changes the probe
// interval, to 4 s and back to 3 s in turn, waits 60 s, unpauses worker-4
// (the return) and waits for the rollout's end. Besides acme and other it runs
// the sites pair-w1, pair-w2 and pair-w3 (C92): site pair-w<N> has one remote
// host whose interface wg0 dials worker-4 and whose wg1 dials worker-N, so
// one of them has both its servers out when the rollout takes worker-N while
// worker-4 has no ready pod. A call loop per site calls its port 80 every
// 100 ms. Per round the test prints
//
//	measure: returning-next round=<i> next=<worker-N|-> next_after_ms=<n|->
//
// next is the first node other than worker-4 whose gateway pod the
// DaemonSet deleted after the return, and next_after_ms the time from the
// return to that deletion. Both are "-" when the DaemonSet deleted no pod of
// another node before the round's end. Per round and site it prints
//
//	measure: returning round=<i> site=<name> servers=<worker-N,..> both_down_ms=<n> api_gap_ms=<n>
//	    node_empty_ms=<lo>..<hi> failed_pause=<n> failed_return=<n> calls=<n>
//
// on one line, with the site's own numbers. both_down_ms is the time in which
// none of the site's servers had a ready gateway pod (noneReady), api_gap_ms
// the longest time in which the API showed no ready endpoint of the site, and
// node_empty_ms the bounds of the longest time in which the caller's node held
// no backend of the site's port http (nodeEmpty), all three from the return
// to the round's end. failed_pause counts the site's failed calls from the
// pause to the return, failed_return those from the return to the round's
// end, and calls all of the site's calls in the round. The pause costs calls
// of its own until worker-4's slices are gone, which is the outage and not the
// rollout, so the two are counted apart (C93).
//
// A round ends when every peer of the five sites has answered a call, which
// must happen within 240 s of the rollout's end (C93). That is all the test
// asserts: it asserts nothing about a loss. A round whose time from the return
// to its end the reader of the caller's node did not watch, or in which a
// watch of the API listed again, prints no line and fails the measurement.
func TestMeasureReturningNode(t *testing.T) {
	rounds := measureRounds(t, 3)
	h := setup(t)
	ctx := t.Context()
	h.waitSiteSlices(t)
	sites := make([]returningSite, 0, 5)
	sites = append(sites,
		returningSite{siteName, siteURL, h.shortNodes([]string{h.worker1, h.worker3}),
			[]string{h.remoteA.body, h.remoteB.body}},
		returningSite{otherSiteName, otherURL, h.shortNodes([]string{h.worker4}), []string{h.remoteC.body}})
	// C92: per site pair-w<N> its host's letter, worker-N, and the tunnel
	// addresses of wg0 and wg1.
	for n, p := range []struct{ letter, node, wg0, wg1 string }{
		{"g", h.worker1, "10.33.0.50", "10.33.0.51"},
		{"h", h.worker2, "10.33.0.60", "10.33.0.61"},
		{"i", h.worker3, "10.33.0.70", "10.33.0.71"},
	} {
		name := fmt.Sprintf("pair-w%d", n+1)
		ho := newHost("dialin-remote-"+p.letter, "remote-"+p.letter,
			newIface(t, "wg0", h.worker4, p.wg0, "120"),
			newIface(t, "wg1", p.node, p.wg1, "121"))
		h.addHostSite(t, name, ho)
		sites = append(sites, returningSite{name, "http://" + name + "/", h.shortNodes([]string{h.worker4, p.node}),
			[]string{ho.ifaceBody(ho.ifaces[0]), ho.ifaceBody(ho.ifaces[1])}})
	}
	names := make([]string, 0, len(sites))
	for _, s := range sites {
		names = append(names, s.name)
	}
	rec := h.startRecorder(t, h.runName("returning"), names...)
	loops := make([]*callLoopRec, 0, len(sites))
	for _, s := range sites {
		loops = append(loops, rec.startCalls(s.name, s.url, "0.1"))
	}
	// The deferred tail prints the lines of the rounds done, also when a later
	// round fails the test: by C90 the lines are the record.
	times := make([]returningRound, 0, rounds)
	defer func() {
		for _, c := range loops {
			c.collect(rec)
		}
		for i, rd := range times {
			rec.logReturningRound(t, i+1, rd, sites, loops)
		}
		rec.stop()
		for _, c := range loops {
			logFailSpans(t, c)
		}
	}()
	sleep(t, 5*time.Second)

	// C93: a round's end state, every peer of the five sites answering,
	// comes within 240 s of the rollout's end.
	const endStateLimit = 240 * time.Second
	failPaused := h.failPaused(t, []string{h.worker4})
	interval := probeInterval
	for i := 1; i <= rounds; i++ {
		if interval == probeInterval {
			interval = rolloutProbeInterval
		} else {
			interval = probeInterval
		}
		down := h.gatewayPodOn(t, h.worker4)
		paused := rec.mark("returning %d: pause %s", i, h.shortNode(h.worker4))
		h.pauseNodes(t, h.worker4)
		notReady, err := h.waitPodNotReady(ctx, down, 120*time.Second)
		if err != nil {
			failPaused("returning round %d: %v", i, err)
		}
		rec.add(notReady, "test", "returning %d: the API shows pod %s with Ready false", i, down.Name)
		rec.mark("returning %d: set the probe interval to %s", i, interval)
		h.setProbeInterval(t, interval)
		sleep(t, 60*time.Second) // as TestRolloutWaitsForADownNode
		if err := unpauseNode(ctx, h.worker4); err != nil {
			t.Fatal(err)
		}
		returned := rec.mark("returning %d: %s unpaused", i, h.shortNode(h.worker4))
		if err := h.waitRollout(ctx); err != nil {
			rec.stop()
			h.dumpDiagnostics(t)
			t.Fatal(err)
		}
		rolledOut := rec.mark("returning %d: rollout done", i)
		t.Logf("returning %d: pod %s Ready false %.1fs after the pause, %s back %.1fs after the pause; rollout done "+
			"%.1fs after the return, at %s; every peer must answer within %s of that, by %s", i, down.Name,
			notReady.Sub(paused).Seconds(), h.shortNode(h.worker4), returned.Sub(paused).Seconds(),
			rolledOut.Sub(returned).Seconds(), clock(rolledOut), endStateLimit, clock(rolledOut.Add(endStateLimit)))
		// C93: the end state only.
		for _, s := range sites {
			for _, body := range s.bodies {
				if err := h.answerBy(ctx, s.url, body, rolledOut.Add(endStateLimit)); err != nil {
					rec.stop()
					h.dumpDiagnostics(t)
					t.Fatalf("returning %d: every peer must answer within %s of the rollout's end at %s: %v", i,
						endStateLimit, clock(rolledOut), err)
				}
			}
		}
		end := rec.mark("returning %d: every peer of the five sites answered", i)
		t.Logf("returning %d: every peer answered %.1fs after the return, %.1fs after the rollout's end", i,
			end.Sub(returned).Seconds(), end.Sub(rolledOut).Seconds())
		times = append(times, returningRound{paused: paused, returned: returned, end: end})
	}
}

// answerBy calls url from the caller pod every second until it answers
// body, as waitAnswer does, and returns an error when it has not by
// deadline.
func (h *harness) answerBy(ctx context.Context, url, body string, deadline time.Time) error {
	var (
		got string
		err error
	)
	poll := wait.PollUntilContextTimeout(ctx, time.Second, time.Until(deadline), true,
		func(ctx context.Context) (bool, error) {
			got, err = h.call(ctx, url)
			return err == nil && got == body, nil
		})
	if poll != nil {
		return fmt.Errorf("no answer %q from %s by %s (the last call: body %q, error %v)", body, url,
			clock(deadline), got, err)
	}
	return nil
}

// logReturningRound prints the lines of round round of
// TestMeasureReturningNode: the round's line returning-next, and the line of
// each site of sites with the calls of its loop of loops. A round in whose
// time from the return to its end a watch of the API listed again prints no
// line and fails the measurement: the numbers of the lines come from the
// watch.
func (r *recorder) logReturningRound(t *testing.T, round int, rd returningRound, sites []returningSite,
	loops []*callLoopRec) {
	t.Helper()
	if err := r.apiWatched(rd.returned, rd.end); err != nil {
		t.Errorf("no measure lines for returning round=%d: %v", round, err)
		return
	}
	t.Logf("measure: returning-next round=%d %s", round, r.nextTaken(rd))
	for j, s := range sites {
		r.logReturning(t, round, rd, s, loops[j])
	}
}

// logReturning prints the line of site s in round round of
// TestMeasureReturningNode, with the calls of its loop. A round whose time
// from the return to its end the reader of the caller's node did not watch,
// or in which the loop made no call in the pause or after the return, prints
// no line and fails the measurement.
func (r *recorder) logReturning(t *testing.T, round int, rd returningRound, s returningSite, calls *callLoopRec) {
	t.Helper()
	head := fmt.Sprintf("returning round=%d site=%s", round, s.name)
	if err := r.nodeWatched(s.name, portHTTP, rd.returned, rd.end); err != nil {
		t.Errorf("no measure line for %s: %v", head, err)
		return
	}
	failedPause, pauseCalls, _ := calls.failedIn(rd.paused, rd.returned)
	failedReturn, returnCalls, _ := calls.failedIn(rd.returned, rd.end)
	if pauseCalls == 0 || returnCalls == 0 {
		t.Errorf("no measure line for %s: the loop made %d calls in the pause and %d after the return", head,
			pauseCalls, returnCalls)
		return
	}
	down := r.noneReady(s.servers, rd.returned, rd.end)
	gap, _ := r.apiGap(s.name, rd.returned, rd.end)
	lo, hi := r.nodeEmpty(s.name, portHTTP, rd.returned, rd.end)
	t.Logf("measure: %s servers=%s both_down_ms=%d api_gap_ms=%d node_empty_ms=%d..%d failed_pause=%d "+
		"failed_return=%d calls=%d", head, strings.Join(s.servers, ","), down.Milliseconds(), gap.Milliseconds(),
		lo.Milliseconds(), hi.Milliseconds(), failedPause, failedReturn, pauseCalls+returnCalls)
}

// nextTaken returns the keys next and next_after_ms of a round of
// TestMeasureReturningNode: the first node other than worker-4 whose gateway
// pod the DaemonSet deleted after the return, and the time from the return to
// that deletion. Both are "-" when the DaemonSet deleted no pod of another
// node before the round's end.
func (r *recorder) nextTaken(rd returningRound) string {
	worker4 := r.h.shortNode(r.h.worker4)
	for _, d := range r.deletions(rd.returned, rd.end) {
		if d.node != worker4 {
			return fmt.Sprintf("next=%s next_after_ms=%d", d.node, d.at.Sub(rd.returned).Milliseconds())
		}
	}
	return "next=- next_after_ms=-"
}
