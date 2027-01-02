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
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// setTakeover turns the gateway's restart takeover off, or on again (C36).
// The API has no field for it. Off scales the controller to 0, which would
// otherwise undo the change, and adds --takeover=false to the gateway's
// arguments in the DaemonSet. On removes the flag again, so the DaemonSet is
// as the controller renders it, and then scales the controller back. Both
// wait for the DaemonSet's rollout.
func (h *harness) setTakeover(ctx context.Context, on bool) error {
	if on {
		// The controller is scaled back also when the DaemonSet could not be
		// restored: it then restores the DaemonSet itself.
		return errors.Join(h.setTakeoverFlag(ctx, true), h.scaleController(ctx, controllerReplicas))
	}
	if err := h.scaleController(ctx, 0); err != nil {
		return err
	}
	return h.setTakeoverFlag(ctx, false)
}

// setTakeoverFlag adds --takeover=false to the gateway's arguments in the
// DaemonSet, or removes it, and waits for the rollout.
func (h *harness) setTakeoverFlag(ctx context.Context, on bool) error {
	dss := h.cs.AppsV1().DaemonSets(namespace)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		ds, err := dss.Get(ctx, daemonSetName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		containers := ds.Spec.Template.Spec.Containers
		i := slices.IndexFunc(containers, func(c corev1.Container) bool { return c.Name == gatewayContainerName })
		if i < 0 {
			return fmt.Errorf("DaemonSet %s has no container %s", daemonSetName, gatewayContainerName)
		}
		args := slices.DeleteFunc(slices.Clone(containers[i].Args), func(a string) bool {
			return strings.HasPrefix(a, "--takeover=")
		})
		if !on {
			args = append(args, "--takeover=false")
		}
		if slices.Equal(args, containers[i].Args) {
			return nil
		}
		containers[i].Args = args
		_, err = dss.Update(ctx, ds, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("set --takeover=%t: %w", on, err)
	}
	return h.waitRollout(ctx)
}

// scaleController sets the controller's replicas and waits until exactly
// that many of its pods exist and are available. With 0 the last pod is gone
// then, so the controller changes nothing any more.
func (h *harness) scaleController(ctx context.Context, replicas int32) error {
	deployments := h.cs.AppsV1().Deployments(controllerNamespace)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		scale, err := deployments.GetScale(ctx, controllerName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if scale.Spec.Replicas == replicas {
			return nil
		}
		scale.Spec.Replicas = replicas
		_, err = deployments.UpdateScale(ctx, controllerName, scale, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("scale the controller to %d: %w", replicas, err)
	}
	var (
		last    appsv1.DeploymentStatus
		pods    int
		lastErr error
	)
	err = wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		d, err := deployments.Get(ctx, controllerName, metav1.GetOptions{})
		if err != nil {
			lastErr = err
			return false, nil
		}
		// Terminating pods are listed too: a pod that still shuts down could
		// still reconcile.
		list, err := h.cs.CoreV1().Pods(controllerNamespace).List(ctx, metav1.ListOptions{LabelSelector: controllerSelector})
		if err != nil {
			lastErr = err
			return false, nil
		}
		s := d.Status
		last, pods, lastErr = s, len(list.Items), nil
		return s.ObservedGeneration >= d.Generation && s.Replicas == replicas && s.UpdatedReplicas == replicas &&
			s.AvailableReplicas == replicas && pods == int(replicas), nil
	})
	if err != nil {
		return fmt.Errorf("controller not at %d available replicas within 3 min: %w "+
			"(last status %+v, %d pods, last error %v)", replicas, err, last, pods, lastErr)
	}
	return nil
}

// newLeaderLimit is how long the new controller may take, from the end of
// its rollout, to lead.
const newLeaderLimit = 60 * time.Second

