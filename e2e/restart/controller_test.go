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
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/render"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

const (
	// otherURL is the site other's first port, as callers in the cluster
	// reach it.
	otherURL = "http://" + otherSiteName + "/"
	// allowedName is the pod in the gateway's namespace that acme's
	// allowedFrom selects by its label app=allowed; outsiderName is the pod
	// in outsideNamespace.
	allowedName      = "allowed"
	outsiderName     = "outsider"
	outsideNamespace = namespace + "-outside"
)

// TestChangingOneSiteKeepsAnother changes the site other while a caller holds
// a connection through acme's Service and calls acme (Review Focus 2): it adds
// a port to other, changes other's maxConnections, removes other's peer and
// adds it back, deletes other and creates it again. Each change reaches every
// gateway pod, those that serve acme among them. Throughout, the held
// connection echoes every 200 ms and no call to acme fails; afterwards no pod
// has let go of acme's peers, so no handshake of theirs restarted: a pod
// releases a peer before its device removes it (C26). The port add keeps
// other's own tunnel too: the pod that holds remote C still holds it, and
// other answers within 10 s.
func TestChangingOneSiteKeepsAnother(t *testing.T) {
	h := setup(t)
	defer h.dumpIfFailed(t)
	h.waitSiteSlices(t)
	// Remote C's tunnel is up before the changes start.
	h.waitAnswer(t, otherURL, h.remoteC.body, 60*time.Second)
	alt := sitePorts[1]
	for _, r := range []*remote{h.remoteA, h.remoteB} {
		h.serveEcho(t, r, alt.targetPort)
	}
	h.waitSiteSlices(t)
	pods := h.livePods(t)
	worker1Pod, worker3Pod := h.gatewayPodOn(t, h.worker1), h.gatewayPodOn(t, h.worker3)
	releasedA := h.releasedTotal(t, worker1Pod, h.remoteA)
	releasedB := h.releasedTotal(t, worker3Pod, h.remoteB)

	holdsC := h.remoteCHolds(t, pods)

	stopHeld := h.holdConnection(t, siteName, alt.servicePort)
	stopCalls := h.startCalls(t)

	t.Logf("change: add port %s to %s", alt.name, otherSiteName)
	h.updateSite(t, otherSiteName, func(s *v1alpha1.DialinSite) {
		s.Spec.Ports = append(s.Spec.Ports, v1alpha1.SitePort{
			Name: alt.name, Port: alt.servicePort, TargetPort: alt.targetPort,
		})
	})
	otherPorts := h.waitSiteAccepted(t, otherSiteName, []sitePort{otherSitePorts[0], alt})
	h.waitOtherPeers(t, pods, peerConfig(h.remoteC.pub, otherSitePorts[0].name, alt.name))
	reached := time.Now()
	t.Logf("change: every gateway pod serves %s with gateway ports %v", otherSiteName, otherPorts)
	// A pod reads the new spec before the status that gives alt its gateway
	// port. Had it left other out until then, it would have removed remote
	// C's peer and added it back without a session, and other would answer
	// again only after remote C's rekey, about 2 min later (R54).
	h.assertRemoteCStillHeld(t, holdsC)
	stillAnswered := h.waitAnswer(t, otherURL, h.remoteC.body, 10*time.Second)
	t.Logf("change: %s still answers on %s, %.1fs after the port add reached every pod",
		otherSiteName, otherSitePorts[0].name, stillAnswered.Sub(reached).Seconds())

	t.Logf("change: set the maxConnections of %s to 50", otherSiteName)
	since := time.Now()
	h.updateSite(t, otherSiteName, func(s *v1alpha1.DialinSite) { s.Spec.MaxConnections = new(int32(50)) })
	h.waitApplied(t, pods, since)

	// The API wants at least one peer per site, so another key with remote
	// C's address stands in while remote C's peer is removed.
	t.Logf("change: remove the peer of remote C from %s and add it back", otherSiteName)
	standIn := generateKey(t).PublicKey()
	setPeer := func(pub wgdev.Key) {
		h.updateSite(t, otherSiteName, func(s *v1alpha1.DialinSite) {
			s.Spec.Peers = []v1alpha1.SitePeer{{PublicKey: pub.String(), Address: h.remoteC.address}}
		})
	}
	setPeer(standIn)
	h.waitOtherPeers(t, pods, peerConfig(standIn, otherSitePorts[0].name, alt.name))
	setPeer(h.remoteC.pub)
	h.waitOtherPeers(t, pods, peerConfig(h.remoteC.pub, otherSitePorts[0].name, alt.name))

	t.Logf("change: delete %s", otherSiteName)
	h.deleteSite(t, otherSiteName)
	h.waitOtherPeers(t, pods, "")

	t.Logf("change: create %s again", otherSiteName)
	createdAt := time.Now()
	h.create(t, newSite(otherSiteName, []*remote{h.remoteC}, otherSitePorts))
	// Deleting other removed remote C's peer from the device; creating it
	// again added the peer without a session. Remote C starts a handshake
	// only at its rekey, about 120 to 135 s after its last one, because its
	// keepalives do not arm WireGuard's new-handshake timer. The bound follows
	// that rekey. The maintainer decided on 2026-12-17 that a re-added peer
	// gets no takeover-style initiation: "never start a handshake" keeps its
	// one exception, the restart takeover, so the bound stays at 150 s.
	answered := h.waitAnswer(t, otherURL, h.remoteC.body, time.Until(createdAt.Add(150*time.Second)))
	t.Logf("change: %s answered through its Service %.1fs after it was created again",
		otherSiteName, answered.Sub(createdAt).Seconds())

	ok, failed, _ := stopCalls()
	held := stopHeld()
	require.Zero(t, failed, "%d of %d calls to %s failed while %s changed", failed, ok+failed, siteName, otherSiteName)
	require.Positive(t, ok, "no call to %s succeeded", siteName)
	require.False(t, held.closed, "the connection held through %s ended while %s changed", siteName, otherSiteName)
	require.Zero(t, held.failed, "%d of %d echoes over the connection held through %s failed while %s changed",
		held.failed, held.ok+held.failed, siteName, otherSiteName)
	require.Positive(t, held.ok, "no echo over the connection held through %s", siteName)
	require.Equal(t, releasedA, h.releasedTotal(t, worker1Pod, h.remoteA),
		"%s let go of remote A while %s changed", worker1Pod.Name, otherSiteName)
	require.Equal(t, releasedB, h.releasedTotal(t, worker3Pod, h.remoteB),
		"%s let go of remote B while %s changed", worker3Pod.Name, otherSiteName)
	t.Logf("%s and %s still hold remote A and remote B: released totals %v and %v before and after",
		worker1Pod.Name, worker3Pod.Name, releasedA, releasedB)
}

