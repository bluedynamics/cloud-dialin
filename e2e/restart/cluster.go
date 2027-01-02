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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/member"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// The zones of worker-1 and worker-3 in e2e/setup/kind-*.yaml.
const (
	zoneA = "zone-a"
	zoneB = "zone-b"
)

// gatewayPods lists the gateway pods on node, terminating ones included.
func (h *harness) gatewayPods(ctx context.Context, node string) ([]corev1.Pod, error) {
	list, err := h.cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(podLabelsOf(h.gateway)).String(),
		FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node).String(),
	})
	if err != nil {
		return nil, fmt.Errorf("list gateway pods on %s: %w", node, err)
	}
	return list.Items, nil
}

// waitPodReady waits until pod's Ready condition is true.
func (h *harness) waitPodReady(t *testing.T, pod *corev1.Pod, timeout time.Duration) {
	t.Helper()
	var last []corev1.PodCondition
	err := wait.PollUntilContextTimeout(t.Context(), 500*time.Millisecond, timeout, true,
		func(ctx context.Context) (bool, error) {
			p, err := h.cs.CoreV1().Pods(namespace).Get(ctx, pod.Name, metav1.GetOptions{})
			if err != nil {
				return false, nil
			}
			last = p.Status.Conditions
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodReady {
					return c.Status == corev1.ConditionTrue, nil
				}
			}
			return false, nil
		})
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("pod %s not ready within %s: %v (last conditions %+v)", pod.Name, timeout, err, last)
	}
}

// siteSliceSelector selects the site's EndpointSlice of node by its labels.
func siteSliceSelector(node string) string { return sliceSelector(siteName, node) }

// sliceSelector selects site's EndpointSlice of node by its labels: a site's
// slice is named by the start of the pod that wrote it (C45), so the name
// changes with every start. The slice of the WireGuard Service is named by the
// node and keeps its name.
func sliceSelector(site, node string) string {
	return labels.Set{
		discoveryv1.LabelServiceName: site,
		epslices.LabelNode:           epslices.LabelValue(node),
	}.String()
}

func sliceAbsent(s *discoveryv1.EndpointSlice) bool { return s == nil }

func sliceReady(s *discoveryv1.EndpointSlice) bool {
	return s != nil && len(s.Endpoints) == 1 && s.Endpoints[0].Conditions.Ready != nil &&
		*s.Endpoints[0].Conditions.Ready
}

// sliceNotReady holds while the slice is absent or its endpoint is not
// ready: either way the Service sends no call to its pod.
func sliceNotReady(s *discoveryv1.EndpointSlice) bool { return !sliceReady(s) }

// waitSlice is waitSiteSlice for the site.
func (h *harness) waitSlice(ctx context.Context, node string, interval, timeout time.Duration, what string,
	cond func(*discoveryv1.EndpointSlice) bool) (time.Time, string, error) {
	return h.waitSiteSlice(ctx, siteName, node, interval, timeout, what, cond)
}

// waitSiteSlice polls site's slice of node every interval until cond holds
// for it, nil while it does not exist, and returns when cond was seen to
// hold, with the name of the slice last seen. After timeout it returns an error.
func (h *harness) waitSiteSlice(ctx context.Context, site, node string, interval, timeout time.Duration, what string,
	cond func(*discoveryv1.EndpointSlice) bool) (time.Time, string, error) {
	var (
		seen    time.Time
		name    = "(none seen)" // of the slice last seen
		last    *discoveryv1.EndpointSlice
		lastErr error
	)
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		list, err := h.cs.DiscoveryV1().EndpointSlices(namespace).List(ctx,
			metav1.ListOptions{LabelSelector: sliceSelector(site, node)})
		if err != nil {
			lastErr = err
			return false, nil
		}
		var s *discoveryv1.EndpointSlice
		switch len(list.Items) {
		case 0:
		case 1:
			s = &list.Items[0]
			name = s.Name
		default:
			lastErr = fmt.Errorf("%d slices for %s", len(list.Items), node)
			return false, nil
		}
		last, lastErr = s, nil
		if !cond(s) {
			return false, nil
		}
		seen = time.Now()
		return true, nil
	})
	if err != nil {
		return time.Time{}, "", fmt.Errorf("slice of %s for %s (%q) not %s within %s: %w (last %+v, last error %v)",
			node, site, name, what, timeout, err, last, lastErr)
	}
	return seen, name, nil
}

// siteSlices returns the EndpointSlices of the site's Service.
func (h *harness) siteSlices(ctx context.Context, site string) ([]discoveryv1.EndpointSlice, error) {
	list, err := h.cs.DiscoveryV1().EndpointSlices(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: discoveryv1.LabelServiceName + "=" + site,
	})
	if err != nil {
		return nil, fmt.Errorf("list the slices of %s: %w", site, err)
	}
	return list.Items, nil
}

