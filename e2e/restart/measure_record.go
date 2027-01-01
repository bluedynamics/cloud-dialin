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
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/bluedynamics/cloud-dialin/internal/epslices"
)

// The kinds of an apiEvent, and the verb of an object that the list before
// a watch returned.
const (
	kindPod     = "pod"
	kindSlice   = "slice"
	verbListed  = "LISTED"
	verbDeleted = string(watch.Deleted)
)

// portHTTP names the port of a site whose backends on the caller's node a
// hand-over's line reports.
const portHTTP = "http"

// envInt returns the integer in the environment variable name, def when it
// is unset.
func envInt(t *testing.T, name string, def int) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("%s=%q: %v", name, v, err)
	}
	return n
}

// recEvent is one line of the events file: an observation at one boundary
// of a call's way.
type recEvent struct {
	at   time.Time
	src  string
	text string
}

// apiEvent is one event of the API watch: the state of a gateway pod (kind
// "pod") or of an EndpointSlice of the namespace (kind "slice") when the
// event arrived.
type apiEvent struct {
	at time.Time
	// verb is the watch's ADDED, MODIFIED or DELETED, and LISTED for an
	// object that the list before the watch returned. node is the object's
	// gateway node, as shortNode names it. service is a slice's Service.
	// address is a pod's address, or that of a slice's endpoint.
	kind, verb, node, service, name, address string
	uid                                      types.UID
	// ready is a pod's Ready condition, or whether a slice has a ready
	// endpoint. deleting says that the object has a deletion timestamp.
	ready, deleting bool
}

// gone reports whether the event says that the object left the API.
func (e apiEvent) gone() bool { return e.verb == verbDeleted }

// recorder collects what happens around a fault on one clock: every node of
// a kind cluster, every pod and this process read the clock of the one
// machine. Each source stamps its events where it takes them, not where
// they arrive.
//
// Two sources are typed, and the numbers of the measure: lines are computed
// from them alone, with the calls that the loops of startCalls count (C90):
//
//	api    a watch of the gateway's pods and of the namespace's
//	       EndpointSlices; stamped when the event arrives here
//	node   the backends that the caller's node holds for the Services (see
//	       nodeBackends); a sample is stamped on the node
//
// The other sources are text. They feed the events file only, so they run
// only when E2E_MEASURE_DIR names a directory. stop then writes every
// event, sorted, to <directory>/<name>.events.log:
//
//	lbdb   (Cilium) the agent's own table of frontends, by a watch inside
//	       the agent: what the agent wants its maps to hold
//	flow   (Cilium) the caller pod's connects as the node's datapath saw
//	       them: the address a connect was translated to, SYN and RST
//	ct     (kube-proxy) the new connections of the caller's node to the
//	       Services, with the backend each was sent to
//	pod    every line of every gateway pod's log, stamped by the pod
//	conn   every gateway pod's counters of ended connections by result,
//	       scraped in a loop on the pod's node; an event per change
//	call   every call of a call loop in the caller pod, with its start, its
//	       duration, its result and wget's error text
//	test   what the test itself did
//
// A recorder of the API alone (see tryRecorder) has the source api and no
// other.
type recorder struct {
	h    *harness
	t    *testing.T
	dir  string // of the events file; empty for none
	name string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
	// node is the reader of the caller's node. A recorder of the API alone
	// (see tryRecorder) has none.
	node *nodeBackends

	mu       sync.Mutex
	api      []apiEvent
	live     map[types.UID]apiEvent // the last event of every object that the API holds
	relists  []relistSpan
	events   []recEvent
	followed map[string]bool // pod UIDs whose log and counters are followed
	calls    []*callLoopRec
}

// relistSpan is a time in which a watch of the API did not run: from the
// end of a watch to the list after which the next one started. The changes
// of that time carry the time of the list. to is zero while no watch has
// started again.
type relistSpan struct {
	what     string // "pods" or "slices"
	from, to time.Time
}

// startRecorder starts a recorder for the Services services of the test's
// namespace: the reader of the caller's node and the API watch, and with
// E2E_MEASURE_DIR the text sources. The call loops are started apart, with
// startCalls. A recorder that cannot start fails the test (C89). Of the
// sources that fail later, the reader of the caller's node fails the test
// when the recorder stops; a watch of the API that ends lists again and
// watches anew, and the numbers of a window that holds that time are not
// computed (apiWatched); a text source that ends stays ended, and nothing
// reports it. The recorder stops when the test ends, or earlier with stop.
func (h *harness) startRecorder(t *testing.T, name string, services ...string) *recorder {
	t.Helper()
	r, err := h.newRecorder(t, name, h.startNodeBackends(t, h.worker2, services...), services)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// tryRecorder starts a recorder of the API alone, for a test of the gate. It
// returns the error instead of failing the test: some tests only log their
// hand-over, and the recorder must not change their verdict (C91). Such a
// recorder reads no node and starts no text source, whatever E2E_MEASURE_DIR
// says: the reader of the caller's node keeps most of a core busy with
// Cilium, too much for the whole time of a test of the gate. Its one source,
// the watch, starts again by itself when it ends; handover returns an error
// for a window that holds that time.
func (h *harness) tryRecorder(t *testing.T) (*recorder, error) {
	t.Helper()
	return h.newRecorder(t, t.Name(), nil, nil)
}

// newRecorder starts a recorder with node, the reader of the caller's node,
// or of the API alone when node is nil. When the recorder cannot start, it
// stops the reader too.
func (h *harness) newRecorder(t *testing.T, name string, node *nodeBackends, services []string) (*recorder, error) {
	t.Helper()
	// The sources outlive the context of the test, which ends before the
	// test's cleanups run; stop ends them.
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{
		h: h, t: t, name: name, ctx: ctx, cancel: cancel, node: node,
		live: map[types.UID]apiEvent{}, followed: map[string]bool{},
	}
	if err := r.start(t.Context(), services); err != nil {
		r.end()
		return nil, fmt.Errorf("start the recorder %s: %w", name, err)
	}
	t.Cleanup(r.stop)
	return r, nil
}

func (r *recorder) start(ctx context.Context, services []string) error {
	if r.node != nil {
		var err error
		if r.dir, err = measureDir(); err != nil {
			return err
		}
	}
	if err := r.watchAPI(); err != nil {
		return err
	}
	if r.dir == "" {
		return nil
	}
	addrs := make([]string, 0, len(services))
	for _, name := range services {
		svc, err := r.h.cs.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("get Service %s: %w", name, err)
		}
		addrs = append(addrs, svc.Spec.ClusterIP)
		r.mark("Service %s has the address %s", name, svc.Spec.ClusterIP)
	}
	if r.h.cilium {
		return r.startCiliumSources(ctx, addrs)
	}
	r.startKubeProxySources(addrs)
	return nil
}

