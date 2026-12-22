---
myst:
  html_meta:
    "description": "Move a peer to another gateway server by changing the remote's Endpoint and restarting its WireGuard interface."
    "property=og:description": "Move a peer to another gateway server by changing the remote's Endpoint and restarting its WireGuard interface."
    "property=og:title": "Move a peer to another gateway server"
    "keywords": "cloud-dialin, peer, endpoint, wg-quick, roaming, gateway server"
---

# Move a peer to another gateway server

This guide shows you how to move a connected peer from one gateway server to another.
You change the remote's configuration.
The site itself does not change.

The commands on this page use three shell variables.
Set them to the name and the namespace of your site, and to the name of its gateway:

```shell
SITE=remote
NAMESPACE=docs
GATEWAY=docs
```

(move-a-peer-find-the-server)=
## Find the new server

List the gateway's servers:

```shell
kubectl -n "$NAMESPACE" get dialingateway "$GATEWAY" -o jsonpath='{.status.endpoints}'
```

Pick the `address` of the server that should hold the peer.
For a site that spans two zones, pick a server in another zone than the site's other peers.
See {doc}`spread-peers-over-zones`.

(move-a-peer-change-the-endpoint)=
## Change the endpoint and restart the interface

On the remote, set `Endpoint` in the `[Peer]` block of `wg0.conf` to the new address:

```text
Endpoint = NEW_ADDRESS
```

Then restart the interface:

```shell
wg-quick down wg0 && wg-quick up wg0
```

The restart starts a new handshake with new session keys.
The gateway pod on the new server then holds the peer.

A live `wg set … endpoint` does not move the peer.
The old pod's next probe pulls the remote back, because the old session keys are still valid.
{ref}`redundancy-model-roaming` explains why.

(move-a-peer-check)=
## Check the move

On the remote, show the endpoint:

```shell
wg show wg0 endpoints
```

It shows the new address.
Wait about 15 seconds, then read the site's status:

```shell
kubectl -n "$NAMESPACE" get dialinsite "$SITE" -o jsonpath='{range .status.peers[*]}{.address} {.state} {.node} {.zone}{"\n"}{end}'
```

The `node` field names the server that now holds the peer.
Find the gateway pod on that node:

```shell
kubectl -n "$NAMESPACE" get pods -o wide
```

If you moved a peer into the zone of another peer, the site is no longer zone redundant.
The condition `ZoneRedundant` is then `False` with the reason `SingleZone`.
See {ref}`conditions-zoneredundant`.
