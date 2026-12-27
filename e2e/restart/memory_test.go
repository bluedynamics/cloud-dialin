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
	"math"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// The capacity target of the memory measurement (C81) and its objects. The
// gateway's nodeSelector matches no node, so it runs no pod and no remote
// connects; the controller accepts its sites all the same (K31).
const (
	capacityNamespace     = "dialin-capacity"
	capacityGateway       = "capacity"
	capacityKeySecret     = "capacity-key"
	capacityTunnelAddress = "10.40.0.1/21" // 1,500 peers do not fit into a /24
	capacitySites         = 500
	capacityPeersPerSite  = 3
	// capacityAcceptTimeout is how long the controller may take to accept
	// all sites after the last create, and capacityDeleteTimeout how long
	// the namespace may take to go away after its delete.
	capacityAcceptTimeout = 10 * time.Minute
	capacityDeleteTimeout = 10 * time.Minute

	// controllerContainerName is the controller's container, as the chart
	// renders it.
	controllerContainerName = "manager"
	memorySampleInterval    = 5 * time.Second
	// steadyPhase is how long the phase steady lasts, and the phase restart
	// from the moment the new controller leads.
	steadyPhase = 2 * time.Minute
	// memoryBound is half the chart's memory limit of 128 MiB for the
	// controller's container (C81).
	memoryBound = 64 << 20
)

// capacityPorts are the ports of every capacity site.
var capacityPorts = []sitePort{
	{name: "http", servicePort: 80, targetPort: 8080},
	{name: "alt", servicePort: 81, targetPort: 8081},
	{name: "admin", servicePort: 82, targetPort: 8082},
}

// The phases of the memory measurement, in order.
const (
	phaseCreate  = "create"
	phaseSteady  = "steady"
	phaseRestart = "restart"
)

// TestControllerMemoryAtTheCapacityTarget measures the working set of the
// controller's container with 500 sites of 3 peers and 3 ports each (C81):
// while it accepts them, in a steady state of 2 min, and over a restart, as
// every chart upgrade does (Review Focus 4), until the new controller has
// led for 2 min. It prints the peak of each phase in a measure: line. It
// asserts that every peak stays at or below half the chart's limit of
// 128 MiB and that the container is not restarted. No remote connects, so
// the controller has no EndpointSlices and no tunnel status to write; the
// bound leaves room for them.
func TestControllerMemoryAtTheCapacityTarget(t *testing.T) {
	h := newHarness(t)
	h.recreateNamespace(t, namespace) // no other gateway claims the NodePort or loads the controller (C81)
	h.recreateNamespace(t, capacityNamespace)
	t.Cleanup(func() { h.deleteNamespace(t, capacityNamespace, capacityDeleteTimeout) })
	h.createCapacityGateway(t)

	first := h.requireControllerReading(t)
	t.Logf("memory: before the sites, controller pod %s has a working set of %d bytes and %d restarts",
		first.pod, first.workingSet, first.restarts)
	sampler, stopSampler := h.startMemorySampler(t, phaseCreate)

	createdAt := time.Now()
	h.createCapacitySites(t)
	created := time.Since(createdAt)
	h.waitCapacitySitesAccepted(t)
	t.Logf("memory: %d sites created in %.1fs, all accepted %.1fs after the first create",
		capacitySites, created.Seconds(), time.Since(createdAt).Seconds())

	sampler.setPhase(phaseSteady, "")
	sleep(t, steadyPhase)
	steady := h.requireControllerReading(t)

	// The peak of the phase restart is the new pod's alone: until the
	// Deployment has created it, the newest pod is still the old one, at the
	// highest working set of the run. Those readings count under the phase
	// steady, so the bound covers them too.
	sampler.setPhase(phaseRestart, steady.pod)
	restartedAt := time.Now()
	h.restartController(t)
	t.Logf("memory: controller restarted and leading after %.1fs", time.Since(restartedAt).Seconds())
	sleep(t, steadyPhase)
	restarted := h.requireControllerReading(t)
	stopSampler()

	peaks := sampler.peaks(t)
	t.Logf("measure: sites=%d peers=%d ports=%d create_peak=%.1fMiB steady_peak=%.1fMiB restart_peak=%.1fMiB limit=128MiB",
		capacitySites, capacitySites*capacityPeersPerSite, capacitySites*len(capacityPorts),
		mebibytes(peaks[phaseCreate]), mebibytes(peaks[phaseSteady]), mebibytes(peaks[phaseRestart]))
	assert.LessOrEqual(t, max(peaks[phaseCreate], peaks[phaseSteady], peaks[phaseRestart]), uint64(memoryBound),
		"half the chart's limit of 128 MiB")

	assert.Equal(t, first.pod, steady.pod, "the controller's pod over the phases create and steady")
	assert.NotEqual(t, steady.pod, restarted.pod, "the controller's pod after the restart is a new one")
	sameContainer := assert.Equal(t, first.restarts, steady.restarts,
		"the restarts of the first pod's container over the phases create and steady")
	sameContainer = assert.Zero(t, restarted.restarts,
		"the restarts of the new pod's container over the phase restart") && sameContainer
	if !sameContainer {
		for _, r := range []controllerReading{steady, restarted} {
			t.Logf("memory: controller pod %s, %d restarts, last termination of the container manager: %s",
				r.pod, r.restarts, r.lastTermination)
		}
	}
}

