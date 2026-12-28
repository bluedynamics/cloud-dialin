# Carry-over from plan 4c

This file is draft input for a later plan and is no plan itself.
Sources: the list "Not in this plan" of [plan 4c](2026-12-23-p4c-e2e.md#not-in-this-plan) and the [plan 4c results](../milestones/2026-12-m4c-e2e.md).
More sources: the reviews of the plan's tasks, its final review, and the [carry-over for plan 4c](p4b-carryover-for-plan-4c.md).
Where an item is listed elsewhere in full, this file names it and points back.
File and symbol names refer to the head of branch `test/p4c-e2e`.
Plan 4c changed no file under `internal/`, `cmd/` or `api/`.
In the chart it changed the controller's memory limit and request.
Every statement about the operator therefore describes v0.1.0 with the fixes of pull requests 6 to 11.

## Findings of plan 4c

Each finding is a behaviour that a run showed.
Plan 4c changed none of them, except the memory limit of finding 4.
The numbers and timelines are in the [results](../milestones/2026-12-m4c-e2e.md#findings).

1. **On Cilium, a rollout of the gateway pods loses calls to a site with two servers.**
   The DaemonSet waits for a new pod's readiness and then deletes the next pod.
   The new pod's endpoint for a site turns ready up to about 2 s after the pod.
   When the DaemonSet takes a site's two servers one right after the other, the site can be without a ready endpoint.
   On Cilium, three of four rollouts lost 5 to 19 calls to acme at that moment.
   On kindnet, three runs showed acme without a ready endpoint for 1 s to 2 s, and no run lost a call to acme.
   What covers the gap on kindnet is not established.
   The spec's "Rollouts and outages" says that callers of sites with peers on other servers see no failed calls.
   It also says that a new pod writes its slices and only then reports Ready.
   The rollout logs show the slice written with an endpoint that is not ready at that moment.
   `TestRolloutLosesNoCall` and `TestRolloutWaitsForADownNode` assert no failed call and fail on Cilium.
   To decide: how to close the time between a new pod's Ready and the readiness of its endpoints.
   To decide: what the spec says and what the two tests assert until then.
2. **On Cilium, one call failed right after the calls had settled on the last host.**
   `TestCrosswiseHostsSurviveAZoneAndAHost` lost one call in one of two runs on Cilium, right after its settle step had passed.
   The call most likely reached a pod that had withdrawn from the site while the caller's node still listed it as a backend.
   The logs do not prove it.
   To decide between two readings.
   By the first, this is a lost call where the test asserts none.
   By the second, the settle step is too weak for a site with two backends left.
3. **A returning node lets the DaemonSet take a second gateway server.**
   A rollout that waits for a down node replaces no healthy pod while the node is down.
   When the node returns, the DaemonSet on kindnet deletes the next node's pod while the returned node has no ready pod yet.
   Two of four gateway servers were then without a ready pod for 6 s to 16 s, in five of five runs on kindnet.
   The two runs on Cilium did not show it.
   Fact K28 of the plan does not say this.
   `TestRolloutWaitsForADownNode` asserts on site acme, which has no peer on the down node, and logs the number.
   To assess: whether a site with one peer on the returning node and one on the node that the DaemonSet takes next loses calls.
   To decide then: whether the operator guards against it, and whether the test asserts it.
4. **The controller's memory at the capacity target reached half the limit of 128Mi.**
   Its peak was between 55,517,184 and 68,337,664 bytes in five runs, and one run was above 64 MiB.
   Plan 4c raised the limit to 192Mi and the request to 96Mi, by the rule of its Task 9.
   The peak differs by up to 12.2 MiB from run to run, and the logs do not show why.
   The measurement connects no remote.
   See [open points](#open-points-of-plan-4c).
5. **`dialin_peer_endpoint_changes_total` does not count a move to another pod.**
   The counter counts per pod, and a pod's first endpoint of a peer is no change.
   After a move by interface restart it read 0, while the remote changed its endpoint once.
   A dashboard or an alert on this counter does not see such a move.
   `dialin_peer_released_total` rose by 1 in the same runs.
6. **The recovery after packet loss varies widely.**
   After the path healed, acme answered through remote A after 3.2 s to 77.1 s in the five runs on record.
   The bound is 240 s.
   The cause of the spread is not established.

## Open points of plan 4c

The maintainer decides these.
The [results](../milestones/2026-12-m4c-e2e.md#open-points-for-the-maintainer) list them with their numbers.

- **The rollout on Cilium** (finding 1).
  `make test-e2e` does not pass on Cilium while a rollout loses calls there.
  The weekly e2e job runs it on kindnet and on Cilium.
- **The lost call of the crosswise test on Cilium** (finding 2).
- **A second gateway server without a ready pod** when a node returns (finding 3): assess, then decide.
- **The controller's memory limit.**
  Plan 4c raised it from 128Mi to 192Mi, and the request from 64Mi to 96Mi.
  The maintainer confirms or changes the two numbers.
  The chart sets no Go memory limit, which is another way to bound the working set.
- **The candidate fixes of risk 6.**
  The plan delivers the data and decides nothing.
- **The reading of "one endpoint change"** in the spec's expectation for a move by interface restart (finding 5).
- **`TestChangingOneSiteKeepsAnother` on kindnet** needed 118.7 s of its 150 s in the gate's run, for a site that was created again.
  The other runs on record needed 16.4 s to 18.1 s.

## Not in plan 4c

The plan left these out by its own list.

- **A test of a plain WireGuard server with the gateway's key that pulls a moved remote back.**
  Plan 4b's runs measured it: the endpoint flapped every few seconds for 45 s.
- **A test of a re-added peer after a restart takeover,** which can be gone for up to about 3 minutes.
- **What the initiation gate does not close** (risk 6 of the spec).
  A rekey of the old pod can fall into the 12 s after a remote moved away.
  A handshake can follow right after a pause of the old pod's process.
  No run of plan 4c aimed at these two cases.

## Not tested by plan 4c

- **A longer gap between the stop and the start of one interface** of a two-interface host.
  `TestTwoInterfacesSurviveAZone` runs `wg-quick down wg1` and `wg-quick up wg1` back to back.
  A gap longer than the probe's withdraw time of about 10 s was not tested.
- **The crosswise layout with one gateway server in each zone.**
  The how-to describes it from a reading of the proxy code: `Proxy.pick` in `internal/proxy/proxy.go` takes a site's usable peers in turn.
  One server then holds two peers of one site.
  The e2e test runs the variant with two servers in each zone only.
- **The controller's memory with live tunnels.**
  The measurement connects no remote.
  It lacks the EndpointSlices and the status writes of live tunnels.
- **The controller's memory on Cilium.**
  `make test-controller-memory` ran on kindnet only.
- **A site whose peers are on the returning node and on the node that the DaemonSet takes next** (finding 3).

## Deferred review findings of plan 4c

Each item names its source (a task's review or the final review), the file and the symbol.
None changes what a test asserts unless it says so.

### The harness (Tasks 1 to 5)

1. **The peer checks match a peer by its address** (Task 1).
   `e2e/restart/status.go`, `healthyChecks` and `outageChecks`: they use `peerState` and no longer compare the public key.
   An address is unique within a site.
2. **The pause time is taken after `docker pause`** (Task 1).
   `e2e/restart/dataplane_test.go`, `pauseNodes`: the bounds start one CLI round trip late.
3. **`siteExec` lives in a test file** (Task 1).
   `e2e/restart/dataplane_test.go`.
   The non-test build of the package fails, as it does on `main`.
4. **An empty `statusCheck.site` reads site acme,** also for a check of the gateway only (Task 1).
   `e2e/restart/status.go`, `waitStatus`.
5. **Two `nolint:unparam` comments** (Tasks 2 and 7).
   `e2e/restart/status.go`, `gatewayCondition`, and `e2e/restart/cluster.go`, `peerCounter`: every caller passes the same value.
6. **`pin-dns.sh` assumes one control-plane node** (Task 2).
   `e2e/setup/pin-dns.sh` compares the nodes of the DNS pods with one node name.
   Both kind configurations have one control-plane node.
7. **`pin-dns.sh` ends without its own message** when a `kubectl` inside `$(...)` fails (Task 2).
8. **The site is logged while the nodes are paused** (Tasks 2 and 5).
   `e2e/restart/calls.go`, `awaitFailover`, calls `logSite` before the caller unpauses.
   It reads the API server and the caller's node only, and it must capture the state during the fault.
9. **`podReady` reports false for a pod without a Ready condition** (Task 3).
   `e2e/restart/rollout_test.go`.
10. **The replacement of the down node's pod is shown indirectly** (Task 3).
    `e2e/restart/rollout_test.go`, `TestRolloutWaitsForADownNode`: the argument check on all four live pods proves it.
11. **`startHost` repeats the steps of `startRemote`** (Task 4).
    `e2e/restart/hosts.go` and `e2e/restart/fixtures.go`: run, wait for `/tmp/ready`, inspect.
12. **`entrypoint.sh` reads `Address` after `wg-quick up`** (Task 4).
    `e2e/remote/entrypoint.sh`: a file without an `Address` line fails inside `wg-quick` first.
13. **The waits for several slices run one after another** (Task 5).
    `e2e/restart/calls.go`, `awaitFailover`: the logged time of a slice that went earlier is an upper bound.
    A slice that was gone before its wait began prints `(none seen)`.
14. **A new `require.Len` runs while a node is paused** (final review).
    `e2e/restart/rollout_test.go`, `TestRolloutWaitsForADownNode`: the check of the live pods before the setting change fails without the diagnostics of `failPaused`.
    The cleanup still unpauses the node.
15. **The leader wait accepts any holder that differs from the one read before the restart** (final review).
    `e2e/restart/controller.go`, `restartController`: a stale value read before the restart could end the wait early.
    No test order reaches it today.

### The measurements (Tasks 7 to 9)

16. **`peerCounter` does not notice a container restart in place,** which resets a pod's counters (Task 7).
    `e2e/restart/cluster.go`.
    A restart shows in the holders of the measure line.
17. **A branch on `t.Context().Done()` that never runs** (Task 7).
    `e2e/restart/stickiness_test.go`, `traceMove`.
18. **The released counter is polled once per second** (Task 8).
    `e2e/restart/stickiness_test.go`, `TestPacketLossLetsGoAndRecovers`: `loss` has a resolution of about 1 s plus the scrape.
19. **`heal` does not retry a failed delete of its rules** (Task 8).
    `e2e/restart/hosts.go`, `dropBetween`: the container is removed afterwards.
20. **`deleteNamespace` is a second delete-and-wait routine** beside `recreateNamespace` (Task 9).
    `e2e/restart/memory_test.go`: it differs in context, timeout and what it logs.

### The how-to (Task 6)

21. **The one-host section explains what its lines do.**
    `docs/sources/how-to/spread-peers-over-zones.md`: the sentences on `Table = off` and on the rule are explanation in a how-to.
    They stay because they keep a reader from removing `Table = off`.
22. **The table of the four interfaces does not name the placeholders** `ADDRESS_IN_ZONE_A` and `ADDRESS_IN_ZONE_B`.
    The text around the table ties them together.

### Later, from the final review

- **A troubleshooting sentence for a stale rule after an unclean stop.**
  `ip rule add` then fails with the same `File exists` text as a missing `Table = off`.
  `docs/sources/how-to/spread-peers-over-zones.md`.
- **One script for the single-interface setup** that `e2e/remote/entrypoint.sh` and `e2e/remote/reconnect.sh` both carry.
- **The helper files of `e2e/restart` as `_test.go` files.**
  The non-test build of the package is then empty instead of broken.

## Later

The rows of the "Later" section of the [carry-over for plan 4b](p4a-carryover-for-plan-4b.md#later) stay open as they are listed there.
One row is done: plan 4c measured the controller's memory at the capacity target.
The deferred review findings of plan 4a in the same file stay open, too.
The decisions on items 56 and 60 of the [carry-over for plan 4c](p4b-carryover-for-plan-4c.md) close those two rows.
