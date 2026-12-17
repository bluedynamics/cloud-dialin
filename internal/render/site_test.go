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

package render_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/render"
)

// site is the site acme of gateway main in namespace connectors as the API
// server returns it, with ports http (80 → 8080) and alt (81 → 8081).
func site() *v1alpha1.DialinSite {
	return &v1alpha1.DialinSite{
		Namespace: "connectors", Name: "acme",
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: "main"},
			Peers:      []v1alpha1.SitePeer{{PublicKey: "unused", Address: "10.33.0.5"}},
			Ports: []v1alpha1.SitePort{
				{Name: "http", Port: 80, TargetPort: 8080, Protocol: new(corev1.ProtocolTCP)},
				{Name: "alt", Port: 81, TargetPort: 8081, Protocol: new(corev1.ProtocolTCP)},
			},
			MaxConnections: new(int32(200)),
		},
	}
}

func TestSiteService(t *testing.T) {
	s := site()
	s.Spec.Service = v1alpha1.SiteService{
		Labels: map[string]string{
			"example.com/team": "a",
			// The operator's own labels win.
			"dialin.bluedynamics.eu/site": "spoofed",
		},
		Annotations: map[string]string{"example.com/note": "b"},
	}

	svc := render.SiteService(s, map[string]int32{"http": 20000, "alt": 20001})

	assert.Equal(t, "acme", svc.Name)
	assert.Equal(t, "connectors", svc.Namespace)
	assert.Equal(t, map[string]string{
		"example.com/team":               "a",
		"dialin.bluedynamics.eu/site":    "acme",
		"dialin.bluedynamics.eu/gateway": "main",
		"app.kubernetes.io/managed-by":   "cloud-dialin",
	}, svc.Labels)
	assert.Equal(t, map[string]string{"example.com/note": "b"}, svc.Annotations)
	assert.Equal(t, corev1.ServiceTypeClusterIP, svc.Spec.Type)
	assert.Nil(t, svc.Spec.Selector, "the gateway pods' EndpointSlices attach by name")
	assert.Equal(t, []corev1.ServicePort{
		{Name: "http", Protocol: corev1.ProtocolTCP, Port: 80, TargetPort: intstr.FromInt32(20000)},
		{Name: "alt", Protocol: corev1.ProtocolTCP, Port: 81, TargetPort: intstr.FromInt32(20001)},
	}, svc.Spec.Ports)

	s.Spec.Service.Labels["example.com/team"] = "changed"
	assert.Equal(t, "a", svc.Labels["example.com/team"], "the Service does not share the site's maps")
}

func TestSiteServiceName(t *testing.T) {
	s := site()
	s.Spec.Service.Name = "acme-api"

	svc := render.SiteService(s, map[string]int32{"http": 20000, "alt": 20001})

	assert.Equal(t, "acme-api", svc.Name)
	assert.Equal(t, "acme", svc.Labels["dialin.bluedynamics.eu/site"])
	assert.Nil(t, svc.Annotations)
}
