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
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The API says which pods a Service has; a node's data plane decides where a
// connect on that node goes, and it follows the API late (K36). The reader
// below shows what a node holds, read from the node itself.

// nodeSample is one read of the backends that a node's data plane holds for
// the Services of a reader.
type nodeSample struct {
	// prevEnd is when the last sample that showed the state before ended:
	// a read that ended then still showed the old state, and the read that
	// ended at end shows this one. It is zero in a reader's first sample.
	prevEnd time.Time
	// start and end are the node's clock before and after the read.
	start, end time.Time
	// backends holds, per "<service>:<port name>", the pod addresses that a
	// connect to that port can be sent to, sorted. A port without a backend
	// has its key and no address.
	backends map[string][]string
}

// The two data planes the reader knows (C89).
const (
	readerCilium    = "cilium"
	readerKubeProxy = "kube-proxy"
)

// firstSampleLimit is how long a reader may take to deliver its first sample.
const firstSampleLimit = 30 * time.Second

// backendLoop runs where a node's data plane is read, until it is stopped
// (see untilStopped). $1 is the command that dumps the data plane, $2 the
// pattern of the lines to keep, $3 the pause between two samples, empty for
// none. It prints one line per sample: the time before the dump, the time
// after it, "ok" or "failed", and the kept lines, or after "failed" the
// dump's output, joined by "|".
const backendLoop = `while :; do
  s=$EPOCHREALTIME
  if dump=$($1 2>&1); then st=ok; else st=failed; fi
  e=$EPOCHREALTIME
  if [ "$st" = ok ]; then dump=$(grep -E -- "$2" <<<"$dump"); fi
  echo "$s $e $st $(tr '\n' '|' <<<"$dump")"
  if [ -n "$3" ]; then sleep "$3"; fi
done`

// untilStopped is the script that every loop of the harness in a node's
// container or in a Cilium agent runs under. It runs the bash script $1
// with the arguments after it until that script ends, or until its own
// input ends. A docker exec or kubectl exec whose client goes away leaves
// its command running, so the harness holds the input open and closes it to
// stop the loop. timeout sends its signal to every process of the loop, and
// ends a loop that outlived its harness after two hours.
const untilStopped = `exec 3<&0
timeout 7200 bash -c "$1" bash "${@:2}" </dev/null 3<&- &
job=$!
{ cat <&3; kill "$job"; } >/dev/null 2>&1 &
exec 3<&-
wait "$job"`

// nodeBackends reads, in a loop on a node, the backends that the node's data
// plane holds for some Services, and keeps every change.
type nodeBackends struct {
	node, reader string
	// keys are the "<service>:<port name>" of the Services' ports.
	keys []string
	// frontends maps, for the Cilium reader, a port's frontend as the agent
	// prints it, "<cluster address>:<port>/<protocol>", to the port's key.
	frontends map[string]string

	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	first  chan struct{} // closed at the first sample

	mu       sync.Mutex
	changed  []nodeSample
	newest   nodeSample
	samples  int
	longest  time.Duration // the longest time from one sample's start to the next one's
	lastFail string        // the last sample that could not be read or parsed
	ended    error         // why the loop ended, unless stop ended it
}

// startNodeBackends starts a reader of the backends that node holds for the
// Services services of the test's namespace, and returns when it has its
// first sample. On a data plane that it cannot read, it fails the test
// (C89). The reader stops when the test ends, or earlier with stop.
func (h *harness) startNodeBackends(t *testing.T, node string, services ...string) *nodeBackends {
	t.Helper()
	n, err := h.newNodeBackends(t.Context(), node, services...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.stop)
	return n
}

