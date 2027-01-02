---
myst:
  html_meta:
    "description": "How a site stays reachable when gateway pods, gateway servers, or zones fail, seen from the remote side."
    "property=og:description": "How a site stays reachable when gateway pods, gateway servers, or zones fail, seen from the remote side."
    "property=og:title": "Redundancy model"
    "keywords": "cloud-dialin, redundancy, zones, roaming, restart takeover, WireGuard, rollout, outage"
---

# Redundancy model

This page explains how a site stays reachable when gateway pods, servers, or zones fail.
It looks at the design from the remote side.
It covers the following topics:

- where the redundancy comes from
- roaming, and what it means for pods that share one key
- why a gateway pod does not start sessions
- the restart takeover
- a peer that the gateway adds back without a session
- why the gateway addresses stay fixed
- zones
- what a rollout, a server outage, and a zone outage do
- the trade-offs against other models, and the known limits

(redundancy-model-replicas)=
## Redundancy from the remote site

The redundancy of a site comes from the site itself.
A site runs two or more replicas of its remote system.
Each replica has its own WireGuard key and its own tunnel address.
In the `DialinSite`, each replica is one {term}`peer`.
Each peer has a tunnel of its own.

A stock WireGuard client dials one endpoint for each `[Peer]` section of its configuration.
A WireGuard interface of a remote has one tunnel to one {term}`gateway server`.
One remote host can run two such interfaces, as in {ref}`spread-peers-over-zones-one-host`.
A gateway server is a node that runs a pod of the gateway.
With the default NodePort Service, each gateway server has its own fixed public address.
The remote's configuration names that address.

All gateway pods of a gateway share one private key.
A remote knows one gateway public key, whichever server it dials.
Every pod has every peer of the gateway on its device.
Any pod can answer any peer.
Every pod is active and serves the tunnels that reach its own server.
The load spreads over the servers together with the tunnels.

A pod {term}`holds <hold>` a peer while the peer sends it authenticated packets.
A pod that holds a peer of a site joins the site's Service.
{doc}`finding-a-gateway-pod` explains how the Service follows these pods.
A site stays reachable while at least one live gateway pod holds one of its peers.

The following diagram shows a site with two replicas over two zones.

```mermaid
flowchart LR
  caller["caller pod"]
  svc["site Service"]
  subgraph za["zone A"]
    subgraph sa["gateway server 203.0.113.10"]
      pa["gateway pod<br/>shared gateway key<br/>holds peer A"]
    end
  end
  subgraph zb["zone B"]
    subgraph sb["gateway server 203.0.113.11"]
      pb["gateway pod<br/>shared gateway key<br/>holds peer B"]
    end
  end
  subgraph site["remote site"]
    ra["replica A<br/>peer A: own key<br/>10.33.0.5"]
    rb["replica B<br/>peer B: own key<br/>10.33.0.6"]
  end
  caller --> svc
  svc -->|"slice of pod A"| pa
  svc -->|"slice of pod B"| pb
  pa <-->|"tunnel A, dialed by replica A"| ra
  pb <-->|"tunnel B, dialed by replica B"| rb
```

Replica A dials the gateway server in zone A.
Replica B dials the gateway server in zone B.
Each gateway pod holds one peer of the site.
Each pod writes a slice for the site.
The Service sends calls to both pods.
When zone A fails, the Service drops the pod in zone A.
Calls then reach the site through replica B.

(redundancy-model-roaming)=
## Roaming and the shared key

WireGuard lets the ends of a tunnel change their addresses.
Both ends send to the address from which they last decrypted a valid packet.
WireGuard calls this behavior {term}`roaming`.
A gateway pod learns the endpoint of a remote behind a NAT router this way.

The shared key turns roaming into a hazard.
Every gateway pod can produce valid packets for every peer.
A pod that sends over a session that the remote still accepts pulls the remote to its own address.
The remote then sends its traffic to that pod's server.
The pod that served the remote until then loses it.

The gateway's UDP Service keeps a remote at the server it dials.
The Service has `externalTrafficPolicy: Local`.
A datagram that reaches a node goes only to the gateway pod on that node.

Roaming shapes the design in two ways.
First, a gateway pod sends only to peers that send it transport data.
It never starts a new session on its own, as {ref}`redundancy-model-no-handshake` explains.
Second, a remote moves to another server only with new session keys.

A remote gets new session keys when it restarts its WireGuard interface.
The restart drops the remote's old session.
The remote then starts a handshake with the server that its configuration names.
The pod on that server answers.
It then holds the peer.
The old pod's probes still use the old session.
The remote no longer has the keys of that session and ignores the probes.
The old pod lets go of the peer once `peerIdleTimeout` has passed.