// end stops every source and waits for it.
func (r *recorder) end() {
	r.cancel()
	r.wg.Wait()
	if r.node != nil {
		r.node.stop()
	}
}

// add keeps a line for the events file.
func (r *recorder) add(at time.Time, src, format string, args ...any) {
	if r.dir == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, recEvent{at: at, src: src, text: fmt.Sprintf(format, args...)})
}

// mark records what the test did, and returns when.
func (r *recorder) mark(format string, args ...any) time.Time {
	now := time.Now()
	r.add(now, "test", format, args...)
	return now
}

// stop collects the call loops and ends every source. With a reader of the
// caller's node it logs how dense the node's samples were and how many of
// them failed, fails the test when the reader's loop ended by itself, and
// writes the events file when there is one. A second call does nothing.
func (r *recorder) stop() {
	r.once.Do(func() {
		r.mu.Lock()
		loops := slices.Clone(r.calls)
		r.mu.Unlock()
		for _, c := range loops {
			c.collect(r)
		}
		r.end()
		if r.node == nil {
			return
		}
		samples, longest := r.node.density()
		failed, last := r.node.failures()
		r.t.Logf("measure: node samples=%d failed=%d longest_ms=%d", samples, failed, longest.Milliseconds())
		if failed > 0 {
			r.t.Logf("measure: node: the last sample that could not be read: %.300q", last)
		}
		if err := r.node.failure(); err != nil {
			r.t.Error(err)
		}
		if r.dir != "" {
			r.writeEvents()
		}
	})
}

// writeEvents writes the events, sorted by their time, with the changes of
// the caller's node among them.
func (r *recorder) writeEvents() {
	for _, s := range r.node.changes() {
		since := "first sample"
		if !s.prevStart.IsZero() {
			since = fmt.Sprintf("the last sample of the old state started %.0f ms before", ms(s.start.Sub(s.prevStart)))
		}
		r.add(s.start, "node", "%s (%s, sample took %.0f ms)", describeBackends(s.backends), since,
			ms(s.end.Sub(s.start)))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	slices.SortStableFunc(r.events, func(a, b recEvent) int { return a.at.Compare(b.at) })
	var b strings.Builder
	for _, e := range r.events {
		fmt.Fprintf(&b, "%s %-5s %s\n", e.at.Format("15:04:05.000000"), e.src, e.text)
	}
	path := filepath.Join(r.dir, r.name+".events.log")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		r.t.Errorf("write the events: %v", err)
		return
	}
	r.t.Logf("measure: %d events in %s", len(r.events), path)
}

// --- the API ---

// watchAPI records every change of the gateway's pods and of the
// namespace's EndpointSlices.
func (r *recorder) watchAPI() error {
	pods := r.h.cs.CoreV1().Pods(namespace)
	selector := labels.SelectorFromSet(podLabels).String()
	err := r.watch("pods", func(ctx context.Context) (string, error) {
		list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return "", err
		}
		now := time.Now()
		listed := make(map[types.UID]bool, len(list.Items))
		for i := range list.Items {
			listed[list.Items[i].UID] = true
			r.podEvent(now, verbListed, &list.Items[i])
		}
		r.dropUnlisted(kindPod, now, listed)
		return list.ResourceVersion, nil
	}, func(ctx context.Context, rv string) (watch.Interface, error) {
		return pods.Watch(ctx, metav1.ListOptions{LabelSelector: selector, ResourceVersion: rv})
	}, func(at time.Time, e watch.Event) {
		if p, ok := e.Object.(*corev1.Pod); ok {
			r.podEvent(at, string(e.Type), p)
		}
	})
	if err != nil {
		return err
	}
	sl := r.h.cs.DiscoveryV1().EndpointSlices(namespace)
	return r.watch("slices", func(ctx context.Context) (string, error) {
		list, err := sl.List(ctx, metav1.ListOptions{})
		if err != nil {
			return "", err
		}
		now := time.Now()
		listed := make(map[types.UID]bool, len(list.Items))
		for i := range list.Items {
			listed[list.Items[i].UID] = true
			r.sliceEvent(now, verbListed, &list.Items[i])
		}
		r.dropUnlisted(kindSlice, now, listed)
		return list.ResourceVersion, nil
	}, func(ctx context.Context, rv string) (watch.Interface, error) {
		return sl.Watch(ctx, metav1.ListOptions{ResourceVersion: rv})
	}, func(at time.Time, e watch.Event) {
		if s, ok := e.Object.(*discoveryv1.EndpointSlice); ok {
			r.sliceEvent(at, string(e.Type), s)
		}
	})
}

