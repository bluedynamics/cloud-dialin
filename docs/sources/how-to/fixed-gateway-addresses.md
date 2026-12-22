---
myst:
  html_meta:
    "description": "Give the gateway servers fixed addresses with NodePort and node addresses, or with a LoadBalancer Service, and plan for address changes."
    "property=og:description": "Give the gateway servers fixed addresses with NodePort and node addresses, or with a LoadBalancer Service, and plan for address changes."
    "property=og:title": "Give the gateway servers fixed addresses"
    "keywords": "cloud-dialin, NodePort, LoadBalancer, public address, endpoints, DialinGateway"
---

# Give the gateway servers fixed addresses

This guide shows you how to give the gateway servers addresses that stay the same.
It covers NodePort on nodes with fixed public addresses, a LoadBalancer Service with a reserved address, and what an address change does.

A remote's WireGuard configuration holds one host and one port per gateway server.
Some resolver helpers resolve a name once and then keep the first address.
Such a helper must not re-resolve a round-robin name, because it can pick another server than the one you chose.
Write the address of a server into the remote's `Endpoint`, and keep that address fixed.

The commands on this page use two shell variables.
Set them to the name and the namespace of your gateway:

```shell
GATEWAY=main
NAMESPACE=docs
```

(fixed-gateway-addresses-plan)=
## Plan four servers with four addresses

An address cannot move to another gateway server once remotes use it.
Plan for four gateway servers with four fixed addresses.
Spread them over the zones your sites need.
See {doc}`spread-peers-over-zones` for the zones.

Each server needs a node that matches `spec.nodeSelector` of the gateway.
The gateway runs one pod on each matching node.

(fixed-gateway-addresses-nodeport)=
## Fix the addresses on the nodes

NodePort is the default `spec.service.type`.
Each gateway pod answers on the public address of its own node, at the node port.
The node port is `spec.service.nodePort`, and its default is 31820.
A remote dials `<node address>:<node port>`.

(fixed-gateway-addresses-node-address)=
### How the controller learns a node's address

The controller reads the address of a node from the node object.
It takes the first of these that is an IP address:

1. The annotation `dialin.bluedynamics.eu/public-address` of the node.
2. The first address of the type `ExternalIP` in the node's status.

If the annotation exists but holds no IP address, the node has no address.
The controller does not fall back to the `ExternalIP` then.
It leaves the `address` of that node empty in `status.endpoints`.

Nodes on a cloud provider carry an `ExternalIP`.
On other clusters, annotate each gateway node with the address that remotes dial:

```shell
kubectl annotate node node-a dialin.bluedynamics.eu/public-address=203.0.113.10 --overwrite
kubectl annotate node node-b dialin.bluedynamics.eu/public-address=203.0.113.11 --overwrite
```

The annotation is the place to name an address when the node's `ExternalIP` is not the one that remotes reach.
The address can be IPv4 or IPv6.

Read the result from the gateway:

```shell
kubectl --namespace "$NAMESPACE" get dialingateway "$GATEWAY" --output jsonpath='{.status.endpoints}'
```

Each entry has the `node`, the `address` with the node port, the `zone`, and `ready`.
Two nodes with the same address both get `duplicateAddress: true`.
See {ref}`conditions-gateway-degraded` for what the gateway reports then.

(fixed-gateway-addresses-load-balancer)=
## Fix the address at a load balancer

Set `spec.service.type` to `LoadBalancer` where the cluster can provide a UDP load balancer.
The address is then the first ingress IP address of the Service, with the WireGuard port 51820.
The address is the same for every node of the gateway.

Reserve a static address with your load balancer implementation first.
How you ask for it depends on that implementation.
The implementation reads an annotation on the Service.
The gateway passes the annotations of `spec.service.annotations` to the Service:

```yaml
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinGateway
metadata:
  name: main
  namespace: docs
spec:
  nodeSelector:
    dialin.bluedynamics.eu/gateway: docs
  tunnelAddress: 10.33.0.1/24
  service:
    type: LoadBalancer
    annotations:
      loadbalancer.example/reserved-address: "198.51.100.10"
```

The annotation key above is a placeholder.
Use the key that your load balancer implementation documents.

`spec.service.type` is immutable.
To change the type, delete the gateway and create it again.
A gateway that you create again generates a new key at once.
Back up the key first, and restore it before you create the gateway again.
{ref}`back-up-the-gateway-key-restore-recreated` shows the order.

With a load balancer, the load balancer picks the pod.
A remote no longer chooses its server.
You cannot spread the peers of a site over zones on purpose.
When a target dies, its tunnels recover on the remote's own timers, which can take up to 3 minutes.
NodePort with fixed node addresses is the recommended setup.

(fixed-gateway-addresses-address-change)=
## What an address change does

A node's address can change, or a load balancer can get a new address.
Remotes that hold the old address must then change their `Endpoint`.
What the gateway pods do differs by Service type.

With NodePort, the pod of that node drains and exits with code 0.
The kubelet starts the container again with the new address.
The pods key their address state by address.
The new pod starts without the old state.
See {ref}`gateway-pod-address-state` for the state and {ref}`gateway-pod-shutdown` for the drain.

With a LoadBalancer Service, nothing drains.
The pods key their address state by node, and a new load balancer address does not change that key.
The pods keep running and the tunnels stay up.
Remotes that dial the old address stop reaching the gateway.

In both cases, read the new address from `status.endpoints` and update every remote.
See {doc}`move-a-peer` to move a single peer to another server.
