---
myst:
  html_meta:
    "description": "How a call to a site's Service reaches a gateway pod, and how the gateway pods keep the Service's endpoint slices current."
    "property=og:description": "How a call to a site's Service reaches a gateway pod, and how the gateway pods keep the Service's endpoint slices current."
    "property=og:title": "How calls find a gateway pod"
    "keywords": "cloud-dialin, Service, EndpointSlice, selector, Lease, RBAC, Cilium"
---

# How calls find a gateway pod

This page explains how a call to a site's Service reaches a gateway pod.
It covers the following topics:

- Services and their endpoint slices
- the slice that a gateway pod writes
- why the gateway pods write their own slices
- how a slice comes and goes
- the cleanup after a gateway pod dies
- why the order of the deletes matters on Cilium
- why write access to slices is sensitive

(finding-a-gateway-pod-services)=
## Services and endpoint slices

A Kubernetes Service gives a group of pods one name and one virtual IP address.
A caller connects to that address.
The cluster's data plane sends the connection on to one pod of the group.
kube-proxy or the cluster's {term}`CNI` plugin provides this data plane.

The data plane learns the pods of a Service from EndpointSlice objects.
An EndpointSlice lists endpoints and ports.
This page calls it a slice for short.
An endpoint is one IP address with a few conditions, such as its readiness.
The label `kubernetes.io/service-name` assigns a slice to its Service.
A Service can have more than one slice.
The data plane combines the endpoints of all its slices.

Most Services have a selector, a set of labels that picks pods.
For such a Service, a controller in the Kubernetes control plane writes the slices.
It lists every pod that matches the selector.
It copies the readiness of each pod into the slice.

A Service can also have no selector.
The control plane's controller then leaves the Service alone.
Another writer must provide its slices.
The Service sends calls to whatever endpoints these slices list.

Each site gets a Service of this kind, of type `ClusterIP`.
The gateway pods write its slices.
A call to the site's Service reaches a gateway pod whose slice for the site is ready.
{ref}`gateway-data-plane-call` follows the call inside the pod.

(finding-a-gateway-pod-slice)=
## The slice of a gateway pod

A gateway pod writes one slice for each site of which it holds at least one peer.
The slice has one endpoint, the pod itself.
The following slice is an example for the site `remote` of the gateway `main` on the node `node-a`.

```yaml
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: remote.main-gateway-7xk2p-3f9a1c
  labels:
    kubernetes.io/service-name: remote
    endpointslice.kubernetes.io/managed-by: dialin.bluedynamics.eu
    dialin.bluedynamics.eu/gateway: main
    dialin.bluedynamics.eu/site: remote
    dialin.bluedynamics.eu/node: node-a
    dialin.bluedynamics.eu/pod: main-gateway-7xk2p-3f9a1c
addressType: IPv4
endpoints:
  - addresses:
      - 198.51.100.17
    nodeName: node-a
    zone: zone-a
    conditions:
      ready: true
      serving: true
      terminating: false
ports:
  - name: http
    port: 20000
    protocol: TCP
```

The fields of the slice have the following roles.

- **`kubernetes.io/service-name`** assigns the slice to the site's Service.
- **`endpointslice.kubernetes.io/managed-by`** names the writer of the slice.
  Kubernetes defines this label so that different writers can manage slices side by side.
  The control plane's controller sets the value `endpointslice-controller.k8s.io` on its own slices.
  The gateway pods set `dialin.bluedynamics.eu`.
- **The ports** carry the names of the site's ports.
  Each port number is the gateway port of that site port.
  The pod listens on the gateway port for calls to the site port.
  The data plane matches a port of the Service to a port of the slice by its name.
  A call to the Service's port `http` goes to port 20000 of the pod.
- **`ready`** tells the data plane whether the endpoint takes new calls.
  The pod sets it while every port of the site passes its probes through this pod.
  The pod sets `serving` to the same value.
  It sets `terminating` to false.
- **`nodeName` and `zone`** say where the endpoint runs.
  The pod takes its zone from its node's entry in the gateway's status.
  A node without a zone label gives an endpoint without a zone.

The other labels belong to cloud-dialin.
They name the gateway, the site, the node, and the start of the pod that wrote the slice.
The lifecycle of a slice relies on the last two.
The site owns the slice.
Deleting the site deletes its slices.
{ref}`gateway-pod-slices` lists the labels and their values.

(finding-a-gateway-pod-own-slices)=
## Why the gateway pods write their own slices

A selector on per-site pod labels could also put the gateway pods into the site Services.
Each pod would carry one label for each site it serves.
Three properties favor slices that the pods write themselves.

