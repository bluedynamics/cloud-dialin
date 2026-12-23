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

// The immutability rules sit on the spec, which always exists, because a
// rule on an optional field does not run when the field is added or
// removed.

// DialinGatewaySpec is a WireGuard dial-in gateway: one pod on each node
// nodeSelector matches, behind one UDP Service that remote sites dial.
// tunnelAddress and service.type are immutable. An unset service.type
// counts as its default, NodePort.
// +kubebuilder:validation:XValidation:rule="self.tunnelAddress == oldSelf.tunnelAddress",message="tunnelAddress is immutable; to change it, delete the gateway and create it again. To keep a generated key, restore its Secret from a backup before the create.",fieldPath=".tunnelAddress"
// +kubebuilder:validation:XValidation:rule="(has(self.service) && has(self.service.type) ? self.service.type : 'NodePort') == (has(oldSelf.service) && has(oldSelf.service.type) ? oldSelf.service.type : 'NodePort')",message="service.type is immutable; to change it, delete the gateway and create it again. To keep a generated key, restore its Secret from a backup before the create.",fieldPath=".service.type"
type DialinGatewaySpec struct {
	// nodeSelector selects the gateway servers; each matching node runs one
	// gateway pod.
	// +required
	// +kubebuilder:validation:MinProperties=1
	NodeSelector map[string]string `json:"nodeSelector"`

	// tolerations of the gateway pods.
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// zoneLabel is the node label that names a node's failure domain.
	// +optional
	// +kubebuilder:default="topology.kubernetes.io/zone"
	ZoneLabel *string `json:"zoneLabel,omitempty"`

	// The gateway pods take the address as a flag at start, so it cannot
	// change.

	// tunnelAddress is the gateway's tunnel address and, by its prefix, the
	// tunnel subnet: an IPv4 CIDR with a prefix length of at most 30, for
	// example 10.33.0.1/24. It is immutable. To change it, delete the
	// gateway and create it again. A generated key is then new, unless its
	// Secret is restored from a backup before the create; a key from
	// privateKeySecretRef stays.
	// +required
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:XValidation:rule="isCIDR(self) && cidr(self).ip().family() == 4 && cidr(self).prefixLength() <= 30",message="must be an IPv4 CIDR with a prefix length of at most 30, for example 10.33.0.1/24"
	TunnelAddress string `json:"tunnelAddress"`

	// service is the UDP Service remote sites dial.
	// +optional
	// +kubebuilder:default={}
	Service GatewayService `json:"service,omitempty"`

	// privateKeySecretRef names the Secret whose key "privateKey" holds the
	// gateway's WireGuard private key, base64 like `wg genkey`. The
	// controller generates the key when it is absent.
	// +optional
	PrivateKeySecretRef *corev1.LocalObjectReference `json:"privateKeySecretRef,omitempty"`

	// forwardPortRange is the range of the gateway pods' internal listener
	// ports, one per site port. It must not contain 8080 or 9090, the pods'
	// own ports.
	// +optional
	// +kubebuilder:default={}
	// +kubebuilder:validation:XValidation:rule="!has(self.from) || !has(self.to) || self.from <= self.to",message="from must not be greater than to"
	// +kubebuilder:validation:XValidation:rule="!has(self.from) || !has(self.to) || (!(self.from <= 8080 && 8080 <= self.to) && !(self.from <= 9090 && 9090 <= self.to))",message="must contain neither 8080 nor 9090, the gateway pods' own ports"
	ForwardPortRange PortRange `json:"forwardPortRange,omitempty"`

	// peerIdleTimeout is how long a gateway pod holds a peer that sends
	// nothing, a positive duration such as 45s.
	// +optional
	// +kubebuilder:default="45s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s')",message="must be a positive duration"
	PeerIdleTimeout *metav1.Duration `json:"peerIdleTimeout,omitempty"`

	// probe configures the gateway pods' probes of the sites' ports.
	// +optional
	// +kubebuilder:default={}
	Probe ProbeSpec `json:"probe,omitempty"`

	// memberLease configures the Lease each gateway pod renews while it is
	// alive.
	// +optional
	// +kubebuilder:default={}
	MemberLease MemberLeaseSpec `json:"memberLease,omitempty"`

	// networkPolicy configures the NetworkPolicies of the gateway pods.
	// +optional
	// +kubebuilder:default={}
	NetworkPolicy GatewayNetworkPolicy `json:"networkPolicy,omitempty"`

	// metrics configures the gateway pods' metrics.
	// +optional
	// +kubebuilder:default={}
	Metrics GatewayMetrics `json:"metrics,omitempty"`

	// podTemplate overrides parts of the gateway pods.
	// +optional
	// +kubebuilder:default={}
	PodTemplate GatewayPodTemplate `json:"podTemplate,omitempty"`
}

