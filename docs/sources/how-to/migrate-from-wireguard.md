---
myst:
  html_meta:
    "description": "Move the remotes of an existing WireGuard server to a cloud-dialin gateway that keeps the server's key."
    "property=og:description": "Move the remotes of an existing WireGuard server to a cloud-dialin gateway that keeps the server's key."
    "property=og:title": "Migrate from an existing WireGuard server"
    "keywords": "cloud-dialin, migration, WireGuard, privateKeySecretRef, DialinGateway, DialinSite"
---

# Migrate from an existing WireGuard server

This guide shows you how to replace one WireGuard server with a cloud-dialin gateway.
The gateway keeps the server's key.
Each remote then changes only its `Endpoint`.

You need a running cloud-dialin installation, as {doc}`install` shows.
You also need gateway nodes with public addresses, as {ref}`fixed-gateway-addresses-node-address` shows.

The commands on this page use two shell variables.
Set them to the name and the namespace of the new gateway:

```shell
GATEWAY=main
NAMESPACE=docs
```

(migrate-from-wireguard-read-the-server)=
## Read the old configuration

Open the configuration of the old server.
A typical one looks like this:

```text
[Interface]
Address = 10.33.0.1/24
ListenPort = 51820
PrivateKey = <the server's private key>

[Peer]
# branch
PublicKey = 3sZ8eVQn0Qx1m5d0b8Jb0m2yq0J9dU7m0m3mXk2Kq1A=
AllowedIPs = 10.33.0.2/32
```

Take three things from it:

- The `PrivateKey` of the `[Interface]` section.
- The `Address` of the server, which becomes the gateway's `tunnelAddress`.
- For each `[Peer]`, the `PublicKey` and the one address in `AllowedIPs`.

A site peer has one tunnel address.
A `[Peer]` with more than one `AllowedIPs` entry does not map to a site peer.
See {ref}`names-and-limits-limits` for the limits of a site.

(migrate-from-wireguard-keep-the-key)=
## Keep the server's key

Write the private key into a file that only you can read:

```shell
umask 077
printf '%s\n' '<the server private key>' > server.key
```

Create a Secret from it, in the gateway's namespace:

```shell
kubectl --namespace "$NAMESPACE" create secret generic server-key --from-file=privateKey=server.key
```

Name the entry `privateKey`.
The Secret is yours: the controller never changes it, and deleting the gateway does not delete it.
Back it up as {ref}`back-up-the-gateway-key-own-key` describes.

Delete `server.key` once the Secret exists.

(migrate-from-wireguard-create-the-gateway)=
## Create the gateway

Name the Secret in `spec.privateKeySecretRef`, and use the server's address as `tunnelAddress`:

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
  privateKeySecretRef:
    name: server-key
```

Label the nodes that serve the gateway:

```shell
kubectl label node node-a dialin.bluedynamics.eu/gateway=docs
```

Apply the manifest, and read the gateway's public key:

```shell
kubectl apply --filename gateway.yaml
kubectl --namespace "$NAMESPACE" get dialingateway "$GATEWAY" --output jsonpath='{.status.publicKey}'
```

The public key must equal the one in the remotes' configurations.
If it differs, the Secret holds another key.
`tunnelAddress` is immutable.
To correct it, delete the gateway and create it again.

(migrate-from-wireguard-map-the-peers)=
## Map each peer to a site

Create one `DialinSite` for each remote, or for each group of remotes that serve the same ports.
Each `[Peer]` becomes an entry in `spec.peers`.
The `PublicKey` is the peer's `publicKey`, and the `AllowedIPs` address is its `address`.
The services of the remote become `spec.ports`.
The `port` is what callers use, and the `targetPort` is the port on the remote.

```yaml
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinSite
metadata:
  name: branch
  namespace: docs
spec:
  gatewayRef:
    name: main
  peers:
    - publicKey: 3sZ8eVQn0Qx1m5d0b8Jb0m2yq0J9dU7m0m3mXk2Kq1A=
      address: 10.33.0.2
  ports:
    - name: http
      port: 80
      targetPort: 8080
```

The site's Service takes the site's name, here `branch`.
Callers in the namespace reach the remote at `branch:80`.
Apply the manifest:

```shell
kubectl apply --filename site.yaml
```

The site stays without a ready peer until its remote dials the gateway.
See {doc}`change-a-site` to change a site later.

(migrate-from-wireguard-cut-over)=
## Cut over the remotes

Run the old server and the gateway side by side.
Move the remotes one at a time.
Both use the same key.
A remote needs only another `Endpoint`.

1. Read the gateway's endpoints:

   ```shell
   kubectl --namespace "$NAMESPACE" get dialingateway "$GATEWAY" --output jsonpath='{.status.endpoints}'
   ```

2. Change the `Endpoint` of the server's `[Peer]` in the remote's configuration to one `address` from the list.
   Leave the `PublicKey` and `AllowedIPs` as they are.
3. Restart the remote's WireGuard interface.
4. Check the state of the site's peer:

   ```shell
   kubectl --namespace "$NAMESPACE" get dialinsite branch --output jsonpath='{.status.peers}'
   ```

   The `state` of the peer is `Connected`.
5. Call the site's Service from a pod, and check that the call succeeds.

Do not move the next remote before this one works.
Give each remote in a site with more than one peer an address from another zone, as {doc}`spread-peers-over-zones` shows.

Keep the old server running until every remote works through the gateway.
Then stop it.

(migrate-from-wireguard-go-back)=
## Go back

While the old server runs, going back is a change of one line.
Set the remote's `Endpoint` to the old server again, and restart its interface.
Both servers hold the same key.
Nothing else changes.

Do not run the old server and the gateway on the same tunnel addresses for the same remote at the same time.
A remote dials one `Endpoint` at a time.
After you stop the old server, going back means starting it again.
