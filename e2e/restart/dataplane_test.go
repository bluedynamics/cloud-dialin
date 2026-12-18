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
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// siteURL is the site's first port, as callers in the cluster reach it.
const siteURL = "http://" + siteName + "/"

// TestServiceReachesSite checks the path from a caller through the site's
// Service and the gateway pods to both remotes: the pods' EndpointSlices,
// calls on both ports, and the metrics of worker-1's pod.
func TestServiceReachesSite(t *testing.T) {
	h := setup(t)
	h.waitSiteSlices(t)

	bodies := map[string]int{}
	for i := 1; i <= 20; i++ {
		body, err := h.call(t.Context(), siteURL)
		if err != nil {
			h.dumpDiagnostics(t)
			t.Fatalf("call %d of 20: %v", i, err)
		}
		bodies[body]++
	}
	t.Logf("20 calls to %s: bodies %v", siteURL, bodies)
	if len(bodies) != 2 || bodies[h.remoteA.body] == 0 || bodies[h.remoteB.body] == 0 {
		h.dumpDiagnostics(t)
		t.Fatalf("20 calls to %s returned %v, want both %q and %q", siteURL, bodies, h.remoteA.body, h.remoteB.body)
	}
	altURL := fmt.Sprintf("http://%s:%d/", siteName, sitePorts[1].servicePort)
	body, err := h.call(t.Context(), altURL)
	if err != nil || (body != h.remoteA.body && body != h.remoteB.body) {
		h.dumpDiagnostics(t)
		t.Fatalf("call to %s: body %q, error %v; want a remote's body", altURL, body, err)
	}
	t.Logf("call to %s: %q", altURL, body)

	pod := h.gatewayPodOn(t, h.worker1)
	text, err := h.metrics(t.Context(), pod)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		name   string
		labels map[string]string
	}{
		{"dialin_port_reachable", map[string]string{"site": siteName, "port": sitePorts[0].name}},
		{"dialin_peer_connected", map[string]string{"site": siteName, "peer": h.remoteA.address}},
	} {
		if v, found := metricSum(text, m.name, m.labels); !found || v != 1 {
			t.Fatalf("metrics of %s: %s%v is %v (found %t), want 1", pod.Name, m.name, m.labels, v, found)
		}
		t.Logf("metrics of %s: %s%v is 1", pod.Name, m.name, m.labels)
	}
}

// largeFile is the file of a known pattern every remote serves, and
// largeFileCommand writes the same pattern (see e2e/remote/entrypoint.sh).
const (
	largeFile        = "large.bin"
	largeFileCommand = `yes "cloud-dialin large file" | head -c 2097152`
)

// TestLargeDownload downloads a 2 MiB file from the remotes through the site
// and compares it with the same file made in the caller pod. The download
// fills the remotes' datagrams to the gateway's MSS. Their path loses
// datagrams over remotePathMTU, so it passes only when the gateway's tunnel
// MTU keeps them within that.
func TestLargeDownload(t *testing.T) {
	h := setup(t)
	h.waitSiteSlices(t)

	want, err := h.inCaller(t.Context(), "sh", "-c", largeFileCommand+" | sha256sum")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		started := time.Now()
		got, err := h.inCaller(ctx, "sh", "-c", "wget -q -T 20 -O - "+siteURL+largeFile+" | sha256sum")
		cancel()
		if err != nil || got != want {
			h.dumpDiagnostics(t)
			t.Fatalf("download %d of 4 of %s%s: sha256 %q, error %v; want %q", i, siteURL, largeFile,
				strings.TrimSpace(got), err, strings.TrimSpace(want))
		}
		t.Logf("download %d of 4 of %s%s: 2 MiB in %v", i, siteURL, largeFile, time.Since(started).Round(time.Millisecond))
	}
}

