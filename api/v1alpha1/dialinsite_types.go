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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// DialinSiteSpec is a remote site: the WireGuard peers that dial a gateway
// for it, and the ports the cluster reaches on them through a Service.
type DialinSiteSpec struct {
	// gatewayRef names the gateway, in the site's namespace, the peers dial.
	// +required
	GatewayRef GatewayReference `json:"gatewayRef"`

	// peers are the WireGuard identities of the site, 1 to 16, each with
	// its own key and address.
	// +required
	// +listType=map
	// +listMapKey=publicKey
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:XValidation:rule="self.all(p, self.exists_one(q, q.address == p.address))",message="peer addresses must be unique"
	Peers []SitePeer `json:"peers"`

	// ports are the ports of the site's Service, 1 to 32, each with its own
	// name and Service port.
	// +required
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:XValidation:rule="self.all(p, self.exists_one(q, q.port == p.port))",message="Service ports must be unique"
	Ports []SitePort `json:"ports"`

	// allowedFrom are the NetworkPolicy peers allowed to connect to the
	// site's ports, 1 to 32 when present. Absent allows the pods in the
	// gateway's namespace.
	// +optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	AllowedFrom []networkingv1.NetworkPolicyPeer `json:"allowedFrom,omitempty"`

	// service configures the site's Service.
	// +optional
	// +kubebuilder:default={}
	Service SiteService `json:"service,omitempty"`

	// maxConnections is the limit of the site's open connections in one
	// gateway pod.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=200
	MaxConnections *int32 `json:"maxConnections,omitempty"`
}

// GatewayReference names a DialinGateway in the same namespace.
type GatewayReference struct {
	// name of the DialinGateway.
	// +required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// SitePeer is a WireGuard identity of a site.
type SitePeer struct {
	// publicKey is the peer's WireGuard public key, base64.
	// +required
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw480]=$`
	PublicKey string `json:"publicKey"`

	// address is the peer's tunnel address, an IPv4 address inside the
	// gateway's tunnel subnet.
	// +required
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:XValidation:rule="isIP(self) && ip(self).family() == 4",message="must be an IPv4 address"
	Address string `json:"address"`
}

// SitePort is a port of a site's Service.
type SitePort struct {
	// name of the Service port: at most 15 lower case letters, digits and
	// '-', with at least one letter, no "--", and neither starting nor
	// ending with '-'.
	// +required
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	// +kubebuilder:validation:XValidation:rule="self.matches('[a-z]') && !self.contains('--')",message="must contain a letter and no '--'"
	Name string `json:"name"`

	// port of the Service. Sites may use the same port.
	// +required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`

	// targetPort is the port on the remote peers.
	// +required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	TargetPort int32 `json:"targetPort"`

	// protocol of the port; only TCP.
	// +optional
	// +kubebuilder:validation:Enum=TCP
	// +kubebuilder:default=TCP
	Protocol *corev1.Protocol `json:"protocol,omitempty"`
}

// SiteService configures a site's Service.
type SiteService struct {
	// name of the Service, a DNS-1035 label. Empty means the site's name.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^([a-z]([-a-z0-9]*[a-z0-9])?)?$`
	Name string `json:"name,omitempty"`

	// annotations of the Service.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// labels of the Service.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
}

// DialinSiteStatus is the observed state of a DialinSite.
type DialinSiteStatus struct {
	// observedGeneration is the generation the status describes.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// serviceName is the name of the site's Service.
	// +optional
	ServiceName string `json:"serviceName,omitempty"`

	// ports has the controller's allocation for each port.
	// +optional
	Ports []SitePortStatus `json:"ports,omitempty"`

	// peers has the state of each peer.
	// +optional
	Peers []SitePeerStatus `json:"peers,omitempty"`

	// readyPeers is the number of connected peers.
	// +optional
	ReadyPeers int32 `json:"readyPeers"`

	// zones is the number of distinct zones of the connected peers.
	// +optional
	Zones int32 `json:"zones"`

	// conditions are Accepted, Ready, Degraded and ZoneRedundant.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// SitePortStatus is the state of a site's port.
type SitePortStatus struct {
	// name of the port.
	// +required
	Name string `json:"name"`

	// gatewayPort is the gateway pods' listener port the controller
	// allocated for the port.
	// +required
	GatewayPort int32 `json:"gatewayPort"`

	// reachable is true while a gateway pod reaches the port on a peer.
	// +required
	Reachable bool `json:"reachable"`
}

// The states of a peer in SitePeerStatus.
const (
	// PeerConnected: a gateway pod holds the peer.
	PeerConnected = "Connected"
	// PeerServerDown: the gateway server that last held the peer is down.
	PeerServerDown = "ServerDown"
	// PeerNoHandshake: no gateway pod has had a handshake with the peer.
	PeerNoHandshake = "NoHandshake"
)

// SitePeerStatus is the state of a site's peer.
type SitePeerStatus struct {
	// publicKey of the peer.
	// +required
	PublicKey string `json:"publicKey"`

	// address of the peer.
	// +required
	Address string `json:"address"`

	// state is Connected, ServerDown or NoHandshake.
	// +required
	State string `json:"state"`

	// node is the gateway server that holds the peer, or that last held it.
	// +optional
	Node string `json:"node,omitempty"`

	// zone of node.
	// +optional
	Zone string `json:"zone,omitempty"`

	// lastHandshake is the time of the peer's last handshake.
	// +optional
	LastHandshake *metav1.Time `json:"lastHandshake,omitempty"`
}

// The name is a label value on the site's Service and EndpointSlices and
// names the site in the gateway pods' configuration.

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=dsite,categories=dialin
// +kubebuilder:printcolumn:name="Gateway",type=string,JSONPath=`.spec.gatewayRef.name`
// +kubebuilder:printcolumn:name="Ready Peers",type=integer,JSONPath=`.status.readyPeers`
// +kubebuilder:printcolumn:name="Zones",type=integer,JSONPath=`.status.zones`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 63 && self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name must be a DNS-1123 label of at most 63 characters"
// +kubebuilder:validation:XValidation:rule="(has(self.spec.service.name) && self.spec.service.name != '') || (self.metadata.name.size() <= 63 && self.metadata.name.matches('^[a-z]([-a-z0-9]*[a-z0-9])?$'))",message="metadata.name must be a DNS-1035 label when spec.service.name is empty"

// DialinSite is a remote site that dials a DialinGateway. Its name must be
// a DNS-1123 label of at most 63 characters. When spec.service.name is
// empty, its name is the Service's name and must be a DNS-1035 label.
type DialinSite struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of DialinSite
	// +required
	Spec DialinSiteSpec `json:"spec"`

	// status defines the observed state of DialinSite
	// +optional
	Status DialinSiteStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// DialinSiteList contains a list of DialinSite
type DialinSiteList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []DialinSite `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &DialinSite{}, &DialinSiteList{})
		return nil
	})
}