// watch lists, then watches from the list's resource version, and lists
// again whenever the watch ends. It returns when the first watch runs. It
// keeps the time from a watch's end to the list after which the next one
// starts as a relistSpan: a change of that time carries the list's time.
func (r *recorder) watch(what string, list func(context.Context) (string, error),
	start func(context.Context, string) (watch.Interface, error), handle func(time.Time, watch.Event)) error {
	ready := make(chan struct{})
	r.wg.Go(func() {
		first := true
		lost := -1 // the index of the open span in r.relists; -1 while a watch runs
		for r.ctx.Err() == nil {
			rv, err := list(r.ctx)
			listed := time.Now()
			if err == nil {
				var w watch.Interface
				if w, err = start(r.ctx, rv); err == nil {
					if first {
						close(ready)
						first = false
					}
					if lost >= 0 {
						r.mu.Lock()
						r.relists[lost].to = listed
						r.mu.Unlock()
						lost = -1
					}
					for e := range w.ResultChan() {
						handle(time.Now(), e)
					}
					w.Stop()
				}
			}
			if r.ctx.Err() != nil {
				return
			}
			if lost < 0 && !first {
				r.mu.Lock()
				lost = len(r.relists)
				r.relists = append(r.relists, relistSpan{what: what, from: time.Now()})
				r.mu.Unlock()
			}
			r.add(time.Now(), "api", "watch of the %s ended (%v), listing again", what, err)
			time.Sleep(100 * time.Millisecond)
		}
	})
	select {
	case <-ready:
		return nil
	case <-time.After(30 * time.Second):
		return fmt.Errorf("the watch of the %s did not start within 30 s", what)
	}
}

// take keeps an event of the watch.
func (r *recorder) take(e apiEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.api = append(r.api, e)
	if e.gone() {
		delete(r.live, e.uid)
	} else {
		r.live[e.uid] = e
	}
}

// dropUnlisted records the deletion of every object of kind that the watch
// knew and that a new list no longer holds: the object left the API between
// two watches.
func (r *recorder) dropUnlisted(kind string, at time.Time, listed map[types.UID]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for uid, e := range r.live {
		if e.kind != kind || listed[uid] {
			continue
		}
		e.at, e.verb = at, verbDeleted
		r.api = append(r.api, e)
		delete(r.live, uid)
	}
}

// apiWatched returns nil when the watches of the API ran through the whole
// time from from to to. Otherwise it names the time in which one did not,
// from the watch's end to the list after which the next one started: the
// changes of that time carry the time of the list, so the watch's numbers
// do not hold for a window that holds it.
func (r *recorder) apiWatched(from, to time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.relists {
		if s.from.After(to) || !s.to.IsZero() && s.to.Before(from) {
			continue
		}
		window := fmt.Sprintf("the window from %s to %s", from.Format("15:04:05.000"), to.Format("15:04:05.000"))
		if s.to.IsZero() {
			return fmt.Errorf("the watch of the %s ended at %s, in %s, and has not started again",
				s.what, s.from.Format("15:04:05.000"), window)
		}
		return fmt.Errorf("the watch of the %s ended at %s and listed again at %s, in %s: the changes of that "+
			"time carry the time of the list", s.what, s.from.Format("15:04:05.000"), s.to.Format("15:04:05.000"),
			window)
	}
	return nil
}

// apiEvents returns the events of the watch in the order of their time.
func (r *recorder) apiEvents() []apiEvent {
	r.mu.Lock()
	events := slices.Clone(r.api)
	r.mu.Unlock()
	slices.SortStableFunc(events, func(a, b apiEvent) int { return a.at.Compare(b.at) })
	return events
}

// firstEvent returns the first event of the watch from from to to that
// match holds for.
func (r *recorder) firstEvent(from, to time.Time, match func(apiEvent) bool) (apiEvent, bool) {
	for _, e := range r.apiEvents() {
		if !e.at.Before(from) && !e.at.After(to) && match(e) {
			return e, true
		}
	}
	return apiEvent{}, false
}

func (r *recorder) podEvent(at time.Time, verb string, p *corev1.Pod) {
	node := r.h.shortNode(p.Spec.NodeName)
	r.take(apiEvent{
		at: at, kind: kindPod, verb: verb, node: node, name: p.Name, address: p.Status.PodIP, uid: p.UID,
		ready: podReady(p), deleting: p.DeletionTimestamp != nil,
	})
	if r.dir == "" {
		return
	}
	var containers strings.Builder
	for _, cs := range p.Status.ContainerStatuses {
		state := "waiting"
		switch {
		case cs.State.Running != nil:
			state = "running"
		case cs.State.Terminated != nil:
			state = "terminated"
		}
		containers.WriteString(" " + cs.Name + "=" + state)
	}
	r.add(at, "api", "pod %s %s uid=%s node=%s ip=%s ready=%t deleting=%t phase=%s%s",
		verb, p.Name, string(p.UID)[:8], node, p.Status.PodIP, podReady(p), p.DeletionTimestamp != nil,
		p.Status.Phase, containers.String())
	if verb == verbDeleted || p.Spec.NodeName == "" {
		return
	}
	r.mu.Lock()
	logs := !r.followed["log/"+string(p.UID)]
	if logs {
		r.followed["log/"+string(p.UID)] = true
	}
	counters := p.Status.PodIP != "" && !r.followed["conn/"+string(p.UID)]
	if counters {
		r.followed["conn/"+string(p.UID)] = true
	}
	r.mu.Unlock()
	tag := node + "/" + string(p.UID)[:4]
	if logs {
		r.wg.Go(func() { r.followPodLog(p.Name, tag) })
	}
	if counters {
		r.wg.Go(func() { r.followPodCounters(p.Spec.NodeName, p.Status.PodIP, tag) })
	}
}