// newNodeBackends is startNodeBackends for a caller that goes on without a
// reader: it returns the error, and the caller stops the reader.
//
// With Cilium, which replaces kube-proxy in the test cluster, the reader runs
// in the agent's container on the node and reads the load-balancing map that
// a connect is translated by. Otherwise it runs in the node's container and
// reads kube-proxy's rules of the nat table: a port's chain has one jump per
// endpoint.
func (h *harness) newNodeBackends(ctx context.Context, node string, services ...string) (*nodeBackends, error) {
	n := &nodeBackends{
		node: node, frontends: map[string]string{},
		done: make(chan struct{}), first: make(chan struct{}),
	}
	addrs := make([]string, 0, len(services))
	names := make([]string, 0, len(services))
	for _, name := range services {
		svc, err := h.cs.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("the reader of %s's backends: get Service %s: %w", node, name, err)
		}
		for _, p := range svc.Spec.Ports {
			key := name + ":" + p.Name
			n.keys = append(n.keys, key)
			frontend := fmt.Sprintf("%s:%d/%s", svc.Spec.ClusterIP, p.Port, cmp.Or(p.Protocol, corev1.ProtocolTCP))
			n.frontends[frontend] = key
		}
		addrs = append(addrs, regexp.QuoteMeta(svc.Spec.ClusterIP))
		names = append(names, regexp.QuoteMeta(name))
	}

	var (
		agent                []string
		dump, pattern, pause string
	)
	if h.cilium {
		var err error
		if agent, err = h.ciliumAgent(ctx, node); err != nil {
			return nil, fmt.Errorf("the reader of %s's backends: %w", node, err)
		}
		n.reader = readerCilium
		// An entry starts with its frontend.
		dump, pattern = "cilium-dbg bpf lb list", "^("+strings.Join(addrs, "|")+"):"
	} else {
		out, err := docker(ctx, "exec", node, "iptables-save", "-t", "nat")
		if err != nil || !strings.Contains(string(out), ":KUBE-SERVICES ") {
			return nil, fmt.Errorf("no reader for the data plane of %s: the cluster has no DaemonSet cilium in "+
				"kube-system, and the node's nat table has no chain KUBE-SERVICES of kube-proxy (iptables-save: %v)",
				node, err)
		}
		n.reader = readerKubeProxy
		// kube-proxy's comment on the jump to an endpoint's chain names the
		// port and the endpoint: "<namespace>/<service>:<port name> ->
		// <address>:<port>".
		dump, pause = "iptables-save -t nat", "0.02"
		pattern = `--comment "` + regexp.QuoteMeta(namespace) + "/(" + strings.Join(names, "|") +
			`)(:[^ "]*)? -> .* -j KUBE-SEP-`
	}

	// The loop outlives the context of the test, which ends before the
	// test's cleanups run; stop ends it.
	loopCtx, cancel := context.WithCancel(context.Background())
	n.cancel = cancel
	var (
		stderr bytes.Buffer
		out    io.Reader
	)
	cmd, err := bashOn(loopCtx, node, agent, backendLoop, dump, pattern, pause)
	if err == nil {
		cmd.Stderr = &stderr
		out, err = cmd.StdoutPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("the reader of %s's backends: %w", node, err)
	}
	go func() {
		defer close(n.done)
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			n.take(sc.Text())
		}
		err := errors.Join(sc.Err(), cmd.Wait())
		n.mu.Lock()
		defer n.mu.Unlock()
		if loopCtx.Err() == nil {
			n.ended = fmt.Errorf("the reader of %s's backends ended: %v: %s", node, err,
				strings.TrimSpace(stderr.String()))
		}
	}()

	select {
	case <-n.first:
		return n, nil
	case <-n.done:
	case <-time.After(firstSampleLimit):
	case <-ctx.Done():
	}
	n.stop()
	n.mu.Lock()
	defer n.mu.Unlock()
	return nil, fmt.Errorf("the reader of %s's backends (%s) gave no sample within %s (its loop: %v; the "+
		"caller's context: %v); last failed sample: %q", node, n.reader, firstSampleLimit, n.ended, ctx.Err(),
		n.lastFail)
}

