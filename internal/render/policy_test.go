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
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/bluedynamics/cloud-dialin/internal/render"
)

func policyPort(protocol corev1.Protocol, port int32) networkingv1.NetworkPolicyPort {
	return networkingv1.NetworkPolicyPort{Protocol: &protocol, Port: new(intstr.FromInt32(port))}
}

func TestCallersPolicy(t *testing.T) {
	acme := site()
	other := site()
	other.Name = "other"
	other.Spec.AllowedFrom = []networkingv1.NetworkPolicyPeer{
		{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "caller"}}},
	}

	got := render.CallersPolicy(gateway(), []render.SitePorts{
		{Site: acme, GatewayPorts: []int32{20000, 20001}},
		{Site: other, GatewayPorts: []int32{20002, 20003}},
	})

	assert.Equal(t, &networkingv1.NetworkPolicy{
		Name: "main-callers", Namespace: "connectors",
		Labels: map[string]string{
			"dialin.bluedynamics.eu/gateway": "main",
			"app.kubernetes.io/managed-by":   "cloud-dialin",
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{
				"app.kubernetes.io/name": "cloud-dialin-gateway", "app.kubernetes.io/instance": "main",
			}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{
				{Ports: []networkingv1.NetworkPolicyPort{policyPort(corev1.ProtocolUDP, 51820)}},
				{
					Ports: []networkingv1.NetworkPolicyPort{policyPort(corev1.ProtocolTCP, 9090)},
					From:  []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{}}},
				},
				{
					Ports: []networkingv1.NetworkPolicyPort{
						policyPort(corev1.ProtocolTCP, 20000), policyPort(corev1.ProtocolTCP, 20001),
					},
					From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}},
				},
				{
					Ports: []networkingv1.NetworkPolicyPort{
						policyPort(corev1.ProtocolTCP, 20002), policyPort(corev1.ProtocolTCP, 20003),
					},
					From: other.Spec.AllowedFrom,
				},
			},
		},
	}, got)
}

func TestCallersPolicyScrapesMetricsFromTheListedPeers(t *testing.T) {
	gw := gateway()
	gw.Spec.NetworkPolicy.MetricsFrom = []networkingv1.NetworkPolicyPeer{
		{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "monitoring"}}},
	}

	got := render.CallersPolicy(gw, nil)

	assert.Len(t, got.Spec.Ingress, 2, "no site, no site rule")
	assert.Equal(t, gw.Spec.NetworkPolicy.MetricsFrom, got.Spec.Ingress[1].From)
}

func TestCallersPolicyIsDeterministic(t *testing.T) {
	sites := func() []render.SitePorts {
		return []render.SitePorts{
			{Site: site(), GatewayPorts: []int32{20000, 20001}},
			{Site: site(), GatewayPorts: []int32{20002, 20003}},
		}
	}

	assert.Equal(t, render.CallersPolicy(gateway(), sites()), render.CallersPolicy(gateway(), sites()))
}
