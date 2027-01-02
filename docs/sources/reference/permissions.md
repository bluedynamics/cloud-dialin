---
myst:
  html_meta:
    "description": "The permissions of the controller and of the gateway pods, the network policies, and the pods' security context."
    "property=og:description": "The permissions of the controller and of the gateway pods, the network policies, and the pods' security context."
    "property=og:title": "Permissions and network policies"
    "keywords": "cloud-dialin, RBAC, ClusterRole, Role, NetworkPolicy, security context"
---

# Permissions and network policies

This page states what the controller and the gateway pods may do, who may reach the pods, and how the pods run.

(permissions-controller)=
## Controller permissions

The chart's ClusterRole for the controller is the file `config/rbac/role.yaml`, which `controller-gen` generates from markers in the code.
The controller holds these rules.

| API group | Resources | Verbs |
|---|---|---|
| core | `nodes` | `get`, `list`, `watch` |
| core | `secrets` | `get`, `create`, `update` |
| core | `configmaps` | `get`, `list`, `watch`, `create`, `update`, `delete` |
| core | `services` | `get`, `list`, `watch`, `create`, `update`, `delete` |
| core | `endpoints` | `get` |
| core | `serviceaccounts` | `get`, `list`, `watch`, `create`, `update` |
| `apps` | `daemonsets` | `get`, `list`, `watch`, `create`, `update` |
| `rbac.authorization.k8s.io` | `roles`, `rolebindings` | `get`, `list`, `watch`, `create`, `update` |
| `networking.k8s.io` | `networkpolicies` | `get`, `list`, `watch`, `create`, `update`, `delete` |
| `discovery.k8s.io` | `endpointslices` | `get`, `list`, `watch`, `create`, `update`, `delete`, `deletecollection` |
| `coordination.k8s.io` | `leases` | `get`, `list`, `create`, `update`, `delete` |
| `events.k8s.io` | `events` | `create`, `patch` |
| `dialin.bluedynamics.eu` | `dialingateways`, `dialinsites` | `get`, `list`, `watch` |
| `dialin.bluedynamics.eu` | `dialingateways/status`, `dialinsites/status` | `get`, `update`, `patch` |
| `dialin.bluedynamics.eu` | `dialingateways/finalizers`, `dialinsites/finalizers` | `update` |

The controller must hold every permission of the gateway's Role.
RBAC lets only a client that holds the permissions of a Role write that Role.

The controller reads `endpoints` for one purpose.
The WireGuard Service of a gateway from version 0.1.0 has a selector, and the control plane keeps an `Endpoints` object for it.
The controller reads the labels of that object before it removes the selector.
It never reads the object of a Service without a selector, and it never writes one.
{ref}`install-upgrade-from-0-1-0` describes the upgrade.

```{versionadded} 0.1.1
The rule for `endpoints`.
```

(permissions-secrets)=
### Secrets

The ClusterRole lets the controller get, create, and update Secrets in every namespace.
RBAC cannot name the Secrets, because their names derive from gateways that do not exist yet.
The rule reads every Secret of the cluster.

The controller uses `update` for one purpose.
It adopts a restored key Secret.
A Secret `<gateway>-key` without a controller, for example one that you restored from a backup, gets the gateway as its controller.
The controller never modifies the Secret that `privateKeySecretRef` names.

(permissions-gateway-pod)=
## Gateway pod permissions

The controller renders one Role for each gateway, in the gateway's namespace.
The pods hold no cluster-scoped permission and read no nodes.

| API group | Resources | Names | Verbs |
|---|---|---|---|
| `dialin.bluedynamics.eu` | `dialinsites` | all | `get`, `list`, `watch` |
| `dialin.bluedynamics.eu` | `dialingateways` | the gateway | `get`, `list`, `watch` |
| core | `secrets` | the gateway's key Secret | `get` |
| `discovery.k8s.io` | `endpointslices` | all | `get`, `list`, `create`, `update`, `delete`, `deletecollection` |
| `coordination.k8s.io` | `leases` | all | `get`, `list`, `create` |
| `coordination.k8s.io` | `leases` | the member Leases of the gateway's nodes | `update` |
| core | `configmaps` | all | `create` |
| core | `configmaps` | the address-state ConfigMaps of the gateway's nodes | `get`, `update` |

The controller omits the two rules that name Leases and ConfigMaps while the gateway has no node.
An empty name list would allow every name.
The controller writes the Role before it writes the status that lists a new node.

RBAC cannot limit `list` or `create` by name.
The pods read and create every Lease of their namespace.
In a namespace of its own, that reach covers only the gateway's own Leases.

The pods write the slices of their sites and one slice of the gateway's WireGuard Service.
{ref}`gateway-pod-slices` lists the names and the labels of both.

Write access to EndpointSlices is a sensitive permission.
The gateway pods hold it for the whole namespace.
{ref}`finding-a-gateway-pod-sensitive` explains the risk and what limits it.

(permissions-network-policies)=
## Network policies

The controller owns one NetworkPolicy for each gateway, named `<gateway>-callers`.
It selects the gateway's pods and has ingress rules only.

| Port | Allowed from |
|---|---|
| UDP 51820 | Everywhere. |
| TCP 9090 | The peers in `spec.networkPolicy.metricsFrom`. Every namespace when the list is empty. |
| TCP gateway port of each site port | The site's `allowedFrom` peers. The pods of the gateway's namespace when `allowedFrom` is absent. |

The policy has no rule for port 8080.
The pod's own node still reaches it.

The policy covers the ports of accepted sites.
The controller rebuilds it at every relevant change.
Do not edit it.
With `spec.networkPolicy.enabled: false`, the controller deletes the policy.
Use that setting where you manage policies in another way.

The controller leaves a NetworkPolicy with that name alone when the gateway does not control it.
It then reports an error.

```{warning}
A CNI that does not enforce NetworkPolicies ignores the callers' policy and `spec.networkPolicy.metricsFrom`.
Then every pod can reach the site ports, the metrics, and the pod's `/status` on port 8080.
Check that your CNI enforces NetworkPolicies before you rely on them.
```

(permissions-security-context)=
## Security context

The gateway pods run with no privileges.

| Setting | Value |
|---|---|
| `runAsNonRoot` | `true` |
| `seccompProfile` | `RuntimeDefault` |
| `allowPrivilegeEscalation` | `false` |
| `readOnlyRootFilesystem` | `true` |
| `capabilities` | Drop `ALL`. |

The pod's service account is `<gateway>-gateway`.
