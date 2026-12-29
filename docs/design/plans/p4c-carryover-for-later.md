# Carry-over from plan 4c

This file is draft input for a later plan and is no plan itself.
Sources: the list "Not in this plan" of [plan 4c](2026-12-23-p4c-e2e.md#not-in-this-plan) and the [plan 4c results](../milestones/2026-12-m4c-e2e.md).
More sources: the reviews of the plan's tasks, its final review, and the [carry-over for plan 4c](p4b-carryover-for-plan-4c.md).
Where an item is listed elsewhere in full, this file names it and points back.
File and symbol names refer to the head of branch `test/p4c-e2e`.
Plan 4c changed no file under `internal/`, `cmd/` or `api/`.
In the chart it changed the controller's memory limit and request.
Every statement about the operator therefore describes v0.1.0 with the fixes of pull requests 6 to 11.
The [follow-up plan](2026-12-28-p4c-findings.md) for the findings changed tests and records only.
Its results are in the [plan 4c findings](../milestones/2026-12-m4c-findings.md).

## Findings of plan 4c

Each finding is a behaviour that a run showed.
Plan 4c changed none of them, except the memory limit of finding 4.
Each row says what a run showed, what is not established, and what is to decide.
The numbers and the timelines are in the [results](../milestones/2026-12-m4c-e2e.md#findings), under the heading that the row links.
Findings 1 to 4 hold the state after the follow-up plan and after the maintainer's decisions of 2026-12-28.

1. **A rollout of the gateway pods loses calls to a site with two servers.**
   The cause is established, and the remedy is pending the maintainer's decision: see [Finding 1](../milestones/2026-12-m4c-findings.md#finding-1-a-rollout-loses-calls-to-a-site-with-two-servers).
   The DaemonSet takes the next node as soon as the last new pod is Ready, and a gateway pod is Ready before its endpoint for a site is.
   When the two nodes are the site's two servers, the API shows no ready endpoint of the site for a time: up to 1671 ms in the runs on record.
   The gap does not depend on the CNI.
   On Cilium every call fails while the caller's node holds no backend; on kindnet a loop loses one or two calls at the most.
   Of the two candidates of the plan 4c results, the first is the cause, and the second decides how long the loss lasts.
   Nothing remedies it yet.
   `TestRolloutLosesNoCall` and `TestRolloutWaitsForADownNode` keep their assertion and can fail by this cause on both CNIs.
   C95 of the [follow-up plan](2026-12-28-p4c-findings.md) says when such a failure is no new finding.
   To decide: the remedy.
   The candidates are the four of the follow-up plan and a fifth that the returning node's measurement raises:
   - `minReadySeconds` on the DaemonSet;
   - the pod reports Ready only when the endpoints of its sites are written with a probe result;
   - the leaving pod keeps its endpoint serving while it terminates;
   - a slice is written at once when its state changes, instead of at the next round;
   - a rollout that the operator drives itself, with the update strategy `OnDelete`, which takes a server only when each of its sites has another server that serves it.

   The [open points of the findings record](../milestones/2026-12-m4c-findings.md#open-points-for-the-maintainer) say per candidate what a measurement shows and what is only reasoned.
   The record recommends none.
   To decide: what the spec says, and whether the two tests may fail until the remedy exists.
2. **A call failed right after the calls had settled.**
   Solved by the node step of the failover helper: see [Finding 2](../milestones/2026-12-m4c-findings.md#finding-2-a-call-fails-right-after-the-calls-have-settled).
   The cause was a weakness of the test's settle step, on both CNIs: N answered calls in a row do not show that the caller's node has dropped the gone pod.
   The helper now waits until the caller's node holds none of the gone pods, within 3 s of the slice's change (C85).
   For the one original run on Cilium the cause is likely and not established: that run had no recorder.
   To decide: the limit of 3 s, see [open points](#open-points-of-plan-4c).
3. **A returning node lets the DaemonSet take a second gateway server.**
   Measured, and the decision is pending: see [Finding 3](../milestones/2026-12-m4c-findings.md#finding-3-a-returning-node).
   On both CNIs the DaemonSet took the next node while the returned node had no ready pod, in 5 of 6 rounds each.
   A site with one server on each of the two nodes had no ready endpoint for 9.7 to 15.8 s and lost 5 to 15 calls on kindnet and 92 to 150 on Cilium.
   The reason is in the DaemonSet controller's source: a pod that is terminal and has a deletion timestamp does not count as unavailable.
   `maxUnavailable: 1` is therefore no promise that a site keeps a server while a node returns.
   The plan 4c results said that the two CNIs differ; the measurement did not confirm that.
   A second loss showed in 4 of the 12 rounds: the rollout took a site's other server when the returned node's new pod was Ready but did not serve the site yet.
   A Ready gateway pod does not mean that its peers are back.
   The spec's "Rollouts and outages" says that the DaemonSet updates one server at a time.
   `TestMeasureReturningNode` measures both losses and asserts the end state only.
   To decide: whether the operator guards against the two losses, and whether a test asserts on them.
4. **The controller's memory at the capacity target exceeded half the limit of 128Mi.**
   One run of five peaked above 64 MiB: see [the controller's memory](../milestones/2026-12-m4c-e2e.md#the-controllers-memory).
   Plan 4c raised the limit to 192Mi and the request to 96Mi, by the rule of its Task 9.
   The maintainer decided on 2026-12-28 that the two numbers stand.
   Not established: why the peak differs from run to run, and what live tunnels add.
5. **`dialin_peer_endpoint_changes_total` does not count a move to another pod.**
   The counter counts per pod, and a pod's first endpoint of a peer is no change.
   After a move by interface restart it read 0, while the remote changed its endpoint once: see [the two readings](../milestones/2026-12-m4c-e2e.md#the-two-readings-of-one-endpoint-change).
   A dashboard or an alert on this counter does not see such a move.
   Not established: nothing, because the code gives the reason.
   To decide: which of the two readings the spec's expectation means.
6. **The recovery after packet loss varies widely.**
   The values of all runs are under [all runs on record](../milestones/2026-12-m4c-e2e.md#all-runs-on-record).
   Not established: the cause of the spread.
   To decide: nothing on its own, because the values are part of the data for risk 6.

## Open points of plan 4c

The maintainer decides these.
The [results](../milestones/2026-12-m4c-e2e.md#open-points-for-the-maintainer) list them with their numbers.
The first five points hold the state after the follow-up plan, and the [findings record](../milestones/2026-12-m4c-findings.md#open-points-for-the-maintainer) lists them with its numbers.

- **The remedy for the rollout's loss** (finding 1).
  The cause is established, and nothing remedies it yet.
  `make test-e2e` can fail on both CNIs while a rollout loses calls.
  By the investigation's numbers, a run of the two rollout tests on Cilium loses no call with odds of about 0.45.
  That is reasoned: a plain rollout is adjacent for acme in one case of two and the down-node test in two of three (K38 of the follow-up plan), and 9 of the investigation's 16 adjacent hand-overs on Cilium lost calls, so the odds are `(1 - 1/2 * 9/16) * (1 - 2/3 * 9/16) = 115/256`.
  The follow-up plan's four adjacent runs of the two tests on Cilium all lost calls; counted in, the share is 13 of 20 and the odds are about 0.38.
  On kindnet the call loop of the two tests lost one call in 2 of 10 rollouts.
  The weekly e2e job runs `make test-e2e` on kindnet and on Cilium.
  The maintainer decides the remedy, and whether the two rollout tests may fail until it exists.
- **The node step's limit of 3 s** (finding 2, C85 of the follow-up plan).
  The longest wait of the step on record is 1.1 s on kindnet and 0.4 s on Cilium without a change to the cluster, and 1.9 s on Cilium with the agent's buffer at 2 s.
  The maintainer confirms or changes the limit.
- **A second gateway server without a ready pod** when a node returns (finding 3).
  The measurement is done.
  The maintainer decides whether the operator guards against the two losses, and whether a test asserts on them.
  The spec's "Rollouts and outages" says that the DaemonSet updates one server at a time.
- **The calls C85 to C95** of the [follow-up plan](2026-12-28-p4c-findings.md#calls-made-while-planning-please-check).
  The plan asks the maintainer to check them.
- **The controller's memory limit.**
  Plan 4c raised it from 128Mi to 192Mi, and the request from 64Mi to 96Mi.
  The maintainer decided on 2026-12-28 that both stand.
  The chart sets no Go memory limit, which is another way to bound the working set.
- **The candidate fixes of risk 6.**
  The plan delivers the data and decides nothing.
- **The reading of "one endpoint change"** in the spec's expectation for a move by interface restart (finding 5).
- **`TestChangingOneSiteKeepsAnother` on kindnet** needed 118.7 s of its 150 s in the gate's run, for a site that was created again.
  The other runs on record needed 16.4 s to 18.1 s, a later run on kindnet on the final code among them.

## Not determined by the investigation and the follow-up plan

The [findings record](../milestones/2026-12-m4c-findings.md#what-is-not-determined) lists these points with their numbers.
Each row says what would determine it, where that is known.

- **The odds of an API gap on the CI runner** (finding 1).
  Its earlier logs sample once a second.
  The two rollout tests now log their hand-over, so its next runs show it.
- **`minReadySeconds: 2`,** and a new pod whose first probe fails.
  A wait of 3 s left 1877 ms at the least.
  `E2E_MEASURE_MIN_READY=2 make test-measure` runs the first; the second needs a remote that is slow to answer after a takeover.
- **Why an endpoint is ready 1.0 s after `port passes`** (K40 of the follow-up plan).
  It is read from the numbers and the two loops of 1 s; a test of it needs a change of code.
- **The two experiments on kindnet** that closed the API gap on Cilium: the hand-over that waits for the endpoint, and `minReadySeconds`.
  `E2E_MEASURE_HANDOVER_WAIT=slice-ready` and `E2E_MEASURE_MIN_READY=3` with `make test-measure CNI=kindnet` run them.
- **Two mechanisms on kindnet that are read** (K37).
  A connect to a Service without a backend is refused only after about a second.
  A connect that is neither refused nor translated while kube-proxy swaps its rules times out after 2 s; that was seen twice.
  A packet capture on the caller pod's interface, and kube-proxy's source, would decide them.
- **The one lag of 1255 to 1283 ms on Cilium** (K36).
  Its cause was not looked for.
- **Acme's window in a zone outage on kindnet.**
  The investigation derived it as short; the runs of the follow-up plan measured it short and also at about a second.
  What decides between the two was not looked into.
- **The windows on the CI runner.**
  The `measure: window` lines of its runs now show them; no run of the CI runner on this branch is on record yet.
- **Why the returned node's new pod exists only 3 to 4 s after its old pod has left the API** (finding 3).
  A reading of the DaemonSet controller's source: the node still carries the unreachable taint with the effect NoSchedule.
  One round with a watch on the node's taints would settle it.
  It changes nothing in the cause of the early take.
- **The second loss of the returning node:** a Ready pod whose peers are not back, with endpoints as late as 129 to 192 s after the return.
  Its timing on the remote's side was not looked into.
- **On kindnet, endpoints on the returned node's new pod that turned ready and then not ready again.**
  The raw events show them in 6 of the 11 rounds of the returning-node measurement on kindnet and in none of the 9 on Cilium.
  The six are rounds 2, 4 and 5 of the measurement's first six rounds on kindnet, both rounds of a later run, and round 3 of the gate.
  In each of the six, calls that the caller's node sent to that pod failed, 6 to 37 a round, for the sites whose endpoint on the pod was ready before the first of them.
  Round 3 of the gate has the time line.
  The calls of three sites through that pod were answered for 4.2 s; then 15 timed out and one was reset, until the caller's node dropped the pod 9.7 to 10.7 s after the first timeout.
  The pod's probes passed again 15.6 s after the first timeout, and the API showed the endpoints as ready for the first 9.7 s after it.
  The rollout took a site's other server in that time.
  Measured in the same round: the calls of a fourth site through the same pod were all answered, 134 connects; its endpoint on the pod turned ready after the first timeout.
  That site's host has one interface, and in four of the five other rounds it lost calls through the pod as the sites with two-interface hosts did.
  In each of the six rounds the pod's proxy logged that its dials to the sites' hosts timed out.
  What stops the pod from reaching the hosts was not looked into.
  A round that also records the WireGuard state of the new pod and of the remote hosts would show which side stopped.
- **On kindnet, a pair site without an API gap that still lost calls after the return.**
  Measured since: the caller's node sent each of these calls, 21 in three rounds, to the returned node's new pod, in a round in which the site's endpoint on that pod turned ready and then not ready again.
  They are the loss of the point above, whose cause is open.
  The lost calls of the site of the next node on kindnet are therefore not, by themselves, the cost of the time without a server.
- **Four calls of the gate's measurements on kindnet that timed out alone,** with no hand-over near them.
  The node's connection tracking shows no connect for any of them.
  A record of the caller pod's name lookups would show whether a lookup stalled.
  Not looked into.
- **The low windows under the 2 s buffer on Cilium.**
  Four of ten host-kill windows were below 160 ms, where the investigation had 596 to 1934 ms.
  Not tested.
- **Two paths that no run showed:** the node step's message when the reader's call into the node stalls at the deadline, and the path of `TestMeasureReturningNode` on which a peer does not answer in time.
- **The reader on a third data plane.**
  kube-proxy in its IPVS mode has the chain that the reader looks for, and the reader would read nothing there.
  The test then fails at its node step and not at its start.
- **The one original run of finding 2** on Cilium, whose cause is likely and not established.
- **Two splits of the investigation that are far from one in two,** taken for chance without a test.

## Open points of the test code after the follow-up plan

The follow-up plan added the reader of a node's backends, the recorder and four measurements.
These points stay open in them.
File names refer to the head of branch `test/p4c-e2e`.

- **`e2e/restart/measure_record.go` holds four concerns in about 1300 lines:** the recorder with its events file, the API watch with the quantities of the `measure:` lines, the text sources, and the call loops.
  A `refactor:` commit splits it before a remedy adds to it.
- **Code that repeats itself:** the two list-and-watch closures of `watchAPI` in `e2e/restart/measure_record.go`, and `setMinReadySeconds` beside `patchDaemonSet` in `e2e/restart/measure_test.go`.
- **The reader runs on after the node step** until the failover helper returns.
  It takes 0.82 of a core on the caller's node with Cilium and 0.25 with kube-proxy, for 7 to 14 s a use.
- **The reader's start has no second try.**
  One failed call into the node fails a test of the gate, with a clear message.
- **`make test-measure` has a timeout of 90 minutes.**
  About 20 rounds of the returning-node measurement pass it.
- **A round of `TestMeasureDataplaneLag` is refused for a new list of the pods' watch,** although its numbers use the slices' events only.
- **`TestMeasureDataplaneLag` prints its lines after its last round.**
  A failure in a later round loses the lines of the rounds before; the three other measurements print them.
- **`apiGap` gives the window's start as `gap_at`** for a gap that is already open there.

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
  `TestMeasureReturningNode` of the follow-up plan measures it, and no test asserts on it.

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
13. **The waits for several slices ran one after another** (Task 5).
    Done by the follow-up plan: the slice step of `awaitFailover` in `e2e/restart/calls.go` polls the slices of all faulty nodes in one loop every 50 ms (C87).
    A slice that was gone at the first poll still prints `(none seen)`.
14. **A new `require.Len` runs while a node is paused** (final review).
    `e2e/restart/rollout_test.go`, `TestRolloutWaitsForADownNode`: the check of the live pods before the setting change fails without the diagnostics of `failPaused`.
    The cleanup still unpauses the node.
15. **The leader wait accepts any holder that differs from the one read before the restart** (final review).
    `e2e/restart/controller.go`, `restartController`: a stale value read before the restart could end the wait early.
    No test order reaches it today.

### The measurements (Tasks 7 to 10)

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
21. **The memory test carries the chart's limit as a literal in four places** (review of Task 10).
    `e2e/restart/memory_test.go`: the comment of `memoryBound`, the doc comment of `TestControllerMemoryAtTheCapacityTarget`, the `measure:` line and the message of the assertion each say 192.
    None is derived from `memoryBound` or from the deployed value.
    No suite under `charts/cloud-dialin/tests/` pins the chart's memory values.
    Nothing therefore ties the test's bound to the chart's default.

### The how-to (Task 6)

22. **The one-host section explains what its lines do.**
    `docs/sources/how-to/spread-peers-over-zones.md`: the sentences on `Table = off` and on the rule are explanation in a how-to.
    They stay because they keep a reader from removing `Table = off`.
23. **The table of the four interfaces does not name the placeholders** `ADDRESS_IN_ZONE_A` and `ADDRESS_IN_ZONE_B`.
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
