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

package controller

import (
	"context"
	"errors"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/render"
)

// sweep deletes the slices and address states of the gateway that belong to
// no gateway node, and the site slices of gateway nodes that failed. nodes are
// the nodes that match the gateway's nodeSelector, alive the nodes with a live
// member. A node with a live member counts as a gateway node that has not
// failed: the cache may not have its labels or its readiness yet, and its pod
// writes slices and state. The address state of a failed node stays, so that
// the pod that starts there when the node is back takes its tunnels over.
// After a failure the next sweep waits sweepRetryMin, then twice as long at
// each failure up to sweepInterval; a success resets it.
func (w *worker) sweep(ctx context.Context, gw *v1alpha1.DialinGateway, nodes []corev1.Node,
	alive sets.Set[string], now time.Time) {
	gatewayNodes, servingNodes := alive.Clone(), alive.Clone()
	for i := range nodes {
		gatewayNodes.Insert(nodes[i].Name)
		if !nodeFailed(&nodes[i]) {
			servingNodes.Insert(nodes[i].Name)
		}
	}
	err := errors.Join(w.sweepSlices(ctx, gw, gatewayNodes, servingNodes), w.sweepStates(ctx, gw, nodes, gatewayNodes))
	if err != nil {
		logError(ctx, err, "sweep the slices and address states of gone and failed nodes")
		w.sweepRetry = min(max(2*w.sweepRetry, sweepRetryMin), sweepInterval)
		w.nextSweep = now.Add(w.sweepRetry)
		return
	}
	w.sweepRetry = 0
	w.nextSweep = now.Add(sweepInterval)
}

// nodeFailed reports whether the node's Ready condition is False or Unknown.
// A node without the condition has not reported yet and counts as not failed.
func nodeFailed(node *corev1.Node) bool {
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status != corev1.ConditionTrue
		}
	}
	return false
}

// sweepSlices deletes the gateway's slices whose node label matches none of
// gatewayNodes, and its site slices whose node label matches none of
// servingNodes, a subset of them, with one call per node label value. Such
// slices are left when a pod died before its holder reached a Lease, or before
// it deleted the slices of the start before it, and no new pod comes to its
// node to delete them: the node left the gateway or failed. The deletes for a
// dead holder select only the identity that the node's Lease names.
//
// The slice of the WireGuard Service, which has no site label, stays on a
// failed node: the node may come back with its pod and the pod's tunnels, and
// kube-proxy deletes their flows once the endpoint is gone. It names an address
// on its own node, which other nodes do not use.
func (w *worker) sweepSlices(ctx context.Context, gw *v1alpha1.DialinGateway,
	gatewayNodes, servingNodes sets.Set[string]) error {
	ofGateway, serving := labelValues(gatewayNodes), labelValues(servingNodes)
	api := w.members.Clientset.DiscoveryV1().EndpointSlices(gw.Namespace)
	selector := labels.Set{epslices.LabelGateway: gw.Name, discoveryv1.LabelManagedBy: epslices.ManagedBy}
	list, err := api.List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return err
	}
	gone := sets.New[string]()
	for i := range list.Items {
		value, ok := list.Items[i].Labels[epslices.LabelNode]
		_, ofSite := list.Items[i].Labels[epslices.LabelSite]
		if ok && (!ofGateway.Has(value) || ofSite && !serving.Has(value)) {
			gone.Insert(value)
		}
	}
	var errs []error
	for _, value := range sets.List(gone) {
		nodeSelector := labels.Merge(selector, labels.Set{epslices.LabelNode: value}).String()
		deleted := "deleted all slices of a node that left the gateway"
		if ofGateway.Has(value) {
			nodeSelector += "," + epslices.LabelSite
			deleted = "deleted the site slices of a gateway node that failed"
		}
		if err := api.DeleteCollection(ctx, metav1.DeleteOptions{},
			metav1.ListOptions{LabelSelector: nodeSelector}); err != nil {
			errs = append(errs, err)
			continue
		}
		logf.FromContext(ctx).Info(deleted, "node", value)
	}
	return errors.Join(errs...)
}

// labelValues returns the values of the node label that the slices of nodes
// have.
func labelValues(nodes sets.Set[string]) sets.Set[string] {
	values := sets.New[string]()
	for node := range nodes {
		values.Insert(epslices.LabelValue(node))
	}
	return values
}

// sweepStates deletes each address-state ConfigMap of the gateway that no
// gateway node has, by its address or, behind a LoadBalancer, by its name,
// and whose recorded node is no gateway node (C34). A state that cannot be
// read records no node.
func (w *worker) sweepStates(ctx context.Context, gw *v1alpha1.DialinGateway, nodes []corev1.Node,
	gatewayNodes sets.Set[string]) error {
	wanted := sets.New(stateConfigMaps(gw, render.Endpoints(gw, nodes, nil))...)
	api := w.members.Clientset.CoreV1().ConfigMaps(gw.Namespace)
	list, err := api.List(ctx, memberObjects(gw.Name))
	if err != nil {
		return err
	}
	var errs []error
	for i := range list.Items {
		cm := &list.Items[i]
		if wanted.Has(cm.Name) || !isStateConfigMap(gw.Name, cm.Name) {
			continue
		}
		// An unreadable state records no node, so it goes.
		state, _ := addrstate.FromConfigMap(cm)
		if gatewayNodes.Has(state.Node) {
			continue
		}
		err = api.Delete(ctx, cm.Name, preconditions(cm.UID, cm.ResourceVersion))
		switch {
		case err == nil:
			logf.FromContext(ctx).Info("deleted the address state no gateway node has", "configMap", cm.Name, "node", state.Node)
		case apierrors.IsNotFound(err) || apierrors.IsConflict(err): // gone or saved meanwhile
		default:
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// isStateConfigMap reports whether name is one of addrstate's names for
// gateway: by address or by node.
func isStateConfigMap(gateway, name string) bool {
	return strings.HasPrefix(name, gateway+"-addr-") || strings.HasPrefix(name, gateway+"-node-")
}