// createCapacityGateway creates the gateway capacity with its key Secret. Its
// nodeSelector matches no node.
func (h *harness) createCapacityGateway(t *testing.T) {
	t.Helper()
	secret := &corev1.Secret{
		Name:       capacityKeySecret,
		Namespace:  capacityNamespace,
		StringData: map[string]string{"privateKey": generateKey(t).Base64()},
	}
	if _, err := h.cs.CoreV1().Secrets(capacityNamespace).Create(t.Context(), secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create key Secret %s: %v", capacityKeySecret, err)
	}
	h.create(t, &v1alpha1.DialinGateway{
		Name:      capacityGateway,
		Namespace: capacityNamespace,
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:        map[string]string{gatewayLabel: capacityGateway},
			TunnelAddress:       capacityTunnelAddress,
			PrivateKeySecretRef: &corev1.LocalObjectReference{Name: capacityKeySecret},
		},
	})
}

// createCapacitySites creates the sites s000 to s499 of the gateway capacity,
// one after another as a user applies them, each with 3 peers of new keys
// and 3 ports. The peers' addresses count up from 10.40.0.2.
func (h *harness) createCapacitySites(t *testing.T) {
	t.Helper()
	address := netip.MustParseAddr("10.40.0.2")
	for i := range capacitySites {
		peers := make([]v1alpha1.SitePeer, 0, capacityPeersPerSite)
		for range capacityPeersPerSite {
			peers = append(peers, v1alpha1.SitePeer{PublicKey: generateKey(t).PublicKey().String(), Address: address.String()})
			address = address.Next()
		}
		site := newSite(fmt.Sprintf("s%03d", i), peers, capacityPorts)
		site.Namespace = capacityNamespace
		site.Spec.GatewayRef.Name = capacityGateway
		h.create(t, site)
	}
}

// waitCapacitySitesAccepted waits until the controller has accepted every
// capacity site with a gateway port for each of its ports.
func (h *harness) waitCapacitySitesAccepted(t *testing.T) {
	t.Helper()
	var (
		accepted   int
		notYet     *v1alpha1.DialinSite // a site not accepted yet, for the failure message
		lastErr    error
		sitesFound int
	)
	err := wait.PollUntilContextTimeout(t.Context(), 2*time.Second, capacityAcceptTimeout, true,
		func(ctx context.Context) (bool, error) {
			var list v1alpha1.DialinSiteList
			if lastErr = h.api.List(ctx, &list, client.InNamespace(capacityNamespace)); lastErr != nil {
				return false, nil
			}
			accepted, notYet, sitesFound = 0, nil, len(list.Items)
			for i := range list.Items {
				site := &list.Items[i]
				if meta.IsStatusConditionTrue(site.Status.Conditions, v1alpha1.ConditionAccepted) &&
					len(site.Status.Ports) == len(capacityPorts) {
					accepted++
				} else if notYet == nil {
					notYet = site
				}
			}
			return accepted == capacitySites, nil
		})
	if err != nil {
		h.logController(t.Context(), t)
		if notYet != nil {
			logSection(t, "DialinSite "+notYet.Name+": status", asJSON(notYet.Status), nil)
		}
		t.Fatalf("%d of %d sites (%d found) accepted with a gateway port per port within %s: %v (last error %v)",
			accepted, capacitySites, sitesFound, capacityAcceptTimeout, err, lastErr)
	}
}