// TestCallersOutsideAllowedFromAreRefused sets acme's allowedFrom to the pods
// labelled app=allowed: the caller, without the label, gets no answer within
// 5 s, and a pod with it gets one. Without allowedFrom the caller is answered
// again, and a pod in another namespace is refused.
func TestCallersOutsideAllowedFromAreRefused(t *testing.T) {
	h := setup(t)
	defer h.dumpIfFailed(t)
	ctx := t.Context()
	h.waitSiteSlices(t)
	callerNode := h.cluster + "-worker2"
	h.createPod(t, namespace, allowedName, map[string]string{"app": "allowed"}, callerNode)
	h.recreateNamespace(t, outsideNamespace)
	h.createPod(t, outsideNamespace, outsiderName, nil, callerNode)
	h.waitPodRunning(t, namespace, allowedName)
	h.waitPodRunning(t, outsideNamespace, outsiderName)

	allowedFrom := []networkingv1.NetworkPolicyPeer{{
		PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "allowed"}},
	}}
	h.updateSite(t, siteName, func(s *v1alpha1.DialinSite) { s.Spec.AllowedFrom = allowedFrom })
	h.waitCallersPolicy(t, allowedFrom)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.NoError(c, h.noAnswer(ctx, namespace, callerName, siteURL))
	}, 30*time.Second, time.Second, "the caller, without the label app=allowed, is still answered")
	t.Logf("allowedFrom app=allowed: the caller gets no answer within 5 s")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, err := h.callFrom(ctx, namespace, allowedName, siteURL)
		assert.NoError(c, err)
	}, 30*time.Second, time.Second, "the pod labelled app=allowed gets no answer")
	t.Logf("allowedFrom app=allowed: the pod labelled app=allowed is answered")

	h.updateSite(t, siteName, func(s *v1alpha1.DialinSite) { s.Spec.AllowedFrom = nil })
	h.waitCallersPolicy(t, []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}})
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, err := h.callFrom(ctx, namespace, callerName, siteURL)
		assert.NoError(c, err)
	}, 30*time.Second, time.Second, "the caller gets no answer after allowedFrom was removed")
	t.Logf("no allowedFrom: the caller is answered again")

	// The outsider reaches the gateway pods, whose metrics port is open to
	// every namespace, so only the site's rule can refuse its calls.
	pod := h.gatewayPodOn(t, h.worker1)
	metricsURL := "http://" + net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(metricsPort)) + "/metrics"
	_, err := h.callFrom(ctx, outsideNamespace, outsiderName, metricsURL)
	require.NoError(t, err, "the pod in %s reaches no gateway pod", outsideNamespace)
	outsideURL := "http://" + siteName + "." + namespace + "/"
	require.NoError(t, h.noAnswer(ctx, outsideNamespace, outsiderName, outsideURL),
		"no allowedFrom: the pod in %s is not refused", outsideNamespace)
	t.Logf("no allowedFrom: the pod in %s reaches %s but gets no answer from %s within 5 s",
		outsideNamespace, metricsURL, outsideURL)
}

