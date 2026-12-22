---
myst:
  html_meta:
    "description": "Build a gateway on a local kind cluster, connect a remote site through a WireGuard tunnel, and call the site from a pod."
    "property=og:description": "Build a gateway on a local kind cluster, connect a remote site through a WireGuard tunnel, and call the site from a pod."
    "property=og:title": "Connect a remote site"
    "keywords": "cloud-dialin, tutorial, kind, WireGuard, DialinGateway, DialinSite"
---

# Connect a remote site

In this tutorial you connect a remote site to a Kubernetes cluster and call it from a pod.
The cluster runs on your machine in kind.
The remote site is a Docker container that dials in to the cluster through a WireGuard tunnel.
You build every part yourself, and each step shows what you should see.

(connect-a-site-what-you-need)=
## What you need

You need these tools on a Linux host:

- Docker 29.10.0
- kind 0.32.0
- kubectl 1.36
- Helm 4.3.2

These are the versions the maintainer tested with.
Later versions should work too.

The tunnel needs WireGuard in the kernel of your Docker host.
Check that first:

```shell
docker run --rm --cap-add NET_ADMIN alpine:3.23 ip link add wg-check type wireguard
```

The command prints nothing when WireGuard is available.
The error `Operation not supported` means that your kernel has no WireGuard.
In that case you cannot follow this tutorial on this host.

Run every block of this page in order, in one bash session.
Do not skip a block, because later blocks use the names and variables of earlier ones.

(connect-a-site-create-the-cluster)=
## Create the cluster

Create a kind cluster with a control-plane node and a worker node.
The worker node carries the label `dialin.bluedynamics.eu/gateway: tutorial`.
The gateway will run on the nodes that have this label.
A gateway node should also have a zone label, which kind does not set.
Without it, the gateway works but reports `Degraded` with the reason `ZoneLabelMissing`.
The worker node gets the zone `zone-a`.
Then the gateway starts in a clean state.

```shell
kind create cluster --name dialin-tutorial --config - <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
  - role: worker
    kubeadmConfigPatches:
      - |
        kind: JoinConfiguration
        nodeRegistration:
          kubeletExtraArgs:
            node-labels: "dialin.bluedynamics.eu/gateway=tutorial,topology.kubernetes.io/zone=zone-a"
EOF
```

Check the nodes:

```shell
kubectl get nodes --show-labels
```

Notice that the node `dialin-tutorial-worker` has the labels `dialin.bluedynamics.eu/gateway=tutorial` and `topology.kubernetes.io/zone=zone-a`.

A gateway node also needs a public address, which is the address remotes dial.
The nodes of kind have no external address.
Annotate the worker node with its internal address:

```shell
NODE_ADDRESS=$(kubectl get node dialin-tutorial-worker -o jsonpath='{.status.addresses[?(@.type=="InternalIP")].address}')
kubectl annotate node dialin-tutorial-worker dialin.bluedynamics.eu/public-address="$NODE_ADDRESS"
```

The command prints `node/dialin-tutorial-worker annotated`.
{ref}`fixed-gateway-addresses-node-address` explains how the controller reads this annotation.

(connect-a-site-install)=
## Install cloud-dialin

Install cert-manager first.
The controller needs it for the certificate of its webhook.
See {ref}`install-cert-manager` for the details.

```shell
kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.21.1/cert-manager.yaml
kubectl -n cert-manager wait --for=condition=Available --timeout=300s deployment/cert-manager deployment/cert-manager-cainjector deployment/cert-manager-webhook
```

Then install the chart.
See {ref}`install-chart` for the details.

```shell
helm install cloud-dialin oci://ghcr.io/bluedynamics/charts/cloud-dialin --namespace cloud-dialin-system --create-namespace
```

Check the rollout:

```shell
kubectl -n cloud-dialin-system rollout status deployment/cloud-dialin-controller
kubectl -n cloud-dialin-system get pods -o wide
```

Notice that two controller pods are `Running`.
Both run on the node `dialin-tutorial-worker`.

(connect-a-site-create-the-gateway)=
## Create the gateway

Create the namespace `tutorial`.
The gateway and the site both live in it.

```shell
kubectl create namespace tutorial
```

Create the gateway.
Its `nodeSelector` matches the label of the worker node.
The tunnel address `10.33.0.1/24` is the gateway's own address inside the tunnels.
The Service is a NodePort Service on port 31820.
The remote reaches the gateway through the node on that port.

```shell
cat > gateway.yaml <<'EOF'
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinGateway
metadata:
  name: tutorial
  namespace: tutorial
spec:
  nodeSelector:
    dialin.bluedynamics.eu/gateway: tutorial
  tunnelAddress: 10.33.0.1/24
  service:
    type: NodePort
    nodePort: 31820
EOF
```

Apply the file.
Right after the install, the controller's webhook can take a few seconds to answer.
The loop repeats the command until it works:

```shell
for i in $(seq 1 12); do kubectl apply -f gateway.yaml && break; sleep 5; done
```

Wait until the gateway is ready:

```shell
kubectl -n tutorial wait --for=condition=Ready --timeout=300s dialingateway/tutorial
kubectl -n tutorial get dialingateway tutorial
```

Notice that `Ready` is `True`.
The controller has generated a private key for the gateway and started a gateway pod on the worker node.

Read the gateway's public key into a variable, and print the endpoints:

```shell
GATEWAY_PUBLIC_KEY=$(kubectl -n tutorial get dialingateway tutorial -o jsonpath='{.status.publicKey}')
echo "$GATEWAY_PUBLIC_KEY"
kubectl -n tutorial get dialingateway tutorial -o jsonpath='{.status.endpoints}'
```

