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
//
// A read shows the node at one moment between its start and its end, and
// nothing says which. So the bounds of a change are strict: the node took
// the state of a sample after prevStart and before end. They rest on the two
// stamps, which the loop takes on the node's clock right before and right
// after the dump. That clock is the one machine's, the test's too, and it
// must not step back. A state that came and went between two samples is not
// seen at all.
type nodeSample struct {
	// prevStart is when the last sample that showed the state before
	// started. It is zero in a reader's first sample.
	prevStart time.Time
	// start and end are the node's clock before and after the read.
	start, end time.Time
	// backends holds, per "<service>:<port name>", the pod addresses that a
	// connect to that port can be sent to, sorted. A port without a backend
	// has its key and no address.
	backends map[string][]string
	// raw is what backends was read from: the kept lines of the dump, each
	// ended by "|". A message that has to show what the reader saw shows it.
	raw string
}

// The two data planes the reader knows (C89).
const (
	readerCilium    = "cilium"
	readerKubeProxy = "kube-proxy"
)

// firstSampleLimit is how long a reader may take to deliver its first sample.
const firstSampleLimit = 30 * time.Second

// samplePause is the pause of a reader's loop between two samples, in
// seconds. Without it the Cilium reader, whose read is the costlier one,
// keeps more than a core of the node busy.
const samplePause = "0.02"

// blindLimit is the longest time between the starts of two samples that
// follow each other for which the reader still counts as watching. Two
// samples are usually 30 to 60 ms apart. The times without a backend that a
// hand-over's line reports are about half a second and longer; a time of
// that length without a sample could hide one.
const blindLimit = 250 * time.Millisecond

// backendLoop runs where a node's data plane is read, until it is stopped
// (see untilStopped). $1 is the command that dumps the data plane, $2 the
// pattern of the lines to keep, $3 the pause between two samples. It prints
// one line per sample: the time before the dump, the time after it, "ok" or
// "failed", and the kept lines, or after "failed" the dump's output, joined
// by "|".
const backendLoop = `while :; do
  s=$EPOCHREALTIME
  if dump=$($1 2>&1); then st=ok; else st=failed; fi
  e=$EPOCHREALTIME
  if [ "$st" = ok ]; then dump=$(grep -E -- "$2" <<<"$dump"); fi
  echo "$s $e $st $(tr '\n' '|' <<<"$dump")"
  sleep "$3"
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
	// pattern is the pattern of the lines of the dump that the loop keeps.
	pattern string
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
	blind    []blindSpan   // the times of more than blindLimit without a sample
	failed   int           // the samples that could not be read or parsed
	lastFail string        // the last of them
	stopped  time.Time     // when stop was called; zero before
	ended    error         // why the loop ended, unless stop ended it
}

// blindSpan is a time without a sample: from the start of one sample to the
// start of the next one.
type blindSpan struct{ from, to time.Time }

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

// newNodeBackends starts the reader of startNodeBackends and returns the
// error instead of failing the test. The caller stops the reader.
//
// With Cilium, which replaces kube-proxy in the test cluster, the reader runs
// in the agent's container on the node and reads the load-balancing map that
// a connect is translated by. Otherwise it runs in the node's container and
// reads kube-proxy's rules of the nat table: a port's chain has one jump per
// endpoint. Both loops pause samplePause between two reads.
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
		agent         []string
		dump, pattern string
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
		if err != nil {
			return nil, fmt.Errorf("the reader of %s's backends: docker exec %s iptables-save -t nat: %w: %.300q",
				node, node, err, out)
		}
		if !strings.Contains(string(out), ":KUBE-SERVICES ") {
			return nil, fmt.Errorf("no reader for the data plane of %s: the cluster has no DaemonSet cilium in "+
				"kube-system, and the node's nat table has no chain KUBE-SERVICES of kube-proxy", node)
		}
		n.reader = readerKubeProxy
		// kube-proxy's comment on the jump to an endpoint's chain names the
		// port and the endpoint: "<namespace>/<service>:<port name> ->
		// <address>:<port>".
		dump = "iptables-save -t nat"
		pattern = `--comment "` + regexp.QuoteMeta(namespace) + "/(" + strings.Join(names, "|") +
			`)(:[^ "]*)? -> .* -j KUBE-SEP-`
	}
	n.pattern = pattern

	// The loop outlives the context of the test, which ends before the
	// test's cleanups run; stop ends it.
	loopCtx, cancel := context.WithCancel(context.Background())
	n.cancel = cancel
	var (
		stderr bytes.Buffer
		out    io.Reader
	)
	cmd, err := bashOn(loopCtx, node, agent, backendLoop, dump, pattern, samplePause)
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
			why := cmp.Or(err, errors.New("exit status 0")).Error()
			if text := strings.TrimSpace(stderr.String()); text != "" {
				why += ": " + text
			}
			n.ended = fmt.Errorf("the loop of the reader of %s's backends ended by itself (%s)", node, why)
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
		"caller's context: %v); last failed sample: %.300q", node, n.reader, firstSampleLimit, n.ended, ctx.Err(),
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
	if n.samples > 0 {
		gap := start.Sub(n.newest.start)
		n.longest = max(n.longest, gap)
		if gap > blindLimit {
			n.blind = append(n.blind, blindSpan{from: n.newest.start, to: start})
		}
	}
	n.samples++
	sample := nodeSample{start: start, end: end, backends: backends, raw: parts[3]}
	if n.samples == 1 {
		n.changed = append(n.changed, sample)
		close(n.first)
	} else if sample.prevStart = n.newest.prevStart; !maps.EqualFunc(backends, n.newest.backends, slices.Equal) {
		sample.prevStart = n.newest.start
		n.changed = append(n.changed, sample)
	}
	n.newest = sample
}