**Readiness per site and pod.**
Kubernetes keeps one readiness flag for each pod.
A gateway pod serves many sites at once.
It can reach the peers of one site and fail to reach those of another.
A selector would carry the pod's one flag into every site's Service.
The pod's own slice carries a flag for one site through one pod.
A pod also joins only the Services of the sites whose peers it holds.
The data plane sends the calls of a site only to the pods that hold one of its peers.

**Ports without restarts.**
The controller allocates a gateway port for each site port from the gateway's `spec.forwardPortRange`.
It does so when the port first appears.
A running pod opens the new listener as soon as it sees the change.
Only after that does the port appear in the pod's slices.
The new port reaches the Service without a pod restart.
With a selector, the control plane would add the new port for every ready pod at once.
A pod that had not opened the listener yet would refuse the first calls.
The slices also record the allocation.
When the controller starts, it reads the allocation from the sites' status.
It takes any port that the status lacks from the slices.

**One writer per object.**
Per-site labels would give a busy pod hundreds of labels.
More than one writer would change the same Pod object.
When the pods write their own slices, each slice has exactly one writer.
That writer is the start of the pod that created the slice.
The controller and the other pods only delete slices.

(finding-a-gateway-pod-lifecycle)=
## How a slice comes and goes

**The start.**
A gateway pod draws an identity at every start of its process.
The identity is the pod's name, a dash, and six random hexadecimal digits.
A container that restarts in place keeps its pod's name.
It still gets a new identity.
Each slice carries the identity twice: in the label `dialin.bluedynamics.eu/pod` and in its name, `<serviceName>.<identity>`.

At its first sync, the pod deletes every slice of its gateway that carries its node's label.
One call deletes them all.
Only then does the pod write its own slices.
The delete removes the slices that a crashed predecessor on the node left behind.
The order also matters on Cilium, as {ref}`finding-a-gateway-pod-cilium` explains.

**While the pod runs.**
The pod syncs its slices every second.
It creates the slice of a site when it holds a first peer of the site.
It updates the slice when the readiness or the ports change.
It deletes the slice when it holds no peer of the site anymore.

The pod reports ready once the restart takeover allows it and a later sync of its slices has succeeded.
A rollout of the gateway's DaemonSet waits for that before it moves to the next node.
The pod is back in its sites' Services before the next pod goes.

Other pods and the controller delete a pod's slices when they judge the pod dead.
A pod whose Lease renewals lapse can find its slices gone.
After a renewal that follows a gap of half the Lease's duration or more, the pod reads its slices from the API again.
It also rereads them every 5 minutes.
It then writes back every slice that is missing or changed.

**The drain.**
On SIGTERM the pod starts its drain.
Its `/readyz` endpoint answers 503 from then on.
The pod deletes every slice that carries its identity, with one call.
The data plane then stops sending new calls to the pod.
The site ports, the proxy, and the tunnels keep working until 5 seconds after the signal, the default of `--drain-delay`.
The delay gives the data plane time to drop the pod.
Then the pod closes its site ports and gives running calls up to 20 seconds, the default of `--drain-timeout`.
{ref}`gateway-pod-shutdown` lists every step of the drain.
When the delete fails, the slices stay until the pod's Lease expires.
The other pods and the controller then delete them.

The following diagram shows a start and a drain.

```mermaid
sequenceDiagram
  participant K as kubelet
  participant P as gateway pod
  participant A as API server
  participant D as cluster data plane
  Note over P: new identity for this start
  P->>A: delete the gateway's slices labeled with this node
  P->>A: create one slice per site with a held peer
  A-->>D: the pod's slices
  Note over P: syncs its slices every second
  Note over P: takeover allows readiness, then a sync succeeds
  K->>P: GET /readyz
  P-->>K: 200
  K->>P: SIGTERM
  Note over P: /readyz answers 503
  P->>A: delete the gateway's slices labeled with this identity
  A-->>D: the pod's slices are gone
  Note over D: new calls go to other pods
  Note over P: site ports keep working until 5 s after the signal
  Note over P: close site ports, running calls get up to 20 s
  Note over P: release peers, save the address state, exit
```

(finding-a-gateway-pod-dead-members)=
## When a gateway pod dies

A gateway pod that crashes, or whose node fails, gets no drain.
Its slices remain.
The data plane keeps sending calls to its address.
Member Leases end this.

Each gateway pod is a {term}`member` of its gateway.
It renews a Lease named `<gateway>-member-<node>` every 2 seconds by default.
The holder of the Lease is the pod's identity.
The controller and every live gateway pod read these Leases.
Each of them judges a member dead when its Lease keeps the same renewal time and holder for the Lease's duration.
That duration is 10 seconds by default.
Each reader times this on its own clock.
It never compares the timestamps in a Lease with its own clock.

A reader then deletes every slice of the gateway that carries the dead holder in its pod label.
One call deletes them all.
While the member stays dead, the reader repeats the delete every 60 seconds.
A slice that the dead pod wrote meanwhile goes too.
With the default settings, callers stop reaching a dead pod after about 12 seconds.

