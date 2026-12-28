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
	sleep(t, 5*time.Second)

	interval := probeInterval
	// A round lasts from its change of the setting to the next round's.
	starts := make([]time.Time, 0, rounds+1)
	for i := 1; i <= rounds; i++ {
		if interval == probeInterval {
			interval = rolloutProbeInterval
		} else {
			interval = probeInterval
		}
		before := h.gatewayPodUIDs(t)
		starts = append(starts, rec.mark("rollout %d: set the probe interval to %s (minReadySeconds %s)", i, interval,
			minReadyText))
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
	}
	starts = append(starts, time.Now())
	slow.collect(rec)
	fast.collect(rec)
	for i := range rounds {
		rec.logRound(t, fmt.Sprintf("rollout round=%d min_ready=%s", i+1, minReadyText), starts[i], starts[i+1],
			slow, fast)
	}
	rec.stop()
	t.Logf("measure: rollouts=%d min_ready=%s acme80_ok=%d acme80_failed=%d acme81_ok=%d acme81_failed=%d",
		rounds, minReadyText, slow.ok, slow.failed, fast.ok, fast.failed)
	logFailSpans(t, slow)
	logFailSpans(t, fast)
}

// logRound prints the line of one round: head, the hand-over of acme from
// from to to, and the calls of the two loops that failed in it. A round
// whose line cannot be computed fails the measurement.
func (r *recorder) logRound(t *testing.T, head string, from, to time.Time, slow, fast *callLoopRec) {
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

// The signs of a new pod that TestMeasureHandover can wait for.
const (
	waitPodReady   = "pod-ready"
	waitSliceReady = "slice-ready"
)

// TestMeasureHandover replaces acme's two servers by hand, one right after
// the other, E2E_MEASURE_ROUNDS times (default 3). It scales the controller
// to 0 and sets the DaemonSet's update strategy to OnDelete, so that the
// order and the moment of each delete are the measurement's. It deletes
// worker-1's pod, waits for the new pod's sign named by
// E2E_MEASURE_HANDOVER_WAIT, waits E2E_MEASURE_HANDOVER_DELAY_MS more, and
// deletes worker-3's pod; the next round takes the two in the other order.
//
//	pod-ready    the API shows the new pod Ready (what the DaemonSet waits for)
//	slice-ready  the API shows the new pod's endpoint of acme ready
//
// Per round it prints
//
//	measure: handover round=<i> wait=<pod-ready|slice-ready> delay_ms=<n> <hand-over> failed_80=<n> ...
//
// with the keys of TestMeasureRollout's line. It is an experiment on the
// cause of a rollout's lost calls: the product's rollout is
// TestMeasureRollout's. The controller and the update strategy are set back
// when it ends.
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

	rec := h.startRecorder(t, h.runName(fmt.Sprintf("handover-%s-%dms", waitFor, delay.Milliseconds())), siteName)
	slow := rec.startCalls("acme80", siteURL, "0.1")
	fast := rec.startCalls("acme81", siteAltURL, "0.02")
	sleep(t, 5*time.Second)

	// A round lasts from its first delete to the next round's.
	starts := make([]time.Time, 0, rounds+1)
	for i := 1; i <= rounds; i++ {
		first, second := h.worker1, h.worker3
		if i%2 == 0 {
			first, second = second, first
		}
		old := h.gatewayPodOn(t, first)
		starts = append(starts, rec.mark("handover %d: delete the pod %s on %s", i, old.Name, h.shortNode(first)))
		h.deletePodNow(t, old)
		fresh := h.waitNewPod(t, first, old.UID, 60*time.Second)
		var seen time.Time
		switch waitFor {
		case waitPodReady:
			seen = h.waitPodReadyFast(t, fresh.Name, 90*time.Second)
		case waitSliceReady:
			var err error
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
	}
	starts = append(starts, time.Now())
	slow.collect(rec)
	fast.collect(rec)
	for i := range rounds {
		rec.logRound(t, fmt.Sprintf("handover round=%d wait=%s delay_ms=%d", i+1, waitFor, delay.Milliseconds()),
			starts[i], starts[i+1], slow, fast)
	}
	rec.stop()
	t.Logf("measure: handovers=%d wait=%s delay=%s acme80_ok=%d acme80_failed=%d acme81_ok=%d acme81_failed=%d",
		rounds, waitFor, delay, slow.ok, slow.failed, fast.ok, fast.failed)
	logFailSpans(t, slow)
	logFailSpans(t, fast)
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
// one fails the measurement.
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