// TestIsolation checks from remote A's site network that the tunnel leads to
// the gateway address alone: it answers a ping, but has no listener on a
// site port, and forwards nothing to the other remote or into the cluster.
func TestIsolation(t *testing.T) {
	h := setup(t)
	h.waitSiteSlices(t)
	inSite := func(args ...string) (string, error) {
		out, err := docker(t.Context(), append([]string{"exec", h.remoteA.name, "ip", "netns", "exec", "site"}, args...)...)
		return strings.TrimSpace(string(out)), err
	}

	// The checks below test the gateway only if remote A sends these packets
	// into the tunnel.
	for _, dst := range []string{h.remoteB.address, "10.96.0.1"} {
		out, err := inSite("ip", "route", "get", dst)
		if err != nil || !strings.Contains(out, " dev wg0 ") {
			t.Fatalf("remote A routes %s as %q (error %v), want through wg0", dst, out, err)
		}
	}
	if out, err := inSite("ping", "-c", "2", "-W", "1", gatewayTunnelAddress); err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("ping from remote A to the gateway address %s: %v\n%s", gatewayTunnelAddress, err, out)
	}
	gatewayPort := strconv.Itoa(int(h.gatewayPorts[sitePorts[0].name]))
	targetPort := strconv.Itoa(int(sitePorts[0].targetPort))
	for _, c := range []struct {
		what string
		args []string
	}{
		{"ping to remote B", []string{"ping", "-c", "2", "-W", "1", h.remoteB.address}},
		{"TCP to a site port at the gateway address", []string{"nc", "-z", "-w", "2", gatewayTunnelAddress, gatewayPort}},
		{"TCP to remote B's site port", []string{"nc", "-z", "-w", "2", h.remoteB.address, targetPort}},
		{"TCP to the API server's Service address", []string{"nc", "-z", "-w", "2", "10.96.0.1", "443"}},
	} {
		out, err := inSite(c.args...)
		var exit *exec.ExitError
		if err == nil || !errors.As(err, &exit) || exit.ExitCode() != 1 {
			h.dumpDiagnostics(t)
			t.Fatalf("%s from remote A (%s): error %v, want exit status 1\n%s",
				c.what, strings.Join(c.args, " "), err, out)
		}
		t.Logf("isolation: %s fails: %s", c.what, out)
	}

	if body, err := h.call(t.Context(), siteURL); err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("call after the isolation checks: %v", err)
	} else {
		t.Logf("call after the isolation checks: %q", body)
	}
	p, err := h.peerStatus(t.Context(), h.gatewayPodOn(t, h.worker1))
	if err != nil || !p.Held || !p.ProbeOK {
		h.dumpDiagnostics(t)
		t.Fatalf("after the isolation checks worker-1's gateway reports remote A as %+v (error %v), "+
			"want held with probeOK", p, err)
	}
}

// TestDrainKeepsCallsWorking deletes worker-1's gateway pod under a steady
// stream of calls: its drain removes its slice at once and keeps its site
// ports open until the callers have moved, so no call fails.
func TestDrainKeepsCallsWorking(t *testing.T) {
	h := setup(t)
	h.waitSiteSlices(t)
	stop := h.startCalls(t)
	sleep(t, 5*time.Second)

	old := h.gatewayPodOn(t, h.worker1)
	h.followLogs(t, old)
	deletedAt := time.Now()
	h.deletePod(t, old)
	gone, name, err := h.waitSlice(t.Context(), h.worker1, 100*time.Millisecond, time.Until(deletedAt.Add(2*time.Second)),
		"deleted", sliceAbsent)
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("drain: %v", err)
	}
	t.Logf("drain: slice %s deleted %.2fs after the delete call", name, gone.Sub(deletedAt).Seconds())
	pod := h.waitNewRunningPod(t, h.worker1, old.UID)
	h.waitPodReady(t, pod, 2*time.Minute)
	t.Logf("drain: new pod %s ready %.1fs after the delete call", pod.Name, time.Since(deletedAt).Seconds())
	sleep(t, 10*time.Second)

	ok, failed, bodies := stop()
	if failed != 0 {
		h.dumpDiagnostics(t)
		t.Fatalf("%d of %d calls failed during the drain", failed, ok+failed)
	}
	if bodies[h.remoteB.body] == 0 {
		h.dumpDiagnostics(t)
		t.Fatalf("no call reached remote B during the drain: bodies %v", bodies)
	}
}

