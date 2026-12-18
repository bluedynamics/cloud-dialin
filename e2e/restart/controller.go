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
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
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
