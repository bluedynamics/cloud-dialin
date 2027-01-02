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

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// The two tests below pin what kube-proxy's connection tracking does to a
// gateway pod that is not Ready yet (C106). kube-proxy deletes the UDP flows
// of every Service's endpoints that do not serve, whenever a Service with a
// UDP port changes its endpoints (K43), but leaves a Service alone that has no
// serving endpoint at all (K47).

// TestRestartRecoveryOfTheOnlyPod restarts the pod of a gateway with one
// node twice, under the bounds of TestRestartRecovery: the remote's datagram
// at the new pod within 16 s and the tunnel back within 18 s, both counted
// from the takeover's start. No other pod serves the gateway's Service while
// the new one is not Ready, so the node's flow to the old pod's address must
// go without one (K47). A restart that misses a bound does not end the test:
// the second then shows whether the first was a single event.
func TestRestartRecoveryOfTheOnlyPod(t *testing.T) {
	h := setup(t).soloGateway(t) // the view: worker1 and remoteA are the second gateway's
	defer h.dumpIfFailed(t)
	for i := 1; i <= 2; i++ {
		// A young session, as in TestRestartRecovery.
		p := h.waitHandshakeYoungerThan(t, 10*time.Second, 130*time.Second)
		h.waitAddressStateListsPeer(t, p)
		old := h.gatewayPodOn(t, h.worker1)
		h.followLogs(t, old)
		deletedAt := time.Now()
		h.deletePod(t, old)
		h.waitPodGone(t, old)
		pod := h.waitNewRunningPod(t, h.worker1, old.UID)
		t.Logf("only pod, restart %d: old pod gone and the new one running %.1fs after the delete, pod IP %s -> %s",
			i, time.Since(deletedAt).Seconds(), old.Status.PodIP, pod.Status.PodIP)
		tk := h.waitTakeoverDone(t, pod, 240*time.Second).Takeover
		h.requireSameContainer(t, pod)
		if len(tk.Peers) != 1 || tk.Peers[0].PublicKey != h.remoteA.pub.String() {
			t.Fatalf("only pod, restart %d: the takeover listed %+v, want only the remote %s", i, tk.Peers, h.remoteA.pub)
		}
		tp := tk.Peers[0]
		t.Logf("only pod, restart %d: source seen %t after %.1fs, recovered %t after %.1fs", i,
			tp.SourceSeen, tp.SourceAfterSeconds, tp.Recovered, tp.AfterSeconds)
		switch {
		case !tp.SourceSeen || tp.SourceAfterSeconds > 16:
			t.Errorf("only pod, restart %d: no datagram reached the new pod within 16 s of the takeover's start "+
				"(seen %t, after %.1fs), as when the remote's flow still goes to the old pod's address (K47)",
				i, tp.SourceSeen, tp.SourceAfterSeconds)
		case !tp.Recovered || tp.AfterSeconds > 18:
			t.Errorf("only pod, restart %d: the remote's datagram arrived after %.1fs, but no tunnel within 18 s "+
				"(recovered %t, after %.1fs)", i, tp.SourceAfterSeconds, tp.Recovered, tp.AfterSeconds)
		}
	}
}

// tunnelsWatch is how long a round of
// TestRestartingPodKeepsItsTunnelsBeforeReady watches the tunnels after the
// bystander's change. A remote whose flow is gone sends by itself after 10 or
// 15 s; only then does the pod see the port that the node gives the remote's
// new flow (K45).
const tunnelsWatch = 20 * time.Second

// openTakeoverLimit is how long a round waits, from the new pod's start,
// until it can change the bystander. After that time the takeover's deadline
// lets the pod turn Ready.
const openTakeoverLimit = 30 * time.Second

// TestRestartingPodKeepsItsTunnelsBeforeReady restarts worker-4's gateway pod
// twice while remote C is cut off, so that the takeover stays open and the
// new pod is not Ready although its other three peers, one of each site of
// C92, are back. Then an unrelated Service with a UDP port changes its
// endpoint. In the next 20 s no call to the three sites may fail, at least a
// quarter of each site's calls must go through the restarted pod, and the
// pod's endpoints of the three peers must stay as they were: a deleted flow
// costs calls and changes the endpoint (K45). A round in which the pod was
// Ready or the three peers were not back before the change has tested nothing
// and says so.
//
// A round that fails ends the test: the remotes' changed ports would keep
// the next round's takeover from recovering the three peers (K45).
func TestRestartingPodKeepsItsTunnelsBeforeReady(t *testing.T) {
	h := setup(t)
	pairs := h.addPairSites(t)
	h.createBystander(t)
	defer func() {
		if !t.Failed() {
			return
		}
		for _, p := range pairs {
			logHost(t.Context(), t, p.host)
		}
		h.restarting(t, h.worker4).dumpDiagnostics(t)
	}()
	for round := 1; round <= 2; round++ {
		h.changeBystanderBeforeReady(t, round, pairs)
	}
}

