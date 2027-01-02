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
	"errors"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
)

// TestRestartRecovery restarts worker-1's gateway pod three times and requires
// remote A's datagram at the new pod within 16 s (risk 1) and the tunnel
// back within 18 s (risk 2), both counted from the takeover's start. After the
// first restart it watches the tunnel through the gateway's first rekey.
func TestRestartRecovery(t *testing.T) {
	h := setup(t)
	for i := 1; i <= 3; i++ {
		// With a young session the remote does not rekey on its own within
		// the budget, so only the takeover can bring the tunnel back.
		p := h.waitHandshakeYoungerThan(t, 10*time.Second, 130*time.Second)
		h.waitAddressStateListsPeer(t, p)
		old := h.gatewayPodOn(t, h.worker1)
		h.followLogs(t, old)
		deletedAt := time.Now()
		h.deletePod(t, old)
		h.waitPodGone(t, old)
		// p's handshake is still the last one at the delete: the next is a
		// rekey, 120 s after it.
		t.Logf("restart %d: handshake %s was %.1fs old at the delete; old pod %s gone %.1fs after delete",
			i, clock(p.LastHandshake), deletedAt.Sub(p.LastHandshake).Seconds(), old.Name, time.Since(deletedAt).Seconds())
		pod := h.waitNewRunningPod(t, h.worker1, old.UID)
		t.Logf("restart %d: pod IP %s -> %s", i, old.Status.PodIP, pod.Status.PodIP)
		st := h.waitTakeoverDone(t, pod, 240*time.Second)
		h.requireSameContainer(t, pod)
		if len(st.Takeover.Peers) != 1 || st.Takeover.Peers[0].PublicKey != h.remoteA.pub.String() {
			h.dumpDiagnostics(t)
			t.Fatalf("restart %d: the takeover listed %+v, want only remote A %s (status %+v)",
				i, st.Takeover.Peers, h.remoteA.pub, st)
		}
		tp := st.Takeover.Peers[0]
		t.Logf("restart %d: source after %.1fs, recovered after %.1fs, %.1fs after delete",
			i, tp.SourceAfterSeconds, tp.AfterSeconds, time.Since(deletedAt).Seconds())
		if !tp.SourceSeen || tp.SourceAfterSeconds > 16 {
			h.dumpDiagnostics(t)
			t.Fatalf("restart %d: no datagram reached the new pod within 16 s (risk 1: stale conntrack or no delivery)", i)
		}
		if !tp.Recovered || tp.AfterSeconds > 18 {
			h.dumpDiagnostics(t)
			t.Fatalf("restart %d: datagram arrived but no tunnel within 18 s (risk 2: listen-first or NAT path)", i)
		}
		if i == 1 {
			h.watchStable(t, pod, 240*time.Second)
		}
	}
}

// TestRestartWithoutTakeover is the control case: with the takeover off, a
// restart must not bring the tunnel back within 30 s, or the measurement above
// cannot tell the takeover from the remote's own timers. The tunnel must come
// back later on the remote's timers, or the remote was not there to recover.
func TestRestartWithoutTakeover(t *testing.T) {
	h := setup(t)
	t.Cleanup(func() {
		// t.Context() has ended by now.
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		if err := h.setTakeover(ctx, true); err != nil {
			t.Errorf("restore the takeover: %v", err)
		}
	})
	if err := h.setTakeover(t.Context(), false); err != nil {
		t.Fatal(err)
	}

	// The rollout restarted worker-1's pod without a takeover; only a
	// handshake the remote starts on its own brings the tunnel back.
	p := h.waitProbeOK(t, 240*time.Second)
	started := containerStartedAt(t, h.gatewayPodOn(t, h.worker1))
	t.Logf("control: tunnel back on the remote's timers after the rollout: "+
		"handshake %s, %.0fs after the container started", clock(p.LastHandshake), p.LastHandshake.Sub(started).Seconds())

	p = h.waitHandshakeYoungerThan(t, 10*time.Second, 130*time.Second)
	h.waitAddressStateListsPeer(t, p)
	old := h.gatewayPodOn(t, h.worker1)
	h.followLogs(t, old)
	deletedAt := time.Now()
	h.deletePod(t, old)
	h.waitPodGone(t, old)
	t.Logf("control: handshake %s was %.1fs old at the delete; old pod %s gone %.1fs after delete",
		clock(p.LastHandshake), deletedAt.Sub(p.LastHandshake).Seconds(), old.Name, time.Since(deletedAt).Seconds())
	pod := h.waitNewRunningPod(t, h.worker1, old.UID)
	t.Logf("control: pod IP %s -> %s", old.Status.PodIP, pod.Status.PodIP)
	h.requireNoRecovery(t, pod, 30*time.Second)

	// The window proves something only if the remote and its path were up:
	// then the remote's own timers bring the tunnel back later.
	p, err := h.pollPeer(t.Context(), pod, 240*time.Second, func(p gateway.PeerStatus) bool { return p.ProbeOK })
	if err != nil {
		t.Logf("control: last peer status %+v: %v", p, err)
		h.dumpDiagnostics(t)
		t.Fatalf("control case: the tunnel did not come back on the remote's timers; " +
			"the remote or its path is down, so the control proves nothing")
	}
	t.Logf("control: tunnel back on the remote's timers %.0f s after the container started",
		p.LastHandshake.Sub(containerStartedAt(t, pod)).Seconds())
	h.requireSameContainer(t, pod)
}

