---
myst:
  html_meta:
    "description": "The versioning, the artifacts, and the supported Kubernetes versions of a cloud-dialin release."
    "property=og:description": "The versioning, the artifacts, and the supported Kubernetes versions of a cloud-dialin release."
    "property=og:title": "Releases"
    "keywords": "cloud-dialin, releases, versions, images, Helm chart"
---

# Releases

This page states how cloud-dialin versions its releases and what a release contains.
The [releases page on GitHub](https://github.com/bluedynamics/cloud-dialin/releases) lists every release with its changes.

(releases-versions)=
## Versions

Versions follow Semantic Versioning.
A release tag is `v` and the version, such as `v1.0.0`.
A tag with a pre-release suffix, such as `v1.0.0-rc.1`, makes a pre-release.
A release tag has no build metadata, such as `+build.1`.
The release checks the tag first.
For any other tag, it publishes nothing.

A release runs the full tests first.
The unit tests, the envtest tests, and the end-to-end tests must pass.
The release publishes nothing unless they pass.
The end-to-end tests run on the two tested CNIs: kindnet and Cilium.

(releases-artifacts)=
## Artifacts

A release publishes these artifacts.
The tag of an image is the version without `v`.

| Artifact | Address |
|---|---|
| Controller image | `ghcr.io/bluedynamics/cloud-dialin-controller` |
| Gateway image | `ghcr.io/bluedynamics/cloud-dialin-gateway` |
| Helm chart | `oci://ghcr.io/bluedynamics/charts/cloud-dialin` |
| Binaries | The GitHub release. |

Both images exist for `linux/amd64` and `linux/arm64`.
The tag `latest` moves only with a final release.
A pre-release does not move it.

The chart's `version` and `appVersion` come from the tag.
The default image tag of the chart is its `appVersion`.

The GitHub release carries these files:

- `cloud-dialin_<version>_linux_amd64.tar.gz`
- `cloud-dialin_<version>_linux_arm64.tar.gz`
- `checksums.txt`

Each archive holds the binaries `cloud-dialin-controller` and `cloud-dialin-gateway`, `LICENSE`, and `README.md`.
A pre-release tag becomes a GitHub pre-release.

(releases-pre-releases)=
## Pre-releases

Helm installs the highest final version by default.
It skips pre-releases.
To install one, pass `--devel` or name the version with `--version`.

```shell
helm install cloud-dialin oci://ghcr.io/bluedynamics/charts/cloud-dialin --namespace cloud-dialin-system --create-namespace --version 1.0.0-rc.1
```

The guide {ref}`install-chart` shows the full install.

(releases-kubernetes)=
## Supported Kubernetes versions

cloud-dialin needs Kubernetes 1.31 or later.
The chart sets `kubeVersion: ">=1.31.0-0"`.
