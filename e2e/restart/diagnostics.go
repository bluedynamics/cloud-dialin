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
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
)

// podLog collects a pod's log while the pod lives: the API server has no log
// for a pod once the pod object is gone.
type podLog struct {
	pod  string
	done chan struct{} // closed when the log stream has ended

	mu  sync.Mutex
	buf bytes.Buffer
	err error
}

func (l *podLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// followLogs collects pod's log until its container ends or the test does;
// dumpDiagnostics prints it as the old pod's log. Call it before deleting pod.
func (h *harness) followLogs(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	l := &podLog{pod: pod.Name, done: make(chan struct{})}
	h.oldLog = l
	stream, err := h.cs.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Follow: true}).
		Stream(t.Context())
	if err != nil {
		l.err = err
		close(l.done)
		return
	}
	go func() {
		defer close(l.done)
		defer stream.Close()
		_, err := io.Copy(l, stream)
		l.mu.Lock()
		l.err = err
		l.mu.Unlock()
	}()
}

// dumpDiagnostics logs what tells a missing datagram (risk 1) from a missing
// tunnel (risk 2), and where callers are sent: the remotes' view of their
// tunnels, the old and the new gateway pod's logs and status on worker-1, the
// address state, the EndpointSlices of the gateway's sites, the controller's
// view, and the connection tracking of remote A's flow on worker-1. Every part
// is best effort.
func (h *harness) dumpDiagnostics(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	for _, r := range h.remotes() {
		out, err := siteExec(ctx, r.name, "wg", "show", "wg0")
		logSection(t, fmt.Sprintf("remote %s (%s): wg show wg0 (netns site)", r.name, r.address), string(out), err)
	}
	h.logOldPod(t)
	h.logWorker1Pods(ctx, t)
	h.logAddressState(ctx, t)
	h.logGatewaySlices(ctx, t)
	h.logController(ctx, t)
	if h.cilium {
		h.logCiliumConntrack(ctx, t)
	} else {
		out, err := docker(ctx, "exec", h.worker1, "conntrack", "-L", "-p", "udp")
		logSection(t, h.worker1+": conntrack -L -p udp, ports 31820 and 51820",
			filterLines(out, strconv.Itoa(nodePort), strconv.Itoa(wireguardPort)), err)
	}
}

func logSection(t *testing.T, title, body string, err error) {
	t.Helper()
	if err != nil {
		t.Logf("--- %s: %v\n%s", title, err, body)
		return
	}
	t.Logf("--- %s\n%s", title, body)
}

// filterLines keeps the lines of out that contain any of subs.
func filterLines(out []byte, subs ...string) string {
	var b strings.Builder
	for line := range strings.Lines(string(out)) {
		for _, s := range subs {
			if strings.Contains(line, s) {
				b.WriteString(line)
				break
			}
		}
	}
	return b.String()
}

// logOldPod logs the collected log of the gateway pod deleted last, after
// waiting a little for its container to end.
func (h *harness) logOldPod(t *testing.T) {
	t.Helper()
	l := h.oldLog
	if l == nil {
		t.Log("--- old gateway pod: none deleted yet")
		return
	}
	select {
	case <-l.done:
	case <-time.After(5 * time.Second):
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	logSection(t, "old gateway pod "+l.pod+": log", l.buf.String(), l.err)
}

// logWorker1Pods logs the log and the status of every gateway pod on
// worker-1 but the old one, whose log logOldPod prints.
func (h *harness) logWorker1Pods(ctx context.Context, t *testing.T) {
	t.Helper()
	pods, err := h.gatewayPods(ctx, h.worker1)
	if err != nil {
		t.Logf("--- gateway pods on %s: %v", h.worker1, err)
		return
	}
	for _, pod := range pods {
		if h.oldLog != nil && pod.Name == h.oldLog.pod {
			continue
		}
		title := fmt.Sprintf("gateway pod %s (%s, IP %s)", pod.Name, pod.Status.Phase, pod.Status.PodIP)
		logs, err := h.cs.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{}).DoRaw(ctx)
		logSection(t, title+": log", string(logs), err)
		raw, err := podGet(ctx, &pod, statusPort, "/status")
		logSection(t, title+": status", string(raw), err)
	}
}

