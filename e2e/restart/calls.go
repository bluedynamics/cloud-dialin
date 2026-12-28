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
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/bluedynamics/cloud-dialin/internal/epslices"
)

// callLoop is the shell loop of startCallsTo; $1 is its directory, $2 the URL.
// It calls the URL every 100 ms until the file stop appears, appends
// "ok <body>" or "fail <epoch seconds>" per call to the file log, and creates the file done
// when it ends. It runs detached, so no kubectl exec has to stay open.
const callLoop = `dir=$1 url=$2
mkdir -p "$dir"
(
  while [ ! -e "$dir/stop" ]; do
    if body=$(wget -q -T 2 -O - "$url" 2>/dev/null); then
      echo "ok $body"
    else
      echo "fail $(date +%s)"
    fi >> "$dir/log"
    sleep 0.1
  done
  touch "$dir/done"
) </dev/null >/dev/null 2>&1 &
`

// stopCallLoop stops the loop in directory $1, waits for its end, and prints
// its log. The running call ends within wget's 2 s timeout.
const stopCallLoop = `dir=$1
touch "$dir/stop"
i=0
until [ -e "$dir/done" ]; do
  i=$((i + 1))
  if [ "$i" -gt 50 ]; then
    echo "the call loop did not end within 5 s" >&2
    exit 1
  fi
  sleep 0.1
done
cat "$dir/log"
`

// kubectl runs kubectl against the test's cluster and returns its standard
// output; on failure the error carries its standard error.
func (h *harness) kubectl(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"--context", "kind-" + h.cluster}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("kubectl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// inCaller runs a command in the caller pod.
func (h *harness) inCaller(ctx context.Context, command ...string) (string, error) {
	return h.kubectl(ctx, append([]string{"-n", namespace, "exec", callerName, "--"}, command...)...)
}

// call makes one HTTP GET of url from the caller pod, with wget's 2 s
// timeout, and returns the body without its trailing newline.
func (h *harness) call(ctx context.Context, url string) (string, error) {
	out, err := h.inCaller(ctx, "wget", "-q", "-T", "2", "-O", "-", url)
	if err != nil {
		return "", fmt.Errorf("call %s: %w", url, err)
	}
	return strings.TrimSpace(out), nil
}

// callsSettleIn calls url from the caller pod until n calls in a row answer
// one of want. It returns the time the last of those calls ended, together
// with the descriptions of the earlier calls that did not answer one of
// want. At the deadline it gives up, cancelling a call in flight, and returns
// an error that lists the calls that did not answer one of want.
func (h *harness) callsSettleIn(ctx context.Context, url string, want []string, n int,
	deadline time.Time) (time.Time, []string, error) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var misses []string
	for inARow := 0; ; {
		body, err := h.call(ctx, url)
		switch {
		case err == nil && slices.Contains(want, body):
			inARow++
			if inARow == n {
				return time.Now(), misses, nil
			}
		case ctx.Err() != nil:
			return time.Time{}, misses, fmt.Errorf("no %d calls in a row answered %s by the deadline; "+
				"the calls that did not: %s", n, oneOf(want), strings.Join(misses, "; "))
		default:
			inARow = 0
			misses = append(misses, fmt.Sprintf("body %q, error %v", body, err))
		}
	}
}

// oneOf names the bodies want for a message: the one body quoted, or "one of"
// and the quoted list.
func oneOf(want []string) string {
	if len(want) == 1 {
		return fmt.Sprintf("%q", want[0])
	}
	return fmt.Sprintf("one of %q", want)
}

// The bounds of a failover (C73, C85).
const (
	// failoverSliceLimit is how long the other gateway pods may take, from the
	// fault, to find a server's member dead and delete its slice, or the
	// server's own pod to find its remote silent and withdraw (K29).
	failoverSliceLimit = 15 * time.Second
	// failoverSettleLimit is how long the calls may take, from the last
	// slice's change, to settle on the servers left: the caller's node drops
	// the gone pods within failoverNodeLimit of it, and the rest is the
	// calls' time. A longer wait has another cause.
	failoverSettleLimit = 5 * time.Second
	// failoverNodeLimit is how long the caller's node may take, from the last
	// slice's change, to drop the gone pods from the Service's backends
	// (C85). Until it has, a connect still reaches a gone pod with the pod's
	// share of the backends (K41). The longest such windows measured are
	// about 1.3 s; the limit is more than twice that and leaves 2 s of
	// failoverSettleLimit for the calls. A node that needs longer is a
	// finding.
	failoverNodeLimit = 3 * time.Second
)