// pollPeer polls pod's status every second until cond holds for remote A
// and returns remote A's status then. After timeout it returns the last
// status it read and an error.
func (h *harness) pollPeer(ctx context.Context, pod *corev1.Pod, timeout time.Duration,
	cond func(gateway.PeerStatus) bool) (gateway.PeerStatus, error) {
	var (
		last    gateway.PeerStatus
		lastErr error
	)
	err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		p, err := h.peerStatus(ctx, pod)
		if err != nil {
			lastErr = err
			return false, nil
		}
		last, lastErr = p, nil
		return cond(p), nil
	})
	if err != nil {
		return last, fmt.Errorf("%w (last error %v)", err, lastErr)
	}
	return last, nil
}

// waitPeer polls the status of worker-1's gateway every second until cond
// holds for remote A, and returns remote A's status then.
func (h *harness) waitPeer(t *testing.T, timeout time.Duration, what string,
	cond func(gateway.PeerStatus) bool) gateway.PeerStatus {
	t.Helper()
	pod := h.gatewayPodOn(t, h.worker1)
	p, err := h.pollPeer(t.Context(), pod, timeout, cond)
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("gateway pod %s on %s did not report %s within %s (last peer status %+v): %v",
			pod.Name, h.worker1, what, timeout, p, err)
	}
	return p
}

func (h *harness) waitProbeOK(t *testing.T, timeout time.Duration) gateway.PeerStatus {
	t.Helper()
	return h.waitPeer(t, timeout, "probeOK", func(p gateway.PeerStatus) bool { return p.ProbeOK })
}

// waitHandshakeYoungerThan waits until worker-1's gateway reports a handshake
// with remote A younger than age.
//
//nolint:unparam // the age is the caller's condition; the tests so far all need 10 s
func (h *harness) waitHandshakeYoungerThan(t *testing.T, age, timeout time.Duration) gateway.PeerStatus {
	t.Helper()
	return h.waitPeer(t, timeout, "a handshake younger than "+age.String(), func(p gateway.PeerStatus) bool {
		return !p.LastHandshake.IsZero() && time.Since(p.LastHandshake) < age
	})
}

// waitAddressStateListsPeer waits until worker-1's address state holds
// remote A with the endpoint and at least the handshake of p, so the next pod
// lists remote A for its takeover.
func (h *harness) waitAddressStateListsPeer(t *testing.T, p gateway.PeerStatus) {
	t.Helper()
	name := addrstate.ConfigMapName(h.gateway, h.worker1IP)
	var (
		last    addrstate.PeerState
		lastErr error
	)
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, 30*time.Second, true,
		func(ctx context.Context) (bool, error) {
			cm, err := h.cs.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				lastErr = err
				return false, nil
			}
			var st addrstate.State
			if err := json.Unmarshal([]byte(cm.Data["state.json"]), &st); err != nil {
				lastErr = err
				return false, nil
			}
			lastErr = errors.New("remote A not listed")
			for _, ps := range st.Peers {
				if ps.PublicKey == h.remoteA.pub.String() {
					last, lastErr = ps, nil
					return ps.Endpoint == p.Endpoint && !ps.LastHandshake.Before(p.LastHandshake), nil
				}
			}
			return false, nil
		})
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("address state %s does not list remote A with endpoint %s and handshake %s within 30 s "+
			"(last entry %+v, last error %v)", name, p.Endpoint, clock(p.LastHandshake), last, lastErr)
	}
}