// TestNodeOutageStopsCalls freezes worker-1 with docker pause: the other pods
// must find its member dead and delete its slice, so callers reach remote B
// alone once the caller's node has dropped worker-1's pod, and the
// controller must report the outage in acme's and the gateway's status
// within 30 s. After the outage worker-1's pod must still hold remote A
// (Review Focus 3: the paused process must not let go of its peers), write
// its slice again, and acme's status must show remote A connected again.
func TestNodeOutageStopsCalls(t *testing.T) {
	h := setup(t)
	h.waitSiteSlices(t)
	h.requireNoDNSOn(t, h.worker1)
	// The status follows the address state, which lags behind the slices; the
	// outage's checks below must see the status change, not its start.
	if _, err := h.waitStatus(t.Context(), time.Now(), 60*time.Second, h.healthyChecks()...); err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("before the outage: %v", err)
	}
	pod := h.gatewayPodOn(t, h.worker1)
	releasedBefore := h.releasedTotal(t, pod, h.remoteA)

	t.Cleanup(func() {
		// Also after a failure: a frozen node breaks every later test.
		if err := unpauseNode(context.Background(), h.worker1); err != nil {
			t.Errorf("%v; unpause it by hand", err)
		}
	})
	// failPaused unpauses worker-1 before the diagnostics, which read its
	// pod's log and status.
	failPaused := func(format string, args ...any) {
		t.Helper()
		if err := unpauseNode(context.Background(), h.worker1); err != nil {
			t.Logf("%v", err)
		}
		h.dumpDiagnostics(t)
		t.Fatalf(format, args...)
	}
	pausedAt := time.Now()
	if out, err := docker(t.Context(), "pause", h.worker1); err != nil {
		failPaused("docker pause %s: %v: %s", h.worker1, err, out)
	}
	outageChecks := h.outageChecks()
	outageStatus := h.startStatusWait(t.Context(), pausedAt, 30*time.Second, outageChecks...)
	gone, name, err := h.waitSlice(t.Context(), h.worker1, 250*time.Millisecond, time.Until(pausedAt.Add(15*time.Second)),
		"deleted", sliceAbsent)
	if err != nil {
		failPaused("outage: %v", err)
	}
	t.Logf("outage: slice %s deleted %.1fs after the pause", name, gone.Sub(pausedAt).Seconds())
	// The API shows the slice gone before the caller's node has dropped
	// worker-1's pod from the Service's backends; a call sent there connects
	// to the paused node and times out (carry-over item 37, R55). So the 20
	// calls wait until settleCalls calls in a row reach remote B, at most
	// settleLimit after the deletion was seen: a longer wait has another
	// cause.
	const settleCalls, settleLimit = 3, 5 * time.Second
	settled, misses, err := h.callsSettle(t.Context(), siteURL, h.remoteB.body, settleCalls, gone.Add(settleLimit))
	if err != nil {
		h.logCallerBackends(t.Context(), t)
		failPaused("outage: the caller's data plane did not settle within %s of the slice deletion: %v",
			settleLimit, err)
	}
	t.Logf("outage: the caller's data plane settled %.1fs after the slice deletion: %d calls in a row "+
		"reached remote B after %d that did not", settled.Sub(gone).Seconds(), settleCalls, len(misses))
	if len(misses) > 0 {
		t.Logf("outage: the calls that did not reach remote B: %s", strings.Join(misses, "; "))
	}
	for i := 1; i <= 20; i++ {
		body, err := h.call(t.Context(), siteURL)
		if err != nil || body != h.remoteB.body {
			h.logCallerBackends(t.Context(), t)
			failPaused("call %d of 20 during the outage: body %q, error %v; want %q", i, body, err, h.remoteB.body)
		}
	}
	t.Logf("outage: 20 calls reached remote B, %.1fs after the pause", time.Since(pausedAt).Seconds())
	first, err := outageStatus()
	logStatusTimes(t, "outage", pausedAt, outageChecks, first)
	if err != nil {
		failPaused("outage: %v", err)
	}

	sleep(t, time.Until(pausedAt.Add(25*time.Second)))
	if err := unpauseNode(t.Context(), h.worker1); err != nil {
		t.Fatal(err)
	}
	unpausedAt := time.Now()
	t.Logf("outage: %s unpaused after %.1fs", h.worker1, unpausedAt.Sub(pausedAt).Seconds())
	connected := peerIs(h.remoteA, "remote A", v1alpha1.PeerConnected)
	connectedStatus := h.startStatusWait(t.Context(), unpausedAt, 60*time.Second, connected)
	back, name, err := h.waitSlice(t.Context(), h.worker1, time.Second, 60*time.Second, "back with ready true", sliceReady)
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("outage: %v", err)
	}
	t.Logf("outage: slice %s back and ready %.1fs after the unpause",
		name, back.Sub(unpausedAt).Seconds())
	first, err = connectedStatus()
	logStatusTimes(t, "after the outage", unpausedAt, []statusCheck{connected}, first)
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("after the outage: %v", err)
	}

	h.requireSameContainer(t, pod)
	p, err := h.peerStatus(t.Context(), pod)
	if err != nil || !p.Held {
		h.dumpDiagnostics(t)
		t.Fatalf("after the outage %s reports remote A as %+v (error %v), want held", pod.Name, p, err)
	}
	released := h.releasedTotal(t, pod, h.remoteA)
	if released != releasedBefore {
		h.dumpDiagnostics(t)
		t.Fatalf("the outage made %s let go of remote A: dialin_peer_released_total %v -> %v",
			pod.Name, releasedBefore, released)
	}
	t.Logf("outage: %s still holds remote A (handshake %s, probeOK %t), released total %v before and after",
		pod.Name, clock(p.LastHandshake), p.ProbeOK, released)
}

