# Carry-over from plan 4c

This file is draft input for a later plan and is no plan itself.
Sources: the list "Not in this plan" of [plan 4c](2026-12-23-p4c-e2e.md#not-in-this-plan) and the [plan 4c results](../milestones/2026-12-m4c-e2e.md).
More sources: the reviews of the plan's tasks, its final review, and the [carry-over for plan 4c](p4b-carryover-for-plan-4c.md).
Where an item is listed elsewhere in full, this file names it and points back.
File and symbol names refer to the head of branch `test/p4c-e2e`.
Plan 4c changed no file under `internal/`, `cmd/` or `api/`.
In the chart it changed the controller's memory limit and request.
The [follow-up plan](2026-12-28-p4c-findings.md) for the findings changed tests and records only.
The [plan of the two remedies](2027-01-01-p4c-remedies.md) changed the operator: when a pod reports Ready, and who writes the endpoints of the gateway's UDP Service.
Every other statement about the operator describes v0.1.0 with the fixes of pull requests 6 to 11.
The results of both are in the [plan 4c findings](../milestones/2026-12-m4c-findings.md).

## Solved by the plan of the two remedies

- **A rollout of the gateway pods lost calls to a site with two servers** (finding 1).
  The DaemonSet took the next node as soon as the last new pod was Ready, and a gateway pod was Ready before its endpoint for a site was.
  A pod now reports Ready after a slice sync with the first probe results of its sites (C96).
  Its test is `TestRolloutHandsOverBetweenASitesServers` in `make test-zones`, which forces the order of a rollout that lost calls.
  It failed on Cilium before the remedy and passes with it on both CNIs.
  The numbers are under [The remedy](../milestones/2026-12-m4c-findings.md#the-remedy) and under [The gate of the two remedies](../milestones/2026-12-m4c-findings.md#the-gate-of-the-two-remedies).
- **On kindnet, calls through a returned pod timed out for 10 to 17 s.**
  kube-proxy deletes the UDP flows of an endpoint that does not serve, and the control plane said so of every gateway pod that was not Ready (K43 to K45).
  Each pod now writes its own slice of the gateway's UDP Service, which says that it serves (C100 to C105, C110 and C111).
  Its test is `TestRestartingPodKeepsItsTunnelsBeforeReady` in `make test-restart`.
  It failed on kindnet before the remedy and passes with it on both CNIs.
  In the plan's gate no call through the returned pod failed in four rounds of `TestMeasureReturningNode` on kindnet.
  The numbers are under [The returned pod's timeouts on kindnet](../milestones/2026-12-m4c-findings.md#the-returned-pods-timeouts-on-kindnet).
- **With kube-proxy, the only pod of a gateway took its tunnels back only when its takeover had run into its deadline** (K47).
  The same remedy solves it.
  Its test is `TestRestartRecoveryOfTheOnlyPod` in `make test-restart`, which failed on kindnet before the remedy and passes with it on both CNIs.

## Findings of plan 4c

Each finding is a behaviour that a run showed.
Plan 4c changed none of them, except the memory limit of finding 4.
Each row says what a run showed, what is not established, and what is to decide.
The numbers and the timelines are in the [results](../milestones/2026-12-m4c-e2e.md#findings), under the heading that the row links.
Findings 1 to 4 hold the state after the plan of the two remedies and after the maintainer's decisions of 2026-12-28 and 2027-01-01.

1. **A rollout of the gateway pods loses calls to a site with two servers.**
   Solved: see [Solved by the plan of the two remedies](#solved-by-the-plan-of-the-two-remedies).
   C95 of the [follow-up plan](2026-12-28-p4c-findings.md), which said when a failure of the two rollout tests is no new finding, has ended (C99).
   A call that `TestRolloutLosesNoCall` or `TestRolloutWaitsForADownNode` loses is a finding again.
   The one exception, a loss that the returning node explains, is in the row on it under [Open points of the two remedies](#open-points-of-the-two-remedies).
   What the other candidates for a remedy would have done stands in the [open points of the findings record](../milestones/2026-12-m4c-findings.md#open-points-for-the-maintainer).
2. **A call failed right after the calls had settled.**
   Solved by the node step of the failover helper: see [Finding 2](../milestones/2026-12-m4c-findings.md#finding-2-a-call-fails-right-after-the-calls-have-settled).
   The cause was a weakness of the test's settle step, on both CNIs: N answered calls in a row do not show that the caller's node has dropped the gone pod.
   The helper now waits until the caller's node holds none of the gone pods, within 3 s of the slice's change (C85).
   For the one original run on Cilium the cause is likely and not established: that run had no recorder.
   The maintainer decided on 2027-01-01 that the limit of 3 s stays.
3. **A returning node lets the DaemonSet take a second gateway server.**
   Measured, and deferred by the maintainer on 2027-01-01: see [Finding 3](../milestones/2026-12-m4c-findings.md#finding-3-a-returning-node).
   On both CNIs the DaemonSet took the next node while the returned node had no ready pod, in 5 of 6 rounds each.
   A site with one server on each of the two nodes had no ready endpoint for 9.7 to 15.8 s and lost 5 to 15 calls on kindnet and 92 to 150 on Cilium.
   The reason is in the DaemonSet controller's source: a pod that is terminal and has a deletion timestamp does not count as unavailable.
   `maxUnavailable: 1` is therefore no promise that a site keeps a server while a node returns.
   The plan 4c results said that the two CNIs differ; the measurement did not confirm that.
   A second loss showed in 4 of the 12 rounds: the rollout took a site's other server when the returned node's new pod was Ready but did not serve the site yet.
   A Ready gateway pod does not mean that its peers are back.
   The spec's "Rollouts and outages" says that the next server waits in a rollout of healthy nodes, and not when a node returns during it (C109).
   `TestMeasureReturningNode` measures both losses and asserts the end state only.
   The remedies leave both losses as they are: four rounds on kindnet with both remedies showed the early take three times and the second loss once.
   Reasoned: the early take comes from the way the DaemonSet counts unavailable pods, which the remedies do not touch, and the second loss stays because a pod waits for no result of a site whose peer it does not hold.
   To decide later: whether the operator guards against the two losses, and whether a test asserts on them.
4. **The controller's memory at the capacity target exceeded half the limit of 128Mi.**
   One run of five peaked above 64 MiB: see [the controller's memory](../milestones/2026-12-m4c-e2e.md#the-controllers-memory).
   Plan 4c raised the limit to 192Mi and the request to 96Mi, by the rule of its Task 9.
   The maintainer decided on 2026-12-28 that the two numbers stand.
   The one run with the two remedies peaked at 66.4 MiB, the largest on record: see [the gate of the two remedies](../milestones/2026-12-m4c-findings.md#the-stickiness-and-the-controllers-memory).
   By the same rule that peak still gives 192Mi.
   Not established: whether the remedies add to the peak, why the peak differs from run to run, and what live tunnels add.
5. **`dialin_peer_endpoint_changes_total` does not count a move to another pod.**
   The counter counts per pod, and a pod's first endpoint of a peer is no change.
   After a move by interface restart it read 0, while the remote changed its endpoint once: see [the two readings](../milestones/2026-12-m4c-e2e.md#the-two-readings-of-one-endpoint-change).
   A dashboard or an alert on this counter does not see such a move.
   Not established: nothing, because the code gives the reason.
   To decide: which of the two readings the spec's expectation means.
6. **The recovery after packet loss varies widely.**
   The values of the runs of plan 4c are under [all runs on record](../milestones/2026-12-m4c-e2e.md#all-runs-on-record).
   The two gates after it had 2.1 and 74.1 s on kindnet and 4.1 and 3.1 s on Cilium: see [the stickiness](../milestones/2026-12-m4c-findings.md#the-stickiness-and-the-controllers-memory).
   Not established: the cause of the spread.
   To decide: nothing on its own, because the values are part of the data for risk 6.

## Open points of plan 4c

The maintainer decides these.
The [results](../milestones/2026-12-m4c-e2e.md#open-points-for-the-maintainer) list them with their numbers.
The [findings record](../milestones/2026-12-m4c-findings.md#open-points-for-the-maintainer) lists the points of the follow-up plan, with what the maintainer decided on 2027-01-01.

- **The calls C85 to C95** of the [follow-up plan](2026-12-28-p4c-findings.md#calls-made-while-planning-please-check).
  The plan asks the maintainer to check them.
  C85 is checked: its limit of 3 s stays.
  C95 has ended (C99): a call that a rollout test loses is a finding, whatever its logged hand-over says.
- **The controller's memory limit.**
  Plan 4c raised it from 128Mi to 192Mi, and the request from 64Mi to 96Mi.
  The maintainer decided on 2026-12-28 that both stand.
  The chart sets no Go memory limit, which is another way to bound the working set.
- **The candidate fixes of risk 6.**
  The plan delivers the data and decides nothing.
- **The reading of "one endpoint change"** in the spec's expectation for a move by interface restart (finding 5).
- **`TestChangingOneSiteKeepsAnother` on kindnet** needed 118.7 s of its 150 s in the gate's run, for a site that was created again.
  The other runs on record needed 16.4 s to 18.1 s, a later run on kindnet on the final code among them.

## Open points of the two remedies

The calls and the facts are those of the [plan of the two remedies](2027-01-01-p4c-remedies.md), the numbers are in the [findings record](../milestones/2026-12-m4c-findings.md#the-returned-pods-timeouts-on-kindnet).

- **The takeover waits for an endpoint that the node's NAT rewrote** (K45, its second effect).
  When a tunnel has lost its flow, the node gives the remote's new flow another source port, and the pod stores that port.
  The takeover of the next start waits for a datagram from exactly that endpoint, up to 180 s after the peer's last handshake.
  The pods' own slices close the way on which kube-proxy took the flow; a flow that is lost for another reason still has this effect.
  The test that would pin it: delete a held peer's flows on the node by hand, restart the pod, and bound the time until the peer is back.
- **The returning node** (K42, finding 3), still deferred.
  A rollout that the operator drives would guard a site against both losses.
  Until then `TestRolloutWaitsForADownNode` meets a returning node, and the DaemonSet can take a second gateway server.
  Acme has no server on that node, so the return alone cannot cost acme a call.
  A failure of the test counts as the returning node's only when its log shows that the DaemonSet took one of acme's two servers while the other had no ready pod, after the line that says `unpaused` (C99).
  Two things in the log show that: the lines `rollout log`, which name each node's pod and its readiness once a second, and a negative `pod_ready_to_delete_ms` in the line `measure: rollout test=TestRolloutWaitsForADownNode`.
  Any other failure of the test is a finding.
  The [findings record](../milestones/2026-12-m4c-findings.md#open-points-for-the-maintainer) says how to read the two.
- **The wait for the label shows in the log only** (C110).
  While a UDP Service with a selector or its `Endpoints` object lacks the label, the controller keeps the gateway pods at their version and logs one line per reconcile.
  Where nothing copies the label the wait does not end.
  The gateway's `Ready` condition stays as it was, and `status.observedGeneration` follows the generation although the DaemonSet has not followed.
  A condition would show such a wait.
  The maintainer decides whether the gateway gets one.
- **That a remote's flow survives a container restart in place** is reasoned (K52).
  `TestContainerRestartInPlace` requires that the restart does not write the node's slice of the UDP Service, and no cluster test looks at the flows.
  The test that would pin it: read the node's connection tracking for the remotes' flows before the kill and when the new start is ready, and require the same entries.
  A container that stops gracefully and restarts in place is a second case: its drain deletes the slice, and the next start creates it again.
  What that does to the remotes' flows was not looked at.
- **A rest of the window without an `Endpoints` object** (C110).
  When a UDP Service with a selector has no such object, the write of the label wakes the controller, and the selector can go milliseconds later.
  An object that the control plane began to write before it saw the label can still arrive after that, without the label.
  That is reasoned; no run showed it.
- **What else the control plane does with the `Endpoints` object** (K51) is read and was not run.
  It writes a mirrored slice again when somebody changes or deletes it, and it deletes a slice that it has already mirrored when the object gets the label.
  It writes an `Endpoints` object again at once when somebody deletes it while the Service has a selector.
  It deletes the object with the Service.
  The gate ran [the other parts of K51](../milestones/2026-12-m4c-findings.md#the-mirrored-slice-without-the-product) without the product, and the same setup would show these.
- **The returning node has not run with the two remedies on Cilium.**
  The gate ran `make test-e2e` and `make test-stickiness` with them on both CNIs, and `make test-controller-memory` on kindnet.
  Of `make test-measure` it ran the rollouts on both CNIs and the returning node on kindnet only.
- **The upgrade from the released v0.1.0** ran once, by hand, on kindnet, and no call failed (C108).
  Every node was healthy and every gateway pod Ready.
  It has not run on Cilium, with a gateway pod that is not Ready, or for a site whose only peer is on the node that is replaced.
  No test of the repository covers it.
- **The `LoadBalancer` type** has not run with the pods' own slices, nor with a leftover slice of the control plane.
- **The bound of 4 s on the wait for the first probe results** (C96) has not run at the capacity target.
- **A cluster without the `Endpoints` API.**
  There the controller's read of the object fails, and with it every reconcile of a gateway whose UDP Service carries the label and still has a selector.
  That is read and was not run.
- **A slice of another writer that names a pod after the pod's first sync.**
  A pod looks for such slices of the UDP Service at its first sync only, so it takes its endpoint over at its next start and not before.
  Nothing sweeps a leftover slice of another writer: the controller's sweep selects the operator's own slices.
- **The version number of a release that carries a change without a way back** is the maintainer's to choose.
  The pages say "0.1.1" where they mark what the two remedies changed.
- **kube-proxy in its nftables and ipvs modes** was not run.
  The code that deletes the flows is the same in all three modes from v1.32.0 to v1.36.1; that is read.
- **The report to kube-proxy's project** about the deleted flows of an endpoint that its rules still use.
  It is the maintainer's, outside the repository.
- **The calls C96 to C111** of the [plan](2027-01-01-p4c-remedies.md#calls-made-while-planning-please-check).
  The plan asks the maintainer to check them.

## Not determined by the investigations and the two plans

The [findings record](../milestones/2026-12-m4c-findings.md#what-is-not-determined) lists these points with their numbers.
Each row says what would determine it, where that is known.

- **The odds of an API gap on the CI runner** (finding 1).
  Its earlier logs sample once a second.
  The two rollout tests now log their hand-over, so its next runs show it.
- **`minReadySeconds: 2`,** and a new pod whose first probe fails.
  A wait of 3 s left 1877 ms at the least.
  `E2E_MEASURE_MIN_READY=2 make test-measure` runs the first; the second needs a remote that is slow to answer after a takeover.
  Nothing depends on it since the remedy of finding 1, which sets no `minReadySeconds` (C97).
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
  On kindnet, a stored port that the node had rewritten explains such a delay; whether it was wrong in the rounds on record was not checked.
  With the two remedies one of four rounds on kindnet still showed it, with an endpoint 191 s after the return.
  The pod's log does not name the port that its takeover waits for; a log of it would settle the question.
  On Cilium its timing was not looked into.
- **The failed calls of a container that restarts in place:** 11 of 168, 7 of 224 and 6 of 255 in three runs on kindnet on 2027-01-02, and 2 to 8 in earlier runs; 6 of 182 on Cilium in the gate of the two remedies.
  On kindnet all fell into the first 2 s after the kill.
  `TestContainerRestartInPlace` logs them and sets no bound, and no cause is established.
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
  A `refactor:` commit splits it before more is added to it.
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

## Deferred remarks on the code of the two remedies

Each item names the file and the symbol.
No run showed a wrong behaviour from one of them.

- **The wake-up at the end of the readiness wait is not pinned by a test.**
  `internal/gateway/serve.go`, `sliceLoop`: without it the loop sees the end of the wait at its next tick, which costs at most 1 s of readiness.
- **A peer that is released and held again between two ticks of the prober keeps its former probe result.**
  `internal/probe/prober.go`, `SiteDecided`: the site then counts as decided by a result from before the release.
- **The order of `SiteDecided` and `SiteReady` is held by a comment.**
  `internal/gateway/serve.go`, `desiredSlices`: one method of the prober that returns both would hold it in code.
- **The bounds of 16 s and 18 s stand in two places.**
  `e2e/restart/notready_test.go` and `e2e/restart/restart_test.go`: the tests repeat them instead of sharing constants.
- **The assertion with the message "the delete did not hang" also holds when the delete is never called.**
  `internal/gateway/drain_test.go`, `TestLastSaveAndSliceDeleteShareTheirBound`: two other tests pin the call.
- **`internal/epslices/slices.go` holds three concerns in one file:** the site slices, the slice of the UDP Service and the take-over from other writers.
- **Each read of `Endpoints` logs the API server's deprecation warning** while the controller waits for the label.
  `internal/controller/gateway.go`, `mayBeMirrored`: on Kubernetes 1.33 or later that is a second line per reconcile.
- **The log line of the wait names an `Endpoints` object that may not exist.**
  `internal/controller/gateway.go`, `applyWireGuardService`: the line says that the Service waits until its label is on "its Endpoints object".
  It also appears, for one reconcile, when the Service lacks the label and no such object exists.
  A later change would name the two cases apart: the Service gets the label in this reconcile, or the object still lacks it.
- **The diagnostics of a failed test print the status of site acme, whatever gateway the test looks at.**
  `e2e/restart/diagnostics.go`, `logController`: a red `TestRestartRecoveryOfTheOnlyPod` lacks the status of its site `lone`.
  A later change would print the status of every site of the harness's gateway, as `logGatewaySlices` does with the slices.
- **The log text "deleted the slices of a dead member" covers the site slices only.**
  `internal/gateway/serve.go`, `cleanupLoop`, and `internal/controller/members.go`, `deleteDeadSlices`: the slice of the UDP Service stays (C102).
  A later change would write "site slices" in both, and in `internal/controller/members_test.go`, which asserts the text.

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