// TestSiteStatusShowsTheTunnels checks acme's status: accepted, ready and
// zone-redundant, with remote A connected on worker-1 in zone-a and remote B
// on worker-3 in zone-b.
func TestSiteStatusShowsTheTunnels(t *testing.T) {
	h := setup(t)
	defer h.dumpIfFailed(t)
	type placement struct{ node, zone string }
	want := map[string]placement{
		h.remoteA.pub.String(): {h.worker1, zoneA},
		h.remoteB.pub.String(): {h.worker3, zoneB},
	}
	var last v1alpha1.DialinSiteStatus
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		site := &v1alpha1.DialinSite{}
		if !assert.NoError(c, h.api.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: siteName}, site)) {
			return
		}
		last = site.Status
		for _, typ := range []string{
			v1alpha1.ConditionAccepted, v1alpha1.ConditionReady, v1alpha1.ConditionZoneRedundant,
		} {
			assert.True(c, meta.IsStatusConditionTrue(site.Status.Conditions, typ), "condition %s", typ)
		}
		assert.EqualValues(c, 2, site.Status.ReadyPeers, "readyPeers")
		assert.EqualValues(c, 2, site.Status.Zones, "zones")
		got := map[string]placement{}
		for _, p := range site.Status.Peers {
			if p.State == v1alpha1.PeerConnected {
				got[p.PublicKey] = placement{p.Node, p.Zone}
			}
		}
		assert.Len(c, site.Status.Peers, len(want), "peers")
		assert.Equal(c, want, got, "connected peers by node and zone")
	}, 60*time.Second, time.Second, "status of %s", siteName)
	t.Logf("status of %s: %s", siteName, asJSON(last))
}

// dumpIfFailed dumps the diagnostics when the test has failed. Deferred in
// the test function, it runs while the test's context is still live.
func (h *harness) dumpIfFailed(t *testing.T) {
	t.Helper()
	if t.Failed() {
		h.dumpDiagnostics(t)
	}
}

