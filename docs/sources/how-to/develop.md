---
myst:
  html_meta:
    "description": "Build, test, deploy, and document cloud-dialin from a clone of the repository, and how a release is made."
    "property=og:description": "Build, test, deploy, and document cloud-dialin from a clone of the repository, and how a release is made."
    "property=og:title": "Develop cloud-dialin"
    "keywords": "cloud-dialin, development, Makefile, tests, kind, release"
---

# Develop cloud-dialin

This guide shows contributors how to build, test, deploy, and document cloud-dialin from a clone of the repository.
It ends with the steps of a release.

The Makefile holds every step.
List its targets with `make help`.
The Makefile pins the tools it needs and downloads them into `bin/` on first use.

(develop-build-and-test)=
## Build and test

Build the two binaries:

```shell
make build
make build-gateway
```

`make build` writes `bin/manager`.
It runs the code generators, `go fmt`, and `go vet` first.
`make build-gateway` writes `bin/gateway`.
It runs `go fmt` and `go vet` first.

Run the unit and envtest tests:

```shell
make test
```

The slow tests wait for WireGuard's own timers.
Run them apart from the others:

```shell
make test-slow
```

Lint the code, the chart, and the workflows:

```shell
make lint
make helm-lint
make helm-unittest
make lint-workflows
```

(develop-generated-files)=
## Generated files

The custom resource definitions, the role of the controller, and the deep-copy code come from the Go types.
Regenerate them after you change a type in `api/`:

```shell
make manifests
make generate
```

`make manifests` also copies the definitions into the chart.
Check that the generated files are current:

```shell
make check-generated
```

(develop-e2e)=
## Run the end-to-end tests

The end-to-end tests run on a kind cluster with Docker.
Only one kind cluster should exist at a time, because more clusters can exhaust the host's file watcher limit.

Create the cluster, run the tests, and delete the cluster:

```shell
make e2e-cluster
make test-e2e
make e2e-cluster-delete
```

`make e2e-cluster` creates the cluster with kind, installs cert-manager, and pins the cluster DNS to the control-plane node.
`make test-e2e` builds the images, loads them into the cluster, installs the chart with `e2e/setup/chart-values.yaml`, and runs the tests.
The tests take a long time.

Set `CNI=cilium` on each of the three commands to use Cilium instead of the default CNI, kindnet.
The name of the cluster is `cloud-dialin-<CNI>`.
To run a part of the tests, use one of `test-restart`, `test-dataplane`, `test-controller`, `test-slices`, or `test-zones`.

On GitHub, the workflow `.github/workflows/e2e.yml` runs `make test-e2e` once for each CNI that it selects.
On a pull request, two labels select the CNIs.
The label `e2e` selects kindnet.
The label `e2e-cilium` selects Cilium.
With both labels, the tests run with both CNIs.
Adding one of the two labels starts a run.
You need triage rights on the repository to add a label.
Without them, ask the maintainer to add it.
Each later commit to a labeled pull request runs the tests again.
Without either label, the end-to-end tests do not run on a pull request.
A commit to `main` runs the tests with kindnet when it changes one of the paths that the workflow lists.
The weekly run uses both CNIs.

`make test-stickiness` measures how a tunnel settles after its remote moves to another gateway server.
It also measures how a tunnel recovers after packet loss between its remote and its gateway server.
It prints its results in lines that start with `measure:`.
`make test-e2e` does not include this measurement.
Run it on demand.

`make test-controller-memory` measures the memory of the controller with 500 sites of 3 peers and 3 ports each.
It prints its results in a line that starts with `measure:`.
It fails when the peak is above half of the controller's memory limit.
`make test-e2e` does not include this measurement.
Run it on demand.

`make test-measure` measures how a rollout of the gateway hands a site over from one gateway server to another.
It also measures the lag of a node's data plane and a rollout during which a down node returns.
It prints its results in lines that start with `measure:`.
Set `E2E_MEASURE_TESTS=<pattern>` on the command line to run the measurements whose test names match the pattern.
Set `E2E_MEASURE_ROUNDS=<n>` to change the number of rounds of each measurement.
Set `E2E_MEASURE_DIR=<absolute directory>` to keep the raw events in that directory.
`make test-e2e` does not include these measurements.
Run them on demand.

(develop-deploy)=
## Deploy to a cluster

`make deploy` installs the chart from the repository into the cluster of your current context:

```shell
make deploy
```

It runs `helm upgrade --install` with the chart's default values.
The default image tag is the chart's `appVersion`.
The target installs the images of that release.
The variable `IMG` does not change the deployed image.

To run images you built, set the chart's `image` values.
Build the images, load them into your kind cluster, and install the chart with their tags:

```shell
make docker-build docker-build-gateway kind helm
bin/kind load docker-image ghcr.io/bluedynamics/cloud-dialin-controller:dev ghcr.io/bluedynamics/cloud-dialin-gateway:dev --name cloud-dialin-kindnet
bin/helm upgrade --install cloud-dialin charts/cloud-dialin --namespace cloud-dialin-system --create-namespace --set image.controller.tag=dev --set image.gateway.tag=dev
```

The two builds tag the images `dev`.
`make kind helm` downloads kind and Helm into `bin/`.
Replace `cloud-dialin-kindnet` with the name of your kind cluster.
Without the load step, the pods cannot pull the `dev` images and stay in `ImagePullBackOff`.
On a cluster outside kind, push the images to a registry that the cluster can pull from.
{ref}`chart-values-controller` lists the values.
Remove the release with `make undeploy`.

(develop-documentation)=
## Build the documentation

The documentation sources are in `docs/sources`.
The build needs Python 3.13 or later.
If `python3` is older, name another interpreter in the variable `PYTHON`, for example `make docs PYTHON=python3.13`.
Build the HTML into `docs/html`:

```shell
make docs
```

Lint the prose with Vale:

```shell
make docs-lint
```

Any output of Vale fails the target.
Check the links with `make docs-linkcheck`.
Regenerate the API reference from the Go types with `make docs-api`.
Do not edit `docs/sources/reference/api.md` by hand.

(develop-release)=
## Make a release

The maintainer makes releases by pushing a tag.
A contributor does not push release tags.

A release tag is `v` and a Semantic Versioning version, such as `v1.2.3`.
Add a pre-release suffix for a pre-release, such as `v1.2.3-rc.1`.
{doc}`/reference/releases` states what a release publishes.

The release workflow first runs the tests on the two tested CNIs: kindnet and Cilium.
It then pushes the two images.
It builds the binaries and packages the chart in jobs that follow the images.

The workflow starts on every tag that begins with `v`.
Its first job checks that the tag is `v` and a Semantic Versioning version without build metadata.
For any other tag, the job fails.
The workflow then builds and publishes nothing.
Delete the wrong tag with `git push --delete origin <tag>`.
Then push a correct tag.

Check a tag before you push it:

```shell
hack/check-release-tag.sh v1.2.3
```

The script prints nothing for a correct tag and names the rule for a wrong one.

Check the release configuration and build the archives without publishing:

```shell
make goreleaser-check
make release-snapshot
```