// slicePoll is how often the slice step of awaitFailover lists the site's
// slices; it stamps each slice's change to that (C87).
const slicePoll = 50 * time.Millisecond

// failover is what a site's callers must see after a fault (C73).
type failover struct {
	site, url string    // the site and its URL for the callers
	since     time.Time // when the fault began; the 15 s count from it
	nodes     []string  // the gateway servers whose slice of the site must go
	// gone is sliceAbsent after a server's outage, sliceNotReady after a
	// remote's.
	gone   func(*discoveryv1.EndpointSlice) bool
	want   []string // the bodies that answer afterwards
	settle int      // calls in a row that settle
	// calls is the number of calls after the settle: all answer one of want,
	// and each of want answers at least once; 0 for none.
	calls int
}

// awaitFailover runs the steps of a failover (C73, C85) and logs each with
// the prefix phase. First the slice of f.site of every node in f.nodes is
// gone within 15 s of f.since. Then the caller's node holds none of the
// gateway pods on f.nodes as a backend of f.site's Service within 3 s of the
// last slice going. Then f.settle calls in a row answer one of f.want within
// 5 s of the last slice going. Then f.calls calls answer one of f.want, and
// each body of f.want answers at least once. It returns when the calls
// settled.
//
// The calls count only once the caller's node has dropped the gone pods.
// The API shows a slice gone before that node has (K41), and until it has, a
// call still connects to a gone pod with the pod's share of the backends: N
// calls that answer in a row then say no more than (1/2)^N. So the helper
// reads the node's backends from the node (newNodeBackends). It reads the
// gone pods' addresses and starts the reader when it begins, while they are
// still backends, and stops the reader when it returns: the reader costs
// the node CPU. Per gone pod it logs the window as a measure: line, from
// the poll that saw the pod's slice change to the strict bounds of the
// node's drop (dropSpan). The poll stamps a change when its list has
// returned, so the window reads up to slicePoll plus one list's time
// shorter than one from the API's change, and negative when the node was
// ahead of that stamp (C87).
//
// On a failure, the reader's start among them, it logs the site's slices,
// status and backends while the fault still holds, and returns the error;
// the caller ends the fault and fails.
func (h *harness) awaitFailover(t *testing.T, phase string, f failover) (settled time.Time, err error) {
	t.Helper()
	ctx := t.Context()
	// A slice that exists and is not ready is gone for sliceNotReady only.
	what := "deleted"
	if f.gone(&discoveryv1.EndpointSlice{}) {
		what = "not ready"
	}
	addrs, addrOf, err := h.gatewayAddrs(ctx, f.nodes) // of the gone pods
	if err != nil {
		h.logSite(ctx, t, f.site)
		return time.Time{}, fmt.Errorf("%s: %w", phase, err)
	}
	began := time.Now()
	backends, err := h.newNodeBackends(ctx, h.worker2, f.site)
	if err != nil {
		h.logSite(ctx, t, f.site)
		return time.Time{}, fmt.Errorf("%s: %w", phase, err)
	}
	defer func() {
		t.Helper()
		ran := time.Since(began)
		backends.stop()
		samples, longest := backends.density()
		t.Logf("%s: the reader of %s's backends ran %.1fs: %d samples, at most %d ms apart",
			phase, h.shortNode(h.worker2), ran.Seconds(), samples, longest.Milliseconds())
	}()

	seen, err := h.awaitSlicesGone(ctx, t, phase, what, f)
	if err != nil {
		h.logSite(ctx, t, f.site)
		return time.Time{}, fmt.Errorf("%s: %w", phase, err)
	}
	var gone time.Time
	for _, at := range seen {
		if at.After(gone) {
			gone = at
		}
	}

	spans, err := backends.awaitDropped(ctx, f.site, addrs, gone.Add(failoverNodeLimit))
	if err != nil {
		h.logSite(ctx, t, f.site)
		return time.Time{}, fmt.Errorf("%s: the node step (the caller's node must drop the gone pods %s of %s within %s "+
			"of the last slice being %s): %w", phase, strings.Join(addrs, ", "), f.site, failoverNodeLimit, what, err)
	}
	dropped := time.Now()
	t.Logf("%s: the caller's node %s holds none of the gone pods %s, %.1fs after the fault, %.1fs after the "+
		"last slice was %s", phase, h.shortNode(h.worker2), strings.Join(addrs, ", "),
		dropped.Sub(f.since).Seconds(), dropped.Sub(gone).Seconds(), what)
	for _, node := range f.nodes {
		span := spans[addrOf[node]]
		// The phase's blanks would break the line's split into keys.
		t.Logf("measure: window test=%s phase=%s site=%s gone=%s ms=%d..%d", t.Name(),
			strings.ReplaceAll(phase, " ", "-"), f.site, h.shortNode(node), span.lastWith.Sub(seen[node]).Milliseconds(),
			span.firstWithout.Sub(seen[node]).Milliseconds())
	}

	wanted := oneOf(f.want)
	settled, misses, err := h.callsSettleIn(ctx, f.url, f.want, f.settle, gone.Add(failoverSettleLimit))
	if err != nil {
		h.logSite(ctx, t, f.site)
		return time.Time{}, fmt.Errorf("%s: %s does not settle on %s within %s of its last slice being %s: %w",
			phase, f.site, wanted, failoverSettleLimit, what, err)
	}
	t.Logf("%s: the calls settled %.1fs after the fault, %.1fs after the last slice was %s: "+
		"%d calls in a row answered %s after %d that did not",
		phase, settled.Sub(f.since).Seconds(), settled.Sub(gone).Seconds(), what, f.settle, wanted, len(misses))
	if len(misses) > 0 {
		t.Logf("%s: the calls that did not answer %s: %s", phase, wanted, strings.Join(misses, "; "))
	}
	if f.calls == 0 {
		return settled, nil
	}
	answered := map[string]int{}
	for i := 1; i <= f.calls; i++ {
		body, err := h.call(ctx, f.url)
		if err != nil || !slices.Contains(f.want, body) {
			h.logSite(ctx, t, f.site)
			return time.Time{}, fmt.Errorf("%s: call %d of %d after the settle: body %q, error %v; want %s",
				phase, i, f.calls, body, err, wanted)
		}
		answered[body]++
	}
	for _, body := range f.want {
		if answered[body] == 0 {
			h.logSite(ctx, t, f.site)
			return time.Time{}, fmt.Errorf("%s: none of %d calls after the settle answered %q; by body %v",
				phase, f.calls, body, answered)
		}
	}
	t.Logf("%s: %d calls answered by body %v, %.1fs after the fault",
		phase, f.calls, answered, time.Since(f.since).Seconds())
	return settled, nil
}