A live `wg set … endpoint` keeps the old session keys.
The remote sends its next packets to the new server.
The pod there has no session with the remote and cannot decrypt them.
The old pod still holds the peer.
It probes the peer over the old session, every 5 seconds by default.
The remote accepts these probes, because its old keys are still valid.
It roams back to the old server.
{doc}`/how-to/move-a-peer` moves a peer with a restart of the interface.

A plain WireGuard server that shares the gateway's key follows neither rule.
When it has data for a remote that moved away, it starts a handshake to the remote's last address.
The remote accepts the handshake, because the key is the same.
It returns to the old server.
{doc}`/how-to/migrate-from-wireguard` removes each remote from the old server before the move for this reason.

(redundancy-model-no-handshake)=
## Why a gateway pod does not start sessions

A handshake from a gateway pod pulls the remote to that pod's server.
The remote may have moved to another server by then.
The design follows one rule: a gateway pod never starts a session with a remote on its own.
The {term}`restart takeover` is the single exception.

The rule rests on what it means to hold a peer.
A pod holds a peer while the peer has sent it an authenticated packet within the gateway's `peerIdleTimeout`.
The default is 45 seconds.
Only a pod that holds a peer probes it and carries its calls.
It sends to the peer only while the peer sends it transport data, such as keepalives.
A handshake initiation from the remote does not count.
Under one-way packet loss, a pod can receive a remote's handshakes while its own answers get lost.
A probe in that state would make wireguard-go start a handshake.

When a pod lets go of a peer, it removes the peer from its device and adds it back unchanged.
That drops the peer's session and the endpoint that the device learned.
Without an endpoint, the device has no address to send a handshake to.
No configuration gives a peer an endpoint.
Two pods cannot keep each other's stale sessions alive.

wireguard-go starts handshakes of its own.
Suppose a data packet goes out and no authenticated packet comes back within 15 seconds.
The device then starts a handshake.
It repeats the handshake every 5 seconds while the pod holds the peer.
A remote that moved to another server and kept its source port would answer.
It would return to the old server.
The {term}`handshake initiation gate` stops these handshakes.
It lets an initiation leave toward an endpoint only within 12 seconds of that peer's last transport data.
The device's own handshake comes at least 15 seconds after that data.
The gate refuses it and counts it in `dialin_gateway_blocked_initiations_total`.

A rekey of a working session passes the gate.
It renews the keys of a session that the remote uses at that moment.
With the default probe interval, the remote answers the pod's probes every 5 seconds.
Its transport data is then always recent enough for the gate.

(redundancy-model-restart-takeover)=
## The restart takeover

A gateway pod restarts on the same server during a rollout, after a crash, or after its node reboots.
The new pod starts without sessions.
Its remotes keep sending keepalives to the same address, with the session of the previous pod.
The new pod cannot decrypt them.

A stock remote does not notice the lost session for a long time.
Keepalives do not make it start a handshake.
A remote that started its session rekeys 2 minutes after the session began.
Otherwise the remote waits until its session expires, 3 minutes after the last handshake.
Unanswered data makes a remote start a handshake about 15 seconds after the data.
Without help, a restart would cut the tunnels of a server for up to 3 minutes.

The restart takeover brings them back sooner.
The previous pod records each peer it holds in the {term}`address state`.
The record includes the peer's endpoint and last handshake.
The new pod reads the address state of its public address.
It knows the endpoint that each recorded peer used.
It does not configure that endpoint yet.
The pod's UDP side sees the source of every datagram, including the datagrams that it cannot decrypt.

The pod listens first.
When a datagram arrives from a recorded endpoint, the pod waits 100 milliseconds.
Then it sets that endpoint on the peer.
It probes the peer with a connection through the tunnel to the peer's tunnel address.
The first packet of the probe makes wireguard-go start a handshake toward the endpoint.
The gate lets this handshake pass, because the takeover expects the endpoint.
The remote answers the handshake.
The pod holds the peer again.

The order of these steps matters.
A datagram that the pod sends before the remote's datagram arrives creates an entry in the node's connection tracking.
That entry blocks the entry of the remote's own flow.
The remote's datagram also proves that the remote still sends to this server.
The handshake cannot pull the remote away from another server.

The wait of 100 milliseconds lets the pod first answer a handshake that the remote starts at the same moment.
A remote that restarted begins with a handshake.
A remote that started a session older than 2 minutes sends one right behind its keepalive.
Two handshakes that cross fail on both sides.
WireGuard retries only after 5 seconds.