func (r *recorder) sliceEvent(at time.Time, verb string, s *discoveryv1.EndpointSlice) {
	e := apiEvent{
		at: at, kind: kindSlice, verb: verb, node: s.Labels[epslices.LabelNode],
		service: s.Labels[discoveryv1.LabelServiceName], name: s.Name, uid: s.UID,
		deleting: s.DeletionTimestamp != nil,
	}
	for _, w := range r.h.workers() {
		if epslices.LabelValue(w) == e.node {
			e.node = r.h.shortNode(w)
		}
	}
	// The address is that of the first ready endpoint, and of the first
	// endpoint when none is ready. A slice of the gateway has one.
	for _, ep := range s.Endpoints {
		isReady := ep.Conditions.Ready != nil && *ep.Conditions.Ready
		if len(ep.Addresses) > 0 && (e.address == "" || isReady && !e.ready) {
			e.address = ep.Addresses[0]
		}
		e.ready = e.ready || isReady
	}
	r.take(e)
	if r.dir == "" {
		return
	}
	var b strings.Builder
	for _, ep := range s.Endpoints {
		fmt.Fprintf(&b, " %v ready=%s serving=%s terminating=%s", ep.Addresses, orUnset(ep.Conditions.Ready),
			orUnset(ep.Conditions.Serving), orUnset(ep.Conditions.Terminating))
	}
	r.add(at, "api", "slice %s %s svc=%s node=%s%s", verb, s.Name, e.service, e.node, b.String())
}

// --- the numbers of a hand-over ---

// podDeletion is the first event of the watch that shows a gateway pod
// leaving: with a deletion timestamp, or deleted.
type podDeletion struct {
	at            time.Time
	node, address string
	uid           types.UID
}

// deletions returns the gateway pods that began to leave from from to to,
// in that order.
func (r *recorder) deletions(from, to time.Time) []podDeletion {
	var (
		out  []podDeletion
		seen = map[types.UID]bool{}
	)
	for _, e := range r.apiEvents() {
		if e.kind != kindPod || seen[e.uid] || !e.deleting && !e.gone() {
			continue
		}
		seen[e.uid] = true
		if !e.at.Before(from) && !e.at.After(to) {
			out = append(out, podDeletion{at: e.at, node: e.node, address: e.address, uid: e.uid})
		}
	}
	return out
}

// deleteOrder returns the gateway nodes, as shortNode names them, in the
// order their pods got a deletion timestamp from from to to.
func (r *recorder) deleteOrder(from, to time.Time) []string {
	dels := r.deletions(from, to)
	order := make([]string, 0, len(dels))
	for _, d := range dels {
		order = append(order, d.node)
	}
	return order
}

// serversAt returns the gateway nodes that had a slice of service at at.
func (r *recorder) serversAt(service string, at time.Time) []string {
	nodes := map[types.UID]string{}
	for _, e := range r.apiEvents() {
		if e.kind != kindSlice || e.service != service || e.at.After(at) {
			continue
		}
		if e.gone() {
			delete(nodes, e.uid)
		} else {
			nodes[e.uid] = e.node
		}
	}
	servers := slices.Sorted(maps.Values(nodes))
	return slices.Compact(servers)
}

// apiGap returns the longest time from from to to in which the API showed
// no ready endpoint of service, and when that time began. Both are zero
// when the API always showed one.
func (r *recorder) apiGap(service string, from, to time.Time) (longest time.Duration, at time.Time) {
	var (
		ready = map[types.UID]bool{}
		since time.Time // when the last ready endpoint left; zero while there is one
	)
	// span counts a time without a ready endpoint that ends at end.
	span := func(end time.Time) {
		if since.IsZero() {
			return
		}
		start := since
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		if end.Sub(start) > longest {
			longest, at = end.Sub(start), start
		}
	}
	for _, e := range r.apiEvents() {
		if e.kind != kindSlice || e.service != service {
			continue
		}
		if e.gone() {
			delete(ready, e.uid)
		} else {
			ready[e.uid] = e.ready
		}
		switch some := slices.Contains(slices.Collect(maps.Values(ready)), true); {
		case some:
			span(e.at)
			since = time.Time{}
		case since.IsZero():
			since = e.at
		}
	}
	span(to)
	return longest, at
}