func (h *harness) logAddressState(ctx context.Context, t *testing.T) {
	t.Helper()
	name := addrstate.ConfigMapName(h.gateway, h.worker1IP)
	cm, err := h.cs.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		logSection(t, "address state "+name, "", err)
		return
	}
	logSection(t, "address state "+name, cm.Data["state.json"], nil)
}

// logSite logs where site's calls go and why: its EndpointSlices, its status,
// and the caller's backends of its Service.
func (h *harness) logSite(ctx context.Context, t *testing.T, site string) {
	t.Helper()
	h.logSiteSlices(ctx, t, site)
	h.logSiteStatus(ctx, t, site)
	h.logSiteBackends(ctx, t, site)
}

// logGatewaySlices logs the EndpointSlices of every site of the gateway under
// test, which is not always that of siteName (soloGateway).
func (h *harness) logGatewaySlices(ctx context.Context, t *testing.T) {
	t.Helper()
	var sites v1alpha1.DialinSiteList
	if err := h.api.List(ctx, &sites, client.InNamespace(namespace)); err != nil {
		logSection(t, "the sites of DialinGateway "+h.gateway, "", err)
		return
	}
	for i := range sites.Items {
		if site := &sites.Items[i]; site.Spec.GatewayRef.Name == h.gateway {
			h.logSiteSlices(ctx, t, site.Name)
		}
	}
}

// logSiteSlices logs site's EndpointSlices: per slice its node, its
// endpoint's address and conditions, its zone and its ports.
func (h *harness) logSiteSlices(ctx context.Context, t *testing.T, site string) {
	t.Helper()
	title := "EndpointSlices of Service " + site
	list, err := h.cs.DiscoveryV1().EndpointSlices(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: discoveryv1.LabelServiceName + "=" + site,
	})
	if err != nil {
		logSection(t, title, "", err)
		return
	}
	var b strings.Builder
	for _, s := range list.Items {
		fmt.Fprintf(&b, "%s:", s.Name)
		for _, ep := range s.Endpoints {
			fmt.Fprintf(&b, " %v ready=%s zone=%s", ep.Addresses, orUnset(ep.Conditions.Ready), orUnset(ep.Zone))
		}
		for _, p := range s.Ports {
			fmt.Fprintf(&b, " %s=%s", orUnset(p.Name), orUnset(p.Port))
		}
		b.WriteString("\n")
	}
	logSection(t, title, b.String(), nil)
}

// logSiteStatus logs the status of the DialinSite site: its peers with their
// state and server, its ports and its conditions.
func (h *harness) logSiteStatus(ctx context.Context, t *testing.T, site string) {
	t.Helper()
	s := &v1alpha1.DialinSite{}
	err := h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: site}, s)
	logSection(t, "DialinSite "+site+": status", asJSON(s.Status), err)
}

// logController logs the status of the DialinGateway and of the DialinSite,
// and per controller pod its restarts, its last termination and the end of
// its log, also of its previous container when it restarted.
func (h *harness) logController(ctx context.Context, t *testing.T) {
	t.Helper()
	gw := &v1alpha1.DialinGateway{}
	err := h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: h.gateway}, gw)
	logSection(t, "DialinGateway "+h.gateway+": status", asJSON(gw.Status), err)
	h.logSiteStatus(ctx, t, siteName)

	pods := h.cs.CoreV1().Pods(controllerNamespace)
	list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: controllerSelector})
	if err != nil {
		logSection(t, "controller pods", "", err)
		return
	}
	tail := int64(100)
	for _, pod := range list.Items {
		var restarts int32
		last := "none"
		for _, cs := range pod.Status.ContainerStatuses {
			restarts += cs.RestartCount
			if term := cs.LastTerminationState.Terminated; term != nil {
				last = fmt.Sprintf("%s, exit code %d at %s", term.Reason, term.ExitCode, term.FinishedAt.Format(time.TimeOnly))
			}
		}
		title := fmt.Sprintf("controller pod %s (%s on %s, %d restarts, last termination: %s)",
			pod.Name, pod.Status.Phase, pod.Spec.NodeName, restarts, last)
		raw, err := pods.GetLogs(pod.Name, &corev1.PodLogOptions{TailLines: &tail}).DoRaw(ctx)
		logSection(t, title+": end of log", string(raw), err)
		if restarts > 0 {
			raw, err := pods.GetLogs(pod.Name, &corev1.PodLogOptions{TailLines: &tail, Previous: true}).DoRaw(ctx)
			logSection(t, title+": end of the previous container's log", string(raw), err)
		}
	}
}