// changeBystanderBeforeReady is one round of
// TestRestartingPodKeepsItsTunnelsBeforeReady.
func (h *harness) changeBystanderBeforeReady(t *testing.T, round int, pairs []pairSite) {
	t.Helper()
	ctx := t.Context()
	notRun := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("round %d: not run, which says nothing about the tunnels of a pod that is not Ready: %v", round, err)
		}
	}
	back := make([]wgdev.Key, 0, len(pairs)) // worker-4's peers that come back before the change
	for _, p := range pairs {
		back = append(back, p.host.ifaces[0].pub)
	}
	old := h.gatewayPodOn(t, h.worker4)
	notRun(h.waitPeersPass(ctx, old, append(slices.Clone(back), h.remoteC.pub)))

	h.followLogs(t, old)
	heal := h.dropBetween(t, h.remoteC, h.worker4)
	deletedAt := time.Now()
	h.deletePod(t, old)
	pod := h.waitNewRunningPod(t, h.worker4, old.UID)
	deadline := time.Now().Add(openTakeoverLimit)
	notRun(h.waitTakeoverOpen(ctx, pod, deadline))
	// The calls tell something about the pod only once they reach it: its
	// slices are ready and the caller's node has them when wg0 answers.
	for _, p := range pairs {
		_, _, err := h.callsSettleIn(ctx, p.url, []string{p.host.ifaceBody(p.host.ifaces[0])}, 1, deadline)
		notRun(err)
	}
	stops := make([]func() (int, int, map[string]int), 0, len(pairs))
	for _, p := range pairs {
		stops = append(stops, h.startCallsTo(t, p.url))
	}

	before, err := h.takeoverOpen(ctx, pod)
	notRun(err)
	changedAt := time.Now()
	h.changeBystander(t, round)
	t.Logf("round %d: changed the endpoint of the Service %s %.1fs after the delete; pod %s is not Ready, %d of %d "+
		"listed peers recovered", round, bystanderName, changedAt.Sub(deletedAt).Seconds(), pod.Name,
		before.Takeover.Recovered, before.Takeover.Listed)
	sleep(t, tunnelsWatch)

	after, err := h.status(ctx, pod)
	if err != nil {
		t.Fatalf("round %d: no status of pod %s after the change: %v", round, pod.Name, err)
	}
	h.logReadySince(t, round, pod, changedAt)
	for i, p := range pairs {
		ok, failed, bodies := stops[i]()
		wg0 := bodies[p.host.ifaceBody(p.host.ifaces[0])]
		t.Logf("round %d: %s: %d calls answered, %d of them by wg0 through the restarted pod, %d failed", round, p.name,
			ok, wg0, failed)
		if failed > 0 {
			t.Errorf("round %d: %d calls to %s failed after the change of an unrelated UDP Service, want none (K45)",
				round, failed, p.name)
		}
		// The site's second server answers the calls that the restarted pod
		// does not get, so calls without a failure alone do not show that the
		// pod served any.
		// The healthy state is an even split between the two servers; half of
		// that share, a quarter of the calls, is more than the few calls
		// before the change and leaves room for the split's chance. A tunnel
		// that is away for a part of the watch only can stay above it; the
		// failed calls show that one.
		switch {
		case ok == 0:
			t.Errorf("round %d: no call to %s was answered", round, p.name)
		case 4*wg0 < ok:
			t.Errorf("round %d: wg0 answered %d of %d calls to %s, want at least a quarter: too few of the "+
				"calls went through the restarted pod", round, wg0, ok, p.name)
		}
	}
	for i, p := range pairs {
		was, _ := findPeer(before, back[i])
		is, _ := findPeer(after, back[i])
		t.Logf("round %d: the pod's endpoint of %s's peer %s: %s before the change, %s after it", round, p.name,
			was.Address, was.Endpoint, is.Endpoint)
		if is.Endpoint != was.Endpoint {
			t.Errorf("round %d: the pod's endpoint of %s's peer %s changed from %s to %s, though the remote did not "+
				"move (K45)", round, p.name, was.Address, was.Endpoint, is.Endpoint)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	heal()
}

// waitPeersPass waits until pod is Ready and its status shows each peer of
// pubs with ProbeOK, so that the pod leaves them all to the next one's
// takeover. After the heal of a cut-off remote that can take until the
// remote's own timers bring its tunnel back.
func (h *harness) waitPeersPass(ctx context.Context, pod *corev1.Pod, pubs []wgdev.Key) error {
	const timeout = 240 * time.Second
	var problem error
	err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		problem = h.peersPassProblem(ctx, pod, pubs)
		return problem == nil, nil
	})
	if err != nil {
		return fmt.Errorf("pod %s on %s does not pass its probes of the four peers within %s: %w (last: %v)",
			pod.Name, pod.Spec.NodeName, timeout, err, problem)
	}
	return nil
}

func (h *harness) peersPassProblem(ctx context.Context, pod *corev1.Pod, pubs []wgdev.Key) error {
	cur, err := h.cs.CoreV1().Pods(namespace).Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if !podReady(cur) {
		return fmt.Errorf("pod %s is not Ready", pod.Name)
	}
	st, err := h.status(ctx, pod)
	if err != nil {
		return err
	}
	for _, pub := range pubs {
		if p, ok := findPeer(st, pub); !ok || !p.ProbeOK {
			return fmt.Errorf("peer %s: %+v", pub, p)
		}
	}
	return nil
}