// noneReady returns the time from from to to in which none of the gateway
// nodes servers, as shortNode names them, had a ready gateway pod in the
// API: a pod whose Ready condition is true and that has no deletion
// timestamp, as the rollout log counts them (rolloutState). For one node it
// is that node's time without a ready pod. Several such times are added up.
func (r *recorder) noneReady(servers []string, from, to time.Time) time.Duration {
	var (
		pods  = map[types.UID]apiEvent{}
		since time.Time // when the last of the nodes lost its ready pod; zero while one has one
		total time.Duration
	)
	up := func() bool {
		for _, p := range pods {
			if slices.Contains(servers, p.node) && p.ready && !p.deleting {
				return true
			}
		}
		return false
	}
	// span adds the time without a ready pod on any of the nodes that ends at
	// end.
	span := func(end time.Time) {
		if since.IsZero() {
			return
		}
		start := since
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		if end.After(start) {
			total += end.Sub(start)
		}
	}
	for _, e := range r.apiEvents() {
		if e.kind != kindPod {
			continue
		}
		if e.at.After(to) {
			break
		}
		if e.gone() {
			delete(pods, e.uid)
		} else {
			pods[e.uid] = e
		}
		switch down := !up(); {
		case !down:
			span(e.at)
			since = time.Time{}
		case since.IsZero():
			since = e.at
		}
	}
	span(to)
	return total
}

// nodeWatched returns nil when the numbers of nodeEmpty for the port port
// of service hold from from to to: the reader of the caller's node reads
// that port, its samples cover that time (see nodeBackends.watched), and at
// least one of them showed a backend. A reader that keeps no line of the
// port shows it empty all the time, which a Service with a server never is.
func (r *recorder) nodeWatched(service, port string, from, to time.Time) error {
	key := service + ":" + port
	if !r.node.reads(key) {
		return fmt.Errorf("the reader of the caller's node does not read the port %s of %s", port, service)
	}
	if err := r.node.watched(from, to); err != nil {
		return err
	}
	changes, newest := r.node.changes(), r.node.latest()
	for i, c := range changes {
		// The last sample that showed c started at lastStart.
		lastStart := newest.start
		if i+1 < len(changes) {
			lastStart = changes[i+1].prevStart
		}
		if len(c.backends[key]) > 0 && !c.start.After(to) && !lastStart.Before(from) {
			return nil
		}
	}
	return fmt.Errorf("no sample of the caller's node showed a backend of %s from %s to %s: the reader keeps no "+
		"line of that port, or the port had no backend in all that time", key, from.Format("15:04:05.000"),
		to.Format("15:04:05.000"))
}

// nodeEmpty returns the longest time from from to to in which the caller's
// node held no backend of the port port of service, as the strict bounds
// that the samples give (see nodeSample): at least lo, at most hi. Both are
// 0 when every sample showed a backend. The numbers hold only for a time
// that the reader watched: see nodeWatched.
func (r *recorder) nodeEmpty(service, port string, from, to time.Time) (lo, hi time.Duration) {
	key := service + ":" + port
	changes := r.node.changes()
	newest := r.node.latest()
	clip := func(at time.Time) time.Time {
		if at.Before(from) {
			return from
		}
		if at.After(to) {
			return to
		}
		return at
	}
	for i := 0; i < len(changes); {
		if len(changes[i].backends[key]) > 0 {
			i++
			continue
		}
		// The node lost its last backend after the start of the last sample
		// with one, and before the end of this sample. Before its first
		// sample the reader knows nothing: the node may have been empty
		// since from.
		intoLo, intoHi := changes[i].prevStart, changes[i].end
		if intoLo.IsZero() {
			intoLo = from
		}
		// It got a backend again after the start of the last sample without
		// one, and before the end of the first sample with one. Without such
		// a sample it was empty at least until the start of the newest
		// sample, and it may be for the rest of the window.
		next := i + 1
		for next < len(changes) && len(changes[next].backends[key]) == 0 {
			next++
		}
		outLo, outHi := newest.start, to
		if next < len(changes) {
			outLo, outHi = changes[next].prevStart, changes[next].end
		}
		if most := clip(outHi).Sub(clip(intoLo)); most > hi {
			lo, hi = max(clip(outLo).Sub(clip(intoHi)), 0), most
		}
		i = next
	}
	return lo, hi
}

// nodeShows returns the first sample of the caller's node that ended after
// from, and not after to, by which the backends of key began to hold
// address, or with held false ceased to hold it. The node changed after the
// sample's prevStart and before its end.
func (r *recorder) nodeShows(key, address string, held bool, from, to time.Time) (nodeSample, bool) {
	changes := r.node.changes()
	for i := 1; i < len(changes); i++ {
		was := slices.Contains(changes[i-1].backends[key], address)
		is := slices.Contains(changes[i].backends[key], address)
		if was != held && is == held && changes[i].end.After(from) && !changes[i].end.After(to) {
			return changes[i], true
		}
	}
	return nodeSample{}, false
}

// handoverStats says how a rollout handed a Service with two servers from
// one server to the other.
type handoverStats struct {
	// order holds the gateway nodes in the order their pods were deleted.
	order []string
	// adjacent says that the Service's two servers were taken one right
	// after the other.
	adjacent bool
	// From the Ready of the new pod on the server that was taken first: to
	// the deletion of the pod on the other server (K33), and to the
	// readiness of the new pod's own endpoint (K34), which is negative when
	// the endpoint was ready first.
	podReadyToDelete, podReadyToEndpoint time.Duration
	// apiGap is the longest time in which the API showed no ready endpoint,
	// and apiGapAt when it began; both are zero without such a time.
	apiGap   time.Duration
	apiGapAt time.Time
	// overlap is the time for which the new endpoint was ready before the
	// old one left. It is not positive when there was a gap instead.
	overlap time.Duration
	// nodeRead says that the recorder reads the caller's node. Then the two
	// numbers after it are the strict bounds of the longest time in which
	// the node held no backend of the port http.
	nodeRead                 bool
	nodeEmptyLo, nodeEmptyHi time.Duration
	// err says why the numbers could not be computed.
	err error
}