A session that the takeover's probe starts has the pod as its initiator.
It rekeys the session every 2 minutes while the remote sends transport data.
A stock remote that answered a handshake starts one of its own only when its session expires.

The takeover gives each peer until 3 minutes after the peer's recorded last handshake.
After that time, the remote's session has expired.
The remote then starts a new handshake by itself.
The pod answers it.

The takeover allows the pod to report ready when every recorded peer is back, or after 30 seconds.
The pod then waits for the first probe results of its sites, for at most 4 seconds with the default settings.
It reports ready when a sync has written the results that it has by then into the endpoint slices of its sites.
A failed probe is a result too.
A site whose service is down does not hold the pod back.
A rollout moves on to the next server only when the pod reports ready.
Readiness does not end the takeover.
The pod keeps waiting for each recorded peer until that peer's 3 minutes have passed.
The UDP Service sends datagrams to the pod before the pod is ready.
{ref}`finding-a-gateway-pod-wireguard` explains how the pod arranges that.

The pod saves its address state every 5 seconds when the state has changed.
It saves the state once more when it shuts down.
Behind a NodePort Service, the address state belongs to the public address.
Behind a LoadBalancer Service, it belongs to the node.
A pod whose public address another node of the gateway shares keeps no state and takes nothing over.
{ref}`gateway-pod-address-state` states the details.

(redundancy-model-re-added-peer)=
## A peer added back without a session

Some changes to a site remove a peer from every gateway pod and add it back.
Deleting a site and creating it again does this to all its peers.
Changing a peer's tunnel address does it to that peer.
The pods add the peer back without a session and without an endpoint.

The remote still uses its old session.
No pod can decrypt its keepalives.
The pods give such a peer no takeover.
The rule against new sessions keeps the restart takeover as its single exception.

The peer comes back when its remote starts a new handshake.
A remote that started its session does so at its rekey, within about 2 minutes.
Unanswered data makes the remote start a handshake about 15 seconds after the data.
After a restart takeover, the gateway pod started the session.
Such a remote waits until its session expires, up to 3 minutes.
The peer is missing from the site in that time.

A change in place keeps the sessions of the site's other peers.
{doc}`/how-to/change-a-site` shows the changes that work in place.

(redundancy-model-fixed-addresses)=
## Why the gateway addresses stay fixed

The address of a gateway server sits in the configuration of every remote that dials it.
A stock client keeps the address it resolved at start.
The gateway cannot tell a remote to dial another address.
It never sends to an address that the remote did not open.

The operator never moves an address between servers.
Each gateway server keeps its own address.
The platform provides the addresses: dedicated servers with their own addresses, or cloud instances with a static address.

A platform may still give the address of a failed server to a replacement machine.
Behind a NodePort Service, the address state belongs to the address.
The pod on the new machine reads it and takes the tunnels over, like a restarted pod.

An address that changes on the same server leaves every remote of the server without a tunnel.
Each remote then needs the new address in its configuration.
{ref}`fixed-gateway-addresses-plan` plans the servers and their addresses.
{ref}`fixed-gateway-addresses-address-change` describes what an address change does.

(redundancy-model-zones)=
## Zones

A zone is the failure domain that a gateway spreads over.
A site with peers in another zone survives the loss of a zone.
The gateway reads each node's zone from the node label that `spec.zoneLabel` names.
The default is `topology.kubernetes.io/zone`, the Kubernetes convention.
On most cloud providers, this label holds the availability zone.
Some providers put a data center into the zone label and the location into the region label.
A gateway on such nodes can set `spec.zoneLabel` to `topology.kubernetes.io/region`.

A peer counts toward the zone of the server that holds it.
The condition `ZoneRedundant` is true when the site's connected peers sit in two zones or more.
A peer on a node without the zone label counts toward no zone.
Such a node also makes the gateway report `Degraded` with the reason `ZoneLabelMissing`.

A remote that dials a round-robin DNS name lands on a server by chance.
With three peers and two zones, a quarter of all sites end up with all peers in one zone.
The operator cannot choose the server that a stock remote dials.
It reports the spread instead, in `status.zones`, the condition `ZoneRedundant`, and the metric `dialin_site_zones`.
The recommended setup gives each peer of a site a server in another zone.
{doc}`/how-to/spread-peers-over-zones` shows the setup.
{ref}`conditions-zoneredundant` lists the reasons of the condition.

(redundancy-model-outages)=
## Rollouts and outages

