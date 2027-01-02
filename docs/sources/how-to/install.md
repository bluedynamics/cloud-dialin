---
myst:
  html_meta:
    "description": "Install, upgrade, and uninstall cloud-dialin with its Helm chart."
    "property=og:description": "Install, upgrade, and uninstall cloud-dialin with its Helm chart."
    "property=og:title": "Install and upgrade cloud-dialin"
    "keywords": "cloud-dialin, Helm, install, upgrade, cert-manager"
---

# Install and upgrade cloud-dialin

This guide shows you how to install cloud-dialin with Helm, upgrade it, and remove it.

(install-before-you-start)=
## Before you start

You need a cluster that runs Kubernetes 1.31 or later, and Helm.
Install cloud-dialin once per cluster.
The custom resource definitions are cluster-wide, and two controllers would reconcile the same gateways.

You must install cert-manager first.
The controller's webhook needs a serving certificate, and cert-manager issues it.
The chart does not install cert-manager, because a bundled copy would clash with clusters that already run one.
The chart creates a cert-manager `Certificate`, and an `Issuer` when you name no issuer of your own.
Without cert-manager's custom resource definitions, `helm install` fails with `no matches for kind "Certificate" in version "cert-manager.io/v1"`.
When cert-manager runs but issues no certificate, the controller pods stay in `ContainerCreating` and wait for the certificate Secret.
An issuer in `certManager.issuerRef` that does not exist has this effect.

(install-cert-manager)=
## Install cert-manager

