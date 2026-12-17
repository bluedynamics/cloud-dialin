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

package render

import (
	"maps"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/validate"
)

// SiteService is the Service callers in the cluster reach a site through. It
// has no selector: the gateway pods write its EndpointSlices, which carry
// each port's gateway port under the port's name. gatewayPorts maps the
// site's port names to their gateway ports. The labels of spec.service give
// way to the operator's own.
func SiteService(site *v1alpha1.DialinSite, gatewayPorts map[string]int32) *corev1.Service {
	labels := maps.Clone(site.Spec.Service.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[epslices.LabelSite] = site.Name
	labels[epslices.LabelGateway] = site.Spec.GatewayRef.Name
	labels[labelManagedBy] = managedBy
	ports := make([]corev1.ServicePort, 0, len(site.Spec.Ports))
	for _, p := range site.Spec.Ports {
		ports = append(ports, corev1.ServicePort{
			Name:       p.Name,
			Protocol:   corev1.ProtocolTCP,
			Port:       p.Port,
			TargetPort: intstr.FromInt32(gatewayPorts[p.Name]),
		})
	}
	return &corev1.Service{
		Name:        validate.ServiceName(site),
		Namespace:   site.Namespace,
		Labels:      labels,
		Annotations: maps.Clone(site.Spec.Service.Annotations),
		Spec: corev1.ServiceSpec{
			Type:  corev1.ServiceTypeClusterIP,
			Ports: ports,
		},
	}
}