**Rollout.**
The gateway's DaemonSet replaces one pod at a time.
The old pod drains first.
It deletes the endpoint slices of its sites at once.
Its tunnels and site ports keep working until 5 seconds after the signal.
The cluster's data plane drops the pod meanwhile.
Running calls then get up to 20 seconds to finish.
The pod saves its address state once more and exits.
{ref}`gateway-pod-shutdown` lists the steps.
The new pod takes the tunnels back with the restart takeover.
The rollout waits until the new pod reports ready.
At that time, the site slices of the new pod carry the first probe results of its sites, unless the wait for them ended first.
The next server to restart can be the other server of a site.
When the site passes its probes, its Service already has a ready endpoint on the new pod.
A site with peers on other servers keeps serving during the rollout.
A site whose peers all sit on the restarting server has no gateway pod until the takeover.

A node that returns from an outage during a rollout is an exception.
Kubernetes can then replace the pod on a second server while the returned node has no ready pod.
It can also replace that pod when the returned node's new pod is ready and its remotes are not back yet.
A site with one peer on each of these two servers can lose calls.

**Server outage.**
A node that fails gives its pod no drain.
The pod's member Lease expires.
The other gateway pods and the controller then delete the pod's site slices.
Callers stop reaching the pod after about 12 seconds.
{ref}`finding-a-gateway-pod-dead-members` explains the cleanup.
The gateway reports `Degraded` with the reason `MemberDown`.
The site's peers on that server get the state `ServerDown`.
The site keeps working through its peers on other servers.

A stock remote cannot switch servers by itself.
Its tunnel comes back when its server does.
A new pod that starts within 3 minutes of a peer's last handshake takes the peer over.
After a longer outage, the remote's session has expired.
The remote starts new handshakes by itself.
The new pod answers them.

**Zone outage.**
A zone outage is a server outage on every server of the zone at once.
Sites whose condition `ZoneRedundant` is true keep running.
The controller may run in the failed zone.
The gateway pods in the other zones delete the dead pods' site slices without waiting for it.
A gateway pod also starts and serves without the controller once its node's entry exists in the gateway's status.

(redundancy-model-trade-offs)=
## Trade-offs and alternatives

Two other models could provide the redundancy.

**Active and standby with a floating address.**
One gateway pod would serve all tunnels.
A standby pod would take over the address when the active pod fails.
The addresses of the gateway servers cannot move between them.
A stock client stays on the address it resolved.
Moving an address between regions takes 90 to 110 seconds in the measurements behind the design.
The active pod would also carry the whole load.

**Two gateways for every site.**
Each remote would list two gateways, as two `[Peer]` sections.
This model would rebuild a redundancy that the site already has through its replicas.
It would also change the configuration of every remote.

**All pods active on fixed addresses, with one shared key.**
This model is the chosen one.
The redundancy comes from the peers of each site.
The remote configuration stays stock.
Every pod carries a share of the load.

The chosen model has costs too.
A single tunnel does not survive the loss of its server.
A site needs at least two peers for any redundancy.
The spread over zones depends on the remote configurations.
The operator only reports it.
Moving a peer takes a restart of the remote's interface.
The shared key needs the rule against new sessions.
That rule leaves gaps.

(redundancy-model-limits)=
## Known limits

The stickiness of tunnels has gaps in a few cases.

**A live endpoint change.**
A remote moved with `wg set … endpoint` returns to its old pod.
{ref}`redundancy-model-roaming` explains the reason.

**A rekey right after a move.**
A remote can move with a restart of its interface while its old pod is the session's initiator.
The old pod's rekey can fall into the 12 seconds after the move.
The gate lets that handshake pass.
A remote that kept its source port answers it and returns to the old server.
A handshake right after a pause of the old pod's process passes in the same way.
The pod's own clock runs behind after a pause.

**Long packet loss.**
After `peerIdleTimeout` of total packet loss, a pod lets go of a peer.
The session can still be alive at the remote.
When the path heals, the pod no longer has the session.
The tunnel then waits for the remote's own timers, up to 3 minutes.
Sites with peers on other servers keep working meanwhile.

Each fix for these gaps has a cost.
A pod could let go at once when another pod records a newer handshake of the same peer.
That decision would depend on the API server and on the clocks of other nodes.
A pod could also take a peer back when the peer's datagrams reach it again.
Pods would then start handshakes again.
Two pods could pull one remote back and forth.
The metrics `dialin_peer_endpoint_changes_total` and `dialin_peer_released_total` show how often the gaps occur.
{ref}`metrics-gateway-pods` describes them.

```{seealso}
- {doc}`gateway-data-plane`
- {doc}`finding-a-gateway-pod`
- [WireGuard protocol](https://www.wireguard.com/protocol/)
```