// GatewayService is the UDP Service of a gateway. It always has
// externalTrafficPolicy Local.
type GatewayService struct {
	// The gateway pods key their address state by public address behind a
	// NodePort and by node behind a LoadBalancer, and take that choice as a
	// flag at start.

	// type of the Service, NodePort or LoadBalancer. It is immutable. To
	// change the type, delete the gateway and create it again. A generated
	// key is then new, unless its Secret is restored from a backup before
	// the create; a key from privateKeySecretRef stays.
	// +optional
	// +kubebuilder:validation:Enum=NodePort;LoadBalancer
	// +kubebuilder:default=NodePort
	Type *corev1.ServiceType `json:"type,omitempty"`

	// nodePort of the Service's WireGuard port.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=31820
	NodePort *int32 `json:"nodePort,omitempty"`

	// annotations of the Service.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// PortRange is a range of ports, both ends included.
type PortRange struct {
	// from is the first port of the range.
	// +optional
	// +kubebuilder:validation:Minimum=1024
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=20000
	From *int32 `json:"from,omitempty"`

	// to is the last port of the range.
	// +optional
	// +kubebuilder:validation:Minimum=1024
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=29999
	To *int32 `json:"to,omitempty"`
}

// ProbeSpec configures the probes of the sites' ports. Its durations are
// positive, written like 5s or 1m30s.
type ProbeSpec struct {
	// The prober looks for due probes once a second.

	// interval between two probes of a port, at least 1s.
	// +optional
	// +kubebuilder:default="5s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="must be at least 1s"
	Interval *metav1.Duration `json:"interval,omitempty"`

	// timeout of one probe.
	// +optional
	// +kubebuilder:default="2s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s')",message="must be a positive duration"
	Timeout *metav1.Duration `json:"timeout,omitempty"`

	// failureThreshold is the number of failed probes in a row after which
	// a port counts as unreachable.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=2
	FailureThreshold *int32 `json:"failureThreshold,omitempty"`
}

// MemberLeaseSpec configures a gateway pod's member Lease. Its durations
// are positive, written like 10s or 1m30s.
type MemberLeaseSpec struct {
	// duration of the Lease.
	// +optional
	// +kubebuilder:default="10s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s')",message="must be a positive duration"
	Duration *metav1.Duration `json:"duration,omitempty"`

	// The lower limit keeps the pods and the controller from calling the API
	// server back to back.

	// renewInterval is how often the pod renews the Lease: at least 1s and
	// at most a third of the duration.
	// +optional
	// +kubebuilder:default="2s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="must be at least 1s"
	RenewInterval *metav1.Duration `json:"renewInterval,omitempty"`
}

// GatewayNetworkPolicy configures the NetworkPolicies of a gateway.
type GatewayNetworkPolicy struct {
	// enabled makes the controller create the NetworkPolicies.
	// +optional
	// +kubebuilder:default=true
	Enabled *bool `json:"enabled,omitempty"`

	// metricsFrom are the peers allowed to scrape the gateway pods' metrics.
	// Empty allows every namespace.
	// +optional
	MetricsFrom []networkingv1.NetworkPolicyPeer `json:"metricsFrom,omitempty"`
}

// GatewayMetrics configures the metrics of the gateway pods.
type GatewayMetrics struct {
	// peerDetail makes the pods export series with a peer label. Off, the
	// pods export none.
	// +optional
	// +kubebuilder:default=true
	PeerDetail *bool `json:"peerDetail,omitempty"`
}

// GatewayPodTemplate overrides parts of the gateway pods.
type GatewayPodTemplate struct {
	// resources of the gateway container.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// priorityClassName of the gateway pods.
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`
}

// DialinGatewayStatus is the observed state of a DialinGateway.
type DialinGatewayStatus struct {
	// observedGeneration is the generation the status describes.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// publicKey is the gateway's WireGuard public key, base64.
	// +optional
	PublicKey string `json:"publicKey,omitempty"`

	// endpoints has one entry per gateway server.
	// +optional
	Endpoints []GatewayEndpoint `json:"endpoints,omitempty"`

	// sites is the number of the gateway's accepted sites.
	// +optional
	Sites int32 `json:"sites"`

	// conditions are Ready, KeyReady and Degraded.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// GatewayEndpoint is a gateway server as remote sites reach it.
type GatewayEndpoint struct {
	// node is the server's Node.
	// +required
	Node string `json:"node"`

	// address is the server's public address and port, for example
	// 203.0.113.11:31820. Empty while the node has no public address.
	// +optional
	Address string `json:"address,omitempty"`

	// zone is the node's zoneLabel value.
	// +optional
	Zone string `json:"zone,omitempty"`

	// ready is set from the member Lease of the gateway pod on the node: true
	// while the controller judges that member alive, that is, while its Lease
	// is renewed within its duration. It does not follow the pod's readiness.
	// +required
	Ready bool `json:"ready"`

	// duplicateAddress is true when another node of the gateway has the same
	// public address.
	// +optional
	DuplicateAddress bool `json:"duplicateAddress,omitempty"`
}

// The limit keeps the names of the gateway's objects valid: the longest,
// the Service <name>-wireguard, adds 10 characters.

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=dgw,categories=dialin
// +kubebuilder:printcolumn:name="Sites",type=integer,JSONPath=`.status.sites`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 53 && self.metadata.name.matches('^[a-z]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name must be a DNS-1035 label of at most 53 characters"

// DialinGateway is a WireGuard dial-in gateway. Its name is a DNS-1035
// label of at most 53 characters.
type DialinGateway struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of DialinGateway
	// +required
	Spec DialinGatewaySpec `json:"spec"`

	// status defines the observed state of DialinGateway
	// +optional
	Status DialinGatewayStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// DialinGatewayList contains a list of DialinGateway
type DialinGatewayList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []DialinGateway `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &DialinGateway{}, &DialinGatewayList{})
		return nil
	})
}
