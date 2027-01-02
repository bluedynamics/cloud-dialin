---
myst:
  html_meta:
    "description": "The rules for names, the names of the objects that cloud-dialin creates, the limits on lists, and the duration format."
    "property=og:description": "The rules for names, the names of the objects that cloud-dialin creates, the limits on lists, and the duration format."
    "property=og:title": "Names and limits"
    "keywords": "cloud-dialin, names, limits, durations, validation"
---

# Names and limits

This page states which names the API accepts, which objects cloud-dialin creates, and which limits and formats apply.
The API server enforces every rule on this page when you create or change an object.

(names-and-limits-names)=
## Names

| Name | Rule | Reason |
|---|---|---|
| `DialinGateway` | A DNS-1035 label of at most 53 characters. | The longest derived name is the Service `<gateway>-wireguard`, which adds 10 characters. A Service name is a DNS-1035 label of at most 63 characters. |
| `DialinSite` | A DNS-1123 label of at most 63 characters. | The name is a label value on the site's Service and slices. |
| `DialinSite` with an empty `spec.service.name` | A DNS-1035 label of at most 63 characters. | The name is then the name of the site's Service. |
| `spec.service.name` | Empty, or a DNS-1035 label of at most 63 characters. | An empty value means the site's name. |
| `spec.ports[].name` | At most 15 lower case letters, digits, and `-`. At least one letter, no `--`, and neither starts nor ends with `-`. | The name is the name of a Service port. Kubernetes requires this form for it. |

A DNS-1035 label starts with a lower case letter.
It contains lower case letters, digits, and `-`, and it ends with a letter or digit.
A DNS-1123 label may also start with a digit.

(names-and-limits-objects)=
## Objects that cloud-dialin creates

The controller creates these objects for a gateway.
Each of them carries the labels `dialin.bluedynamics.eu/gateway: <gateway>` and `app.kubernetes.io/managed-by: cloud-dialin`.

| Kind | Name | Created by |
|---|---|---|
| DaemonSet | `<gateway>-gateway` | The controller. |
| ServiceAccount | `<gateway>-gateway` | The controller. |
| Role | `<gateway>-gateway` | The controller. |
| RoleBinding | `<gateway>-gateway` | The controller. |
| Service | `<gateway>-wireguard` | The controller. |
| Secret | `<gateway>-key` | The controller, when `privateKeySecretRef` is absent. |
| NetworkPolicy | `<gateway>-callers` | The controller, unless `spec.networkPolicy.enabled` is false. |
| Lease | `<gateway>-member-<node>` | The gateway pod on the node. |
| ConfigMap | `<gateway>-addr-<address>` or `<gateway>-node-<node>` | The gateway pod. See {ref}`gateway-pod-address-state`. |

Each gateway pod also writes the EndpointSlice `<gateway>-wireguard.<node>` for its node.
Its labels are in {ref}`gateway-pod-wireguard-slice`.

The controller creates this object for a site:

| Kind | Name | Created by |
|---|---|---|
| Service | `spec.service.name`, or the site's name for an empty `spec.service.name` | The controller. |

The site's Service has the type `ClusterIP` and no selector.
It carries the labels `dialin.bluedynamics.eu/site` and `dialin.bluedynamics.eu/gateway`.
The EndpointSlices of the Service come from the gateway pods.
Their names are in {ref}`gateway-pod-slices`.

The creator cuts a Lease, ConfigMap, or EndpointSlice name above 253 characters and ends it with a hash.

(names-and-limits-limits)=
## List limits and defaults

| Field | Limit or default |
|---|---|
| `DialinSite` `spec.peers` | 1 to 16 entries. The addresses must be unique. |
| `DialinSite` `spec.ports` | 1 to 32 entries. The names and the Service ports must be unique. |
| `DialinSite` `spec.allowedFrom` | 1 to 32 entries when present. |
| `DialinSite` `spec.maxConnections` | At least 1. The default is 200. |
| `DialinGateway` `spec.tunnelAddress` | An IPv4 CIDR with a prefix length of at most 30, such as `10.33.0.1/24`. Immutable. |
| `DialinGateway` `spec.forwardPortRange` | From 1024 to 65535. The default is 20000 to 29999. It must contain neither 8080 nor 9090. |
| `DialinGateway` `spec.probe.failureThreshold` | At least 1. The default is 2. |

The API reference lists every field and its default.
For example, see {ref}`api-dialingatewayspec` and {ref}`api-dialinsitespec`.

(names-and-limits-durations)=
## Durations

Every duration in the API is a positive duration.
Write it as a number and a unit, such as `5s`, `1m30s`, `500ms`, or `1.5s`.
The units are `ns`, `us`, `µs`, `ms`, `s`, `m`, and `h`.
You can chain more than one number and unit pair.

The API server checks a duration against the pattern `^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`.
Then it checks that the value is positive.
Two fields have a floor of 1 second: `spec.probe.interval` and `spec.memberLease.renewInterval`.

| Value | Result |
|---|---|
| `5s`, `1m30s`, `500ms`, `1.5s`, `1h30m` | Accepted. |
| `.5s` | Refused. A number needs digits before the point. |
| `5.s` | Refused. A number needs digits after the point. |
| `0` | Refused. A bare number has no unit. |
| `0s` | Refused with the message `must be a positive duration`. |
| `-5s` | Refused. The pattern has no sign. |
| `5x` | Refused. The unit `x` does not exist. |
| `μs` with the Greek letter mu | Refused. Use `us`, or `µs` with the micro sign. |

Two cases give an error message that does not name the rule:

- `5x` fails the pattern.
  The API server then reports a second error: `type conversion error from 'string' to 'google.protobuf.Duration' evaluating rule: must be a positive duration`.
- A duration that matches the pattern but is too large, such as `99999999999h`, fails with the same conversion error.
  The message of the positive rule does not appear.
