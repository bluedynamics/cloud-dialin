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
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// SitePorts is an accepted site with the gateway ports it is served on, in
// the order of its spec.ports.
type SitePorts struct {
	Site         *v1alpha1.DialinSite
	GatewayPorts []int32
}

// CallersPolicyName is the name of the gateway's callers' NetworkPolicy (C32).
func CallersPolicyName(gateway string) string { return gateway + "-callers" }

// CallersPolicy returns <gateway>-callers, selecting the gateway's pods, with ingress
// rules only: UDP 51820 from anywhere; TCP 9090 from spec.networkPolicy.metricsFrom, or
// from every namespace when it is empty; per site, its gateway ports from its
// allowedFrom, or from the pods of the gateway's namespace when allowedFrom is absent.
// Port 8080 gets no rule; the pod's node still reaches it (K4). The rules follow the
// order of sites and of their ports, so equal input gives an equal policy.
func CallersPolicy(gw *v1alpha1.DialinGateway, sites []SitePorts) *networkingv1.NetworkPolicy {
	udp, tcp := corev1.ProtocolUDP, corev1.ProtocolTCP
	port := func(protocol corev1.Protocol, p int32) networkingv1.NetworkPolicyPort {
		return networkingv1.NetworkPolicyPort{Protocol: &protocol, Port: new(intstr.FromInt32(p))}
	}

	metricsFrom := peersOrAll(gw.Spec.NetworkPolicy.MetricsFrom, networkingv1.NetworkPolicyPeer{
		NamespaceSelector: &metav1.LabelSelector{},
	})
	rules := []networkingv1.NetworkPolicyIngressRule{
		{Ports: []networkingv1.NetworkPolicyPort{port(udp, wireGuardPort)}},
		{Ports: []networkingv1.NetworkPolicyPort{port(tcp, metricsPort)}, From: metricsFrom},
	}
	for _, s := range sites {
		if len(s.GatewayPorts) == 0 {
			continue
		}
		var ports []networkingv1.NetworkPolicyPort
		for _, p := range s.GatewayPorts {
			ports = append(ports, port(tcp, p))
		}
		rules = append(rules, networkingv1.NetworkPolicyIngressRule{
			Ports: ports,
			From: peersOrAll(s.Site.Spec.AllowedFrom, networkingv1.NetworkPolicyPeer{
				PodSelector: &metav1.LabelSelector{},
			}),
		})
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: objectMeta(gw, CallersPolicyName(gw.Name)),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: podSelector(gw)},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     rules,
		},
	}
}

// peersOrAll returns a copy of peers, or fallback alone when peers is empty.
func peersOrAll(peers []networkingv1.NetworkPolicyPeer, fallback networkingv1.NetworkPolicyPeer) []networkingv1.NetworkPolicyPeer {
	if len(peers) == 0 {
		return []networkingv1.NetworkPolicyPeer{fallback}
	}
	out := make([]networkingv1.NetworkPolicyPeer, len(peers))
	for i := range peers {
		peers[i].DeepCopyInto(&out[i])
	}
	return out
}