The key is a 44-character string.
The endpoints list the node that serves the gateway, with its address.

(connect-a-site-start-the-remote)=
## Start the remote

The remote is an Alpine container on the Docker network `kind`.
It has the capability `NET_ADMIN` to create a WireGuard interface.
It sleeps until you give it work.

```shell
docker run -d --name tutorial-remote --network kind --cap-add NET_ADMIN alpine:3.23 sleep infinity
```

Install the WireGuard tools and generate the remote's key pair:

```shell
docker exec tutorial-remote apk add --no-cache wireguard-tools
docker exec tutorial-remote sh -c 'umask 077; mkdir -p /etc/wireguard; wg genkey > /etc/wireguard/private.key; wg pubkey < /etc/wireguard/private.key > /etc/wireguard/public.key'
```

Read the remote's public key into a variable:

```shell
REMOTE_PUBLIC_KEY=$(docker exec tutorial-remote cat /etc/wireguard/public.key)
echo "$REMOTE_PUBLIC_KEY"
```

Notice that you see a 44-character key.
The private key never leaves the container.

(connect-a-site-create-the-site)=
## Create the site

Create the site `remote` in the gateway `tutorial`.
It has one peer, the remote, which you identify by its public key.
The peer's address is the one the remote will hold inside the tunnel.
The port `http` forwards port 80 of the site's Service to port 8080 on the remote.

The field `allowedFrom` lists who may call the site.
Here every pod in the namespace `tutorial` may.

```shell
kubectl apply -f - <<EOF
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinSite
metadata:
  name: remote
  namespace: tutorial
spec:
  gatewayRef:
    name: tutorial
  peers:
    - publicKey: $REMOTE_PUBLIC_KEY
      address: 10.33.0.5
  ports:
    - name: http
      port: 80
      targetPort: 8080
  allowedFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: tutorial
EOF
```

Check the site:

```shell
kubectl -n tutorial get dialinsite remote
```

Notice that `READY PEERS` is `0` and `READY` is `False`.
No peer has dialed in yet.

(connect-a-site-bring-up-the-tunnel)=
## Bring up the tunnel

Write the WireGuard configuration of the remote.
The remote dials the gateway at the node `dialin-tutorial-worker`, port 31820.
It sends only traffic for the gateway's tunnel address through the tunnel.
The keepalive keeps an idle tunnel open.

```shell
docker exec -i tutorial-remote sh -c 'umask 077; cat > /etc/wireguard/wg0.conf' <<EOF
[Interface]
PrivateKey = $(docker exec tutorial-remote cat /etc/wireguard/private.key)
Address = 10.33.0.5/32

[Peer]
PublicKey = $GATEWAY_PUBLIC_KEY
Endpoint = dialin-tutorial-worker:31820
AllowedIPs = 10.33.0.1/32
PersistentKeepalive = 25
EOF
```

Bring up the tunnel:

```shell
docker exec tutorial-remote wg-quick up wg0
```

The output lists the commands that create the interface `wg0` and give it the address `10.33.0.5/32`.

(connect-a-site-serve-a-page)=
## Serve a page from the remote

Create a one-line page and serve it with the BusyBox web server.
Alpine ships the server in the package `busybox-extras`.
The server listens on the remote's tunnel address, port 8080.

```shell
docker exec tutorial-remote apk add --no-cache busybox-extras
docker exec tutorial-remote sh -c 'mkdir -p /www && echo "Hello from the remote site" > /www/index.html'
docker exec -d tutorial-remote httpd -f -p 10.33.0.5:8080 -h /www
```

The last two commands print nothing.
The server now runs in the background of the container.

(connect-a-site-watch-it-become-ready)=
## Watch the site become ready

The gateway pod and the remote now complete a WireGuard handshake.
Wait for the site to report `Ready`.
The meaning of every condition is in {ref}`conditions-site`.

```shell
kubectl -n tutorial wait --for=condition=Ready --timeout=120s dialinsite/remote
kubectl -n tutorial get dialinsite remote
```

Notice that `Ready` is now `True`.
The reason is `AllPortsReachable`, see {ref}`conditions-ready`.

(connect-a-site-call-the-site)=
## Call the site from a pod

The controller has created a Service named `remote` in the namespace `tutorial`.
Run a short-lived pod that calls it:

```shell
kubectl -n tutorial run curl --rm -i --restart=Never --image=curlimages/curl:8.11.1 -- curl -s http://remote
```

Notice that `kubectl` prints two lines about the session first.
Then you see the page of the remote site:

```text
Hello from the remote site
```

The call went from the pod to the gateway pod, through the WireGuard tunnel, and to the web server in the container.
The remote opened no port.

(connect-a-site-notice-the-isolation)=
## Notice the isolation

Now look from the other side.
From the remote, try to reach the gateway's tunnel address:

```shell
docker exec tutorial-remote wget -T 3 -O- http://10.33.0.1/
```

The call fails:

```text
Connecting to 10.33.0.1 (10.33.0.1:80)
wget: can't connect to remote host (10.33.0.1): Connection refused
```

The remote reaches nothing in your cluster.
The gateway pod accepts calls from the cluster and sends them into the tunnel, but it answers nothing that comes from the tunnel.
{doc}`/explanation/gateway-data-plane` explains why.

(connect-a-site-clean-up)=
## Clean up

Delete the cluster, the container, and the gateway file:

```shell
kind delete cluster --name dialin-tutorial
docker rm -f tutorial-remote
rm gateway.yaml
```

The gateway, the site, and their keys disappear with the cluster.