// gatewayAddrs returns the addresses of the live gateway pods on nodes, in
// the order of nodes and by node. A node without exactly one live gateway
// pod, or whose pod has no address, is an error.
func (h *harness) gatewayAddrs(ctx context.Context, nodes []string) (addrs []string, addrOf map[string]string,
	err error) {
	addrOf = make(map[string]string, len(nodes))
	for _, node := range nodes {
		pods, err := h.gatewayPods(ctx, node)
		if err != nil {
			return nil, nil, err
		}
		var live []corev1.Pod
		for _, p := range pods {
			if p.DeletionTimestamp == nil {
				live = append(live, p)
			}
		}
		switch {
		case len(live) != 1:
			return nil, nil, fmt.Errorf("%d live gateway pods on %s, want 1", len(live), node)
		case live[0].Status.PodIP == "":
			return nil, nil, fmt.Errorf("the gateway pod %s on %s has no address", live[0].Name, node)
		}
		addrOf[node] = live[0].Status.PodIP
		addrs = append(addrs, live[0].Status.PodIP)
	}
	return addrs, addrOf, nil
}

// awaitSlicesGone is the slice step of awaitFailover. It lists f.site's
// slices every slicePoll until f.gone holds for the slice of every node in
// f.nodes, or for its absence, and returns per node when a poll first saw it
// so. It logs that time per node with the prefix phase. A slice already gone
// at the first poll is seen gone then, and its name as "(none seen)". 15 s
// after f.since it returns an error that names the nodes whose slice is not
// gone.
func (h *harness) awaitSlicesGone(ctx context.Context, t *testing.T, phase, what string,
	f failover) (map[string]time.Time, error) {
	t.Helper()
	// nodeSlice is what the polls saw of a node's slice.
	type nodeSlice struct {
		name    string // of the slice last seen
		last    *discoveryv1.EndpointSlice
		lastErr error
	}
	states := make(map[string]*nodeSlice, len(f.nodes))
	for _, node := range f.nodes {
		states[node] = &nodeSlice{name: "(none seen)"}
	}
	seen := make(map[string]time.Time, len(f.nodes))
	var listErr error
	err := wait.PollUntilContextTimeout(ctx, slicePoll, time.Until(f.since.Add(failoverSliceLimit)), true,
		func(ctx context.Context) (bool, error) {
			list, err := h.siteSlices(ctx, f.site)
			if listErr = err; err != nil {
				return false, nil
			}
			now := time.Now()
			for _, node := range f.nodes {
				if _, done := seen[node]; done {
					continue
				}
				var mine []discoveryv1.EndpointSlice
				for _, s := range list {
					if s.Labels[epslices.LabelNode] == epslices.LabelValue(node) {
						mine = append(mine, s)
					}
				}
				sl := states[node]
				var s *discoveryv1.EndpointSlice
				switch len(mine) {
				case 0:
				case 1:
					s = &mine[0]
					sl.name = s.Name
				default:
					sl.lastErr = fmt.Errorf("%d slices for %s", len(mine), node)
					continue
				}
				sl.last, sl.lastErr = s, nil
				if f.gone(s) {
					seen[node] = now
				}
			}
			return len(seen) == len(f.nodes), nil
		})
	var notGone []string
	for _, node := range f.nodes {
		at, done := seen[node]
		sl := states[node]
		if done {
			t.Logf("%s: slice %s of %s for %s %s %.1fs after the fault",
				phase, sl.name, node, f.site, what, at.Sub(f.since).Seconds())
			continue
		}
		notGone = append(notGone, fmt.Sprintf("slice of %s for %s (%q) not %s within %s of the fault (last %+v, "+
			"last error %v)", node, f.site, sl.name, what, failoverSliceLimit, sl.last, sl.lastErr))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w (last error of the list: %v)", strings.Join(notGone, "; "), err, listErr)
	}
	return seen, nil
}

