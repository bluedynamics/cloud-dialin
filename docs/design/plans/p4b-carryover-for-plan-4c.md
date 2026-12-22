# Carry-over from plan 4b into plan 4c

Draft input for writing plan 4c, the Chainsaw suite, not a plan itself.
Sources: the [carry-over for plan 4b](p4a-carryover-for-plan-4b.md), the tasks of plan 4b and their reviews, and the [plan 4b results](../milestones/2026-12-m4b-docs.md).
Where an item is listed there in full, this file names it and points back.

## Plan 4c: the Chainsaw suite

The suite's scope is unchanged: the section "Plan 4c: the Chainsaw suite" of the [carry-over for plan 4b](p4a-carryover-for-plan-4b.md#plan-4c-the-chainsaw-suite) lists what plan 4a's Go tests do not cover.

- Stopping both nodes of a zone: zone-redundant sites keep working, the others are flagged.
- A rollout of the gateway DaemonSet with no failed call for sites with peers on several servers.
- The two stickiness scenarios, which measure instead of asserting a target.
- 45 s of packet loss between a peer and its server, recording how long the tunnel needs after the path heals.
- The small probe binary that drives the network checks, so that Chainsaw handles only Kubernetes state.

What the initiation gate does not close, and the decision on the candidate fixes of risk 6, stay as that section states them.
Plan 4b's runs measured two related behaviours the suite can pin:

- A plain WireGuard server with the gateway's key pulls a moved remote back, with the endpoint flapping every few seconds for 45 s; removing the peer from the old server first prevents it.
- A re-added peer after a restart takeover can be gone for up to about 3 minutes.

## Findings of the final review that wait

These findings are not documentation; each is a change to the chart, the workflow or the measurement of a limit.

55. **A release tag that is not semver passes the image push and fails at `helm package`.**
    `how-to/develop.md` documents the behaviour and says to delete the images of a bad tag.
    Validate the tag in the first job of `.github/workflows/release.yml`.
56. **A cert-manager capability check could fail fast.**
    `.Capabilities.APIVersions.Has "cert-manager.io/v1"` in the chart's templates gives a clear error at install time.
    Without cert-manager's CRDs, `helm install` already fails with `no matches for kind "Certificate" in version "cert-manager.io/v1"` (seen on kind in the fix wave); the check would only word it better.
58. **The controller's 128Mi memory limit is unmeasured** while Services and Nodes are cached cluster-wide.
    `charts/cloud-dialin/values.yaml`.
60. **The ServiceMonitor's `bearerTokenFile` is deprecated** in the Prometheus Operator; use an authorization secret reference.
    `charts/cloud-dialin/templates/servicemonitor.yaml`.
61. **No alert covers the controller itself being down**: an `absent()` rule on the controller's own series.
    `charts/cloud-dialin/templates/prometheusrule.yaml`.

## Found while writing the documentation

- **The first apply right after an install gets `connection refused` from the webhook Service.**
  After `helm upgrade --install` and the rollout, the first `DialinGateway` apply failed, although the readiness check includes the webhook's started check (`cmd/controller/main.go`).
  An EndpointSlice propagation lag is the likely cause.
  The tutorial retries; the install guide gives no hint.
- **The dashboards' stat panels "Ready" and "Peers connected" show 0 in green**, because they have no thresholds.
  That misleads for an offline site.
- **The metrics of the controller exist only on the leader.**
  A scrape of the `ServiceMonitor` sees one pod's series; the page says so, and an alert on `absent()` (finding 61) must take it into account.
- **"Delete the gateway and create it again" loses a generated key** (candidate for the maintainer).
  The CEL immutability messages of `tunnelAddress` and `service.type` and the API descriptions give that advice.
  A gateway created again generates a new key at once, unless its `<gateway>-key` is restored before the create, as `how-to/back-up-the-gateway-key.md#back-up-the-gateway-key-restore-recreated` shows.
  The messages could name that order or link the guide.
- **A ready slice can point at a dead pod for good.**
  A pod that died before its member Lease named its identity, on a failed node that the gateway's `nodeSelector` still selects, leaves its slices: no delete for a dead holder selects them, no new start on the node deletes them, and the controller's sweep counts the node as a gateway node.
  The slice stays ready and points at a dead IP until a pod starts on the node or the node leaves the gateway.
  `explanation/finding-a-gateway-pod.md` states the gap; a test can pin it, and a fix could sweep nodes that are not `Ready`.
- **Four links of the API reference land at the top of the Kubernetes API reference.**
  The anchors `duration-v1-meta`, `networkpolicypeer-v1-networking`, `protocol-v1-core` and `servicetype-v1-core` do not exist on that page (see "The gates" in the [plan 4b results](../milestones/2026-12-m4b-docs.md#the-gates)).
  The link check skips them.
  Rewrite the four anchors in `make docs-api` after the generation, or have crd-ref-docs let a known type override its Kubernetes link.

## Later

The rows of the "Later" section of the [carry-over for plan 4b](p4a-carryover-for-plan-4b.md#later) stay open as they are listed there: the items from plan 2, the items from plan 3's deferred findings, and the two calls of plan 4a (a zone label on the pods' series, and the controller's memory at the capacity target).
The deferred review findings of plan 4a in the same file stay open except where the final whole-branch review of plan 4b ticks them off.
Plan 4b changed no file under `internal/`, so no row of these lists changed.
