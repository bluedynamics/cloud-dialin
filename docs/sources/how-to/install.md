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

Then upgrade the release:

```shell
helm upgrade cloud-dialin oci://ghcr.io/bluedynamics/charts/cloud-dialin --namespace cloud-dialin-system --version "$NEW_VERSION" --values values.yaml
```

Leave out `--values` when you installed without a values file.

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