// fail counts a sample that could not be read or parsed, and keeps it. Such
// a sample shows no state: it must not pass for a node without backends, and
// the time until the next sample that can be read is a time without a
// sample.
func (n *nodeBackends) fail(what string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.failed++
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
// of changes; its start says until when the reader has seen them at least.
func (n *nodeBackends) latest() nodeSample {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.newest
}

// dropSpan holds the strict bounds of the moment a node dropped an address
// from a Service's backends (see nodeSample): after lastWith, the start of
// the last sample that showed the address, and before firstWithout, the end
// of the first sample after it that did not.
type dropSpan struct{ lastWith, firstWithout time.Time }

// dropPoll is how often awaitDropped looks at the newest sample. Two samples
// are usually 30 to 60 ms apart.
const dropPoll = 10 * time.Millisecond

// awaitDropped returns once the newest sample shows none of addrs among the
// backends of any port of service, with the span in which the node dropped
// each of them.
//
// An address that no sample showed fails the wait once the others are gone:
// the samples then say nothing about when the node dropped it, and a reader
// that reads no backend at all would pass at once (C86). A reader whose loop
// has ended fails the wait at once: no sample can follow. At the deadline,
// or when ctx ends, the wait fails with the addresses that the node still
// holds. If the newest sample then started more than blindLimit before, the
// error leads with the reader instead, which has had no sample since, and
// says why as far as the reader knows. Each error names the node and shows
// the newest sample, as read and as the lines kept by the reader's pattern.
func (n *nodeBackends) awaitDropped(ctx context.Context, service string, addrs []string,
	deadline time.Time) (map[string]dropSpan, error) {
	tick := time.NewTicker(dropPoll)
	defer tick.Stop()
	for {
		// Once done is closed, ended and stopped no longer change.
		loopEnded := false
		select {
		case <-n.done:
			loopEnded = true
		default:
		}
		n.mu.Lock()
		spans, held, unseen := dropSpans(n.changed, service, addrs)
		newest, ended, stopped, failed, lastFail := n.newest, n.ended, n.stopped, n.failed, n.lastFail
		n.mu.Unlock()
		// loop says why the reader's loop ended; it is empty while the loop
		// runs.
		loop := ""
		switch {
		case ended != nil:
			loop = ended.Error()
		case loopEnded:
			loop = "its loop was stopped at " + stopped.Format("15:04:05.000")
		}
		failures := ""
		if failed > 0 {
			failures = fmt.Sprintf("; samples that could not be read: %d, the last one: %.300q", failed, lastFail)
		}
		// read and content describe the newest sample.
		read := fmt.Sprintf("read %s to %s", newest.start.Format("15:04:05.000"), newest.end.Format("15:04:05.000"))
		content := func() string {
			return fmt.Sprintf("%s; the lines kept by %#q: %q", describeBackends(newest.backends), n.pattern, newest.raw)
		}
		unseenToo := ""
		if len(unseen) > 0 {
			unseenToo = fmt.Sprintf(", and no sample showed %s", strings.Join(unseen, ", "))
		}
		// blind is the error of a reader that has had no sample since its
		// newest one started; when says at which moment of the wait, if not
		// at its loop's end.
		blind := func(when string) error {
			why := cmp.Or(loop, "its loop runs, and no read has ended since")
			if loop == "" && failed > 0 {
				why = "its loop runs"
			}
			return fmt.Errorf("the reader of %s's backends (%s) has had no sample since %s, for %d ms%s: %s%s; "+
				"its newest sample, %s, shows %s as a backend of %s%s: %s", n.node, n.reader,
				newest.start.Format("15:04:05.000"), time.Since(newest.start).Milliseconds(), when, why, failures,
				read, strings.Join(held, ", "), service, unseenToo, content())
		}
		// saw describes the newest sample and the reader's state.
		saw := func() string {
			s := "the newest sample, " + read + ": " + content() + failures
			if loop != "" {
				s += "; " + loop
			}
			return s
		}
		switch {
		case len(held) == 0 && len(unseen) == 0:
			return spans, nil
		case len(held) == 0:
			return nil, fmt.Errorf("no sample of the reader of %s's backends (%s) showed %s as a backend of %s, "+
				"so it cannot tell when the node dropped it; %s", n.node, n.reader, strings.Join(unseen, ", "),
				service, saw())
		case loopEnded:
			return nil, blind("")
		case !time.Now().Before(deadline) && time.Since(newest.start) > blindLimit:
			return nil, blind(" at the deadline " + deadline.Format("15:04:05.000"))
		case !time.Now().Before(deadline):
			return nil, fmt.Errorf("%s still holds %s as a backend of %s at the deadline %s%s; %s", n.node,
				strings.Join(held, ", "), service, deadline.Format("15:04:05.000"), unseenToo, saw())
		}
		select {
		case <-ctx.Done():
			if time.Since(newest.start) > blindLimit {
				return nil, blind(fmt.Sprintf(" when the wait ends (%v)", context.Cause(ctx)))
			}
			return nil, fmt.Errorf("%s still holds %s as a backend of %s when the wait ends (%w)%s; %s", n.node,
				strings.Join(held, ", "), service, context.Cause(ctx), unseenToo, saw())
		case <-tick.C:
		}
	}
}

// dropSpans reads a reader's changes for awaitDropped. It returns, for each
// address of addrs that the node held as a backend of service and then
// dropped, the span of the last drop; the addresses that the last change
// still holds; and those that no change showed.
func dropSpans(changes []nodeSample, service string,
	addrs []string) (spans map[string]dropSpan, held, unseen []string) {
	spans = map[string]dropSpan{}
	for _, addr := range addrs {
		var (
			span       dropSpan
			seen, with bool
		)
		for _, c := range changes {
			switch {
			case holdsBackend(c.backends, service, addr):
				seen, with = true, true
			case with:
				// The samples from the change before up to this one showed
				// the address; the last of them started at prevStart.
				span, with = dropSpan{lastWith: c.prevStart, firstWithout: c.end}, false
			}
		}
		switch {
		case with:
			held = append(held, addr)
		case !seen:
			unseen = append(unseen, addr)
		default:
			spans[addr] = span
		}
	}
	return spans, held, unseen
}

// holdsBackend reports whether backends hold addr for a port of service.
func holdsBackend(backends map[string][]string, service, addr string) bool {
	for key, list := range backends {
		if strings.HasPrefix(key, service+":") && slices.Contains(list, addr) {
			return true
		}
	}
	return false
}

// watched returns nil when the reader's samples cover the time from from to
// to: its first sample is not later than from, and no two samples that
// follow each other are more than blindLimit apart in that time, the newest
// sample and to among them. Otherwise it says which time has no sample, and
// why when the reader knows: its loop ended, or samples failed.
func (n *nodeBackends) watched(from, to time.Time) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	why := ""
	switch {
	case n.ended != nil:
		why = fmt.Sprintf(": %v", n.ended)
	case n.failed > 0:
		why = fmt.Sprintf(": samples that could not be read: %d, the last one: %.300q", n.failed, n.lastFail)
	}
	if first := n.changed[0].start; from.Before(first) {
		return fmt.Errorf("the reader of %s's backends (%s) has its first sample at %s, %d ms after the window's start",
			n.node, n.reader, first.Format("15:04:05.000"), first.Sub(from).Milliseconds())
	}
	// The time after the newest sample counts as far as the window goes.
	worst, at := time.Duration(0), time.Time{}
	for _, span := range append(slices.Clone(n.blind), blindSpan{from: n.newest.start, to: to}) {
		begin, end := span.from, span.to
		if begin.Before(from) {
			begin = from
		}
		if end.After(to) {
			end = to
		}
		if end.Sub(begin) > worst {
			worst, at = end.Sub(begin), begin
		}
	}
	if worst > blindLimit {
		return fmt.Errorf("the reader of %s's backends (%s) has no sample for %d ms from %s%s", n.node, n.reader,
			worst.Milliseconds(), at.Format("15:04:05.000"), why)
	}
	return nil
}

// reads reports whether the reader reads the port key,
// "<service>:<port name>".
func (n *nodeBackends) reads(key string) bool { return slices.Contains(n.keys, key) }

// density returns how many samples the reader has, and the longest time
// from one sample's start to the next one's. The time since the newest
// sample counts too, until now or until stop was called: a reader whose
// samples ceased has a long one.
func (n *nodeBackends) density() (samples int, longest time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	until := n.stopped
	if until.IsZero() {
		until = time.Now()
	}
	return n.samples, max(n.longest, until.Sub(n.newest.start))
}

// failures returns how many samples could not be read or parsed, and the
// last of them.
func (n *nodeBackends) failures() (failed int, last string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.failed, n.lastFail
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
		n.mu.Lock()
		n.stopped = time.Now()
		n.mu.Unlock()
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
