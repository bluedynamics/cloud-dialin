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

package source_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/source"
)

// changedCase is one update of site acme and whether Translate can see it.
type changedCase struct {
	name   string
	change func(*v1alpha1.DialinSite)
	served bool
}

// changedSite is acme as the controller leaves it: accepted, with its
// ports, two peers and a full status.
func changedSite() v1alpha1.DialinSite {
	site := testSite("ns", "acme", 0, 5)
	site.Generation = 3
	site.ResourceVersion = "10"
	site.Spec.Peers = append(site.Spec.Peers, v1alpha1.SitePeer{PublicKey: peerKey(6), Address: "10.33.0.6"})
	handshake := metav1.NewTime(created)
	site.Status.Peers = []v1alpha1.SitePeerStatus{
		{PublicKey: peerKey(5), Address: "10.33.0.5", State: v1alpha1.PeerConnected, Node: "n1", Zone: "z1", LastHandshake: &handshake},
		{PublicKey: peerKey(6), Address: "10.33.0.6", State: v1alpha1.PeerConnected, Node: "n2", Zone: "z2", LastHandshake: &handshake},
	}
	site.Status.ReadyPeers, site.Status.Zones = 2, 2
	site.Status.Ports[0].Reachable, site.Status.Ports[1].Reachable = true, true
	for _, c := range []string{v1alpha1.ConditionReady, v1alpha1.ConditionDegraded, v1alpha1.ConditionZoneRedundant} {
		meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
			Type: c, Status: metav1.ConditionTrue, Reason: "Test",
		})
	}
	return site
}

func changedCases() []changedCase {
	setFalse := func(t string) func(*v1alpha1.DialinSite) {
		return func(site *v1alpha1.DialinSite) {
			meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{Type: t, Status: metav1.ConditionFalse, Reason: "Changed"})
		}
	}
	return []changedCase{
		{"generation", func(s *v1alpha1.DialinSite) { s.Generation++ }, true},
		{"accepted false", setFalse(v1alpha1.ConditionAccepted), true},
		{"accepted removed", func(s *v1alpha1.DialinSite) {
			meta.RemoveStatusCondition(&s.Status.Conditions, v1alpha1.ConditionAccepted)
		}, true},
		{"service name", func(s *v1alpha1.DialinSite) { s.Status.ServiceName = "acme-svc" }, true},
		{"gateway port", func(s *v1alpha1.DialinSite) { s.Status.Ports[0].GatewayPort = 20002 }, true},
		{"port gone", func(s *v1alpha1.DialinSite) { s.Status.Ports = s.Status.Ports[:1] }, true},

		{"handshake", func(s *v1alpha1.DialinSite) {
			later := metav1.NewTime(created.Add(time.Minute))
			s.Status.Peers[0].LastHandshake = &later
		}, false},
		{"ready peers", func(s *v1alpha1.DialinSite) { s.Status.ReadyPeers = 1 }, false},
		{"zones", func(s *v1alpha1.DialinSite) { s.Status.Zones = 1 }, false},
		{"ready", setFalse(v1alpha1.ConditionReady), false},
		{"degraded", setFalse(v1alpha1.ConditionDegraded), false},
		{"zone redundant", setFalse(v1alpha1.ConditionZoneRedundant), false},
		{"reachable", func(s *v1alpha1.DialinSite) { s.Status.Ports[0].Reachable = false }, false},
		{"label and annotation", func(s *v1alpha1.DialinSite) {
			s.Labels = map[string]string{"a": "b"}
			s.Annotations = map[string]string{"c": "d"}
		}, false},
		{"resource version", func(s *v1alpha1.DialinSite) { s.ResourceVersion = "11" }, false},
	}
}

func TestServedChanged(t *testing.T) {
	for _, tc := range changedCases() {
		t.Run(tc.name, func(t *testing.T) {
			before := changedSite()
			after := *before.DeepCopy()
			tc.change(&after)
			assert.Equal(t, tc.served, source.ServedChanged(&before, &after))
		})
	}
}

// A change that ServedChanged calls unserved must leave Translate's result
// as it was, so a future Translate that reads another field fails here.
func TestServedChangedCoversTranslate(t *testing.T) {
	gw := testGateway("ns")
	other := testSite("ns", "other", 1, 7)
	for _, tc := range changedCases() {
		if tc.served {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			before := changedSite()
			after := *before.DeepCopy()
			tc.change(&after)
			require.False(t, source.ServedChanged(&before, &after))
			oldCfg, oldSkips := source.Translate(gw, []v1alpha1.DialinSite{before, other})
			newCfg, newSkips := source.Translate(gw, []v1alpha1.DialinSite{after, other})
			assert.Equal(t, oldCfg, newCfg)
			assert.Equal(t, oldSkips, newSkips)
			assert.Len(t, oldCfg.Sites, 2, "both sites are served, so the comparison means something")
		})
	}
}