// deleteNamespace deletes the namespace name and waits up to timeout until it
// is gone. If it is not, it logs the sites left in it with their finalizers
// and fails the test.
func (h *harness) deleteNamespace(t *testing.T, name string, timeout time.Duration) {
	t.Helper()
	// t.Context() has ended by now.
	ctx := context.Background()
	nss := h.cs.CoreV1().Namespaces()
	deletedAt := time.Now()
	if err := nss.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		t.Errorf("delete namespace %s: %v", name, err)
		return
	}
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		_, err := nss.Get(ctx, name, metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	if err != nil {
		kctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		out, kerr := h.kubectl(kctx, "-n", name, "get", "dialinsites",
			"-o", "custom-columns=NAME:.metadata.name,FINALIZERS:.metadata.finalizers")
		logSection(t, "namespace "+name+": the sites left and their finalizers", out, kerr)
		t.Errorf("namespace %s not gone within %s of its delete: %v", name, timeout, err)
		return
	}
	t.Logf("memory: namespace %s gone %.1fs after its delete", name, time.Since(deletedAt).Seconds())
}

// controllerReading is one reading of the controller's container manager.
type controllerReading struct {
	pod             string // the controller pod's name
	workingSet      uint64 // in bytes, from the kubelet's summary
	restarts        int32
	lastTermination string // the reason of the container's last termination, or "none"
}

