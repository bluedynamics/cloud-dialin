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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// AddSliceDeleteCollection makes cs carry out a DeleteCollection of
// EndpointSlices: it deletes every slice in the call's namespace that the
// call's label selector matches. The fake's tracker has no case for
// DeleteCollection, so without it the call fails. A match that is gone by the
// time of its delete is skipped, as the API server does (K11).
func AddSliceDeleteCollection(cs *fake.Clientset) {
	AddSliceDeleteCollectionAfterList(cs, nil)
}

// AddSliceDeleteCollectionAfterList is AddSliceDeleteCollection with afterList
// called at the first DeleteCollection, between listing the matches and
// deleting them by name. afterList works on the tracker, not through cs: the
// fake holds its lock while a reactor runs (K13).
func AddSliceDeleteCollectionAfterList(cs *fake.Clientset, afterList func(k8stesting.ObjectTracker)) {
	gvr := discoveryv1.SchemeGroupVersion.WithResource("endpointslices")
	gvk := discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice")
	cs.PrependReactor("delete-collection", gvr.Resource, func(a k8stesting.Action) (bool, runtime.Object, error) {
		dc := a.(k8stesting.DeleteCollectionAction)
		list, err := cs.Tracker().List(gvr, gvk, dc.GetNamespace())
		if err != nil {
			return true, nil, err
		}
		var matches []discoveryv1.EndpointSlice
		for _, s := range list.(*discoveryv1.EndpointSliceList).Items {
			if dc.GetListRestrictions().Labels.Matches(labels.Set(s.Labels)) {
				matches = append(matches, s)
			}
		}
		if afterList != nil {
			hook := afterList
			afterList = nil
			hook(cs.Tracker())
		}
		for _, s := range matches {
			if err := cs.Tracker().Delete(gvr, s.Namespace, s.Name); err != nil && !apierrors.IsNotFound(err) {
				return true, nil, err
			}
		}
		return true, nil, nil
	})
}