// handover computes how the gateway's pods were replaced from from to to,
// and what that did to service, a Service with two servers. A recorder of
// the API alone computes what the API shows. handover computes no numbers
// for a time in which a watch of the API listed again (apiWatched), and,
// with a reader of the caller's node, for a time that the reader did not
// watch.
func (r *recorder) handover(service string, from, to time.Time) handoverStats {
	s := handoverStats{order: r.deleteOrder(from, to), nodeRead: r.node != nil}
	if s.err = r.apiWatched(from, to); s.err != nil {
		return s
	}
	s.apiGap, s.apiGapAt = r.apiGap(service, from, to)
	if s.nodeRead {
		if s.err = r.nodeWatched(service, portHTTP, from, to); s.err != nil {
			return s
		}
		s.nodeEmptyLo, s.nodeEmptyHi = r.nodeEmpty(service, portHTTP, from, to)
	}
	servers := r.serversAt(service, from)
	if len(servers) != 2 {
		s.err = fmt.Errorf("%s has the servers %v when the window starts, want two", service, servers)
		return s
	}
	// The deletions of the pods on the two servers, in their order.
	var (
		first, second       podDeletion
		firstPos, secondPos = -1, -1
	)
	for i, d := range r.deletions(from, to) {
		switch {
		case !slices.Contains(servers, d.node):
		case firstPos < 0:
			first, firstPos = d, i
		case secondPos < 0 && d.node != first.node:
			second, secondPos = d, i
		}
	}
	if secondPos < 0 {
		s.err = fmt.Errorf("the pods on %v were not both deleted: the order is %v", servers, s.order)
		return s
	}
	s.adjacent = secondPos == firstPos+1

	podIsReady, ok1 := r.firstEvent(first.at, to, func(e apiEvent) bool {
		return e.kind == kindPod && e.node == first.node && e.uid != first.uid && e.ready && !e.gone()
	})
	endpoint, ok2 := r.firstEvent(first.at, to, func(e apiEvent) bool {
		return e.kind == kindSlice && e.service == service && e.node == first.node && e.ready && !e.gone() &&
			e.address != first.address
	})
	left, ok3 := r.firstEvent(second.at, to, func(e apiEvent) bool {
		return e.kind == kindSlice && e.service == service && e.node == second.node && (e.gone() || !e.ready)
	})
	if !ok1 || !ok2 || !ok3 {
		s.err = fmt.Errorf("the watch did not show all of: the new pod on %s ready (%t), its endpoint of %s ready "+
			"(%t), the endpoint on %s gone (%t)", first.node, ok1, service, ok2, second.node, ok3)
		return s
	}
	s.podReadyToDelete = second.at.Sub(podIsReady.at)
	s.podReadyToEndpoint = endpoint.at.Sub(podIsReady.at)
	s.overlap = left.at.Sub(endpoint.at)
	return s
}

// String prints the numbers as the keys of a measure: line. The nodes of
// the order are abbreviated, "w4" for worker-4. gap_at is the local time of
// day at which the API's longest gap began, so that a failed call can be
// held against it (C95), and "-" without a gap. node_empty_ms is "-" when
// the recorder does not read the caller's node.
func (s handoverStats) String() string {
	order := make([]string, 0, len(s.order))
	for _, node := range s.order {
		order = append(order, strings.Replace(node, "worker-", "w", 1))
	}
	gapAt, overlap, nodeEmpty := "-", "-", "-"
	if s.apiGap.Milliseconds() > 0 {
		gapAt = s.apiGapAt.Local().Format("15:04:05.000")
	}
	if s.overlap > 0 {
		overlap = strconv.FormatInt(s.overlap.Milliseconds(), 10)
	}
	if s.nodeRead {
		nodeEmpty = fmt.Sprintf("%d..%d", s.nodeEmptyLo.Milliseconds(), s.nodeEmptyHi.Milliseconds())
	}
	return fmt.Sprintf("order=%s adjacent=%t pod_ready_to_delete_ms=%d pod_ready_to_endpoint_ms=%d api_gap_ms=%d "+
		"gap_at=%s overlap_ms=%s node_empty_ms=%s", strings.Join(order, ","), s.adjacent,
		s.podReadyToDelete.Milliseconds(), s.podReadyToEndpoint.Milliseconds(), s.apiGap.Milliseconds(), gapAt,
		overlap, nodeEmpty)
}

// --- the gateway pods ---

// followPodLog records every line of the pod's log under the time the pod
// wrote into it. The gateway logs JSON lines with the key time.
func (r *recorder) followPodLog(pod, tag string) {
	var stream io.ReadCloser
	for start := time.Now(); ; {
		var err error
		stream, err = r.h.cs.CoreV1().Pods(namespace).GetLogs(pod, &corev1.PodLogOptions{
			Container: gatewayContainerName, Follow: true,
		}).Stream(r.ctx)
		if err == nil {
			break
		}
		if r.ctx.Err() != nil || time.Since(start) > 90*time.Second {
			r.add(time.Now(), "pod", "%s: no log stream: %v", tag, err)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	defer stream.Close()
	sc := bufio.NewScanner(stream)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		var fields map[string]any
		at := time.Now()
		if err := json.Unmarshal([]byte(line), &fields); err == nil {
			if ts, ok := fields["time"].(string); ok {
				if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
					at = parsed.Local()
				}
			}
			delete(fields, "time")
			var b strings.Builder
			fmt.Fprintf(&b, "%v %q", fields["level"], fields["msg"])
			for _, k := range slices.Sorted(maps.Keys(fields)) {
				if k != "level" && k != "msg" {
					fmt.Fprintf(&b, " %s=%v", k, fields[k])
				}
			}
			line = b.String()
		}
		r.add(at, "pod", "%s: %s", tag, line)
	}
}