// statusCheck is a test of acme's and the gateway's status, with what it
// tests.
type statusCheck struct {
	what string
	ok   func(*v1alpha1.DialinSite, *v1alpha1.DialinGateway) bool
}

// healthyChecks are what acme's and the gateway's status show before the
// outage: both remotes connected, acme neither degraded nor in one zone
// only, worker-1's endpoint ready, and the gateway not degraded.
func (h *harness) healthyChecks() []statusCheck {
	return []statusCheck{
		peerIs(h.remoteA, "remote A", v1alpha1.PeerConnected),
		peerIs(h.remoteB, "remote B", v1alpha1.PeerConnected),
		{siteName + " Degraded=False", func(site *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
			return meta.IsStatusConditionFalse(site.Status.Conditions, v1alpha1.ConditionDegraded)
		}},
		{siteName + " ZoneRedundant=True", func(site *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
			return meta.IsStatusConditionTrue(site.Status.Conditions, v1alpha1.ConditionZoneRedundant)
		}},
		h.worker1EndpointReady(true),
		{"gateway Degraded=False", func(_ *v1alpha1.DialinSite, gw *v1alpha1.DialinGateway) bool {
			return meta.IsStatusConditionFalse(gw.Status.Conditions, v1alpha1.ConditionDegraded)
		}},
	}
}

// outageChecks are what the controller must report while worker-1 is
// paused: remote A ServerDown, acme Degraded with PeerMissing and not
// zone-redundant, worker-1's endpoint not ready, and the gateway Degraded
// with MemberDown.
func (h *harness) outageChecks() []statusCheck {
	return []statusCheck{
		peerIs(h.remoteA, "remote A", v1alpha1.PeerServerDown),
		{siteName + " Degraded=True (PeerMissing)", func(site *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
			return hasCondition(site.Status.Conditions, v1alpha1.ConditionDegraded, metav1.ConditionTrue,
				v1alpha1.ReasonPeerMissing)
		}},
		{siteName + " ZoneRedundant=False", func(site *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
			return meta.IsStatusConditionFalse(site.Status.Conditions, v1alpha1.ConditionZoneRedundant)
		}},
		h.worker1EndpointReady(false),
		{"gateway Degraded=True (MemberDown)", func(_ *v1alpha1.DialinSite, gw *v1alpha1.DialinGateway) bool {
			return hasCondition(gw.Status.Conditions, v1alpha1.ConditionDegraded, metav1.ConditionTrue,
				v1alpha1.ReasonMemberDown)
		}},
	}
}

// peerIs is the check that acme's status shows remote r, called name, in
// state.
func peerIs(r *remote, name, state string) statusCheck {
	is := func(site *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
		p := sitePeerStatus(site, r)
		return p != nil && p.State == state
	}
	return statusCheck{name + " " + state + " on " + siteName, is}
}

// worker1EndpointReady is the check that the gateway's status lists
// worker-1's endpoint with ready.
func (h *harness) worker1EndpointReady(ready bool) statusCheck {
	is := func(_ *v1alpha1.DialinSite, gw *v1alpha1.DialinGateway) bool {
		i := slices.IndexFunc(gw.Status.Endpoints, func(ep v1alpha1.GatewayEndpoint) bool { return ep.Node == h.worker1 })
		return i >= 0 && gw.Status.Endpoints[i].Ready == ready
	}
	return statusCheck{fmt.Sprintf("endpoint of %s ready: %t", h.worker1, ready), is}
}

// startStatusWait runs waitStatus in a goroutine, so that it times the
// checks from since while the test goes on; result returns its result. The
// goroutine ends with ctx at the latest and never touches the test.
func (h *harness) startStatusWait(ctx context.Context, since time.Time, timeout time.Duration,
	checks ...statusCheck) (result func() ([]time.Time, error)) {
	type waited struct {
		first []time.Time
		err   error
	}
	done := make(chan waited, 1)
	go func() {
		first, err := h.waitStatus(ctx, since, timeout, checks...)
		done <- waited{first, err}
	}()
	return func() ([]time.Time, error) {
		r := <-done
		return r.first, r.err
	}
}