// asJSON formats v as indented JSON for the log.
func asJSON(v any) string {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

// orUnset formats *p, or "unset" when p is nil.
func orUnset[T any](p *T) string {
	if p == nil {
		return "unset"
	}
	return fmt.Sprint(*p)
}

// logCiliumConntrack logs the Cilium agent's connection tracking entries of
// remote A's address on worker-1.
func (h *harness) logCiliumConntrack(ctx context.Context, t *testing.T) {
	t.Helper()
	title := "cilium-dbg bpf ct list global on " + h.worker1 + ", remote A " + h.remoteA.ip
	agent, err := h.ciliumAgent(ctx, h.worker1)
	if err != nil {
		logSection(t, title, "no Cilium agent found", err)
		return
	}
	out, err := exec.CommandContext(ctx, agent[0],
		append(agent[1:], "cilium-dbg", "bpf", "ct", "list", "global")...).CombinedOutput()
	logSection(t, title, filterLines(out, h.remoteA.ip), err)
}

// ciliumAgent returns the kubectl exec prefix into the container cilium-agent
// of the Cilium agent's pod on node: a command that follows it runs there.
func (h *harness) ciliumAgent(ctx context.Context, node string) ([]string, error) {
	agents, err := h.cs.CoreV1().Pods("kube-system").List(ctx, metav1.ListOptions{
		LabelSelector: "k8s-app=cilium",
		FieldSelector: "spec.nodeName=" + node,
	})
	if err != nil {
		return nil, fmt.Errorf("list the Cilium agent's pods on %s: %w", node, err)
	}
	if len(agents.Items) == 0 {
		return nil, fmt.Errorf("no pod of the Cilium agent on %s", node)
	}
	// The prefix as one types it: none of its parts holds a blank.
	return strings.Fields(fmt.Sprintf("kubectl --context kind-%s -n kube-system exec %s -c cilium-agent --",
		h.cluster, agents.Items[0].Name)), nil
}

// logCallerBackends is logSiteBackends for the site.
func (h *harness) logCallerBackends(ctx context.Context, t *testing.T) {
	t.Helper()
	h.logSiteBackends(ctx, t, siteName)
}

// logSiteBackends logs where the caller pod's node sends calls to site's
// Service: the Cilium agent's entries of the Service's ClusterIP, or
// kube-proxy's iptables rules of the Service.
func (h *harness) logSiteBackends(ctx context.Context, t *testing.T, site string) {
	t.Helper()
	svc, err := h.cs.CoreV1().Services(namespace).Get(ctx, site, metav1.GetOptions{})
	if err != nil {
		logSection(t, "the backends of Service "+site+" on "+h.worker2, "", err)
		return
	}
	clusterIP := svc.Spec.ClusterIP
	if !h.cilium {
		out, err := docker(ctx, "exec", h.worker2, "iptables-save", "-t", "nat")
		logSection(t, h.worker2+": iptables-save -t nat, Service "+namespace+"/"+site,
			filterLines(out, namespace+"/"+site+":"), err)
		return
	}
	title := "cilium-dbg service list on " + h.worker2 + ", Service " + site + " " + clusterIP
	agent, err := h.ciliumAgent(ctx, h.worker2)
	if err != nil {
		logSection(t, title, "no Cilium agent found", err)
		return
	}
	out, err := exec.CommandContext(ctx, agent[0], append(agent[1:], "cilium-dbg", "service", "list")...).CombinedOutput()
	logSection(t, title, serviceEntries(out, clusterIP), err)
}

// serviceEntries keeps the entries of cilium-dbg service list output whose
// frontend has the address ip: each entry's first line and the lines of its
// further backends, which start with blanks where the ID and the frontend
// stand.
func serviceEntries(out []byte, ip string) string {
	var b strings.Builder
	keep := false
	for line := range strings.Lines(string(out)) {
		if !strings.HasPrefix(line, " ") {
			keep = strings.Contains(line, " "+ip+":")
		}
		if keep {
			b.WriteString(line)
		}
	}
	return b.String()
}