Follow the [cert-manager installation documentation](https://cert-manager.io/docs/installation/) for your cluster.
As one example, this command installs the release that the maintainer tested with:

```shell
kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.21.1/cert-manager.yaml
kubectl -n cert-manager wait --for=condition=Available --timeout=300s deployment/cert-manager deployment/cert-manager-cainjector deployment/cert-manager-webhook
```

(install-chart)=
## Install the chart

Install the chart into its own namespace:

```shell
helm install cloud-dialin oci://ghcr.io/bluedynamics/charts/cloud-dialin --namespace cloud-dialin-system --create-namespace
```

Without `--version`, Helm installs the highest final version.
Pass `--version` to pin one, for example `--version 0.1.0`.
See {ref}`releases-pre-releases` for pre-releases.

Check the rollout:

```shell
kubectl -n cloud-dialin-system rollout status deployment/cloud-dialin-controller
kubectl -n cloud-dialin-system get pods -o wide
kubectl -n cloud-dialin-system get pdb
```

Two controller pods run.
On a cluster with two or more nodes that accept them, they run on different nodes.
The budget `cloud-dialin-controller` allows one disruption.
One pod is active.
It holds the leader election Lease:

```shell
kubectl -n cloud-dialin-system get lease dialin.bluedynamics.eu -o jsonpath='{.spec.holderIdentity}'
```

Right after the rollout, a create or a change of a gateway or a site can fail for a few seconds.
The error names the webhook and ends with `connection refused`:

```text
failed calling webhook "vdialingateway-v1alpha1.kb.io": failed to call webhook: Post "https://cloud-dialin-webhook.cloud-dialin-system.svc:443/validate-dialin-bluedynamics-eu-v1alpha1-dialingateway?timeout=10s": dial tcp 10.96.153.160:443: connect: connection refused
```

The pods are ready before the nodes route the webhook Service to them.
Repeat the command after a few seconds.

(install-values)=
## Choose values

The defaults work for a first install.
Put the keys you change into a values file:

```yaml
replicaCount: 2
spreadOverZones: true
certManager:
  issuerRef:
    name: internal-ca
    kind: ClusterIssuer
metrics:
  enabled: true
  readerSubjects:
    - kind: ServiceAccount
      name: prometheus
      namespace: monitoring
```

- `replicaCount` sets the controller replicas.
- `spreadOverZones` adds a preference to spread the replicas over zones.
- `certManager.issuerRef` names an existing issuer for the webhook certificate.
  Without it, the chart creates a self-signed issuer.
- `metrics` serves the controller's metrics and binds readers to them.

Pass the file with `--values`:

```shell
helm install cloud-dialin oci://ghcr.io/bluedynamics/charts/cloud-dialin --namespace cloud-dialin-system --create-namespace --values values.yaml
```

The page {doc}`/reference/chart-values` lists every key.

(install-upgrade)=
## Upgrade

Before you upgrade from version 0.1.0, check the gateway pods as {ref}`install-upgrade-from-0-1-0` shows.

Helm installs the custom resource definitions in `crds/` with the first install only.
It never upgrades them.
Apply them yourself before every `helm upgrade`.
{doc}`/reference/releases` describes the versions and their charts.

Set the version you upgrade to.
The value `0.1.0` is a placeholder: replace it with the new version.

```shell
NEW_VERSION=0.1.0
```

Unpack the chart of that version into a directory of its own:

```shell
helm pull oci://ghcr.io/bluedynamics/charts/cloud-dialin --version "$NEW_VERSION" --untar --untardir "chart-$NEW_VERSION"
```

Helm does not unpack a chart over one that an earlier upgrade left in the same place.
The directory name with the version keeps the upgrades apart.

Apply the definitions with server-side apply:

```shell
kubectl apply --server-side --force-conflicts -f "chart-$NEW_VERSION/cloud-dialin/crds/"
```

The flag `--force-conflicts` takes over the fields that Helm's own field manager set at the first install.

Keep the controller and the gateway pods on the same version.
Leave `image.controller.tag` and `image.gateway.tag` empty, or set both to the same tag.
An empty tag selects the version of the chart.

```{warning}
Do not set `image.gateway.tag` to 0.1.0 under a later controller.
The later controller removes the selector of each gateway's WireGuard Service.
Pods of version 0.1.0 do not write the slices that the Service then needs.
A node then loses its WireGuard endpoint when its pod is next replaced.
Nothing restores the endpoint until a gateway pod of the later version runs on the node.
```

Then upgrade the release:

```shell
helm upgrade cloud-dialin oci://ghcr.io/bluedynamics/charts/cloud-dialin --namespace cloud-dialin-system --version "$NEW_VERSION" --values values.yaml
```

Leave out `--values` when you installed without a values file.

(install-upgrade-from-0-1-0)=
### Upgrade from 0.1.0

In version 0.1.0, the WireGuard Service of a gateway has a selector.
Later versions remove it.
The controller first puts a label on the Service.
It then removes the selector and replaces the gateway pods.
{ref}`finding-a-gateway-pod-wireguard` explains the change.

```{warning}
You cannot go back to 0.1.0 without an interruption of the tunnels.
The controller of version 0.1.0 would give the Service its selector back while the gateway pods still write their own slices.
```

Before you run `helm upgrade`, check that every gateway pod is ready:

```shell
kubectl get pods --all-namespaces -l app.kubernetes.io/name=cloud-dialin-gateway
```

Each pod must show `1/1` in the column `READY`.
On a cluster with kube-proxy, a pod that is not ready when the selector goes can lose calls at each step of the rollout.

Upgrade the release as {ref}`install-upgrade` shows.
Then wait for the new controller:

```shell
kubectl -n cloud-dialin-system rollout status deployment/cloud-dialin-controller
```

Check each gateway.
Set the namespace and the name of the gateway, for example:

```shell
GATEWAY_NAMESPACE=dialin
GATEWAY=main
```

Check that the Service has no selector:

```shell
kubectl -n "$GATEWAY_NAMESPACE" get service "$GATEWAY-wireguard" -o jsonpath='{.spec.selector}'
```

The command prints nothing for a Service without a selector.
If it still prints a selector after a minute, follow {ref}`install-upgrade-waiting`.

Wait for the new gateway pods:

```shell
kubectl -n "$GATEWAY_NAMESPACE" rollout status "daemonset/$GATEWAY-gateway"
```

List the slices of the Service:

```shell
kubectl -n "$GATEWAY_NAMESPACE" get endpointslices -l "kubernetes.io/service-name=$GATEWAY-wireguard"
```

After the rollout, each gateway node has one slice, named `<gateway>-wireguard.<node>`.
A slice with another name belongs to the control plane.
It goes with the last gateway pod of version 0.1.0.
It stays when a node left the gateway after the selector went and before the node got a new pod.
Delete such a leftover after the rollout, for example the slice `main-wireguard-abcde`:

```shell
kubectl -n "$GATEWAY_NAMESPACE" delete endpointslice main-wireguard-abcde
```

The control plane also leaves an `Endpoints` object with the name of the Service.
The object has no effect, and Kubernetes deletes it with the Service.
You can delete it after the rollout:

```shell
kubectl -n "$GATEWAY_NAMESPACE" delete endpoints "$GATEWAY-wireguard"
```

(install-upgrade-waiting)=
### When the Service keeps its selector

The controller removes the selector in two steps.
It always sets the label `endpointslice.kubernetes.io/skip-mirror` on the Service first.
The control plane copies the label to the `Endpoints` object of the same name.
The controller waits for the copy and looks again every second.
It removes the selector when the object has the label, or when the Service has the label and no such object exists.

While the controller waits, it does not update the gateway's ServiceAccount, Role, RoleBinding, or DaemonSet.
The gateway pods keep their version.
The controller still writes the gateway's status, for example the number of accepted sites.
It does not read the nodes.
The endpoints and the conditions `Ready` and `Degraded` in the status stay as they were.
No condition shows the wait.

Look for it in the log of the controller:

```shell
kubectl -n cloud-dialin-system logs -l app.kubernetes.io/component=controller --tail=-1 | grep 'keeps its selector'
```

The controller logs this message each time it looks:

```text
the WireGuard Service keeps its selector, and the gateway pods their version, until the control plane has copied the Service's label to its Endpoints object
```

The fields `namespace` and `service` of the line name the Service.
A few of these lines during an upgrade are normal.
On Kubernetes 1.33 or later, the log also shows the harmless warning `v1 Endpoints is deprecated in v1.33+`.

If the message goes on for more than a minute, the control plane of your cluster does not copy the label.
Delete the `Endpoints` object by hand:

```shell
kubectl -n "$GATEWAY_NAMESPACE" delete endpoints "$GATEWAY-wireguard"
```

The controller then removes the selector and replaces the gateway pods.

(install-uninstall)=
## Uninstall

Remove the release:

```shell
helm uninstall cloud-dialin --namespace cloud-dialin-system
```

The custom resource definitions stay, and so do the gateways and sites that use them.
Helm never deletes them.

```{warning}
Deleting the custom resource definitions deletes every gateway and site in the cluster and their generated keys.
Back up the keys first.
Restore each key before you create its gateway again, as {ref}`back-up-the-gateway-key-restore-recreated` shows.
```

Delete the definitions only when you remove cloud-dialin for good:

```shell
kubectl delete crd dialingateways.dialin.bluedynamics.eu dialinsites.dialin.bluedynamics.eu
```