// restartController restarts the controller as every chart upgrade does,
// with kubectl rollout restart of its Deployment, waits up to 3 min for the
// rollout, and then up to 60 s until the new controller leads: the Lease of
// the leader election names another holder than before the restart. A ready
// pod does not lead yet. The old leader does not release the Lease when it
// stops, so the new pod takes it only once it has run out, and reconciles
// nothing before. What a caller observes after the return, it observes of a
// controller that works. A cleanup waits until exactly one controller pod
// runs and is available, also after a failure, so that the next test starts
// with one controller.
func (h *harness) restartController(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	t.Cleanup(func() {
		// t.Context() has ended by now.
		if err := h.scaleController(context.Background(), controllerReplicas); err != nil {
			t.Errorf("after the controller's restart: %v", err)
		}
	})
	before, err := h.controllerLeader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deployment := "deployment/" + controllerName
	restartedAt := time.Now()
	if _, err := h.kubectl(ctx, "-n", controllerNamespace, "rollout", "restart", deployment); err != nil {
		t.Fatal(err)
	}
	if _, err := h.kubectl(ctx, "-n", controllerNamespace, "rollout", "status", deployment, "--timeout=3m"); err != nil {
		h.logController(ctx, t)
		t.Fatal(err)
	}
	rolledOutAt := time.Now()
	var (
		leader  string // the holder of the last read that succeeded
		lastErr error
	)
	err = wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, newLeaderLimit, true,
		func(ctx context.Context) (bool, error) {
			holder, err := h.controllerLeader(ctx)
			if err != nil {
				// The read that the limit cuts short fails too.
				lastErr = err
				return false, nil
			}
			leader, lastErr = holder, nil
			return leader != "" && leader != before, nil
		})
	if err != nil {
		h.logController(ctx, t)
		t.Fatalf("no new controller leads within %s of the rollout: the Lease %s named %q at its last read, "+
			"before the restart %q: %v (last error %v)", newLeaderLimit, controllerLeaseName, leader, before, err, lastErr)
	}
	t.Logf("controller: the new controller leads %.1fs after the restart, %.1fs after its rollout "+
		"(Lease %s: %s, before %s)", time.Since(restartedAt).Seconds(), time.Since(rolledOutAt).Seconds(),
		controllerLeaseName, leader, before)
}

// controllerLeader returns the holder of the Lease of the controller's leader
// election, "" while it has none.
func (h *harness) controllerLeader(ctx context.Context) (string, error) {
	lease, err := h.cs.CoordinationV1().Leases(controllerNamespace).Get(ctx, controllerLeaseName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("get the controller's Lease %s: %w", controllerLeaseName, err)
	}
	if lease.Spec.HolderIdentity == nil {
		return "", nil
	}
	return *lease.Spec.HolderIdentity, nil
}

// setProbeInterval changes the gateway's spec.probe.interval to d, as a user
// changes a setting, and waits up to 60 s until the controller has rendered
// it into the DaemonSet's template as the argument --probe-interval=<d>
// (K30). The DaemonSet rolls then; the caller waits for that.
func (h *harness) setProbeInterval(t *testing.T, d time.Duration) {
	t.Helper()
	ctx := t.Context()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		gw := &v1alpha1.DialinGateway{}
		if err := h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: gatewayName}, gw); err != nil {
			return err
		}
		gw.Spec.Probe.Interval = &metav1.Duration{Duration: d}
		return h.api.Update(ctx, gw)
	})
	if err != nil {
		t.Fatalf("set the probe interval of gateway %s to %s: %v", gatewayName, d, err)
	}
	want := probeIntervalArg(d)
	var (
		last    []string
		lastErr error
	)
	err = wait.PollUntilContextTimeout(ctx, time.Second, 60*time.Second, true, func(ctx context.Context) (bool, error) {
		ds, err := h.cs.AppsV1().DaemonSets(namespace).Get(ctx, daemonSetName, metav1.GetOptions{})
		if err != nil {
			lastErr = err
			return false, nil
		}
		last, lastErr = gatewayArgs(&ds.Spec.Template.Spec), nil
		return slices.Contains(last, want), nil
	})
	if err != nil {
		h.logController(ctx, t)
		t.Fatalf("DaemonSet %s's template has no argument %s within 60 s: %v (last arguments %v, last error %v)",
			daemonSetName, want, err, last, lastErr)
	}
}

// probeIntervalArg is the gateway's argument for the probe interval d, as
// the controller renders it.
func probeIntervalArg(d time.Duration) string { return "--probe-interval=" + d.String() }

// gatewayArgs returns the arguments of the container gateway in spec, nil
// when spec has no such container.
func gatewayArgs(spec *corev1.PodSpec) []string {
	i := slices.IndexFunc(spec.Containers, func(c corev1.Container) bool { return c.Name == gatewayContainerName })
	if i < 0 {
		return nil
	}
	return spec.Containers[i].Args
}

// gatewayPodUIDs returns the UID of the live gateway pod per node. A node
// whose pod terminates and has no new pod yet has no entry: a rollout deletes
// the old pod of a down node at once (K28), and the node's kubelet confirms
// the deletion only when the node is back.
func (h *harness) gatewayPodUIDs(t *testing.T) map[string]types.UID {
	t.Helper()
	list, err := h.cs.CoreV1().Pods(namespace).List(t.Context(), metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(podLabels).String(),
	})
	if err != nil {
		t.Fatalf("list the gateway pods: %v", err)
	}
	uids := map[string]types.UID{}
	for _, p := range list.Items {
		if p.DeletionTimestamp != nil {
			continue
		}
		if uid, found := uids[p.Spec.NodeName]; found {
			t.Fatalf("two live gateway pods on %s: %s and %s", p.Spec.NodeName, uid, p.UID)
		}
		uids[p.Spec.NodeName] = p.UID
	}
	return uids
}
