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

// Package k8stest helps tests that run against client-go's fake clientset.
// Only tests import it.
package k8stest

import (
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// AddSliceDeleteCollection makes cs carry out a DeleteCollection of
// EndpointSlices: it deletes every slice in the call's namespace that the
// call's label selector matches. The fake's tracker has no case for
// DeleteCollection, so without it the call fails.
func AddSliceDeleteCollection(cs *fake.Clientset) {
	gvr := discoveryv1.SchemeGroupVersion.WithResource("endpointslices")
	gvk := discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice")
	cs.PrependReactor("delete-collection", gvr.Resource, func(a k8stesting.Action) (bool, runtime.Object, error) {
		dc := a.(k8stesting.DeleteCollectionAction)
		list, err := cs.Tracker().List(gvr, gvk, dc.GetNamespace())
		if err != nil {
			return true, nil, err
		}
		for _, s := range list.(*discoveryv1.EndpointSliceList).Items {
			if !dc.GetListRestrictions().Labels.Matches(labels.Set(s.Labels)) {
				continue
			}
			if err := cs.Tracker().Delete(gvr, s.Namespace, s.Name); err != nil {
				return true, nil, err
			}
		}
		return true, nil, nil
	})
}