// gatewayPodOn returns the gateway pod on node that is not terminating.
func (h *harness) gatewayPodOn(t *testing.T, node string) *corev1.Pod {
	t.Helper()
	pods, err := h.gatewayPods(t.Context(), node)
	if err != nil {
		t.Fatal(err)
	}
	var live []corev1.Pod
	for _, p := range pods {
		if p.DeletionTimestamp == nil {
			live = append(live, p)
		}
	}
	if len(live) != 1 {
		t.Fatalf("%d live gateway pods on %s, want 1", len(live), node)
	}
	return &live[0]
}

// deletePod deletes pod with the default grace period.
func (h *harness) deletePod(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	err := h.cs.CoreV1().Pods(namespace).Delete(t.Context(), pod.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &pod.UID},
	})
	if err != nil {
		t.Fatalf("delete pod %s: %v", pod.Name, err)
	}
}

// waitPodGone polls every 250 ms until the pod object is gone.
func (h *harness) waitPodGone(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	err := wait.PollUntilContextTimeout(t.Context(), 250*time.Millisecond, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			p, err := h.cs.CoreV1().Pods(namespace).Get(ctx, pod.Name, metav1.GetOptions{})
			return apierrors.IsNotFound(err) || (err == nil && p.UID != pod.UID), nil
		})
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("pod %s not gone within 2 min: %v", pod.Name, err)
	}
}

// waitNewRunningPod waits for a gateway pod on node other than oldUID whose
// gateway container runs. The returned pod records that container's restart
// count and start time for requireSameContainer; the container must not have
// restarted yet.
func (h *harness) waitNewRunningPod(t *testing.T, node string, oldUID types.UID) *corev1.Pod {
	t.Helper()
	var (
		pod     *corev1.Pod
		lastErr error
	)
	err := wait.PollUntilContextTimeout(t.Context(), 500*time.Millisecond, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			pods, err := h.gatewayPods(ctx, node)
			lastErr = err
			if err != nil {
				return false, nil
			}
			for i, p := range pods {
				if p.UID != oldUID && p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodRunning &&
					p.Status.PodIP != "" && !containerRunningSince(&p).IsZero() {
					pod = &pods[i]
					return true, nil
				}
			}
			return false, nil
		})
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("no new running gateway pod on %s within 2 min: %v (last list error %v)", node, err, lastErr)
	}
	if c := gatewayContainer(pod); c.RestartCount != 0 {
		h.dumpDiagnostics(t)
		t.Fatalf("gateway container of the new pod %s restarted %d times before it was seen running",
			pod.Name, c.RestartCount)
	}
	return pod
}

// requireSameContainer fails the test when pod's gateway container is no
// longer the one waitNewRunningPod recorded. A restarted container reports a
// fresh takeover whose times count from its own start, so it would hide a
// failed one.
func (h *harness) requireSameContainer(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	cur, err := h.cs.CoreV1().Pods(namespace).Get(t.Context(), pod.Name, metav1.GetOptions{})
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("get pod %s to check its gateway container: %v", pod.Name, err)
	}
	was, now := gatewayContainer(pod), gatewayContainer(cur)
	if now.RestartCount != was.RestartCount || !containerRunningSince(cur).Equal(containerRunningSince(pod)) {
		h.dumpDiagnostics(t)
		t.Fatalf("gateway container of pod %s restarted: restart count %d -> %d, running since %s -> %s",
			pod.Name, was.RestartCount, now.RestartCount, containerRunningSince(pod), containerRunningSince(cur))
	}
}

// waitTakeoverDone polls pod's status every second until its takeover is done.
func (h *harness) waitTakeoverDone(t *testing.T, pod *corev1.Pod, timeout time.Duration) gateway.Status {
	t.Helper()
	var (
		last    gateway.Status
		lastErr error
	)
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		st, err := h.status(ctx, pod)
		if err != nil {
			lastErr = err
			return false, nil
		}
		last, lastErr = st, nil
		return st.Takeover.Done, nil
	})
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("takeover of pod %s not done within %s (last status %+v, last error %v)",
			pod.Name, timeout, last, lastErr)
	}
	return last
}

