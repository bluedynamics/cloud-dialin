---
myst:
  html_meta:
    "description": "The ports, health endpoints, tunnel MTU, endpoint slices, member Leases, and shutdown of a gateway pod."
    "property=og:description": "The ports, health endpoints, tunnel MTU, endpoint slices, member Leases, and shutdown of a gateway pod."
    "property=og:title": "Gateway pod"
    "keywords": "cloud-dialin, gateway pod, health, MTU, EndpointSlice, Lease"
---

# Gateway pod

This page states the facts about the pods that the controller runs for a gateway.
The controller runs one pod on every node that the gateway's `nodeSelector` selects.
The pods belong to the DaemonSet `<gateway>-gateway`.

(gateway-pod-ports)=
## Ports

The pod's container has the name `gateway`.
It declares three ports.

| Name | Port | Protocol | Use |
|---|---|---|---|
| `wireguard` | 51820 | UDP | The WireGuard device. The gateway's Service forwards its port to this port. |
| `status` | 8080 | TCP | The health endpoints and `/status`. |
| `metrics` | 9090 | TCP | The metrics. See {doc}`metrics`. |

The site ports listen on the pod's IP address.
Each one listens on its gateway port, which the controller allocates from `spec.forwardPortRange`.
The range must contain neither 8080 nor 9090.

(gateway-pod-health)=
## Health

The status server on port 8080 answers three paths.

| Path | Answer |
|---|---|
| `/healthz` | 200 while the gateway runs and its device still receives. Otherwise 503. |
| `/readyz` | 200 once the pod is ready. 503 before that, and from the start of the shutdown on. |
| `/status` | A JSON document with `ready`, `takeover`, and the state of every configured peer. |

The pod is ready when the restart takeover allows it and a sync of the pod's endpoint slices has succeeded.
It stays ready until the shutdown starts.
The kubelet asks `/readyz` every 2 seconds.
A rollout moves on to the next gateway server when the pod reports ready.

While the pod starts, the status server answers before the gateway exists.
`/healthz` answers 200 and `/readyz` answers 503.
`/status` is not served yet.
This state lasts until the pod has read the key Secret, the first sync of the API, and its node's entry in the gateway's `status.endpoints`.
For a gateway with `spec.service.type: NodePort`, the entry must also have an address.

The answer is deliberate.
The kubelet must not restart a pod that waits for the API or for a restored key Secret.
Two log lines show the wait:

- The pod logs a warning at every retry of the key Secret, every 2 seconds.
- The pod logs a warning every 30 seconds while it waits for its node's entry in the gateway's status.

(gateway-pod-mtu)=
## Tunnel packet size

The pod sets the tunnel's MTU at start.
The value is the smaller of 1280 and the MTU of the pod's route to the internet less 80 bytes.
The 80 bytes are the WireGuard overhead over IPv6.
The tunnel carries IPv4 only.
The MTU must be at least 576.

The pod finds the route's MTU with two probe addresses from the documentation ranges, `192.0.2.1` and `2001:db8::1`.
It takes the smaller MTU of the two routes.
The pod ignores a family without a route.
The pod fails to start when it has no route at all or when the MTU would be below 576.

The pod logs the result as `tunnelMTU` in its line `gateway starting`.

(gateway-pod-receive-buffer)=
## Receive buffer

The WireGuard device asks the kernel for a UDP receive buffer of 7 MiB.
The kernel caps the buffer at the node's `net.core.rmem_max`.
The kernel's default is 212,992 bytes.
The pod has no `CAP_NET_ADMIN`.
It cannot raise the buffer above that value.

A small buffer drops datagrams when a burst arrives faster than the pod reads.
WireGuard sees the dropped datagrams as packet loss.
Set `net.core.rmem_max` to at least 7340032 on every node of the gateway.

```shell
sysctl -w net.core.rmem_max=7340032
```

The capacity target of the design measures CPU throughput on a test harness.
It does not cover bursts.

(gateway-pod-slices)=
## Endpoint slices

Each pod writes the EndpointSlices of the site Services that it serves.
A site Service has no selector.
These slices are its only endpoints.
Each slice has one endpoint, the pod, and one port for each site port.
{doc}`/explanation/finding-a-gateway-pod` explains how the Service uses the slices and why the pods write them.