// podCounterLoop runs on the pod's node. $1 is the pod's address, $2 its
// metrics port. It prints, about seven times a second, the time and the
// pod's counters of ended connections, and ends when the pod no longer
// answers.
const podCounterLoop = `fails=0
while [ "$fails" -lt 20 ]; do
  t=$EPOCHREALTIME
  if m=$(curl -s --max-time 1 "http://$1:$2/metrics"); then
    fails=0
    echo "$t $(grep '^dialin_proxy_connections_total' <<<"$m" | tr '\n' ';')"
  else
    fails=$((fails + 1))
  fi
  sleep 0.12
done`

// followPodCounters records every change of the pod's
// dialin_proxy_connections_total. The proxy logs a refused connection only
// at the debug level, which the gateway's API cannot set, so the counter of
// the result no-peer is the sign of a refusal.
func (r *recorder) followPodCounters(node, ip, tag string) {
	last := map[string]string{}
	r.stream("conn "+tag, node, nil, podCounterLoop, []string{ip, strconv.Itoa(metricsPort)}, func(line string) {
		stamp, rest, _ := strings.Cut(line, " ")
		at, ok := parseEpoch(stamp)
		if !ok {
			return
		}
		var changed []string
		for m := range strings.SplitSeq(rest, ";") {
			series, value, found := strings.Cut(strings.TrimSpace(m), " ")
			if !found {
				continue
			}
			series = shortSeries(series)
			if last[series] != value {
				changed = append(changed, fmt.Sprintf("%s %s->%s", series, orZero(last[series]), value))
				last[series] = value
			}
		}
		if len(changed) > 0 {
			r.add(at, "conn", "%s: %s", tag, strings.Join(changed, " "))
		}
	})
}

// shortSeries turns a series of dialin_proxy_connections_total into
// site/port/result.
func shortSeries(series string) string {
	label := func(name string) string {
		_, rest, found := strings.Cut(series, name+`="`)
		if !found {
			return "?"
		}
		value, _, _ := strings.Cut(rest, `"`)
		return value
	}
	return label("site") + "/" + label("port") + "/" + label("result")
}

func orZero(s string) string {
	if s == "" {
		return "0"
	}
	return s
}

// --- the text sources of the caller's node ---

// stampLoop prefixes every line of the command $1 with the time it was
// read.
const stampLoop = `bash -c "$1" 2>&1 | while IFS= read -r line; do
  echo "$EPOCHREALTIME $line"
done`

// follow runs command on node, or with the exec prefix of ciliumAgent in
// the node's Cilium agent, and records each of its lines under the time the
// line was read where the command runs. A line that starts with a time of
// its own, as hubble's do, is recorded under that time.
func (r *recorder) follow(src, node string, agent []string, command string, keep func(string) bool) {
	r.wg.Go(func() {
		r.stream(src, node, agent, stampLoop, []string{command}, func(line string) {
			stamp, rest, _ := strings.Cut(line, " ")
			at, ok := parseEpoch(stamp)
			if !ok || (keep != nil && !keep(rest)) {
				return
			}
			if own, text, found := strings.Cut(rest, ": "); found {
				if parsed, err := time.Parse(time.RFC3339Nano, own); err == nil {
					at, rest = parsed.Local(), text
				}
			}
			r.add(at, src, "%s", rest)
		})
	})
}

// stream runs a bash script with its arguments where bashOn runs it, and
// hands each line of its output to handle, until the script ends or the
// recorder stops.
func (r *recorder) stream(what, node string, agent []string, script string, args []string, handle func(string)) {
	var out io.Reader
	cmd, err := bashOn(r.ctx, node, agent, script, args...)
	if err == nil {
		out, err = cmd.StdoutPipe()
	}
	if err == nil {
		cmd.Stderr = cmd.Stdout
		err = cmd.Start()
	}
	if err != nil {
		r.add(time.Now(), "test", "%s: %v", what, err)
		return
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		handle(sc.Text())
	}
	_ = cmd.Wait()
}

// startCiliumSources starts the text sources of the caller's node on Cilium
// for the Service addresses addrs.
func (r *recorder) startCiliumSources(ctx context.Context, addrs []string) error {
	agent, err := r.h.ciliumAgent(ctx, r.h.worker2)
	if err != nil {
		return err
	}
	// The agent's table of frontends: what it reconciles its maps to.
	r.follow("lbdb", r.h.worker2, agent, "cilium-dbg shell -- db/watch frontends", func(line string) bool {
		for _, a := range addrs {
			if strings.Contains(line, a+":") {
				return true
			}
		}
		return false
	})
	// The caller's connects as the datapath saw them. A connect to a Service
	// is translated at the socket (trace-sock); SYN and RST show where the
	// connection went and who ended it.
	observe := "hubble observe --follow --color never --time-format RFC3339Micro --pod " + namespace + "/" +
		callerName
	r.follow("flow", r.h.worker2, agent, observe+" --type trace-sock --type drop --type policy-verdict", nil)
	r.follow("flow", r.h.worker2, agent, observe+" --type trace:to-endpoint --type trace:to-network "+
		"--type trace:to-stack --type trace:from-endpoint", func(line string) bool {
		return strings.Contains(line, "(TCP Flags: SYN)") || strings.Contains(line, "RST")
	})
	return nil
}