// memberHolder returns the holder of node's member Lease: the identity of the
// pod's current start.
func (h *harness) memberHolder(ctx context.Context, node string) (string, error) {
	lease, err := h.cs.CoordinationV1().Leases(namespace).Get(ctx, member.LeaseName(gatewayName, node),
		metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("get the member Lease of %s: %w", node, err)
	}
	if lease.Spec.HolderIdentity == nil {
		return "", fmt.Errorf("the member Lease of %s has no holder", node)
	}
	return *lease.Spec.HolderIdentity, nil
}

// killGatewayContainer stops the gateway container of node's pod with
// `docker exec <node> crictl stop --timeout 0 <id>`: SIGKILL, no drain. The
// kubelet starts it again in the same pod, with a new identity.
func (h *harness) killGatewayContainer(t *testing.T, node string) {
	t.Helper()
	pod := h.gatewayPodOn(t, node)
	out, err := docker(t.Context(), "exec", node, "crictl", "ps", "--name", "^"+gatewayContainerName+"$",
		"--label", "io.kubernetes.pod.name="+pod.Name, "-q")
	if err != nil {
		t.Fatalf("find the gateway container of %s on %s: %v: %s", pod.Name, node, err, out)
	}
	ids := strings.Fields(string(out))
	if len(ids) != 1 {
		t.Fatalf("%d running gateway containers of %s on %s (%q), want 1", len(ids), pod.Name, node, out)
	}
	if out, err := docker(t.Context(), "exec", node, "crictl", "stop", "--timeout", "0", ids[0]); err != nil {
		t.Fatalf("stop container %s of %s on %s: %v: %s", ids[0], pod.Name, node, err, out)
	}
	t.Logf("kill: stopped container %s of %s on %s with no grace period", ids[0], pod.Name, node)
}

// waitSiteSlices waits up to 60 s until the site's Service has exactly the
// slices of worker-1 and worker-3, each with its node's gateway pod as the one
// ready endpoint, in its node's zone, and with the site's gateway ports from
// its status.
func (h *harness) waitSiteSlices(t *testing.T) {
	t.Helper()
	const timeout = 60 * time.Second
	want := map[string]string{h.worker1: zoneA, h.worker3: zoneB} // node → zone
	var problem error
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		problem = h.siteSlicesProblem(ctx, want)
		return problem == nil, nil
	})
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatalf("site slices not as wanted within %s: %v (last problem: %v)", timeout, err, problem)
	}
}

// siteSlicesProblem returns what keeps the site's slices from being exactly
// those of the nodes in want, as waitSiteSlices describes them; nil when
// nothing does.
func (h *harness) siteSlicesProblem(ctx context.Context, want map[string]string) error {
	list, err := h.cs.DiscoveryV1().EndpointSlices(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: discoveryv1.LabelServiceName + "=" + siteName,
	})
	if err != nil {
		return err
	}
	if len(list.Items) != len(want) {
		names := make([]string, 0, len(list.Items))
		for _, s := range list.Items {
			names = append(names, s.Name)
		}
		return fmt.Errorf("slices %v, want those of %d nodes", names, len(want))
	}
	for node, zone := range want {
		i := slices.IndexFunc(list.Items, func(s discoveryv1.EndpointSlice) bool {
			return s.Labels[epslices.LabelNode] == epslices.LabelValue(node)
		})
		if i < 0 {
			return fmt.Errorf("no slice of node %s", node)
		}
		pods, err := h.gatewayPods(ctx, node)
		if err != nil {
			return err
		}
		if len(pods) != 1 {
			return fmt.Errorf("%d gateway pods on %s, want 1", len(pods), node)
		}
		if err := sliceProblem(&list.Items[i], pods[0].Status.PodIP, zone, h.gatewayPorts); err != nil {
			return fmt.Errorf("slice %s: %w", list.Items[i].Name, err)
		}
	}
	return nil
}

// sliceProblem returns what keeps s from having podIP as its one ready
// endpoint in zone and exactly the TCP ports want, by name; nil when nothing
// does.
func sliceProblem(s *discoveryv1.EndpointSlice, podIP, zone string, want map[string]int32) error {
	if !sliceReady(s) {
		return fmt.Errorf("endpoints %+v, want one that is ready", s.Endpoints)
	}
	ep := s.Endpoints[0]
	if !slices.Equal(ep.Addresses, []string{podIP}) {
		return fmt.Errorf("addresses %v, want the pod's %s", ep.Addresses, podIP)
	}
	if ep.Zone == nil || *ep.Zone != zone {
		return fmt.Errorf("zone %s, want %s", orUnset(ep.Zone), zone)
	}
	got := map[string]int32{}
	for _, p := range s.Ports {
		if p.Name != nil && p.Port != nil && p.Protocol != nil && *p.Protocol == corev1.ProtocolTCP {
			got[*p.Name] = *p.Port
		}
	}
	if !maps.Equal(got, want) {
		return fmt.Errorf("TCP ports %v, want %v", got, want)
	}
	return nil
}