// bashOn returns the command that runs a bash script with its arguments in
// the container of a kind node, or, with the exec prefix of ciliumAgent, in
// the node's Cilium agent. The script runs until it ends or ctx does (see
// untilStopped).
func bashOn(ctx context.Context, node string, agent []string, script string, args ...string) (*exec.Cmd, error) {
	bash := append([]string{"bash", "-c", untilStopped, "bash", script}, args...)
	var cmd *exec.Cmd
	if agent == nil {
		cmd = exec.CommandContext(ctx, "docker", slices.Insert(bash, 0, "exec", "-i", node)...)
	} else {
		// The prefix ends with "--"; the option goes before it.
		kubectl := slices.Insert(slices.Clone(agent), len(agent)-1, "-i")
		cmd = exec.CommandContext(ctx, kubectl[0], slices.Concat(kubectl[1:], bash)...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// The end of ctx closes the input, which ends the script. A client that
	// has not ended 5 s later is killed.
	cmd.Cancel = stdin.Close
	cmd.WaitDelay = 5 * time.Second
	return cmd, nil
}

// take reads one line of backendLoop.
func (n *nodeBackends) take(line string) {
	parts := strings.SplitN(line, " ", 4)
	if len(parts) < 4 {
		n.fail(line)
		return
	}
	start, okStart := parseEpoch(parts[0])
	end, okEnd := parseEpoch(parts[1])
	if !okStart || !okEnd || parts[2] != "ok" {
		n.fail(line)
		return
	}
	backends, err := n.parse(strings.Split(parts[3], "|"))
	if err != nil {
		n.fail(err.Error())
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.samples > 0 && start.Sub(n.newest.start) > n.longest {
		n.longest = start.Sub(n.newest.start)
	}
	n.samples++
	sample := nodeSample{start: start, end: end, backends: backends}
	if n.samples == 1 {
		n.changed = append(n.changed, sample)
		close(n.first)
	} else if sample.prevEnd = n.newest.prevEnd; !maps.EqualFunc(backends, n.newest.backends, slices.Equal) {
		sample.prevEnd = n.newest.end
		n.changed = append(n.changed, sample)
	}
	n.newest = sample
}

// fail keeps a sample that could not be read or parsed. Such a sample shows
// no state: it must not pass for a node without backends.
func (n *nodeBackends) fail(what string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lastFail = what
}

// parse turns the kept lines of one sample into the backends per port. A
// kept line that it cannot read fails the sample: the data plane's output
// is then not what the reader knows.
func (n *nodeBackends) parse(lines []string) (map[string][]string, error) {
	backends := make(map[string][]string, len(n.keys))
	for _, key := range n.keys {
		backends[key] = []string{}
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var (
			key, address string
			ok           bool
		)
		if n.reader == readerCilium {
			key, address, ok = n.ciliumBackend(line)
		} else {
			key, address, ok = kubeProxyBackend(line)
		}
		if ok && address == "" {
			continue
		}
		if _, known := backends[key]; !ok || !known {
			return nil, fmt.Errorf("the %s reader cannot read the line %q", n.reader, line)
		}
		backends[key] = append(backends[key], address)
	}
	for _, addrs := range backends {
		slices.Sort(addrs)
	}
	return backends, nil
}

// ciliumBackend reads one entry of cilium-dbg bpf lb list, such as the
// first of
//
//	10.96.233.127:80/TCP (1)   10.244.1.250:20003/TCP (56) (1)
//	10.96.233.127:80/TCP (0)   0.0.0.0:0 (56) (0) [ClusterIP, non-routable]
//	10.96.233.127:0/ANY (0)    0.0.0.0:0 (55) (0) [ClusterIP, non-routable]
//
// An entry with the backend 0.0.0.0:0 is the head of a frontend, which the
// frontend has with or without backends: it names no backend, and its
// address comes back empty.
func (n *nodeBackends) ciliumBackend(line string) (key, address string, ok bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return "", "", false
	}
	backend, _, _ := strings.Cut(fields[2], "/")
	to, err := netip.ParseAddrPort(backend)
	if err != nil {
		return "", "", false
	}
	if to.Addr().IsUnspecified() {
		return "", "", true
	}
	return n.frontends[fields[0]], to.Addr().String(), true
}

// kubeProxyBackend reads one jump of a port's chain to an endpoint's chain,
// such as
//
//	-A KUBE-SVC-X -m comment --comment "ns/acme:http -> 10.244.2.7:20003" -j KUBE-SEP-Y
func kubeProxyBackend(line string) (key, address string, ok bool) {
	_, rest, found := strings.Cut(line, `--comment "`)
	comment, _, closed := strings.Cut(rest, `"`)
	port, backend, arrow := strings.Cut(comment, " -> ")
	to, err := netip.ParseAddrPort(backend)
	if !found || !closed || !arrow || err != nil {
		return "", "", false
	}
	key = strings.TrimPrefix(port, namespace+"/")
	if !strings.Contains(key, ":") {
		key += ":" // a port without a name
	}
	return key, to.Addr().String(), true
}

// changes returns the first sample and every sample that differs from the
// one before it.
func (n *nodeBackends) changes() []nodeSample {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.changed)
}

// latest returns the sample read last. Its backends are those of the last
// of changes; its end says until when the reader has seen them.
func (n *nodeBackends) latest() nodeSample {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.newest
}

// reads reports whether the reader reads the port key,
// "<service>:<port name>".
func (n *nodeBackends) reads(key string) bool { return slices.Contains(n.keys, key) }

// density returns how many samples the reader has, and the longest time
// from one sample's start to the next one's.
func (n *nodeBackends) density() (samples int, longest time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.samples, n.longest
}

// failure returns why the reader's loop ended, and nil while it runs or
// after stop ended it.
func (n *nodeBackends) failure() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ended
}

// stop ends the reader and waits for its loop. A second call does nothing.
func (n *nodeBackends) stop() {
	n.once.Do(func() {
		n.cancel()
		<-n.done
	})
}

// describeBackends writes a sample's backends on one line, the ports in the
// order of their keys.
func describeBackends(backends map[string][]string) string {
	parts := make([]string, 0, len(backends))
	for _, key := range slices.Sorted(maps.Keys(backends)) {
		parts = append(parts, key+"="+strings.Join(backends[key], ","))
	}
	return strings.Join(parts, " ")
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// parseEpoch parses bash's EPOCHREALTIME, seconds with six decimals.
func parseEpoch(s string) (time.Time, bool) {
	sec, frac, _ := strings.Cut(strings.ReplaceAll(s, ",", "."), ".")
	secs, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || secs < 1e9 {
		return time.Time{}, false
	}
	for len(frac) < 9 {
		frac += "0"
	}
	nanos, err := strconv.ParseInt(frac[:9], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(secs, nanos), true
}