// watchStable polls pod's status every 5 s for d. Every poll must see ProbeOK
// and a ProbeAt later than the poll before; two failed probe rounds in a row
// fail the test, and so do two failed status reads in a row. It logs every
// change of LastHandshake: after a takeover the gateway is the initiator, so a
// change about 120 s after the takeover is its own rekey, which the tunnel
// must survive.
func (h *harness) watchStable(t *testing.T, pod *corev1.Pod, d time.Duration) {
	t.Helper()
	first, err := h.peerStatus(t.Context(), pod)
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("watchStable: %v", err)
	}
	t.Logf("watchStable: start: handshake %s (%.1fs old), endpoint %s, probeOK %t",
		clock(first.LastHandshake), time.Since(first.LastHandshake).Seconds(), first.Endpoint, first.ProbeOK)
	prev := first
	changes, failed, readErrs := 0, 0, 0
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for end := time.Now().Add(d); time.Now().Before(end); {
		select {
		case <-t.Context().Done():
			t.Fatal("watchStable: test ended")
		case <-tick.C:
		}
		p, err := h.peerStatus(t.Context(), pod)
		if err != nil {
			// A failed read says nothing about the probes; it neither counts
			// as a failed probe round nor ends a run of them.
			readErrs++
			t.Logf("watchStable: status read failed: %v", err)
			if readErrs >= 2 {
				h.dumpDiagnostics(t)
				t.Fatalf("watchStable: two status reads in a row failed: %v", err)
			}
			continue
		}
		readErrs = 0
		if !p.ProbeOK || !p.ProbeAt.After(prev.ProbeAt) {
			failed++
			t.Logf("watchStable: failed round: probeOK %t, probeAt %s, previous probeAt %s",
				p.ProbeOK, clock(p.ProbeAt), clock(prev.ProbeAt))
		} else {
			failed = 0
		}
		if failed >= 2 {
			h.dumpDiagnostics(t)
			t.Fatalf("watchStable: two failed probe rounds in a row")
		}
		if !p.LastHandshake.Equal(prev.LastHandshake) {
			changes++
			t.Logf("watchStable: handshake %s -> %s, %.1fs after the takeover's handshake",
				clock(prev.LastHandshake), clock(p.LastHandshake), p.LastHandshake.Sub(first.LastHandshake).Seconds())
		}
		prev = p
	}
	if changes == 0 {
		h.dumpDiagnostics(t)
		t.Fatalf("watchStable: no new handshake within %s, so the tunnel was not watched through a rekey", d)
	}
	t.Logf("watchStable: probeOK held for %s through %d handshake change(s)", d, changes)
	h.requireSameContainer(t, pod)
}

// requireNoRecovery fails the test when pod's gateway reports a handshake or
// ProbeOK for remote A within d after its container started. ProbeOK alone
// could miss a handshake by up to one probe round and its timeout. A status
// without remote A does not count as a read.
func (h *harness) requireNoRecovery(t *testing.T, pod *corev1.Pod, d time.Duration) {
	t.Helper()
	// startedAt has whole seconds; one more second covers the truncation.
	end := containerStartedAt(t, pod).Add(d + time.Second)
	reads := 0
	var last gateway.Status
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for time.Now().Before(end) {
		st, err := h.status(t.Context(), pod)
		if p, ok := findPeer(st, h.remoteA.pub); err == nil && ok {
			reads++
			last = st
			if p.ProbeOK || !p.LastHandshake.IsZero() {
				t.Logf("control: status %+v", st)
				h.dumpDiagnostics(t)
				t.Fatalf("control case recovered without takeover; the test cannot tell the mechanism apart")
			}
		}
		select {
		case <-t.Context().Done():
			t.Fatal("control: test ended")
		case <-tick.C:
		}
	}
	if reads == 0 {
		h.dumpDiagnostics(t)
		t.Fatalf("control: no status of pod %s read within %s after its container started", pod.Name, d)
	}
	t.Logf("control: no handshake and probeOK false for %s after the container started "+
		"(%d status reads; takeover done %t, listed %d, recovered %d; last peer status %+v)",
		d, reads, last.Takeover.Done, last.Takeover.Listed, last.Takeover.Recovered, last.Peers)
	h.requireSameContainer(t, pod)
}

// containerStartedAt returns when pod's gateway container started; the API
// has whole seconds.
func containerStartedAt(t *testing.T, pod *corev1.Pod) time.Time {
	t.Helper()
	started := containerRunningSince(pod)
	if started.IsZero() {
		t.Fatalf("pod %s: gateway container not running", pod.Name)
	}
	return started
}

// gatewayContainer returns the status of pod's gateway container, the zero
// status when the pod reports none.
func gatewayContainer(pod *corev1.Pod) corev1.ContainerStatus {
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name == gatewayContainerName {
			return cs
		}
	}
	return corev1.ContainerStatus{}
}

// containerRunningSince returns when pod's gateway container started, zero
// while it does not run.
func containerRunningSince(pod *corev1.Pod) time.Time {
	if r := gatewayContainer(pod).State.Running; r != nil {
		return r.StartedAt.Time
	}
	return time.Time{}
}

// clock formats a timestamp from the gateway's status for the log.
func clock(ts time.Time) string {
	if ts.IsZero() {
		return "never"
	}
	return ts.Format("15:04:05.000")
}