// waitAnswer calls url from the caller pod every second until it answers
// body, and returns when it did.
func (h *harness) waitAnswer(t *testing.T, url, body string, timeout time.Duration) time.Time {
	t.Helper()
	var at time.Time
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		got, err := h.call(t.Context(), url)
		if assert.NoError(c, err) && assert.Equal(c, body, got) {
			at = time.Now()
		}
	}, timeout, time.Second, "no answer %q from %s within %s", body, url, timeout)
	return at
}

// callFrom makes one HTTP GET of url from the pod in namespace ns with
// wget's 5 s timeout, and returns the body without its trailing newline.
func (h *harness) callFrom(ctx context.Context, ns, pod, url string) (string, error) {
	out, err := h.kubectl(ctx, "-n", ns, "exec", pod, "--", "wget", "-q", "-T", "5", "-O", "-", url)
	if err != nil {
		return "", fmt.Errorf("call %s from %s/%s: %w", url, ns, pod, err)
	}
	return strings.TrimSpace(out), nil
}

// noAnswer calls url from the pod in namespace ns and returns nil when the
// call got no answer within 5 s, else what it got. A refused connection or a
// failed name lookup is an answer of its own, not the silence of a
// NetworkPolicy.
func (h *harness) noAnswer(ctx context.Context, ns, pod, url string) error {
	body, err := h.callFrom(ctx, ns, pod, url)
	switch {
	case err == nil:
		return fmt.Errorf("call %s from %s/%s: answered %q", url, ns, pod, body)
	case !strings.Contains(err.Error(), "download timed out"):
		return fmt.Errorf("want no answer within 5 s: %w", err)
	}
	return nil
}

// updateSite applies change to the site name and updates it.
func (h *harness) updateSite(t *testing.T, name string, change func(*v1alpha1.DialinSite)) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		site := &v1alpha1.DialinSite{}
		if err := h.api.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: name}, site); err != nil {
			return err
		}
		change(site)
		return h.api.Update(t.Context(), site)
	})
	require.NoError(t, err, "update site %s", name)
}

// deleteSite deletes the site name and waits until it, its Service and its
// EndpointSlices are gone; its owner references make the API delete the
// latter two.
func (h *harness) deleteSite(t *testing.T, name string) {
	t.Helper()
	ctx := t.Context()
	err := h.api.Delete(ctx, &v1alpha1.DialinSite{Name: name, Namespace: namespace})
	require.NoError(t, err, "delete site %s", name)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		err := h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &v1alpha1.DialinSite{})
		assert.True(c, apierrors.IsNotFound(err), "site: %v", err)
		_, err = h.cs.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
		assert.True(c, apierrors.IsNotFound(err), "Service: %v", err)
		list, err := h.cs.DiscoveryV1().EndpointSlices(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: discoveryv1.LabelServiceName + "=" + name,
		})
		if assert.NoError(c, err) {
			assert.Empty(c, list.Items, "EndpointSlices")
		}
	}, 60*time.Second, time.Second, "site %s, its Service or its EndpointSlices not gone", name)
}

// livePods returns the gateway pods that are not terminating, one per
// gateway node, by node name.
func (h *harness) livePods(t *testing.T) []*corev1.Pod {
	t.Helper()
	list, err := h.cs.CoreV1().Pods(namespace).List(t.Context(), metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(podLabels).String(),
	})
	require.NoError(t, err, "list the gateway pods")
	var pods []*corev1.Pod
	for i := range list.Items {
		if list.Items[i].DeletionTimestamp == nil {
			pods = append(pods, &list.Items[i])
		}
	}
	require.Len(t, pods, gatewayNodes, "live gateway pods")
	slices.SortFunc(pods, func(a, b *corev1.Pod) int { return strings.Compare(a.Spec.NodeName, b.Spec.NodeName) })
	return pods
}

// peerConfig describes a peer of a site and the names of the site's ports as
// otherPeers does.
func peerConfig(pub wgdev.Key, ports ...string) string {
	return pub.String() + " [" + strings.Join(ports, " ") + "]"
}

