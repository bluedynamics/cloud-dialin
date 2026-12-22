---
myst:
  html_meta:
    "description": "Spread the peers of a site over gateway servers in two zones and check that the site is zone redundant."
    "property=og:description": "Spread the peers of a site over gateway servers in two zones and check that the site is zone redundant."
    "property=og:title": "Spread a site's peers over zones"
    "keywords": "cloud-dialin, zones, ZoneRedundant, zoneLabel, redundancy, peers"
---

# Spread a site's peers over zones

This guide shows you how to connect a site's peers through gateway servers in different zones.
A site with peers in two zones stays connected when one zone fails.

You need a site with at least two peers, each on its own remote.
A remote holds one tunnel to one gateway server.
Give each of two replicas of the remote system one peer that has its own key and tunnel address.

The commands on this page use three shell variables.
Set them to the name and the namespace of your site and gateway:

```shell
SITE=remote
GATEWAY=docs
NAMESPACE=docs
```

(spread-peers-over-zones-label-the-nodes)=
## Label the gateway nodes with zones

The gateway reads each node's zone from a node label.
The default label is `topology.kubernetes.io/zone`.
Cloud providers set it.
To use another label, set `spec.zoneLabel` on the gateway.

On a cluster without zone labels, set them yourself.
Label every gateway node:

```shell
kubectl label node NODE_A topology.kubernetes.io/zone=zone-a --overwrite
kubectl label node NODE_B topology.kubernetes.io/zone=zone-b --overwrite
```

Replace `NODE_A` and `NODE_B` with the names of two nodes that the gateway's `nodeSelector` matches.
A gateway node without the label makes the gateway report `Degraded` with the reason `ZoneLabelMissing`.
See {ref}`conditions-gateway`.

(spread-peers-over-zones-run-servers)=
## Run gateway servers in two zones

A gateway runs one pod on each node that matches its `nodeSelector`.
Make sure that nodes in at least two zones match.

List the gateway's servers with their zones:

```shell
kubectl -n "$NAMESPACE" get dialingateway "$GATEWAY" -o jsonpath='{.status.endpoints}'
```

Each entry has the `address` that remotes dial, the `node`, the `zone`, and `ready`.
Every address must be reachable by the remotes.
A node on a cloud provider has a public address by itself.
On other clusters, annotate the node with `dialin.bluedynamics.eu/public-address`.
See {ref}`fixed-gateway-addresses-node-address`.

(spread-peers-over-zones-point-each-peer)=
## Point each peer at a server in another zone

Give each remote replica its own peer in `spec.peers` of the site.
Then set the `Endpoint` in each remote's WireGuard configuration to a server from `status.endpoints`.
Use a server in a zone that no other peer of the site uses.

The first remote dials the server in `zone-a`:

```text
[Peer]
PublicKey = GATEWAY_PUBLIC_KEY
Endpoint = ADDRESS_IN_ZONE_A
AllowedIPs = 10.33.0.1/32
PersistentKeepalive = 25
```

The second remote has the same block with `ADDRESS_IN_ZONE_B` as its `Endpoint`.
Replace the placeholders with the gateway's public key from `status.publicKey` and the `address` values from `status.endpoints`.
Bring up each remote's interface:

```shell
wg-quick up wg0
```

(spread-peers-over-zones-check)=
## Check that the site is zone redundant

Wait until both peers have connected, then read the site:

```shell
kubectl -n "$NAMESPACE" get dialinsite "$SITE"
```

The column `ZONES` shows the number of distinct zones of the connected peers.
It shows `2` for two peers in two zones.

Check which server holds each peer:

```shell
kubectl -n "$NAMESPACE" get dialinsite "$SITE" -o jsonpath='{range .status.peers[*]}{.address} {.state} {.node} {.zone}{"\n"}{end}'
```

Each line shows a peer, its state, its server, and the server's zone.

Check the condition:

```shell
kubectl -n "$NAMESPACE" get dialinsite "$SITE" -o jsonpath='{.status.conditions[?(@.type=="ZoneRedundant")]}'
```

For peers in two zones, the condition is `True` with the reason `MultipleZones`.
With all connected peers in one zone, the condition is `False` with the reason `SingleZone`.
See {ref}`conditions-zoneredundant`.

The controller exports the same count as the metric `dialin_site_zones`.
See {ref}`metrics-controller`.

If a peer sits in the wrong zone, move it as described in {doc}`move-a-peer`.