The name of a slice is `<serviceName>.<identity>`.
The `serviceName` is the name of the site's Service.
The `identity` is the pod's name, a dash, and six random hexadecimal digits.
The pod draws the digits at every start of the process.
A container that restarts in place gets new slices.

A slice carries these labels:

| Label | Value |
|---|---|
| `kubernetes.io/service-name` | The name of the site's Service. |
| `endpointslice.kubernetes.io/managed-by` | `dialin.bluedynamics.eu` |
| `dialin.bluedynamics.eu/gateway` | The gateway's name. |
| `dialin.bluedynamics.eu/site` | The site's name. |
| `dialin.bluedynamics.eu/node` | The node's name. |
| `dialin.bluedynamics.eu/pod` | The identity of the pod's start. |

The pod cuts a value that is no valid label value to 50 characters and appends a hash.
The site owns its slices.
Deleting a site removes them.

Find the slices of a pod by their labels and not by their names.
List them with a label selector:

```shell
kubectl get endpointslices -l dialin.bluedynamics.eu/gateway=main,dialin.bluedynamics.eu/node=node-a
```

Older versions named a slice `<serviceName>.<node>`.
These slices go by themselves:

- A pod's first sync deletes the slices that carry its node's label.
- The delete for a dead member selects slices by the pod label.
- The controller's orphan sweep selects them by the node label.

```{warning}
Never copy a gateway's EndpointSlice by hand.
On Cilium, deleting one of two slices that name the same pod IP drops that pod from the Service until the remaining slice changes.
The pod never creates such a pair, because a start deletes its node's slices before it writes its own.
Cilium tracks the behavior as [a bug](https://github.com/cilium/cilium/issues/49077).
```

(gateway-pod-leases)=
## Member leases

Each pod renews a Lease named `<gateway>-member-<node>` in the gateway's namespace.
The pod renews it every `spec.memberLease.renewInterval`, which is 2 seconds by default.
The Lease lasts `spec.memberLease.duration`, which is 10 seconds by default.
The holder of the Lease is the identity of the pod's start.
The pod cuts a name above 253 characters and ends it with a hash.

The controller and every live pod judge a member dead when its Lease stops changing for the Lease's duration.
They then delete the slices that carry the dead member's identity.
The controller shows the result in `status.endpoints[].ready` and in the metric `dialin_gateway_member_up`.

The pod's Role allows updates only to the Leases of the gateway's nodes.
A node that has left the gateway's status drops out of the Role.
The pod on that node can then be draining, and the API server refuses its renewal with the error 403.
The refusal is harmless.
The Lease expires, and the node has left.

(gateway-pod-shutdown)=
## Shutdown

The pod's grace period is 30 seconds.
On SIGTERM the pod drains in these steps:

1. `/readyz` answers 503, the pod stops following changes, and it deletes its endpoint slices with one call.
2. The pod waits until `--drain-delay` has passed since the drain began, which is 5 seconds by default.
   The site ports, the proxy, the probes, and the tunnels keep working.
3. The proxy refuses new connections and waits up to `--drain-timeout` for the running ones, which is 20 seconds by default.
   Then it closes the rest.
4. The pod releases the held peers and saves the address state one last time.
5. The pod stops its loops and closes the device.
   It renews its member Lease until then.

A second signal ends the process at once.

The pod also drains when its node's entry in the gateway's status changes.
It then exits with code 0, and the kubelet starts the container again with the new values.
The entry counts as changed when the zone or `duplicateAddress` differs.
With `--state-key=address`, a changed address counts too.

(gateway-pod-address-state)=
## Address state

The pod keeps the state of its peers in a ConfigMap.
A pod that replaces it reads the ConfigMap to take the peers over.
The flag `--state-key` chooses what names the ConfigMap.
The controller sets it to `address` behind a NodePort Service, and the ConfigMap is `<gateway>-addr-<address>`.
It sets `node` behind a LoadBalancer Service, and the ConfigMap is `<gateway>-node-<node>`.

Only with `address` does a changed address drain the pod.
See {doc}`/how-to/fixed-gateway-addresses` for the fixed addresses that avoid it.
Behind a load balancer, a new load balancer address drains nothing.
A pod whose public address another node of the gateway shares keeps no state and takes nothing over.
