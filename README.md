# cloud-dialin

Kubernetes operator that lets remote sites dial in to a cluster over WireGuard
and exposes the ports they declare as ordinary Kubernetes Services.

Workloads in a cluster often need to call services at remote sites:
on-premises systems behind NAT and firewalls, where nobody opens an inbound
port. With cloud-dialin each site dials out to the cluster with a stock
WireGuard client. Cluster workloads then call the site through a Service,
and nothing else of the tunnel is reachable, in either direction.
It is a reverse port-forward gateway, not a VPN.

> **Status:** alpha, under active development. The API (`v1alpha1`) may
> still change. The [documentation](https://bluedynamics.github.io/cloud-dialin/)
> has a tutorial, how-to guides, a reference and explanations.

## Features

- **Two resources:** a `DialinGateway` describes the gateway servers, and a
  `DialinSite` describes one remote site with its WireGuard peers and ports.
- **Userspace data plane:** each gateway pod runs wireguard-go on a gVisor
  netstack. It needs no privileges, no `hostNetwork` and no kernel module, and
  it changes nothing in the node's network.
- **Isolation by construction:** callers reach only the declared ports of a
  site. A site cannot reach the cluster, and sites cannot reach each other.
- **Redundancy from the remote side:** a site runs several replicas, each
  with its own WireGuard identity. The tunnels spread over gateway servers in
  several zones, and the site's Service follows whichever pod holds a session.
- **Live site changes:** sites are added, changed and removed without
  restarting the gateway or dropping other sites' sessions.
- **Fast restart recovery:** a restarted gateway pod takes over its
  predecessor's sessions within seconds instead of waiting for the remote's
  next handshake.
- **Allowed callers per site:** `allowedFrom` limits which workloads may call
  a site, enforced with NetworkPolicies.
- **Observability:** per-site and per-port status in the resources, Events,
  and Prometheus metrics for tunnels, probes and proxied connections.

## Installation

cloud-dialin needs Kubernetes 1.31 or later and
[cert-manager](https://cert-manager.io), which issues the certificate of the
controller's admission webhook.

```sh
helm install cloud-dialin oci://ghcr.io/bluedynamics/charts/cloud-dialin \
  --namespace cloud-dialin-system --create-namespace
```

The chart installs the controller; the controller runs the gateway pods.
Both images, `ghcr.io/bluedynamics/cloud-dialin-controller` and
`ghcr.io/bluedynamics/cloud-dialin-gateway`, are built for `linux/amd64` and
`linux/arm64`. The chart's `values.yaml` lists its options, among them a
PodMonitor, a ServiceMonitor, alerting rules and Grafana dashboards, all off
by default. Helm installs the CRDs with the first install only: before an
upgrade, apply the new version's CRDs by hand, as the chart's notes explain.

## Example

```yaml
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinGateway
metadata:
  name: main
  namespace: connectors
spec:
  nodeSelector:                    # the gateway servers; one pod per node
    dialin.bluedynamics.eu/gateway: main
  tunnelAddress: 10.33.0.1/24      # gateway address and tunnel subnet
  service:
    type: NodePort                 # the UDP Service remote sites dial
    nodePort: 31820
---
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinSite
metadata:
  name: acme
  namespace: connectors
spec:
  gatewayRef:
    name: main
  peers:                           # the site's WireGuard identities
    - publicKey: "base64…"
      address: 10.33.0.5
    - publicKey: "base64…"
      address: 10.33.0.6
  ports:
    - name: http
      port: 80                     # port of the Service acme
      targetPort: 8080             # port on the remote peers
```

The controller generates the gateway key and publishes the public key and
the gateway servers' addresses in the `DialinGateway` status.
Pods in the namespace `connectors` then call the site at `http://acme`.

## Documentation

- [User documentation](https://bluedynamics.github.io/cloud-dialin/): start
  with the [tutorial](https://bluedynamics.github.io/cloud-dialin/tutorials/connect-a-site.html)
  that connects a remote site.
- [Design](docs/design/specs/2026-12-09-cloud-dialin-design.md): the
  full design, including the API, zones, capacity, monitoring and security.

## Development

Go 1.27, controller-runtime and kubebuilder's layout.

```sh
make lint test          # unit and envtest tests
make test-slow          # tests that wait for WireGuard's own timers
make test-capacity      # capacity check of one gateway pod

# end-to-end tests in a kind cluster, with kindnet or Cilium
make e2e-cluster CNI=kindnet
make test-e2e CNI=kindnet
make e2e-cluster-delete CNI=kindnet
```

The [development guide](https://bluedynamics.github.io/cloud-dialin/how-to/develop.html)
explains the targets, the generated files and the release steps.
Run `make help` for all targets.

## License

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