The controller may run in the zone that failed.
A standby replica must win the leader election before it acts.
The gateway pods in the other zones delete the slices without waiting for it.
The deletes are idempotent.
Repeated deletes of the same slices do no harm.
A pod deletes nothing after a round in which its own renewal or its read of the Leases failed.
A pod cut off from the API server cannot tell a dead member from a live one.
The deletes also run apart from the renewal of the pod's own Lease.
A slow API server cannot make a pod miss its own renewal.

The identity protects the next start on the dead member's node.
The new pod there writes slices with a new identity.
The delete for the dead holder selects the old identity in the pod label.
It leaves the new slices alone.
The name protects them too.
The API server carries out the delete of a collection in two steps.
It lists the matching slices and then deletes each one by name.
A slice created between the two steps under a listed name would go too.
The name changes with every start.
Two starts of one pod share a slice name only when their six random digits match.
The chance of that is 1 in 16,777,216.

Two cases escape both deletes.
A pod can die before its Lease names its identity.
A container that restarts in place can also take its node's Lease over and die before it deletes the slices of the start before it.
In both cases, the slices carry an identity that no delete for a dead holder selects.
When no new pod starts on that node, no start deletes them by their node label either.
Every 60 seconds the controller deletes the gateway's slices of nodes that left the gateway or failed.
A node leaves the gateway when its Node object goes or no longer matches the gateway's `nodeSelector`.
A node fails when its `Ready` condition is `False` or `Unknown`.
A node with a live member always keeps its slices.
Its pod still renews its Lease and serves calls.
The address state of a failed node stays.
The pod that starts there when the node is back takes the tunnels over.

```{versionchanged} 0.1.1
The controller also deletes the slices of a failed node without a live member.
Before, these slices stayed until a pod started on the node again or the node left the gateway.
```

(finding-a-gateway-pod-cilium)=
## Why the order matters on Cilium

Kubernetes allows one endpoint to appear in more than one slice of a Service.
A data plane must combine the slices and remove the duplicates.
Cilium mishandles one case.
When one of two slices that list the same pod IP address goes, Cilium drops the pod from the Service.
The pod stays dropped until its remaining slice changes.
Cilium tracks the behavior as a bug in [issue 49077](https://github.com/cilium/cilium/issues/49077).

A container that restarts in place keeps its pod's IP address.
The slices of its previous start list the same address under other names.
Suppose the new start wrote its slices first.
The Service would then have two slices for one address.
The later delete of the old slices would drop the pod on Cilium.
The start deletes its node's slices before it writes its own.
No such pair arises.
The order of these two steps prevents the bug on Cilium.
A copy of a gateway pod's slice made by hand creates the same pair.

(finding-a-gateway-pod-sensitive)=
## Why write access to slices is sensitive

Whoever writes a slice decides where its Service sends calls.
A writer of slices can point a Service at addresses that the writer itself should not reach.
These addresses can belong to pods in other namespaces.
A load balancer or an ingress that the target trusts then forwards traffic to them.
A NetworkPolicy that admits the load balancer or the ingress cannot block that traffic.
Kubernetes tracks the problem as [CVE-2021-25740](https://github.com/kubernetes/kubernetes/issues/103675).
It has no patch.
Kubernetes leaves write access to EndpointSlices out of its default `admin` and `edit` roles.
Its [RBAC documentation](https://kubernetes.io/docs/reference/access-authn-authz/rbac/#write-access-for-endpoints) describes the reason.

The gateway pods need this permission to write their own slices.
The controller renders one Role for each gateway, in the gateway's namespace.
The Role's rule for EndpointSlices allows `get`, `list`, `create`, `update`, `delete`, and `deletecollection`.
The rule names no slices.
RBAC cannot limit `create` or `deletecollection` by name.
It cannot select objects by label either.
The rule covers every slice in the gateway's namespace.

The pods hold no cluster-scoped permission.
They cannot write a slice in another namespace.
A slice can only add endpoints to a Service of its own namespace.
A gateway pod can still add endpoints to any Service of the gateway's namespace.
Anyone who can run a pod with the gateway pods' service account can do the same.
A gateway in a namespace of its own limits this reach to the gateway's own Services.

The controller holds the same permission in every namespace.
RBAC lets only a client that holds a permission grant it in a Role.
{ref}`permissions-gateway-pod` lists the rules of the gateway pods' Role.

```{seealso}
- [Services without selectors](https://kubernetes.io/docs/concepts/services-networking/service/#services-without-selectors)
- [EndpointSlices](https://kubernetes.io/docs/concepts/services-networking/endpoint-slices/)
- [CVE-2021-25740](https://github.com/kubernetes/kubernetes/issues/103675)
```