// otherPeers describes the peers of the site other in a gateway pod's
// status, each with the names of its ports, as peerConfig does; "" when the
// pod serves no peer of other.
func otherPeers(st gateway.Status) string {
	var peers []string
	for _, p := range st.Peers {
		if p.Site != otherSiteName {
			continue
		}
		names := make([]string, 0, len(p.Ports))
		for _, port := range p.Ports {
			names = append(names, port.Name)
		}
		peers = append(peers, p.PublicKey+" ["+strings.Join(names, " ")+"]")
	}
	return strings.Join(peers, "; ")
}

// waitOtherPeers waits until every pod's status describes the peers of the
// site other as want, as otherPeers does.
func (h *harness) waitOtherPeers(t *testing.T, pods []*corev1.Pod, want string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		for _, pod := range pods {
			st, err := h.status(t.Context(), pod)
			if assert.NoError(c, err) {
				assert.Equal(c, want, otherPeers(st), "peers of %s in %s on %s", otherSiteName, pod.Name, pod.Spec.NodeName)
			}
		}
	}, 30*time.Second, 500*time.Millisecond, "the gateway pods do not serve %s with the peers %q", otherSiteName, want)
}

// remoteCHolds waits until a gateway pod holds remote C's peer and returns
// each pod that does with its last handshake with remote C.
func (h *harness) remoteCHolds(t *testing.T, pods []*corev1.Pod) map[*corev1.Pod]time.Time {
	t.Helper()
	holds := map[*corev1.Pod]time.Time{}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		clear(holds)
		for _, pod := range pods {
			st, err := h.status(t.Context(), pod)
			if !assert.NoError(c, err) {
				continue
			}
			if p, ok := findPeer(st, h.remoteC.pub); ok && p.Held {
				holds[pod] = p.LastHandshake
			}
		}
		assert.NotEmpty(c, holds, "no gateway pod holds remote C")
	}, 10*time.Second, 500*time.Millisecond, "no gateway pod holds remote C")
	return holds
}

// assertRemoteCStillHeld asserts that each pod of holds still holds remote
// C's peer with the handshake it had then or a later one. A pod that removed
// the peer from its device in between has let go of it and has had no
// handshake with it since: the peer it added back starts without one. It
// does not stop the test, so that the answer check after it runs too.
func (h *harness) assertRemoteCStillHeld(t *testing.T, holds map[*corev1.Pod]time.Time) {
	t.Helper()
	for pod, before := range holds {
		st, err := h.status(t.Context(), pod)
		if !assert.NoError(t, err) {
			continue
		}
		p, ok := findPeer(st, h.remoteC.pub)
		if !assert.True(t, ok, "%s lists no peer of remote C: %+v", pod.Name, st.Peers) {
			continue
		}
		if assert.True(t, p.Held && !p.LastHandshake.Before(before),
			"%s let go of remote C: held %v, last handshake %s, before the change %s",
			pod.Name, p.Held, p.LastHandshake.Format(time.TimeOnly), before.Format(time.TimeOnly)) {
			t.Logf("%s still holds remote C, last handshake %s", pod.Name, p.LastHandshake.Format(time.TimeOnly))
		}
	}
}

// appliedMessage is what a gateway pod logs after it applied a site
// configuration.
const appliedMessage = "site configuration applied"

// waitApplied waits until every pod has logged that it applied a site
// configuration after since. It tells that a change that the pods' status
// does not show, such as a site's maxConnections, has reached them.
func (h *harness) waitApplied(t *testing.T, pods []*corev1.Pod, since time.Time) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		for _, pod := range pods {
			raw, err := h.cs.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
				Container: gatewayContainerName,
			}).DoRaw(t.Context())
			if !assert.NoError(c, err, "log of %s", pod.Name) {
				continue
			}
			assert.True(c, appliedSince(raw, since), "%s has not logged %q since %s",
				pod.Name, appliedMessage, since.Format(time.TimeOnly))
		}
	}, 30*time.Second, time.Second, "the gateway pods have not all applied the change")
}

