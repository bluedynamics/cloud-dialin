---
myst:
  html_meta:
    "description": "The conditions and reasons of DialinGateway and DialinSite, with what each means and what you do."
    "property=og:description": "The conditions and reasons of DialinGateway and DialinSite, with what each means and what you do."
    "property=og:title": "Conditions"
    "keywords": "cloud-dialin, conditions, reasons, status"
---

# Conditions

This page lists the conditions in the status of a `DialinGateway` and a `DialinSite`.
Each condition has one reason at a time.
The reason says why the condition has its status.
The controller also emits a Kubernetes event when a condition or its reason changes.

(conditions-gateway)=
## Gateway conditions

A gateway has the conditions `Ready`, `KeyReady`, and `Degraded`.

(conditions-gateway-ready)=
### `Ready`

`Ready` says whether the gateway serves.

| Reason | Status | Meaning | What you do |
|---|---|---|---|
| `Serving` | True | The key is ready and at least one member is alive. | Nothing. |
| `InvalidSpec` | False | The gateway's specification is invalid. The message lists the errors. | Fix the specification. |
| `KeyNotReady` | False | The key is not ready. The message repeats the `KeyReady` message. | Read `KeyReady`. |
| `NoMemberAlive` | False | No member of the gateway is alive. | Check the gateway pods and the nodes they run on. |

(conditions-keyready)=
### `KeyReady`

`KeyReady` says whether the controller has the gateway's private key.
Without `privateKeySecretRef`, the controller generates the key into the Secret `<gateway>-key`.
That Secret names the gateway as its controller.
Deleting the gateway deletes its key.
The field `status.publicKey` is the controller's memory that a key existed.

`KeyReady` reflects the Secret as of the gateway's last reconcile.
The controller does not watch Secrets.
A deleted or edited Secret shows at the next reconcile of the gateway.
Node status updates trigger it at least every few minutes per node.
Changes to pods, the DaemonSet, and sites trigger it too.
While `KeyReady` is False, the controller checks every 10 seconds.
The guard never replaces or changes a key, whatever the timing.
For the steps to back up, restore, and recover a key, see {ref}`back-up-the-gateway-key-backup`.

| Reason | Status | Meaning | What you do |
|---|---|---|---|
| `KeyReady` | True | The controller has a valid key. | Nothing. |
| `SecretNotFound` | False | The Secret that `privateKeySecretRef` names does not exist. | Create the Secret. |
| `InvalidKey` | False | The Secret lacks the key entry, or the entry is not a valid WireGuard private key. | Correct the Secret. |
| `GeneratedKeyMissing` | False | The controller generated a key into `<gateway>-key`, and the Secret no longer exists. The controller creates nothing. | Restore the Secret from a backup, or delete the gateway and create it again. |
| `SecretNotOwned` | False | Another object controls `<gateway>-key`. The gateway does not use the Secret. | With a `status.publicKey`, wait until the garbage collector deletes the Secret, or delete it yourself while its owner exists, and restore it from a backup. Without one, delete the gateway, and restore the backup before you create the gateway again. |
| `GeneratedKeyChanged` | False | `<gateway>-key` holds a key whose public key differs from `status.publicKey`. The controller neither uses nor adopts it. | Restore the right key from a backup, or delete the gateway and create it again. |

Creating the gateway again gives it a new key, unless you restore its Secret first.
A new key changes the configuration of every remote.

When you restore the Secret, remove its owner references or name the current gateway in them.
A stale owner reference to a deleted gateway makes the garbage collector delete the restored Secret.
The controller adopts a restored Secret that has no controller reference.

While `KeyReady` is False, the DaemonSet, the pods, and `status.publicKey` stay.
Running pods keep the key they read at start.
A gateway pod that restarts waits for the Secret and stays unready.

The Secret that `privateKeySecretRef` names is yours.
The controller never modifies it and does not guard it.

(conditions-gateway-degraded)=
### `Degraded`

`Degraded` says whether something about the gateway's nodes needs attention.
When more than one problem exists, the reason is the first of `DuplicateAddress`, `ZoneLabelMissing`, and `MemberDown`.
The message names the nodes of every problem.

| Reason | Status | Meaning | What you do |
|---|---|---|---|
| `AsExpected` | False | Every node has its own address and a zone, and every member is alive. | Nothing. |
| `DuplicateAddress` | True | Two nodes of the gateway have the same public address. | Give the nodes distinct addresses. |
| `ZoneLabelMissing` | True | A node of the gateway lacks the zone label. | Label the node with the zone label of the gateway. |
| `MemberDown` | True | A member of the gateway is down. | Check the pod and the node. |

(conditions-site)=
## Site conditions

A site has the conditions `Accepted`, `Ready`, `Degraded`, and `ZoneRedundant`.
A site that is not accepted has `Ready` False with the reason `NotAccepted`.
It has neither `Degraded` nor `ZoneRedundant`.

(conditions-accepted)=
### `Accepted`

`Accepted` says whether the controller took the site into the gateway's configuration.

| Reason | Status | Meaning | What you do |
|---|---|---|---|
| `Accepted` | True | The controller accepted the site. | Nothing. |
| `InvalidSpec` | False | The site's specification is invalid. The message lists the errors. | Fix the specification. |
| `Conflict` | False | A key, an address, or a Service name conflicts with an older site of the same gateway. | Change the conflicting value. |
| `ServiceNameConflict` | False | A Service that the operator does not own has the site's Service name. | Choose another Service name or remove the Service. |
| `PortRangeExhausted` | False | The gateway's `forwardPortRange` has no free port left. | Widen the range or remove a site. |
| `GatewayNotFound` | False | The gateway that the site names does not exist. | Create the gateway or correct the name. |
| `GatewayInvalid` | False | The gateway that the site names is invalid. | Read the gateway's `Ready` condition. |

(conditions-ready)=
### `Ready`

`Ready` says whether every port of the site is reachable through some gateway pod.

| Reason | Status | Meaning | What you do |
|---|---|---|---|
| `AllPortsReachable` | True | Every port is reachable through a connected peer. | Nothing. |
| `GatewayUnavailable` | False | No peer has a session, and the gateway servers that the peers last used are down. | Restore the gateway servers. |
| `NoPeerConnected` | False | No peer has a session. | Check the remote peers and the path to the gateway. |
| `PortUnreachable` | False | A port is unreachable through the connected peers. The message names the ports. | Check the service on the site behind the port. |
| `NotAccepted` | False | The controller did not accept the site. | Read the `Accepted` condition. |

(conditions-degraded)=
### `Degraded`

`Degraded` says whether the site lost some of its peers, but not all.

| Reason | Status | Meaning | What you do |
|---|---|---|---|
| `AllPeersConnected` | False | Every peer has a session. | Nothing. |
| `NoPeerConnected` | False | No peer has a session. `Ready` reports this case. | Read `Ready`. |
| `PeerMissing` | True | Some peers have a session and some do not. The message names both groups. | Check the peers that the message names as missing. |

(conditions-zoneredundant)=
### `ZoneRedundant`

`ZoneRedundant` says whether the connected peers span two zones or more.

| Reason | Status | Meaning | What you do |
|---|---|---|---|
| `MultipleZones` | True | The connected peers span two zones or more. | Nothing. |
| `SingleZone` | False | The connected peers span fewer than two zones. | Connect a peer through a gateway server in another zone. |

The metric `dialin_site_condition` exports every site condition with its reason.
See {ref}`metrics-controller`.