// podGet makes an HTTP GET of path on port of pod from the pod's own node,
// with docker exec and curl, and returns the body (C39). The gateway's
// NetworkPolicy refuses the API server's pod proxy, but always admits the
// pod's own node (K4).
func podGet(ctx context.Context, pod *corev1.Pod, port int, path string) ([]byte, error) {
	if pod.Spec.NodeName == "" || pod.Status.PodIP == "" {
		return nil, fmt.Errorf("GET %s of %s: the pod has no node or no IP address", path, pod.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	url := "http://" + net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(port)) + path
	cmd := exec.CommandContext(ctx, "docker", "exec", pod.Spec.NodeName, "curl", "-sSf", url)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("GET %s of %s on %s: %w: %s", path, pod.Name, pod.Spec.NodeName, err,
			strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// status reads a gateway pod's /status.
func (h *harness) status(ctx context.Context, pod *corev1.Pod) (gateway.Status, error) {
	raw, err := podGet(ctx, pod, statusPort, "/status")
	if err != nil {
		return gateway.Status{}, err
	}
	var st gateway.Status
	if err := json.Unmarshal(raw, &st); err != nil {
		return gateway.Status{}, fmt.Errorf("parse /status of %s: %w", pod.Name, err)
	}
	return st, nil
}

// peerStatus returns remote A's entry in a gateway pod's status.
func (h *harness) peerStatus(ctx context.Context, pod *corev1.Pod) (gateway.PeerStatus, error) {
	st, err := h.status(ctx, pod)
	if err != nil {
		return gateway.PeerStatus{}, err
	}
	p, ok := findPeer(st, h.remoteA.pub)
	if !ok {
		return gateway.PeerStatus{}, fmt.Errorf("status of %s: peers %+v, remote A %s is missing",
			pod.Name, st.Peers, h.remoteA.pub)
	}
	return p, nil
}

// findPeer returns the entry of the peer with public key pub in st.
func findPeer(st gateway.Status, pub wgdev.Key) (gateway.PeerStatus, bool) {
	for _, p := range st.Peers {
		if p.PublicKey == pub.String() {
			return p, true
		}
	}
	return gateway.PeerStatus{}, false
}

// metrics reads pod's /metrics.
func (h *harness) metrics(ctx context.Context, pod *corev1.Pod) (string, error) {
	raw, err := podGet(ctx, pod, metricsPort, "/metrics")
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// releasedTotal returns pod's dialin_peer_released_total for r over all
// reasons, 0 while the pod never let go of r.
func (h *harness) releasedTotal(t *testing.T, pod *corev1.Pod, r *remote) float64 {
	t.Helper()
	text, err := h.metrics(t.Context(), pod)
	if err != nil {
		h.dumpDiagnostics(t)
		t.Fatal(err)
	}
	v, _ := metricSum(text, "dialin_peer_released_total", map[string]string{"site": siteName, "peer": r.address})
	return v
}

// peerCounter returns the sum of metric's samples for the peer of site with
// the tunnel address address over the live gateway pods, 0 while no pod has
// any.
//
//nolint:unparam // the site is part of the peer's labels; every call site names it
func (h *harness) peerCounter(t *testing.T, metric, site, address string) float64 {
	t.Helper()
	sum := 0.0
	for _, pod := range h.livePods(t) {
		text, err := h.metrics(t.Context(), pod)
		if err != nil {
			t.Fatal(err)
		}
		v, _ := metricSum(text, metric, map[string]string{"site": site, "peer": address})
		sum += v
	}
	return sum
}

// podsHolding returns the nodes of the live gateway pods whose status shows
// the peer with public key pub as held, sorted.
func (h *harness) podsHolding(t *testing.T, pub wgdev.Key) []string {
	t.Helper()
	var nodes []string
	for _, pod := range h.livePods(t) {
		st, err := h.status(t.Context(), pod)
		if err != nil {
			t.Fatal(err)
		}
		if p, ok := findPeer(st, pub); ok && p.Held {
			nodes = append(nodes, pod.Spec.NodeName)
		}
	}
	return nodes
}

// metricSum returns the sum of the samples of name in the Prometheus text
// format whose labels include want, and whether there was any.
func metricSum(text, name string, want map[string]string) (float64, bool) {
	sum, found := 0.0, false
	for line := range strings.Lines(text) {
		rest, ok := strings.CutPrefix(line, name+"{")
		if !ok {
			continue
		}
		labelText, valueText, ok := strings.Cut(rest, "} ")
		if !ok {
			continue
		}
		// The gateway's label values hold no quote, so `",` ends a pair.
		sample := map[string]string{}
		for pair := range strings.SplitSeq(labelText, `",`) {
			if k, v, ok := strings.Cut(pair, `="`); ok {
				sample[k] = strings.TrimSuffix(v, `"`)
			}
		}
		match := true
		for k, v := range want {
			match = match && sample[k] == v
		}
		// A sample may end in a timestamp after its value.
		values := strings.Fields(valueText)
		if !match || len(values) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(values[0], 64)
		if err == nil {
			sum += v
			found = true
		}
	}
	return sum, found
}