// kubeletSummary is the part of the kubelet's summary (stats/summary) the
// test reads. The module does not depend on k8s.io/kubelet, which has its
// types.
type kubeletSummary struct {
	Pods []struct {
		PodRef struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"podRef"`
		Containers []struct {
			Name   string `json:"name"`
			Memory *struct {
				WorkingSetBytes *uint64 `json:"workingSetBytes"`
			} `json:"memory"`
		} `json:"containers"`
	} `json:"pods"`
}

// controllerWorkingSet finds the controller's pod, the newest controller pod
// not being deleted, and reads the working set of its container manager from
// the summary of the pod's kubelet, through the API server's node proxy. It
// returns that with the container's restart count and last termination. A
// read fails while no such pod runs or while the kubelet has no stats of it
// yet, as right after the controller's restart.
func (h *harness) controllerWorkingSet(ctx context.Context) (controllerReading, error) {
	list, err := h.cs.CoreV1().Pods(controllerNamespace).List(ctx, metav1.ListOptions{LabelSelector: controllerSelector})
	if err != nil {
		return controllerReading{}, fmt.Errorf("list the controller pods: %w", err)
	}
	var pod *corev1.Pod
	for i := range list.Items {
		p := &list.Items[i]
		if p.DeletionTimestamp == nil && (pod == nil || pod.CreationTimestamp.Before(&p.CreationTimestamp)) {
			pod = p
		}
	}
	if pod == nil {
		return controllerReading{}, fmt.Errorf("no controller pod that is not being deleted")
	}
	r := controllerReading{pod: pod.Name, lastTermination: "none"}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != controllerContainerName {
			continue
		}
		r.restarts = cs.RestartCount
		if term := cs.LastTerminationState.Terminated; term != nil {
			r.lastTermination = fmt.Sprintf("%s, exit code %d at %s", term.Reason, term.ExitCode,
				term.FinishedAt.Format(time.TimeOnly))
		}
	}
	if pod.Spec.NodeName == "" {
		return controllerReading{}, fmt.Errorf("controller pod %s is not scheduled yet", pod.Name)
	}
	raw, err := h.cs.CoreV1().RESTClient().Get().
		AbsPath("/api/v1/nodes", pod.Spec.NodeName, "proxy", "stats", "summary").DoRaw(ctx)
	if err != nil {
		return controllerReading{}, fmt.Errorf("read the kubelet's summary of node %s: %w", pod.Spec.NodeName, err)
	}
	var summary kubeletSummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		return controllerReading{}, fmt.Errorf("parse the kubelet's summary of node %s: %w", pod.Spec.NodeName, err)
	}
	for _, p := range summary.Pods {
		if p.PodRef.Namespace != controllerNamespace || p.PodRef.Name != pod.Name {
			continue
		}
		for _, c := range p.Containers {
			if c.Name == controllerContainerName && c.Memory != nil && c.Memory.WorkingSetBytes != nil {
				r.workingSet = *c.Memory.WorkingSetBytes
				return r, nil
			}
		}
	}
	return controllerReading{}, fmt.Errorf("the kubelet's summary of node %s has no working set of container %s in pod %s",
		pod.Spec.NodeName, controllerContainerName, pod.Name)
}

// requireControllerReading reads the controller's working set, trying for
// up to 60 s: a controller pod that has just started has no stats yet.
func (h *harness) requireControllerReading(t *testing.T) controllerReading {
	t.Helper()
	var (
		r       controllerReading
		lastErr error
	)
	err := wait.PollUntilContextTimeout(t.Context(), 2*time.Second, 60*time.Second, true,
		func(ctx context.Context) (bool, error) {
			r, lastErr = h.controllerWorkingSet(ctx)
			return lastErr == nil, nil
		})
	require.NoError(t, err, "read the controller's working set within 60 s (last error %v)", lastErr)
	return r
}

// memorySampler reads the controller's working set every 5 s and keeps the
// peak of each phase.
type memorySampler struct {
	mu    sync.Mutex
	phase string
	// oldPod is the controller's pod of before the phase, "" for none. Its
	// readings count under the phase steady, the phase that pod ran in.
	oldPod  string
	peak    map[string]uint64
	samples map[string]int  // the readings counted per phase
	old     map[string]int  // the readings of oldPod per phase they were taken in
	failed  map[string]bool // the phases whose first failed read was logged
}

// startMemorySampler starts sampling in the phase phase. stop ends the
// sampling; a cleanup ends it too, because a goroutine must not log after
// its test.
func (h *harness) startMemorySampler(t *testing.T, phase string) (s *memorySampler, stop func()) {
	t.Helper()
	s = &memorySampler{
		phase: phase, peak: map[string]uint64{}, samples: map[string]int{}, old: map[string]int{},
		failed: map[string]bool{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The kubelet refreshes the numbers of its summary only every 10 to
		// 15 s. Two reads 5 s apart can return the same value, and a spike
		// that falls between two refreshes is not seen.
		tick := time.NewTicker(memorySampleInterval)
		defer tick.Stop()
		for {
			// A reading belongs to the phase in which its read started: a
			// read that returns after a phase change saw the phase before.
			phase, oldPod := s.current()
			r, err := h.controllerWorkingSet(ctx)
			if ctx.Err() != nil {
				return
			}
			s.record(t, phase, oldPod, r, err)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return s, stop
}

// record counts the reading r in the peak of phase, the phase in which its
// read started. A reading of the pod oldPod counts under the phase steady
// instead: the bound covers it there, and the peak of the phase restart stays
// the new pod's. The first such reading of a phase is logged. A failed read,
// as while the restarted controller's pod has no stats yet, is logged once
// per phase.
func (s *memorySampler) record(t *testing.T, phase, oldPod string, r controllerReading, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err != nil:
		if !s.failed[phase] {
			s.failed[phase] = true
			t.Logf("memory: phase %s: %v (the first failed read of the phase; the sampling goes on)", phase, err)
		}
	case r.pod == oldPod:
		if s.old[phase] == 0 {
			t.Logf("memory: phase %s: a reading of %d bytes of pod %s, the pod of before the phase, counts under "+
				"the phase %s (the first such reading of the phase; the sampling goes on)",
				phase, r.workingSet, r.pod, phaseSteady)
		}
		s.old[phase]++
		s.samples[phaseSteady]++
		s.peak[phaseSteady] = max(s.peak[phaseSteady], r.workingSet)
	default:
		s.samples[phase]++
		s.peak[phase] = max(s.peak[phase], r.workingSet)
	}
}

// setPhase starts the phase phase. oldPod is the controller's pod of before
// the phase, whose readings from now on count under the phase steady; ""
// names no such pod.
func (s *memorySampler) setPhase(phase, oldPod string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.phase, s.oldPod = phase, oldPod
}

// current returns the phase and the controller's pod of before it.
func (s *memorySampler) current() (phase, oldPod string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase, s.oldPod
}

// peaks logs, for each phase, the peak, the number of readings counted under
// it, and the number of readings of the pod of before the phase taken in it,
// which count under the phase steady. It fails the test for a phase without
// a reading, and returns the peaks in bytes by phase. Call it once the
// sampling has stopped.
func (s *memorySampler) peaks(t *testing.T) map[string]uint64 {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, phase := range []string{phaseCreate, phaseSteady, phaseRestart} {
		t.Logf("memory: phase %s: peak %d bytes in %d readings; %d readings taken in this phase were of the pod "+
			"of before it and count under the phase %s", phase, s.peak[phase], s.samples[phase], s.old[phase], phaseSteady)
		if s.samples[phase] == 0 {
			t.Errorf("phase %s: no reading of the controller's working set", phase)
		}
	}
	return s.peak
}

// mebibytes returns b in MiB, rounded up to a tenth, so that a peak above
// the bound never prints as the bound.
func mebibytes(b uint64) float64 { return math.Ceil(float64(b)*10/(1<<20)) / 10 }