// waitStatus reads acme's and the gateway's status every 250 ms until every
// check holds in one read, and returns when each check held first, zero for
// one that never did. After since plus timeout it returns an error with the
// checks that do not hold and the last status.
func (h *harness) waitStatus(ctx context.Context, since time.Time, timeout time.Duration,
	checks ...statusCheck) ([]time.Time, error) {
	first := make([]time.Time, len(checks))
	var (
		site    v1alpha1.DialinSite
		gw      v1alpha1.DialinGateway
		failing []string
		lastErr error
	)
	err := wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, time.Until(since.Add(timeout)), true,
		func(ctx context.Context) (bool, error) {
			// A read decodes into the object; fields a new status omits must
			// not keep the values of the read before.
			site, gw = v1alpha1.DialinSite{}, v1alpha1.DialinGateway{}
			lastErr = errors.Join(
				h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: siteName}, &site),
				h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: gatewayName}, &gw))
			if lastErr != nil {
				return false, nil
			}
			now := time.Now()
			failing = failing[:0]
			for i, c := range checks {
				if !c.ok(&site, &gw) {
					failing = append(failing, c.what)
				} else if first[i].IsZero() {
					first[i] = now
				}
			}
			return len(failing) == 0, nil
		})
	if err != nil {
		return first, fmt.Errorf("not within %s: %s (last error %v; last status of %s %s; of the gateway %s)",
			timeout, strings.Join(failing, ", "), lastErr, siteName, asJSON(site.Status), asJSON(gw.Status))
	}
	return first, nil
}

// logStatusTimes logs, prefixed with phase, when each check held first,
// counted from since.
func logStatusTimes(t *testing.T, phase string, since time.Time, checks []statusCheck, first []time.Time) {
	t.Helper()
	for i, c := range checks {
		if first[i].IsZero() {
			t.Logf("%s: %s did not hold", phase, c.what)
			continue
		}
		t.Logf("%s: %s %.1fs after %s", phase, c.what, first[i].Sub(since).Seconds(), since.Format(time.TimeOnly))
	}
}

// sitePeerStatus returns r's entry in site's status, nil when it has none.
func sitePeerStatus(site *v1alpha1.DialinSite, r *remote) *v1alpha1.SitePeerStatus {
	i := slices.IndexFunc(site.Status.Peers, func(p v1alpha1.SitePeerStatus) bool { return p.PublicKey == r.pub.String() })
	if i < 0 {
		return nil
	}
	return &site.Status.Peers[i]
}

// hasCondition tells whether conditions have typ with status and reason.
func hasCondition(conditions []metav1.Condition, typ string, status metav1.ConditionStatus, reason string) bool {
	c := meta.FindStatusCondition(conditions, typ)
	return c != nil && c.Status == status && c.Reason == reason
}

// requireNoDNSOn fails the test when a cluster DNS pod runs on node: pausing
// the node would then break the caller's name lookups, not the gateway.
func (h *harness) requireNoDNSOn(t *testing.T, node string) {
	t.Helper()
	list, err := h.cs.CoreV1().Pods("kube-system").List(t.Context(), metav1.ListOptions{
		LabelSelector: "k8s-app=kube-dns",
		FieldSelector: "spec.nodeName=" + node,
	})
	if err != nil {
		t.Fatalf("list the DNS pods on %s: %v", node, err)
	}
	if len(list.Items) > 0 {
		t.Fatalf("DNS pod %s runs on %s; the outage test needs the cluster DNS elsewhere",
			list.Items[0].Name, node)
	}
}

// unpauseNode unpauses node's container if it is paused.
func unpauseNode(ctx context.Context, node string) error {
	out, err := docker(ctx, "inspect", "-f", "{{.State.Paused}}", node)
	if err != nil {
		return fmt.Errorf("inspect %s: %w: %s", node, err, out)
	}
	if strings.TrimSpace(string(out)) != "true" {
		return nil
	}
	if out, err := docker(ctx, "unpause", node); err != nil {
		return fmt.Errorf("docker unpause %s: %w: %s", node, err, out)
	}
	return nil
}

// sleep waits for d, and fails the test if it ends first.
func sleep(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-t.Context().Done():
		t.Fatal("test ended while waiting")
	case <-time.After(d):
	}
}
