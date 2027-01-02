# Carry-over from plan 4b into plan 4c

Draft input for writing plan 4c, the Chainsaw suite, not a plan itself.
Sources: the [carry-over for plan 4b](p4a-carryover-for-plan-4b.md), the tasks of plan 4b and their reviews, and the [plan 4b results](../milestones/2026-12-m4b-docs.md).
Where an item is listed there in full, this file names it and points back.

Plan 4c is done: see [the plan](2026-12-23-p4c-e2e.md) and [its results](../milestones/2026-12-m4c-e2e.md).
The paragraphs that start with "Plan 4c:" say what became of the rows above them.
What stays open is in the [carry-over from plan 4c](p4c-carryover-for-later.md).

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

Plan 4c: the scenarios are done, in Go instead of Chainsaw, by the maintainer's decision of 2026-12-23.
The zone outage and the rollouts are tests of `make test-zones`, which is part of `make test-e2e`.
On kindnet all of them pass.
On Cilium the two rollouts of the gateway pods lose calls to a site with two servers: see the [findings](../milestones/2026-12-m4c-e2e.md#findings) in the results.
The two stickiness scenarios and the packet loss are measurements of `make test-stickiness`.
The probe binary is dropped: the test process drives the network checks (C72 of the plan).
The decision on the candidate fixes of risk 6 stays open.
The [results](../milestones/2026-12-m4c-e2e.md#data-for-risk-6) hold the data for it.
No test pins the two behaviours that plan 4b's runs measured, and both stay open.

## Findings of the final review that wait

These findings are not documentation; each is a change to the chart, the workflow or the measurement of a limit.

56. **A cert-manager capability check could fail fast.**
    `.Capabilities.APIVersions.Has "cert-manager.io/v1"` in the chart's templates gives a clear error at install time.
    Without cert-manager's CRDs, `helm install` already fails with `no matches for kind "Certificate" in version "cert-manager.io/v1"` (seen on kind in the fix wave); the check would only word it better.

    Plan 4c: dropped by the maintainer's decision of 2026-12-23.
    The chart gets no capability check.
58. **The controller's 128Mi memory limit is unmeasured** while Services and Nodes are cached cluster-wide.
    `charts/cloud-dialin/values.yaml`.

    Plan 4c: measured by `make test-controller-memory` at the capacity target.
    See [the controller's memory](../milestones/2026-12-m4c-e2e.md#the-controllers-memory) in the results.
    One run of five peaked above half the limit of 128Mi.
    Plan 4c raised the limit to 192Mi and the request to 96Mi, by the rule of its Task 9.
    The maintainer confirms the two numbers with the pull request.
60. **The ServiceMonitor's `bearerTokenFile` is deprecated** in the Prometheus Operator; use an authorization secret reference.
    `charts/cloud-dialin/templates/servicemonitor.yaml`.

    Plan 4c: kept as it is by the maintainer's decision of 2026-12-23.
    It changes only if it causes trouble.

## Found while writing the documentation

- **The first apply right after an install gets `connection refused` from the webhook Service.**
  After `helm upgrade --install` and the rollout, the first `DialinGateway` apply failed, although the readiness check includes the webhook's started check (`cmd/controller/main.go`).
  An EndpointSlice propagation lag is the likely cause.
  The tutorial retries; the install guide gives no hint.
- **Four links of the API reference land at the top of the Kubernetes API reference.**
  The anchors `duration-v1-meta`, `networkpolicypeer-v1-networking`, `protocol-v1-core` and `servicetype-v1-core` do not exist on that page (see "The gates" in the [plan 4b results](../milestones/2026-12-m4b-docs.md#the-gates)).
  The link check skips them.
  Rewrite the four anchors in `make docs-api` after the generation, or have crd-ref-docs let a known type override its Kubernetes link.

Plan 4c: both were fixed on `main` before the plan started, by pull requests 10 and 11.
The commit `docs: say that the webhook can refuse calls right after the install` gives the install guide the hint.
The commit `fix: link the four Kubernetes types of the API reference to real anchors` rewrites the four anchors in `make docs-api`.

## Later

The rows of the "Later" section of the [carry-over for plan 4b](p4a-carryover-for-plan-4b.md#later) stay open as they are listed there: the items from plan 2, the items from plan 3's deferred findings, and the two calls of plan 4a (a zone label on the pods' series, and the controller's memory at the capacity target).
The deferred review findings of plan 4a in the same file stay open except where the final whole-branch review of plan 4b ticks them off.
Plan 4b changed no file under `internal/`, so no row of these lists changed.

Plan 4c: the controller's memory at the capacity target is measured, as item 58 above says.
Plan 4c changed no file under `internal/`, `cmd/` or `api/`.
In the chart it changed the controller's memory limit and request.
Every other row of these lists stays open.
The [carry-over from plan 4c](p4c-carryover-for-later.md#later) points to them.
