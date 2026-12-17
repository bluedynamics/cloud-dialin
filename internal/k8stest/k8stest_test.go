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

package k8stest_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/bluedynamics/cloud-dialin/internal/k8stest"
)

func TestAddSliceDeleteCollection(t *testing.T) {
	cs := fake.NewSimpleClientset()
	k8stest.AddSliceDeleteCollection(cs)
	for _, s := range []struct{ ns, name, pod string }{
		{"a", "one", "gw-old"}, {"a", "two", "gw-old"}, {"a", "three", "gw-new"}, {"b", "four", "gw-old"},
	} {
		_, err := cs.DiscoveryV1().EndpointSlices(s.ns).Create(t.Context(), &discoveryv1.EndpointSlice{
			Name: s.name, Namespace: s.ns, Labels: map[string]string{"pod": s.pod},
			AddressType: discoveryv1.AddressTypeIPv4,
		}, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	require.NoError(t, cs.DiscoveryV1().EndpointSlices("a").DeleteCollection(t.Context(), metav1.DeleteOptions{},
		metav1.ListOptions{LabelSelector: "pod=gw-old"}))

	names := func(ns string) []string {
		list, err := cs.DiscoveryV1().EndpointSlices(ns).List(t.Context(), metav1.ListOptions{})
		require.NoError(t, err)
		out := make([]string, 0, len(list.Items))
		for _, s := range list.Items {
			out = append(out, s.Name)
		}
		return out
	}
	assert.Equal(t, []string{"three"}, names("a"), "the matches in the namespace are gone")
	assert.Equal(t, []string{"four"}, names("b"), "another namespace is untouched")
}
