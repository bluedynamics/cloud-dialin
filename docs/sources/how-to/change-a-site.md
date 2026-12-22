---
myst:
  html_meta:
    "description": "Change a DialinSite in place: add or remove a port or a peer, rename the Service, and change allowedFrom."
    "property=og:description": "Change a DialinSite in place: add or remove a port or a peer, rename the Service, and change allowedFrom."
    "property=og:title": "Change a site"
    "keywords": "cloud-dialin, DialinSite, ports, peers, allowedFrom, Service"
---

# Change a site

This guide shows you how to change a running `DialinSite` in place.
It covers ports, peers, the Service name, and `allowedFrom`.

Edit the site and apply the changed manifest with `kubectl apply`.
Do not delete the site and create it again.
The controller applies each change without a restart, and the site's other ports and peers keep serving.

The commands on this page use three shell variables.
Set them to the name and the namespace of your site, and to the file that holds its manifest:

```shell
SITE=remote
NAMESPACE=docs
MANIFEST=site.yaml
```

```{warning}
Deleting a site and creating it again removes its peers from every gateway pod.
Changing a peer's tunnel address does the same for that peer.
The gateway then adds the peer back without a session.
The peer comes back when its remote starts a new handshake.
That takes up to about 3 minutes, or about 15 seconds when the remote had unanswered data.
The site has no peer in that time.
{ref}`redundancy-model-re-added-peer` explains why the gateway does not start the handshake.
```

(change-a-site-add-a-port)=
## Add a port

Add an entry to `spec.ports` in your manifest.
The name and the Service port must be unique in the site.
The limits are in {ref}`names-and-limits-limits`.

```yaml
  ports:
    - name: http
      port: 80
      targetPort: 8080
    - name: admin
      port: 81
      targetPort: 8081
```

Start a server on the new target port of every peer, then apply the manifest:

```shell
kubectl apply -f "$MANIFEST"
```

The Service answers on the new port about a second after the apply.
Calls to the new port fail with a refused connection until then.
The other ports keep serving all the time.

Check the site's status:

```shell
kubectl -n "$NAMESPACE" get dialinsite "$SITE" -o jsonpath='{.status.ports}'
```

The status lists the new port with its gateway port.
Its `reachable` field can be `false` for a few seconds, until a gateway pod has probed the port on a peer.
The meaning of `reachable` is in {ref}`conditions-ready`.

(change-a-site-remove-a-port)=
## Remove a port

Delete the entry from `spec.ports` and apply the manifest.
The site's status drops the port.
Calls to the removed port time out.
The site's other ports keep serving.

(change-a-site-add-or-remove-a-peer)=
## Add or remove a peer

Add or delete an entry in `spec.peers`.
A site has 1 to 16 peers, and each has its own key and tunnel address.
Give a new peer an address inside the gateway's tunnel subnet that no other peer of the site uses.

A new peer connects when its remote dials in.
Configure the remote first, as in {ref}`connect-a-site-bring-up-the-tunnel`.
A removed peer no longer belongs to the site.
Its remote cannot carry traffic for the site any more.

Do not change the `address` of an existing peer.
The warning at the top of this page explains why.
Add a peer with the new address and delete the old one instead.

(change-a-site-rename-the-service)=
## Rename the service

Set or change `spec.service.name` in your manifest, then apply it.
An empty name means the site's name.

```yaml
  service:
    name: remote-api
```

The controller creates the new Service first.
It deletes the old Service once the site's status names the new one.
Callers that use the old name fail from then on.
Change them before or right after the apply.

Check the name in the status:

```shell
kubectl -n "$NAMESPACE" get dialinsite "$SITE" -o jsonpath='{.status.serviceName}'
```

A Service of the new name that the site does not own stops the change.
The site then reports `Accepted` as `False` with the reason `ServiceNameConflict`.
See {ref}`conditions-site`.

(change-a-site-change-allowed-from)=
## Change who may call the site

`spec.allowedFrom` lists the network policy peers that may connect to the site's ports.
Edit the list and apply the manifest.

```yaml
  allowedFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: docs
    - podSelector:
        matchLabels:
          app: billing
```

The controller updates the gateway's network policy for the callers.
A cluster network plugin that does not enforce network policies ignores the list.
See {ref}`permissions-network-policies`.