// startKubeProxySources starts the text source of the caller's node with
// kube-proxy: every new connection to a Service address, with the backend
// it was sent to.
func (r *recorder) startKubeProxySources(addrs []string) {
	for _, a := range addrs {
		r.follow("ct", r.h.worker2, nil, "conntrack -E -e NEW -p tcp --orig-dst "+a+" -o timestamp", nil)
	}
}

// --- the calls ---

// timedCallLoop is the shell loop of startCalls; $1 is its directory, $2 the
// URL, $3 the pause between two calls. Per call it appends the start and the
// end in seconds with six decimals, wget's exit code, the body and wget's
// error text to the file log. It runs detached, as callLoop does.
const timedCallLoop = `dir=$1 url=$2 pause=$3
mkdir -p "$dir"
(
  while [ ! -e "$dir/stop" ]; do
    s=$EPOCHREALTIME
    body=$(wget -q -T 2 -O - "$url" 2>"$dir/err")
    rc=$?
    e=$EPOCHREALTIME
    echo "$s $e $rc body=$body err=$(tr '\n' ' ' <"$dir/err")" >> "$dir/log"
    sleep "$pause"
  done
  touch "$dir/done"
) </dev/null >/dev/null 2>&1 &
`

// callLoopRec is one loop of calls in the caller pod. It has its calls
// after collect.
type callLoopRec struct {
	label, dir string
	collected  bool
	ok, failed int
	all        []timedCall
}

// timedCall is one call of a call loop.
type timedCall struct {
	start, end time.Time
	ok         bool
	err        string // wget's error text
}

// startCalls starts a loop in the caller pod that calls url with pause
// between two calls. The loop ends, and its calls are counted, when collect
// is called or the recorder stops.
func (r *recorder) startCalls(label, url, pause string) *callLoopRec {
	r.t.Helper()
	c := &callLoopRec{label: label, dir: fmt.Sprintf("/tmp/measure-%s-%d", label, time.Now().UnixNano())}
	if _, err := r.h.inCaller(r.ctx, "bash", "-c", timedCallLoop, "bash", c.dir, url, pause); err != nil {
		r.t.Fatalf("start the calls to %s: %v", url, err)
	}
	r.mu.Lock()
	r.calls = append(r.calls, c)
	r.mu.Unlock()
	r.mark("calls %s: to %s every %s s plus the call's time", label, url, pause)
	return c
}

// collect stops the loop, reads its calls and logs how many succeeded and
// failed. A second call does nothing.
func (c *callLoopRec) collect(r *recorder) {
	r.t.Helper()
	if c.collected {
		return
	}
	c.collected = true
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	log, err := r.h.inCaller(ctx, "sh", "-c", stopCallLoop, "sh", c.dir)
	if err != nil {
		r.t.Errorf("stop the calls %s: %v", c.label, err)
		return
	}
	for line := range strings.Lines(log) {
		parts := strings.SplitN(strings.TrimSuffix(line, "\n"), " ", 4)
		if len(parts) < 4 {
			continue
		}
		start, ok1 := parseEpoch(parts[0])
		end, ok2 := parseEpoch(parts[1])
		if !ok1 || !ok2 {
			continue
		}
		body, errText, _ := strings.Cut(strings.TrimPrefix(parts[3], "body="), " err=")
		call := timedCall{start: start, end: end, ok: parts[2] == "0", err: strings.TrimSpace(errText)}
		c.all = append(c.all, call)
		if call.ok {
			c.ok++
			r.add(start, "call", "%s ok %q %.0f ms", c.label, body, ms(end.Sub(start)))
		} else {
			c.failed++
			r.add(start, "call", "%s FAIL rc=%s %.0f ms: %s", c.label, parts[2], ms(end.Sub(start)), call.err)
		}
	}
	r.t.Logf("measure: calls %s: %d ok, %d failed", c.label, c.ok, c.failed)
}

// failedIn returns, of the loop's calls that started at from or later and
// before to, how many failed and how many there were, and the failed calls
// per error: the part of wget's text that names the cause.
func (c *callLoopRec) failedIn(from, to time.Time) (failed, total int, errs map[string]int) {
	errs = map[string]int{}
	for _, call := range c.all {
		if call.start.Before(from) || !call.start.Before(to) {
			continue
		}
		total++
		if !call.ok {
			failed++
			errs[shortError(call.err)]++
		}
	}
	return failed, total, errs
}

// shortError returns the part of wget's error text after its last colon,
// which names the cause, with "_" for each blank.
func shortError(text string) string {
	if i := strings.LastIndex(text, ": "); i >= 0 {
		text = text[i+2:]
	}
	if text = strings.Join(strings.Fields(text), "_"); text == "" {
		return "no_error_text"
	}
	return text
}

// errorCounts prints the failed calls per error of some loops as
// "<error>=<count>,...", in the order of the errors' names, and "-" when
// there is none.
func errorCounts(errs ...map[string]int) string {
	sum := map[string]int{}
	for _, m := range errs {
		for text, n := range m {
			sum[text] += n
		}
	}
	if len(sum) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(sum))
	for _, text := range slices.Sorted(maps.Keys(sum)) {
		parts = append(parts, text+"="+strconv.Itoa(sum[text]))
	}
	return strings.Join(parts, ",")
}
