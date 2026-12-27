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

You need a site with at least two peers in two zones.
Each peer is a WireGuard interface with its own key and tunnel address.
An interface holds one tunnel to one gateway server.
Choose one of three layouts for the interfaces:

- two replicas of the remote system with one interface each, as in {ref}`spread-peers-over-zones-point-each-peer`
- one remote host with two interfaces, as in {ref}`spread-peers-over-zones-one-host`
- two such hosts crosswise over the zones, as in {ref}`spread-peers-over-zones-two-hosts`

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

Follow this section for two replicas of the remote system with one interface each.
For one or two remote hosts with two interfaces each, continue with {ref}`spread-peers-over-zones-one-host`.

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

(spread-peers-over-zones-one-host)=
## Use one remote host with two interfaces

One remote host can hold both peers of the site on two WireGuard interfaces.
The interface `wg0` dials a server in `zone-a`.
The interface `wg1` dials a server in `zone-b`.
Run the commands for the remote host in a root shell on that host, for example one that `sudo -i` opens.
With `sudo` before a single command, the shell still runs its `>` redirection without root.
Run the `kubectl` commands where you have access to the cluster, as in the rest of this guide.

Create a key pair for each interface:

```shell
umask 077
mkdir -p /etc/wireguard
wg genkey > /etc/wireguard/wg0.key
wg genkey > /etc/wireguard/wg1.key
wg pubkey < /etc/wireguard/wg0.key
wg pubkey < /etc/wireguard/wg1.key
```

The last two commands print the public keys of `wg0` and `wg1`.

Give the site one peer for each interface in `spec.peers`:

```yaml
  peers:
    - publicKey: WG0_PUBLIC_KEY
      address: 10.33.0.20
    - publicKey: WG1_PUBLIC_KEY
      address: 10.33.0.21
```

Replace `WG0_PUBLIC_KEY` and `WG1_PUBLIC_KEY` with the public keys of `wg0` and `wg1`.
Apply the site's manifest with `kubectl apply`.
The rules for peer addresses are in {ref}`change-a-site-add-or-remove-a-peer`.

Read the gateway's public key:

```shell
kubectl -n "$NAMESPACE" get dialingateway "$GATEWAY" -o jsonpath='{.status.publicKey}'
```

Write the configuration of `wg0` to `/etc/wireguard/wg0.conf`:

```text
[Interface]
PrivateKey = WG0_PRIVATE_KEY
Address = 10.33.0.20/32
Table = off
PostUp = ip rule add from 10.33.0.20 table 120; ip route add 10.33.0.1/32 dev %i table 120
PreDown = ip rule del from 10.33.0.20 table 120

[Peer]
PublicKey = GATEWAY_PUBLIC_KEY
Endpoint = ADDRESS_IN_ZONE_A
AllowedIPs = 10.33.0.1/32
PersistentKeepalive = 25
```

Write the configuration of `wg1` to `/etc/wireguard/wg1.conf`:

```text
[Interface]
PrivateKey = WG1_PRIVATE_KEY
Address = 10.33.0.21/32
Table = off
PostUp = ip rule add from 10.33.0.21 table 121; ip route add 10.33.0.1/32 dev %i table 121
PreDown = ip rule del from 10.33.0.21 table 121

[Peer]
PublicKey = GATEWAY_PUBLIC_KEY
Endpoint = ADDRESS_IN_ZONE_B
AllowedIPs = 10.33.0.1/32
PersistentKeepalive = 25
```

Replace the placeholders:

- `WG0_PRIVATE_KEY` and `WG1_PRIVATE_KEY` with the contents of `wg0.key` and `wg1.key`
- `GATEWAY_PUBLIC_KEY` with the gateway's public key
- `ADDRESS_IN_ZONE_A` and `ADDRESS_IN_ZONE_B` with the `address` of a server in each zone from `status.endpoints`

The files also contain the example addresses of this guide.
`10.33.0.1` is the gateway's tunnel address, the address in its `spec.tunnelAddress` without the prefix length.
`10.33.0.20` and `10.33.0.21` are the tunnel addresses of the two peers in `spec.peers`.
If your gateway or your peers have other addresses, replace each address in every line that contains it.
With a wrong address, the tunnel still completes its handshake but carries no calls.

The two files differ in the key, the tunnel address, the routing table, and the server.
The lines of the `[Interface]` sections do the following:

- `Table = off` keeps wg-quick from adding a route for `AllowedIPs`.
  Do not remove it.
  Without it, the route of the second interface collides with the route of the first.
  wg-quick then fails with `RTNETLINK answers: File exists`.
  It deletes the second interface again.
- `PostUp` adds a rule for packets from the interface's tunnel address.
  The rule sends them to the interface's own routing table.
  That table's only route leads to the gateway through the interface.
  Each reply thus leaves through the interface of its source address.
- `PreDown` deletes the rule when the interface goes down.

Nothing else on the host may use the routing tables 120 and 121.
Check that `ip rule` lists no rule for them and that they hold no routes:

```shell
ip rule
ip route show table 120
ip route show table 121
```

An unused table shows no route, or an error that the table does not exist.
If a table is in use, pick another number and change it in `PostUp` and `PreDown`.

Let the service on the host listen on both tunnel addresses or on the wildcard address `0.0.0.0`.
A reply carries the tunnel address that its call came in on as its source address.
This holds for a service on the wildcard address, too.
Each reply thus leaves through the interface that carried its call.
A service that listens on a tunnel address must start after `wg-quick up` of that interface.
A service on the wildcard address can start at any time.

Bring up both interfaces:

```shell
wg-quick up wg0
wg-quick up wg1
```

Both interfaces carry calls to the site.
To restart one interface, take it down and bring it up again:

```shell
wg-quick down wg1
wg-quick up wg1
```

The rule for its tunnel address then exists exactly once.
The interface answers calls again.

(spread-peers-over-zones-two-hosts)=
## Cross two remote hosts over the zones

Two remote hosts with two interfaces each keep the site connected when one zone and one host fail together.
With two gateway servers in each zone, each of the four interfaces dials its own server.
A failed server then interrupts one interface only.
With one gateway server in each zone, both hosts dial the same two servers.
List the servers as in {ref}`spread-peers-over-zones-run-servers`.

Set up each host as in {ref}`spread-peers-over-zones-one-host`.
On both hosts, the interface `wg0` dials a server in `zone-a`.
The interface `wg1` dials a server in `zone-b`.
Give the site all four peers in `spec.peers`.

The following table shows the variant with two servers in each zone.
In it, the second host dials the two servers that the first host does not use.

| Host | Interface | Tunnel address | Zone | Server |
|---|---|---|---|---|
| first host | `wg0` | `10.33.0.20` | `zone-a` | first server in `zone-a` |
| first host | `wg1` | `10.33.0.21` | `zone-b` | first server in `zone-b` |
| second host | `wg0` | `10.33.0.22` | `zone-a` | second server in `zone-a` |
| second host | `wg1` | `10.33.0.23` | `zone-b` | second server in `zone-b` |

The second host's files have other keys and other tunnel addresses.
Change each tunnel address in `Address`, `PostUp`, and `PreDown`.
With two servers in each zone, the files also name the two other servers as `Endpoint`.
Each host has its own routing tables.
The second host can use the tables 120 and 121, too.

When one zone and one host fail, the interface of the other host in the other zone still works.
The site keeps answering through that interface.

(spread-peers-over-zones-check)=
## Check that the site is zone redundant

Wait until every peer has connected, then read the site:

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
