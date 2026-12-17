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
// no gateway node. After a failure the next sweep waits sweepRetryMin, then
// twice as long at each failure up to sweepInterval; a success resets it.
func (w *worker) sweep(ctx context.Context, gw *v1alpha1.DialinGateway, nodes []corev1.Node,
	gatewayNodes sets.Set[string], now time.Time) {
	err := errors.Join(w.sweepSlices(ctx, gw, gatewayNodes), w.sweepStates(ctx, gw, nodes, gatewayNodes))
	if err != nil {
		logError(ctx, err, "sweep the slices and address states of gone nodes")
		w.sweepRetry = min(max(2*w.sweepRetry, sweepRetryMin), sweepInterval)
		w.nextSweep = now.Add(w.sweepRetry)
		return
	}
	w.sweepRetry = 0
	w.nextSweep = now.Add(sweepInterval)
}

// sweepSlices deletes the gateway's slices whose node label matches no
// gateway node, with one call per node label value. Such slices are left
// when a pod died before its holder reached a Lease and no new pod comes to
// its node to delete them.
func (w *worker) sweepSlices(ctx context.Context, gw *v1alpha1.DialinGateway, gatewayNodes sets.Set[string]) error {
	keep := sets.New[string]()
	for node := range gatewayNodes {
		keep.Insert(epslices.LabelValue(node))
	}
	api := w.members.Clientset.DiscoveryV1().EndpointSlices(gw.Namespace)
	selector := labels.Set{epslices.LabelGateway: gw.Name, discoveryv1.LabelManagedBy: epslices.ManagedBy}
	list, err := api.List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return err
	}
	gone := sets.New[string]()
	for i := range list.Items {
		if value, ok := list.Items[i].Labels[epslices.LabelNode]; ok && !keep.Has(value) {
			gone.Insert(value)
		}
	}
	var errs []error
	for _, value := range sets.List(gone) {
		nodeSelector := labels.Merge(selector, labels.Set{epslices.LabelNode: value})
		if err := api.DeleteCollection(ctx, metav1.DeleteOptions{},
			metav1.ListOptions{LabelSelector: nodeSelector.String()}); err != nil {
			errs = append(errs, err)
			continue
		}
		logf.FromContext(ctx).Info("deleted the slices of a node that is no gateway node", "node", value)
	}
	return errors.Join(errs...)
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
