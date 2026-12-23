---
myst:
  heading_anchors: 4
---

# API reference

This page lists the fields of `DialinGateway` and `DialinSite`.
It is generated from the Go types by `make docs-api`.

## Packages
- [dialin.bluedynamics.eu/v1alpha1](#dialinbluedynamicseuv1alpha1)


## dialin.bluedynamics.eu/v1alpha1

Package v1alpha1 contains API Schema definitions for the dialin v1alpha1 API group.

### Resource types
- [DialinGateway](#dialingateway)
- [DialinSite](#dialinsite)



(api-dialingateway)=
#### DialinGateway



DialinGateway is a WireGuard dial-in gateway. Its name is a DNS-1035
label of at most 53 characters.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `dialin.bluedynamics.eu/v1alpha1` | | |
| `kind` _string_ | `DialinGateway` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  | Optional: \{\} <br /> |
| `spec` _[DialinGatewaySpec](#dialingatewayspec)_ | spec defines the desired state of DialinGateway |  | Required: \{\} <br /> |
| `status` _[DialinGatewayStatus](#dialingatewaystatus)_ | status defines the observed state of DialinGateway |  | Optional: \{\} <br /> |


(api-dialingatewayspec)=
#### DialinGatewaySpec



DialinGatewaySpec is a WireGuard dial-in gateway: one pod on each node
nodeSelector matches, behind one UDP Service that remote sites dial.
tunnelAddress and service.type are immutable. An unset service.type
counts as its default, NodePort.



_Appears in:_
- [DialinGateway](#dialingateway)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `nodeSelector` _object (keys:string, values:string)_ | nodeSelector selects the gateway servers; each matching node runs one<br />gateway pod. |  | MinProperties: 1 <br />Required: \{\} <br /> |
| `tolerations` _[Toleration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#toleration-v1-core) array_ | tolerations of the gateway pods. |  | Optional: \{\} <br /> |
| `zoneLabel` _string_ | zoneLabel is the node label that names a node's failure domain. | topology.kubernetes.io/zone | Optional: \{\} <br /> |
| `tunnelAddress` _string_ | tunnelAddress is the gateway's tunnel address and, by its prefix, the<br />tunnel subnet: an IPv4 CIDR with a prefix length of at most 30, for<br />example 10.33.0.1/24. It is immutable. To change it, delete the<br />gateway and create it again. A generated key is then new, unless its<br />Secret is restored from a backup before the create; a key from<br />privateKeySecretRef stays. |  | MaxLength: 18 <br />Required: \{\} <br /> |
| `service` _[GatewayService](#gatewayservice)_ | service is the UDP Service remote sites dial. | \{  \} | Optional: \{\} <br /> |
| `privateKeySecretRef` _[LocalObjectReference](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#localobjectreference-v1-core)_ | privateKeySecretRef names the Secret whose key "privateKey" holds the<br />gateway's WireGuard private key, base64 like `wg genkey`. The<br />controller generates the key when it is absent. |  | Optional: \{\} <br /> |
| `forwardPortRange` _[PortRange](#portrange)_ | forwardPortRange is the range of the gateway pods' internal listener<br />ports, one per site port. It must not contain 8080 or 9090, the pods'<br />own ports. | \{  \} | Optional: \{\} <br /> |
| `peerIdleTimeout` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#duration-v1-meta)_ | peerIdleTimeout is how long a gateway pod holds a peer that sends<br />nothing, a positive duration such as 45s. | 45s | Pattern: `^([0-9]+(\.[0-9]+)?(ns\|us\|µs\|ms\|s\|m\|h))+$` <br />Type: string <br />Optional: \{\} <br /> |
| `probe` _[ProbeSpec](#probespec)_ | probe configures the gateway pods' probes of the sites' ports. | \{  \} | Optional: \{\} <br /> |
| `memberLease` _[MemberLeaseSpec](#memberleasespec)_ | memberLease configures the Lease each gateway pod renews while it is<br />alive. | \{  \} | Optional: \{\} <br /> |
| `networkPolicy` _[GatewayNetworkPolicy](#gatewaynetworkpolicy)_ | networkPolicy configures the NetworkPolicies of the gateway pods. | \{  \} | Optional: \{\} <br /> |
| `metrics` _[GatewayMetrics](#gatewaymetrics)_ | metrics configures the gateway pods' metrics. | \{  \} | Optional: \{\} <br /> |
| `podTemplate` _[GatewayPodTemplate](#gatewaypodtemplate)_ | podTemplate overrides parts of the gateway pods. | \{  \} | Optional: \{\} <br /> |


(api-dialingatewaystatus)=
#### DialinGatewayStatus



DialinGatewayStatus is the observed state of a DialinGateway.



_Appears in:_
- [DialinGateway](#dialingateway)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `observedGeneration` _integer_ | observedGeneration is the generation the status describes. |  | Optional: \{\} <br /> |
| `publicKey` _string_ | publicKey is the gateway's WireGuard public key, base64. |  | Optional: \{\} <br /> |
| `endpoints` _[GatewayEndpoint](#gatewayendpoint) array_ | endpoints has one entry per gateway server. |  | Optional: \{\} <br /> |
| `sites` _integer_ | sites is the number of the gateway's accepted sites. |  | Optional: \{\} <br /> |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#condition-v1-meta) array_ | conditions are Ready, KeyReady and Degraded. |  | Optional: \{\} <br /> |


(api-dialinsite)=
#### DialinSite



DialinSite is a remote site that dials a DialinGateway. Its name must be
a DNS-1123 label of at most 63 characters. When spec.service.name is
empty, its name is the Service's name and must be a DNS-1035 label.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `dialin.bluedynamics.eu/v1alpha1` | | |
| `kind` _string_ | `DialinSite` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  | Optional: \{\} <br /> |
| `spec` _[DialinSiteSpec](#dialinsitespec)_ | spec defines the desired state of DialinSite |  | Required: \{\} <br /> |
| `status` _[DialinSiteStatus](#dialinsitestatus)_ | status defines the observed state of DialinSite |  | Optional: \{\} <br /> |


(api-dialinsitespec)=
#### DialinSiteSpec



DialinSiteSpec is a remote site: the WireGuard peers that dial a gateway
for it, and the ports the cluster reaches on them through a Service.



_Appears in:_
- [DialinSite](#dialinsite)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `gatewayRef` _[GatewayReference](#gatewayreference)_ | gatewayRef names the gateway, in the site's namespace, the peers dial. |  | Required: \{\} <br /> |
| `peers` _[SitePeer](#sitepeer) array_ | peers are the WireGuard identities of the site, 1 to 16, each with<br />its own key and address. |  | MaxItems: 16 <br />MinItems: 1 <br />Required: \{\} <br /> |
| `ports` _[SitePort](#siteport) array_ | ports are the ports of the site's Service, 1 to 32, each with its own<br />name and Service port. |  | MaxItems: 32 <br />MinItems: 1 <br />Required: \{\} <br /> |
| `allowedFrom` _[NetworkPolicyPeer](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#networkpolicypeer-v1-networking) array_ | allowedFrom are the NetworkPolicy peers allowed to connect to the<br />site's ports, 1 to 32 when present. Absent allows the pods in the<br />gateway's namespace. |  | MaxItems: 32 <br />MinItems: 1 <br />Optional: \{\} <br /> |
| `service` _[SiteService](#siteservice)_ | service configures the site's Service. | \{  \} | Optional: \{\} <br /> |
| `maxConnections` _integer_ | maxConnections is the limit of the site's open connections in one<br />gateway pod. | 200 | Minimum: 1 <br />Optional: \{\} <br /> |


(api-dialinsitestatus)=
#### DialinSiteStatus



DialinSiteStatus is the observed state of a DialinSite.



_Appears in:_
- [DialinSite](#dialinsite)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `observedGeneration` _integer_ | observedGeneration is the generation the status describes. |  | Optional: \{\} <br /> |
| `serviceName` _string_ | serviceName is the name of the site's Service. |  | Optional: \{\} <br /> |
| `ports` _[SitePortStatus](#siteportstatus) array_ | ports has the controller's allocation for each port. |  | Optional: \{\} <br /> |
| `peers` _[SitePeerStatus](#sitepeerstatus) array_ | peers has the state of each peer. |  | Optional: \{\} <br /> |
| `readyPeers` _integer_ | readyPeers is the number of connected peers. |  | Optional: \{\} <br /> |
| `zones` _integer_ | zones is the number of distinct zones of the connected peers. |  | Optional: \{\} <br /> |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#condition-v1-meta) array_ | conditions are Accepted, Ready, Degraded and ZoneRedundant. |  | Optional: \{\} <br /> |


(api-gatewayendpoint)=
#### GatewayEndpoint



GatewayEndpoint is a gateway server as remote sites reach it.



_Appears in:_
- [DialinGatewayStatus](#dialingatewaystatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `node` _string_ | node is the server's Node. |  | Required: \{\} <br /> |
| `address` _string_ | address is the server's public address and port, for example<br />203.0.113.11:31820. Empty while the node has no public address. |  | Optional: \{\} <br /> |
| `zone` _string_ | zone is the node's zoneLabel value. |  | Optional: \{\} <br /> |
| `ready` _boolean_ | ready is set from the member Lease of the gateway pod on the node: true<br />while the controller judges that member alive, that is, while its Lease<br />is renewed within its duration. It does not follow the pod's readiness. |  | Required: \{\} <br /> |
| `duplicateAddress` _boolean_ | duplicateAddress is true when another node of the gateway has the same<br />public address. |  | Optional: \{\} <br /> |


(api-gatewaymetrics)=
#### GatewayMetrics



GatewayMetrics configures the metrics of the gateway pods.



_Appears in:_
- [DialinGatewaySpec](#dialingatewayspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `peerDetail` _boolean_ | peerDetail makes the pods export series with a peer label. Off, the<br />pods export none. | true | Optional: \{\} <br /> |


(api-gatewaynetworkpolicy)=
#### GatewayNetworkPolicy



GatewayNetworkPolicy configures the NetworkPolicies of a gateway.



_Appears in:_
- [DialinGatewaySpec](#dialingatewayspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enabled` _boolean_ | enabled makes the controller create the NetworkPolicies. | true | Optional: \{\} <br /> |
| `metricsFrom` _[NetworkPolicyPeer](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#networkpolicypeer-v1-networking) array_ | metricsFrom are the peers allowed to scrape the gateway pods' metrics.<br />Empty allows every namespace. |  | Optional: \{\} <br /> |


(api-gatewaypodtemplate)=
#### GatewayPodTemplate



GatewayPodTemplate overrides parts of the gateway pods.



_Appears in:_
- [DialinGatewaySpec](#dialingatewayspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `resources` _[ResourceRequirements](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#resourcerequirements-v1-core)_ | resources of the gateway container. |  | Optional: \{\} <br /> |
| `priorityClassName` _string_ | priorityClassName of the gateway pods. |  | Optional: \{\} <br /> |


(api-gatewayreference)=
#### GatewayReference



GatewayReference names a DialinGateway in the same namespace.



_Appears in:_
- [DialinSiteSpec](#dialinsitespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | name of the DialinGateway. |  | MinLength: 1 <br />Required: \{\} <br /> |


(api-gatewayservice)=
#### GatewayService



GatewayService is the UDP Service of a gateway. It always has
externalTrafficPolicy Local.



_Appears in:_
- [DialinGatewaySpec](#dialingatewayspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `type` _[ServiceType](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#servicetype-v1-core)_ | type of the Service, NodePort or LoadBalancer. It is immutable. To<br />change the type, delete the gateway and create it again. A generated<br />key is then new, unless its Secret is restored from a backup before<br />the create; a key from privateKeySecretRef stays. | NodePort | Enum: [NodePort LoadBalancer] <br />Optional: \{\} <br /> |
| `nodePort` _integer_ | nodePort of the Service's WireGuard port. | 31820 | Maximum: 65535 <br />Minimum: 1 <br />Optional: \{\} <br /> |
| `annotations` _object (keys:string, values:string)_ | annotations of the Service. |  | Optional: \{\} <br /> |


(api-memberleasespec)=
#### MemberLeaseSpec



MemberLeaseSpec configures a gateway pod's member Lease. Its durations
are positive, written like 10s or 1m30s.



_Appears in:_
- [DialinGatewaySpec](#dialingatewayspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `duration` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#duration-v1-meta)_ | duration of the Lease. | 10s | Pattern: `^([0-9]+(\.[0-9]+)?(ns\|us\|µs\|ms\|s\|m\|h))+$` <br />Type: string <br />Optional: \{\} <br /> |
| `renewInterval` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#duration-v1-meta)_ | renewInterval is how often the pod renews the Lease: at least 1s and<br />at most a third of the duration. | 2s | Pattern: `^([0-9]+(\.[0-9]+)?(ns\|us\|µs\|ms\|s\|m\|h))+$` <br />Type: string <br />Optional: \{\} <br /> |


(api-portrange)=
#### PortRange



PortRange is a range of ports, both ends included.



_Appears in:_
- [DialinGatewaySpec](#dialingatewayspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `from` _integer_ | from is the first port of the range. | 20000 | Maximum: 65535 <br />Minimum: 1024 <br />Optional: \{\} <br /> |
| `to` _integer_ | to is the last port of the range. | 29999 | Maximum: 65535 <br />Minimum: 1024 <br />Optional: \{\} <br /> |


(api-probespec)=
#### ProbeSpec



ProbeSpec configures the probes of the sites' ports. Its durations are
positive, written like 5s or 1m30s.



_Appears in:_
- [DialinGatewaySpec](#dialingatewayspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `interval` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#duration-v1-meta)_ | interval between two probes of a port, at least 1s. | 5s | Pattern: `^([0-9]+(\.[0-9]+)?(ns\|us\|µs\|ms\|s\|m\|h))+$` <br />Type: string <br />Optional: \{\} <br /> |
| `timeout` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#duration-v1-meta)_ | timeout of one probe. | 2s | Pattern: `^([0-9]+(\.[0-9]+)?(ns\|us\|µs\|ms\|s\|m\|h))+$` <br />Type: string <br />Optional: \{\} <br /> |
| `failureThreshold` _integer_ | failureThreshold is the number of failed probes in a row after which<br />a port counts as unreachable. | 2 | Minimum: 1 <br />Optional: \{\} <br /> |


(api-sitepeer)=
#### SitePeer



SitePeer is a WireGuard identity of a site.



_Appears in:_
- [DialinSiteSpec](#dialinsitespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `publicKey` _string_ | publicKey is the peer's WireGuard public key, base64. |  | Pattern: `^[A-Za-z0-9+/]\{42\}[AEIMQUYcgkosw480]=$` <br />Required: \{\} <br /> |
| `address` _string_ | address is the peer's tunnel address, an IPv4 address inside the<br />gateway's tunnel subnet. |  | MaxLength: 15 <br />Required: \{\} <br /> |


(api-sitepeerstatus)=
#### SitePeerStatus



SitePeerStatus is the state of a site's peer.



_Appears in:_
- [DialinSiteStatus](#dialinsitestatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `publicKey` _string_ | publicKey of the peer. |  | Required: \{\} <br /> |
| `address` _string_ | address of the peer. |  | Required: \{\} <br /> |
| `state` _string_ | state is Connected, ServerDown or NoHandshake. |  | Required: \{\} <br /> |
| `node` _string_ | node is the gateway server that holds the peer, or that last held it. |  | Optional: \{\} <br /> |
| `zone` _string_ | zone of node. |  | Optional: \{\} <br /> |
| `lastHandshake` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#time-v1-meta)_ | lastHandshake is the time of the peer's last handshake. |  | Optional: \{\} <br /> |


(api-siteport)=
#### SitePort



SitePort is a port of a site's Service.



_Appears in:_
- [DialinSiteSpec](#dialinsitespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | name of the Service port: at most 15 lower case letters, digits and<br />'-', with at least one letter, no "--", and neither starting nor<br />ending with '-'. |  | MaxLength: 15 <br />Pattern: `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$` <br />Required: \{\} <br /> |
| `port` _integer_ | port of the Service. Sites may use the same port. |  | Maximum: 65535 <br />Minimum: 1 <br />Required: \{\} <br /> |
| `targetPort` _integer_ | targetPort is the port on the remote peers. |  | Maximum: 65535 <br />Minimum: 1 <br />Required: \{\} <br /> |
| `protocol` _[Protocol](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.37/#protocol-v1-core)_ | protocol of the port; only TCP. | TCP | Enum: [TCP] <br />Optional: \{\} <br /> |


(api-siteportstatus)=
#### SitePortStatus



SitePortStatus is the state of a site's port.



_Appears in:_
- [DialinSiteStatus](#dialinsitestatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | name of the port. |  | Required: \{\} <br /> |
| `gatewayPort` _integer_ | gatewayPort is the gateway pods' listener port the controller<br />allocated for the port. |  | Required: \{\} <br /> |
| `reachable` _boolean_ | reachable is true while a gateway pod reaches the port on a peer. |  | Required: \{\} <br /> |


(api-siteservice)=
#### SiteService



SiteService configures a site's Service.



_Appears in:_
- [DialinSiteSpec](#dialinsitespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | name of the Service, a DNS-1035 label. Empty means the site's name. |  | MaxLength: 63 <br />Pattern: `^([a-z]([-a-z0-9]*[a-z0-9])?)?$` <br />Optional: \{\} <br /> |
| `annotations` _object (keys:string, values:string)_ | annotations of the Service. |  | Optional: \{\} <br /> |
| `labels` _object (keys:string, values:string)_ | labels of the Service. |  | Optional: \{\} <br /> |