// waitTakeoverOpen polls until takeoverOpen holds for pod, until deadline at
// most.
func (h *harness) waitTakeoverOpen(ctx context.Context, pod *corev1.Pod, deadline time.Time) error {
	var problem error
	err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, time.Until(deadline), true,
		func(ctx context.Context) (bool, error) {
			_, problem = h.takeoverOpen(ctx, pod)
			return problem == nil, nil
		})
	if err != nil {
		return fmt.Errorf("%w (last: %v)", err, problem)
	}
	return nil
}

// takeoverOpen returns pod's status when it shows three of four listed peers
// recovered, all but remote C, and the API then shows the pod not Ready;
// else an error that says what differs.
func (h *harness) takeoverOpen(ctx context.Context, pod *corev1.Pod) (gateway.Status, error) {
	st, err := h.status(ctx, pod)
	if err != nil {
		return st, err
	}
	tk := st.Takeover
	c := slices.IndexFunc(tk.Peers, func(p gateway.TakeoverPeer) bool { return p.PublicKey == h.remoteC.pub.String() })
	if tk.Listed != 4 || tk.Recovered != 3 || c < 0 || tk.Peers[c].Recovered {
		return st, fmt.Errorf("the takeover of pod %s shows %d of %d listed peers recovered, want 3 of 4, all but "+
			"remote C %s: %+v", pod.Name, tk.Recovered, tk.Listed, h.remoteC.pub, tk.Peers)
	}
	cur, err := h.cs.CoreV1().Pods(namespace).Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil {
		return st, err
	}
	if podReady(cur) {
		return st, fmt.Errorf("pod %s is Ready", pod.Name)
	}
	return st, nil
}

// logReadySince logs when pod turned Ready, counted from the bystander's
// change. The pod may do so within the watch; what the test pins is the time
// before.
func (h *harness) logReadySince(t *testing.T, round int, pod *corev1.Pod, changedAt time.Time) {
	t.Helper()
	cur, err := h.cs.CoreV1().Pods(namespace).Get(t.Context(), pod.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("round %d: get pod %s after the change: %v", round, pod.Name, err)
	}
	for _, c := range cur.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			t.Logf("round %d: pod %s turned Ready %.0f s after the change (the API has whole seconds)", round, pod.Name,
				c.LastTransitionTime.Sub(changedAt).Seconds())
			return
		}
	}
	t.Logf("round %d: pod %s is still not Ready %.1fs after the change", round, pod.Name, time.Since(changedAt).Seconds())
}

// bystanderName names the Service of
// TestRestartingPodKeepsItsTunnelsBeforeReady that has nothing to do with the
// gateway, and its slice.
const bystanderName = "bystander"

// createBystander creates the Service bystander, with one UDP port and no
// selector, and its one slice, and removes both when the test ends.
func (h *harness) createBystander(t *testing.T) {
	t.Helper()
	svcs, sl := h.cs.CoreV1().Services(namespace), h.cs.DiscoveryV1().EndpointSlices(namespace)
	t.Cleanup(func() {
		// t.Context() has ended by now.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := svcs.Delete(ctx, bystanderName, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete the Service %s: %v", bystanderName, err)
		}
		if err := sl.Delete(ctx, bystanderName, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete the slice %s: %v", bystanderName, err)
		}
	})
	slice := bystanderSlice(0)
	svc := &corev1.Service{
		Name: bystanderName, Namespace: namespace,
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
			Name: *slice.Ports[0].Name, Port: *slice.Ports[0].Port, Protocol: corev1.ProtocolUDP,
		}}},
	}
	if _, err := svcs.Create(t.Context(), svc, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the Service %s: %v", bystanderName, err)
	}
	if _, err := sl.Create(t.Context(), slice, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the slice %s: %v", bystanderName, err)
	}
}

// changeBystander gives the bystander's endpoint the address of round.
func (h *harness) changeBystander(t *testing.T, round int) {
	t.Helper()
	sl := h.cs.DiscoveryV1().EndpointSlices(namespace)
	if _, err := sl.Update(t.Context(), bystanderSlice(round), metav1.UpdateOptions{}); err != nil {
		t.Fatalf("change the slice %s: %v", bystanderName, err)
	}
}

// bystanderSlice returns the bystander's slice with the address of round n,
// which belongs to no pod: nobody calls the Service.
func bystanderSlice(n int) *discoveryv1.EndpointSlice {
	return &discoveryv1.EndpointSlice{
		Name: bystanderName, Namespace: namespace,
		Labels:      map[string]string{discoveryv1.LabelServiceName: bystanderName},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{{
			Addresses:  []string{fmt.Sprintf("10.244.250.%d", 10+n)},
			Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
		}},
		Ports: []discoveryv1.EndpointPort{{
			Name: new("udp"), Port: new(int32(9999)), Protocol: new(corev1.ProtocolUDP),
		}},
	}
}