// startCalls is startCallsTo with siteURL.
func (h *harness) startCalls(t *testing.T) (stop func() (ok, failed int, bodies map[string]int)) {
	t.Helper()
	return h.startCallsTo(t, siteURL)
}

// startCallsTo starts a loop in the caller pod that calls url every 100 ms.
// stop ends it after its running call and returns the calls that succeeded,
// those that failed, and the successful calls per body. A test that ends
// before it calls stop ends the loop in its cleanup.
func (h *harness) startCallsTo(t *testing.T, url string) (stop func() (ok, failed int, bodies map[string]int)) {
	t.Helper()
	dir := fmt.Sprintf("/tmp/calls-%d", time.Now().UnixNano())
	if _, err := h.inCaller(t.Context(), "sh", "-c", callLoop, "sh", dir, url); err != nil {
		t.Fatalf("start the calls to %s: %v", url, err)
	}
	stopped := false
	t.Cleanup(func() {
		if stopped {
			return
		}
		// t.Context() has ended by now.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := h.inCaller(ctx, "touch", dir+"/stop"); err != nil {
			t.Logf("stop the calls to %s: %v", url, err)
		}
	})
	return func() (int, int, map[string]int) {
		t.Helper()
		stopped = true
		log, err := h.inCaller(t.Context(), "sh", "-c", stopCallLoop, "sh", dir)
		if err != nil {
			t.Fatalf("stop the calls to %s: %v", url, err)
		}
		ok, failed, bodies := 0, 0, map[string]int{}
		// trace draws the calls in order, one character per call: "x" for a
		// failed call, else the letter of its body; the bodies get letters
		// in the order they first appear.
		var trace, legend strings.Builder
		var failTimes []time.Time
		letters := map[string]byte{}
		for line := range strings.Lines(log) {
			line = strings.TrimSuffix(line, "\n")
			if stamp, isFail := strings.CutPrefix(line, "fail "); isFail {
				failed++
				trace.WriteByte('x')
				if sec, err := strconv.ParseInt(stamp, 10, 64); err == nil {
					failTimes = append(failTimes, time.Unix(sec, 0))
				}
				continue
			}
			body, found := strings.CutPrefix(line, "ok ")
			if !found {
				t.Fatalf("calls to %s: unexpected line %q in the log", url, line)
			}
			ok++
			bodies[body]++
			letter, seen := letters[body]
			if !seen {
				letter = byte('a' + len(letters))
				letters[body] = letter
				fmt.Fprintf(&legend, "%c = %q, ", letter, body)
			}
			trace.WriteByte(letter)
		}
		t.Logf("calls to %s: %d ok, %d failed; in order (%sx = failed):\n%s",
			url, ok, failed, legend.String(), trace.String())
		if len(failTimes) > 0 {
			first, last := failTimes[0], failTimes[len(failTimes)-1]
			t.Logf("calls to %s: the failed calls span %s to %s, %d s (whole seconds)", url,
				clock(first), clock(last), int(last.Sub(first).Seconds()))
		}
		return ok, failed, bodies
	}
}