// appliedSince tells whether the gateway's JSON log has an appliedMessage
// logged after since.
func appliedSince(log []byte, since time.Time) bool {
	for line := range strings.Lines(string(log)) {
		var entry struct {
			Time time.Time `json:"time"`
			Msg  string    `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == appliedMessage && entry.Time.After(since) {
			return true
		}
	}
	return false
}

// serveEcho replaces remote r's HTTP server on its target port by an echo
// server that first sends r's body. busybox httpd ends each connection after
// one response, so a held connection needs another server. The gateway's
// probe only connects; the swap takes less than one probe interval.
func (h *harness) serveEcho(t *testing.T, r *remote, port int32) {
	t.Helper()
	ctx := t.Context()
	listen := fmt.Sprintf("%s:%d", r.address, port)
	out, err := docker(ctx, "exec", r.name, "pkill", "-f", "^httpd -h /www -p "+listen+"$")
	require.NoError(t, err, "stop the HTTP server of remote %s on %s: %s", r.name, listen, out)
	out, err = docker(ctx, "exec", "-d", r.name, "ip", "netns", "exec", "site",
		"nc", "-lk", "-s", r.address, "-p", strconv.Itoa(int(port)), "-e", "sh", "-c", "echo "+r.body+"; exec cat")
	require.NoError(t, err, "start the echo server of remote %s on %s: %s", r.name, listen, out)
	require.Eventually(t, func() bool {
		_, err := docker(ctx, "exec", r.name, "ip", "netns", "exec", "site",
			"nc", "-z", "-w", "1", r.address, strconv.Itoa(int(port)))
		return err == nil
	}, 5*time.Second, 100*time.Millisecond, "the echo server of remote %s does not listen on %s", r.name, listen)
}

// echoLoop is the shell loop of holdConnection; $1 is its directory, $2 and
// $3 the host and the port. It opens one connection with nc and keeps it:
// it saves the first line the server sends, the remote's body, to the file
// via; then, every 200 ms, it sends the next number and waits up to 2 s for
// its echo, and appends "ok <n>" or "fail <n>" to the file log, or "closed"
// when the connection has ended, which ends the loop. It ends when the file
// stop appears and creates the file done, as stopCallLoop expects. It runs
// detached, so no kubectl exec has to stay open.
const echoLoop = `dir=$1 host=$2 port=$3
mkdir -p "$dir"
mkfifo "$dir/in" "$dir/out"
nc "$host" "$port" < "$dir/in" > "$dir/out" 2> "$dir/err" &
echo $! > "$dir/nc.pid"
(
  trap '' PIPE
  exec 3> "$dir/in" 4< "$dir/out"
  if read -t 5 via <&4; then echo "$via" > "$dir/via"; fi
  i=0
  while [ ! -e "$dir/stop" ]; do
    i=$((i + 1))
    if ! echo "$i" >&3; then
      echo closed
      break
    fi
    result="fail $i"
    while :; do
      read -t 2 line <&4
      rc=$?
      if [ "$rc" -ne 0 ]; then
        [ "$rc" -gt 128 ] || result=closed
        break
      fi
      if [ "$line" = "$i" ]; then
        result="ok $i"
        break
      fi
    done
    echo "$result"
    [ "$result" != closed ] || break
    sleep 0.2
  done >> "$dir/log"
  touch "$dir/done"
) </dev/null >/dev/null 2>&1 &
`

// heldConnection is what holdConnection's loop saw: the echoes that came
// back, those that did not, and whether the connection ended.
type heldConnection struct {
	ok, failed int
	closed     bool
}

// holdConnection opens a connection from the caller pod to port of the
// Service host and echoes over it every 200 ms (echoLoop). It returns once
// the first echo came back. stop ends the loop and returns what it saw. A
// test that ends before it calls stop ends the loop in its cleanup.
func (h *harness) holdConnection(t *testing.T, host string, port int32) (stop func() heldConnection) {
	t.Helper()
	ctx := t.Context()
	target := net.JoinHostPort(host, strconv.Itoa(int(port)))
	dir := fmt.Sprintf("/tmp/held-%d", time.Now().UnixNano())
	_, err := h.inCaller(ctx, "sh", "-c", echoLoop, "sh", dir, host, strconv.Itoa(int(port)))
	require.NoError(t, err, "start the connection to %s", target)
	stopped := false
	t.Cleanup(func() {
		if stopped {
			return
		}
		// t.Context() has ended by now.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := h.inCaller(ctx, "sh", "-c", `touch "$1/stop"; kill "$(cat "$1/nc.pid")"`, "sh", dir); err != nil {
			t.Logf("stop the connection to %s: %v", target, err)
		}
	})
	var first string
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		log, err := h.inCaller(ctx, "cat", dir+"/log")
		if assert.NoError(c, err) && assert.NotEmpty(c, log, "log") {
			first, _, _ = strings.Cut(log, "\n")
		}
	}, 10*time.Second, 200*time.Millisecond, "no first round over the connection to %s", target)
	require.Equal(t, "ok 1", first, "first round over the connection to %s", target)

	return func() heldConnection {
		t.Helper()
		stopped = true
		log, err := h.inCaller(t.Context(), "sh", "-c", stopCallLoop, "sh", dir)
		require.NoError(t, err, "stop the connection to %s", target)
		via, err := h.inCaller(t.Context(), "sh", "-c", `kill "$(cat "$1/nc.pid")" 2>/dev/null; cat "$1/via"`, "sh", dir)
		require.NoError(t, err, "end the connection to %s", target)
		var held heldConnection
		// trace draws the rounds in order: "." for an echo that came back,
		// "x" for one that did not, "|" for the end of the connection.
		var trace strings.Builder
		for line := range strings.Lines(log) {
			line = strings.TrimSuffix(line, "\n")
			switch {
			case strings.HasPrefix(line, "ok "):
				held.ok++
				trace.WriteByte('.')
			case strings.HasPrefix(line, "fail "):
				held.failed++
				trace.WriteByte('x')
			case line == "closed":
				held.closed = true
				trace.WriteByte('|')
			default:
				t.Fatalf("connection to %s: unexpected line %q in the log", target, line)
			}
		}
		t.Logf("connection to %s through %s: %d echoes, %d failed, ended %t; "+
			"in order (. = echo, x = failed, | = ended):\n%s",
			target, strings.TrimSpace(via), held.ok, held.failed, held.closed, trace.String())
		return held
	}
}

// waitCallersPolicy waits until the gateway's callers' NetworkPolicy admits
// want to acme's gateway ports: the controller has reconciled acme's
// allowedFrom then.
func (h *harness) waitCallersPolicy(t *testing.T, want []networkingv1.NetworkPolicyPeer) {
	t.Helper()
	name := render.CallersPolicyName(gatewayName)
	gatewayPort := h.gatewayPorts[sitePorts[0].name]
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		np, err := h.cs.NetworkingV1().NetworkPolicies(namespace).Get(t.Context(), name, metav1.GetOptions{})
		if !assert.NoError(c, err) {
			return
		}
		i := slices.IndexFunc(np.Spec.Ingress, func(r networkingv1.NetworkPolicyIngressRule) bool {
			return slices.ContainsFunc(r.Ports, func(p networkingv1.NetworkPolicyPort) bool {
				return p.Port != nil && p.Port.IntValue() == int(gatewayPort)
			})
		})
		if !assert.GreaterOrEqual(c, i, 0, "no rule for gateway port %d in %+v", gatewayPort, np.Spec.Ingress) {
			return
		}
		from := np.Spec.Ingress[i].From
		assert.True(c, apiequality.Semantic.DeepEqual(want, from), "rule for gateway port %d admits %s, want %s",
			gatewayPort, asJSON(from), asJSON(want))
	}, 30*time.Second, 500*time.Millisecond, "NetworkPolicy %s", name)
}
