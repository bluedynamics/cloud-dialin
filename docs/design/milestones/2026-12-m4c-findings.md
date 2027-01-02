# Milestone 4c findings: the causes, the node step, the measurements and the remedies

The [plan 4c results](2026-12-m4c-e2e.md#findings) left three findings open: a rollout of the gateway pods that loses calls, one call that failed right after the calls had settled, and a returning node that lets the DaemonSet take a second gateway server.
An investigation on 2026-12-28 established the causes of the first two.
The follow-up plan ([2026-12-28-p4c-findings.md](../plans/2026-12-28-p4c-findings.md)) then changed the tests and nothing else.
The failover helper now waits until the caller's node has dropped the gone pods.
The recorder of the investigation became the on-demand target `make test-measure`, with a new measurement of a rollout that meets a returning node.
The follow-up plan changed nothing under `internal/`, `cmd/`, `api/` and `charts/`.

A second investigation on 2027-01-01 found the cause of the timeouts of a returned pod on kindnet, which the follow-up plan had left open.
The [plan of the two remedies](../plans/2027-01-01-p4c-remedies.md) then changed the operator: a pod reports Ready after its sites' first probe results, and each pod writes its own slice of the gateway's UDP Service.
Its results are under [The remedy](#the-remedy) and [The returned pod's timeouts on kindnet](#the-returned-pods-timeouts-on-kindnet), and its gate is under [The gate of the two remedies](#the-gate-of-the-two-remedies).
Every other section describes the runs of December 2026, without the remedies, unless it says otherwise.
In those sections "the plan" and "this plan" mean the follow-up plan, and "the gate" means its gate of December 2026.

The state of the findings:

1. **A rollout loses calls to a site with two servers.**
   The cause is established: see [Finding 1](#finding-1-a-rollout-loses-calls-to-a-site-with-two-servers).
   It is remedied: see [The remedy](#the-remedy).
   `TestRolloutLosesNoCall` and `TestRolloutWaitsForADownNode` no longer have an exception for this cause (C99 ends C95).
2. **A call fails right after the calls have settled.**
   The cause is established, and it is a weakness of the test's settle step: see [Finding 2](#finding-2-a-call-fails-right-after-the-calls-have-settled).
   The node step of the failover helper solves it.
3. **A returning node lets the DaemonSet take a second gateway server.**
   Twelve rounds measured it on both CNIs, and the DaemonSet controller's source gives the reason: see [Finding 3](#finding-3-a-returning-node).
   Fact K42 of the plan said that the CNIs differ, and the measurement did not confirm that.
   Nothing remedies it: the maintainer deferred it on 2027-01-01.
4. **On kindnet, a returned pod's calls time out for 10 to 17 s.**
   kube-proxy deleted the flows of a pod that carried tunnels and was not Ready: see [The returned pod's timeouts on kindnet](#the-returned-pods-timeouts-on-kindnet).
   It is remedied, and so is a slow restart of a gateway's only pod, which has a related cause.

What the maintainer decides is under [Open points for the maintainer](#open-points-for-the-maintainer).
What the investigations and the two plans left open is under [What is not determined](#what-is-not-determined).

Code: branch `test/p4c-e2e`.
The gate of December 2026 ran on the commit "docs: say who can add an e2e label", before the commits of this record.
[The gates](#the-gates) list every run of it.
[The gate of the two remedies](#the-gate-of-the-two-remedies) names its own commit and lists its own runs.
The logs, the raw events and the scripts that read them stay on the machine that ran them and are not part of the repository.
A time of day is the local time of that machine, one hour ahead of UTC.

The facts K1 to K42 and the calls C1 to C95 are those of the follow-up plan and of the plans before it.
K43 to K52 and C96 to C111 are those of the [plan of the two remedies](../plans/2027-01-01-p4c-remedies.md).

This record marks how each statement is known.
**Measured** means read from a `measure:` line, a log line or the raw events of a run.
**Read from source** means taken from code, without a run that tests it.
**Reasoned** means concluded from the two, without a run of its own.

## What was built

By task, as the follow-up plan numbers them.
The commits are named by their subjects.

- **Task 1, the recorder becomes an on-demand measurement.**
  `e2e/restart/backends.go` reads the backends that a node's data plane holds for a Service: Cilium's load-balancing map in the agent, or kube-proxy's rules on the node.
  `e2e/restart/measure_record.go` and `e2e/restart/measure_test.go` hold the recorder and the measurements `TestMeasureRollout`, `TestMeasureHandover` and `TestMeasureDataplaneLag`.
  `make test-measure` runs them, outside `make test-e2e`.
  The two rollout tests log their hand-over from the API watch alone (C91).
  Commits: "refactor: one lookup of the Cilium agent in the e2e diagnostics", "test: measure a rollout's hand-overs and the data plane's lag on demand", "test: keep a hand-over's line to what the node's reader watched", "test: log the rollout tests' hand-over from the API alone".
- **Task 2, the node step.**
  `awaitFailover` in `e2e/restart/calls.go` waits, between the slice step and the calls, until the caller's node holds none of the gone pods as a backend of the site's Service (C85).
  It logs the window per gone pod as a `measure: window` line.
  Commit: "test: the failover helper waits for the caller's node".
- **Task 3, the returning node.**
  `TestMeasureReturningNode` repeats the scenario of `TestRolloutWaitsForADownNode` with three more sites, each with one server on the returning node (C92).
  Commit: "test: measure a rollout that meets a returning node".
- **Task 4, the developer page.**
  [Develop cloud-dialin](../../sources/how-to/develop.md) names the two labels that start the e2e job on a pull request, and `make test-measure`.
  Commit: "docs: name the e2e labels and the measurements for developers".
- **Task 5, the gate and the records.**
  This file, the links from the plan 4c results, the carry-over and the spec.

A review of the plan's commits ran before Task 5, and its fixes are part of the branch.
Commits: "test: the failover helper returns what its reader could not do", "test: the returning node's line holds the site's own numbers", "test: a hand-over's numbers know a watch that listed again", "refactor: one tail for the two hand-over measurements", "test: a measurement prints the rounds it finished", "docs: say who can add an e2e label".
The plan's text followed the code in five commits whose subjects start with "docs: plan 4c findings".

## The setup and the terms

The cluster, the sites acme, other, dual and crosswise, and the caller pod on worker-2 are those of the [plan 4c results](2026-12-m4c-e2e.md#the-setup).
Acme's two servers are worker-1 and worker-3.
Versions: kind v0.32.0, node image `kindest/node:v1.36.1` with kube-proxy in its iptables mode, Cilium 1.20.2, Go 1.27.
The plan adds three sites for the returning-node measurement (C92).
Site `pair-w<N>`, for N = 1, 2, 3, has one remote host with two interfaces: `wg0` dials worker-4, and `wg1` dials worker-N.

The terms of this record:

- A **hand-over** is the moment a rollout goes from one node to the next.
  It is **adjacent** for a site when the two nodes are the site's two servers.
- The **API gap** of a site is a time in which the API shows no ready endpoint of the site's Service.
- The **caller's node** is worker-2.
  Its data plane decides where a connect of the caller pod goes: Cilium's load-balancing map, or kube-proxy's rules.
- The **window** of a failover is the time from the API's change of a gone pod's slice until the caller's node has dropped that pod.
- A **gone pod** is the gateway pod of a server that a failover takes out: paused with its node, or withdrawn from the site.
- The **return** is the moment a paused node runs again.
  **`next`** is the first node other than the returning one whose pod the DaemonSet deletes after the return.

How the numbers are taken:

| Source | What it gives | Resolution |
|---|---|---|
| The API watch of the test | every event of the gateway's pods and of the namespace's EndpointSlices | stamped at arrival at the test; the node's own watch can get the same event a few milliseconds earlier or later |
| The reader of the caller's node | the backends that the node holds for a Service, read in a loop on the node | a read takes about 30 ms with Cilium and about 6 ms with kube-proxy, and the loop pauses 20 ms; a change is known to the time between two reads |
| The call loops in the caller pod | every call with its start, its duration and the exact error text | one call every 0.1 s plus the call's time on port 80; one every 23 ms on port 81 in the hand-over measurements |
| The text sources, only with `E2E_MEASURE_DIR` | the pods' logs and counters, Cilium's flows, the node's connection tracking | they feed the events file and no `measure:` line (C90) |

The nodes of a kind cluster are containers on one machine.
The nodes, the pods and the test therefore read one clock.
A bound of the reader is strict: `lo..hi` says that the node changed after `lo` and before `hi`.

The investigation used the same recorder before it entered the repository, with four more measurements that the plan dropped: the node step now logs their quantity in every run.

## Finding 1: a rollout loses calls to a site with two servers

### The cause

Established by the investigation, on Cilium, with every boundary on one clock and three experiments (K33, K34, K35, K38):

1. In a rollout the DaemonSet controller deletes the next node's pod as soon as the API shows the last node's new pod Ready: 8 to 19 ms later.
2. A gateway pod is Ready when its takeover has ended and its slices are written once.
   Its endpoint for a site turns ready later: when a probe has passed and the next slice round has run.
   In 65 of 95 new pods the endpoint turned ready after the pod, by up to 1941 ms; in the others up to 1274 ms before it.
3. A leaving pod deletes its slices as the first step of its drain, 21 to 38 ms after its deletion (`internal/gateway/drain.go`).
   It serves for 5 s after that.
4. In an adjacent hand-over the API therefore shows no ready endpoint of the site from the deletion of the leaving pod's slice until the new pod's endpoint is ready.
   That API gap was 434 to 1532 ms in the nine rounds of the investigation that lost calls.
5. The caller's node follows the API (K36).
   When it has dropped its last backend, every connect to the Service fails until it has the new one (K37).
6. The loss needs an adjacent hand-over.
   The DaemonSet controller takes the nodes in the order of a Go map, which is random.
   No rollout without an adjacent hand-over lost a call.

The gap has two edges: the moment the rollout takes the next server, which follows the pod's readiness, and the moment the leaving pod's endpoint leaves the API.
The gap does not depend on the CNI.
What the caller's node makes of it does: see [kindnet](#kindnet-the-same-gap-costs-one-or-two-calls).

The two candidates of the [plan 4c results](2026-12-m4c-e2e.md#on-cilium-a-rollout-of-the-gateway-pods-loses-calls-to-a-site-with-two-servers) come out like this.
The first, the time between a new pod's Ready and the readiness of its endpoint, is the cause.
The second, the time until the caller's node has the new endpoint, is no cause by itself: it decides how long the loss lasts.

### The rollouts on Cilium

Eleven rollouts of the investigation, without any change to the cluster.
Times are in ms.
"/readyz 200" is the new pod's log line `gateway ready`.
The API gap is the time from the deletion of the second server's slice to the readiness of the first server's new endpoint; "none" with a negative number means that the new endpoint was ready first.
"Node without backend" gives the bounds of the time in which the caller's node held no backend of acme's port 80.

| Round | Order of the deletes | Adjacent for acme | /readyz 200 to pod Ready | /readyz 200 to endpoint ready | Pod Ready to the second delete | API gap | Node without backend | Failed, port 80 | Failed, port 81 |
|---|---|---|---|---|---|---|---|---|---|
| trial | w1, w3, w2, w4 | yes | 1292 | 1986 | 11 | 660 | 458..518 | 4 | 21 |
| 1 | w4, w2, w3, w1 | yes | 1106 | 1256 | 9 | 120 | never | 0 | 0 |
| 2 | w2, w4, w1, w3 | yes | 809 | 1715 | 10 | 858 | 983..1040 | 10 | 42 |
| 3 | w2, w3, w4, w1 | no | 1457 | 1599 | 16134 | none (-16021) | never | 0 | 0 |
| 4 | w4, w2, w3, w1 | yes | 545 | 1740 | 10 | 1165 | 966..1023 | 10 | 43 |
| 5 | w4, w2, w1, w3 | yes | 648 | 1775 | 8 | 1095 | 978..1037 | 10 | 42 |
| 6 | w4, w1, w3, w2 | yes | 1979 | 1875 | 19 | none (-149) | never | 0 | 0 |
| 7 | w3, w4, w1, w2 | no | 1591 | 1268 | 14143 | none (-14485) | never | 0 | 0 |
| 8 | w3, w1, w2, w4 | yes | 1132 | 1712 | 10 | 548 | 470..531 | 5 | 21 |
| 9 | w3, w4, w2, w1 | no | 1168 | 1690 | 24171 | none (-23679) | never | 0 | 0 |
| 10 | w3, w1, w4, w2 | yes | 162 | 1581 | 10 | 1384 | 1484..1554 | 14 | 63 |

A rollout lost calls only when it was adjacent for acme (8 of 11), and then only when the API had a gap that the node followed (6 of 8).
In round 1 the gap was 120 ms, and the node changed from the old backend to the new one in one step.
In round 6 the kubelet's probe came late, so the endpoint was ready before the pod.

The time line of round 8, with the API gap of 548 ms and 5 and 21 failed calls:

| Time | Source | Event |
|---|---|---|
| 11:19:17.818 | pod's log | worker-3's new pod: `created endpoint slice` for acme, not ready, and `gateway ready` |
| 11:19:18.523 | pod's log | worker-3's new pod: `port passes` for both ports |
| 11:19:18.950 | API | worker-3's new pod is Ready |
| 11:19:18.960 | API | worker-1's pod has a deletion timestamp, 10 ms later |
| 11:19:18.982 | API | worker-1's slice of acme is deleted: no ready endpoint from here |
| until 11:19:19.354 | flows | the caller's connects still reach worker-1's draining pod, and the calls answer |
| 11:19:19.364 | node | acme has no backend, 382 ms after the deletion |
| 11:19:19.370 | calls | the first failed call: `Host is unreachable` |
| 11:19:19.530 | API | worker-3's endpoint of acme is ready: the API gap ends after 548 ms |
| 11:19:19.859 | calls | the last failed call |
| 11:19:19.866 | node | acme's backend is worker-3's new pod, 336 ms after the readiness |

All 285 failed calls of the eleven rollouts and all 128 of the forced hand-overs below have one error text: `wget: can't connect to remote host (<Service address>): Host is unreachable`.
Each took 1 to 5 ms, and one took 9 ms.

| Runs | Failed calls | Ready endpoints in the API at the call's start | Backends on the node at the call's start | Where the connect went |
|---|---|---|---|---|
| 11 rollouts | 205 | 0 | 0 | nowhere: no SYN left the caller |
| 11 rollouts | 5 | 0 | changing from 1 to 0 within the sample | nowhere |
| 11 rollouts | 70 | 1, the new endpoint, ready for less than 500 ms | 0 | nowhere |
| 11 rollouts | 5 | 1 | changing from 0 to 1 within the sample | nowhere |
| 8 forced hand-overs | 84, 2, 41 and 1 | as the four rows above | as above | nowhere |

No pod's counter with a result other than `ok` moved within a second of a failed call.
No failed call has another verdict.

### The experiments

Each experiment changes one thing.
A forced hand-over runs with the controller scaled to 0 and the DaemonSet's update strategy at `OnDelete`: the test deletes one server's pod, waits, and deletes the other server's pod.
All experiments of this table ran on Cilium.

| Experiment | Rounds | Rounds with an API gap | Rounds that lost calls | Failed calls |
|---|---|---|---|---|
| Rollouts, nothing changed | 11, 8 adjacent | 7: 120 to 1384 ms | 6 | 285 |
| Forced hand-over, second delete when the new pod is Ready | 8 | 6: 7, 80, 170, 434, 512 and 1532 ms | 3 | 128 of 17870 |
| Forced hand-over, second delete when the new pod's endpoint is ready | 8 | 0: the new endpoint was ready 28 to 124 ms before the old one left | 0 | 0 of 17408 |
| Rollouts with `minReadySeconds: 3` on the DaemonSet | 10, 7 adjacent | 0: the new endpoint was ready 1877 to 3851 ms before the old one left | 0 | 0 of 37574 |
| Forced hand-over at pod Ready, the agent's buffer at 50 ms | 8 | 3: 91, 141 and 544 ms | 3 | 39 of 17411 |

Both changes that close the API gap removed the loss.
The last row shows that a node that follows the API faster does not lose fewer calls: it no longer skips a short gap.
With `minReadySeconds: 3` the second delete came 3018 to 3030 ms after the pod's Ready.

How long a hand-over must wait, by these numbers: the endpoint was ready at most 1941 ms after the pod.
By the code the endpoint is ready at most one probe round of 1 s plus one slice round of 1 s after `/readyz` answers 200, as long as the first probe passes.
A wait of 3 s left 1877 ms at the least.
A wait of 2 s was not run.
A new pod whose first probe fails was not measured: its endpoint turns ready later by whole probe rounds, and no fixed wait covers that.

One more number, read and not tested (K40): in 89 of 95 new pods the endpoint turned ready 1.00 to 1.02 s after the pod's log line `port passes`.
The probe loop (`runPeriod` in `internal/probe/prober.go`) and the slice loop (`sliceInterval` in `internal/gateway/serve.go`) both tick every second, and a passed probe waits for the next slice round.

### The caller's node follows the API late

Measured by `TestMeasureDataplaneLag`: one Service without a selector, and one slice that changes through not ready, ready, deleted and created (K36).

| Data plane | Change | Changes | The node shows it after |
|---|---|---|---|
| Cilium | alone | 160 | 16 to 526 ms in 159, median 239 ms; once 1255 to 1283 ms |
| Cilium, the agent's `lb-reflector-wait-time` at 50 ms | alone | 80 | 8 to 79 ms, median 46 ms |
| kube-proxy | alone, the last change 1.5 to 3 s before | 160 | 16 to 64 ms, median 34 ms |
| kube-proxy | 100 ms after a change of another slice of the same Service | 80 | median 951 ms, at most 1055 ms |

Cilium's agent buffers the events of the API for up to its `lb-reflector-wait-time`, 500 ms by default.
All changes of the node lay on one grid of 500 ms.
The node therefore skips an API gap that falls between two steps, and it stretches one that holds a step to the next step: 434 to about 500 ms, 858 to about 1000 ms, 1384 to about 1500 ms.
kube-proxy has `iptables.minSyncPeriod: 1s` in a kind cluster.
It applies a change at once when it has not applied one for a second, and otherwise one second after its last step.
The cause of the one lag of 1255 to 1283 ms on Cilium was not looked for.

### kindnet: the same gap costs one or two calls

Ten rollouts and eight forced hand-overs of the investigation on kindnet, without a change.
The columns are those of the table for Cilium.

| Round | Order of the deletes | Adjacent for acme | /readyz 200 to pod Ready | /readyz 200 to endpoint ready | Pod Ready to the second delete | API gap | Node without backend | Failed, port 80 | Failed, port 81 |
|---|---|---|---|---|---|---|---|---|---|
| rollout 1 | w1, w2, w3, w4 | no | 809 | 1775 | 6088 | none | never | 0 | 0 |
| rollout 2 | w2, w1, w4, w3 | no | 725 | 1693 | 16222 | none | never | 0 | 0 |
| rollout 3 | w3, w1, w2, w4 | yes | 593 | 1166 | 7 | 548 | 1074..1156 | 1 | 1 |
| rollout 4 | w4, w3, w2, w1 | no | 1151 | 1278 | 6129 | none | never | 0 | 0 |
| rollout 5 | w1, w3, w4, w2 | yes | 430 | 1014 | 10 | 556 | never | 0 | 0 |
| rollout 6 | w2, w4, w3, w1 | yes | 853 | 1807 | 10 | 923 | 1048..1119 | 1 | 0 |
| rollout 7 | w2, w4, w3, w1 | yes | 915 | 1840 | 22 | 889 | 1039..1099 | 0 | 1 |
| rollout 8 | w4, w2, w3, w1 | yes | 996 | 974 | 10 | none (-53) | never | 0 | 0 |
| rollout 9 | w3, w4, w2, w1 | no | 1949 | 1989 | 22121 | none | never | 0 | 0 |
| rollout 10 | w1, w4, w3, w2 | no | 312 | 1451 | 16169 | none | never | 0 | 0 |
| hand-over 1 | w1, w3 | yes | 1900 | 1915 | 32 | none (-59) | never | 0 | 0 |
| hand-over 2 | w3, w1 | yes | 73 | 1182 | 28 | 1060 | 971..1265 | 1 | 2 |
| hand-over 3 | w1, w3 | yes | 21 | 1321 | 36 | 1236 | 789..1096 | 1 | 2 |
| hand-over 4 | w3, w1 | yes | 1288 | 1277 | 23 | none (-70) | never | 0 | 0 |
| hand-over 5 | w1, w3 | yes | 686 | 1051 | 24 | 312 | 1039..1473 | 0 | 1 |
| hand-over 6 | w3, w1 | yes | 858 | 1792 | 33 | 873 | 1082..1345 | 1 | 1 |
| hand-over 7 | w1, w3 | yes | 87 | 1232 | 20 | 1099 | 1079..1304 | 1 | 1 |
| hand-over 8 | w3, w1 | yes | 1536 | 1838 | 22 | 253 | never | 0 | 0 |

kindnet is not lossless.
Of the 13 adjacent hand-overs, 10 had an API gap.
The caller's node lost acme's backends in 8 of them, and calls failed in the same 8: 15 of 46691 calls, 6 of them in the loop on port 80 that the two rollout tests use.
The hand-over run gives wider bounds for the node because its reader had pauses of up to 447 ms.

Two things make the loss small on kindnet, and both are measured:

1. kube-proxy applies changes at most once a second.
   A deletion and a readiness less than a second apart are often applied in one step, and the node never has no backend: rollout 5 with a gap of 556 ms, hand-over 8 with 253 ms.
2. A connect to a Service without a backend is not refused at once (K37).
   It is refused about a second later: 1003 to 1070 ms.
   When the node has a backend again by then, the call is answered after about a second: eight calls were, in 1039 to 1069 ms.
   Of the calls that start while the node has no backend, only one that starts in the first 40 to 160 ms is refused.

On Cilium a connect without a backend fails within 5 ms, and the loop goes on failing until the node has the new backend.

| Failed calls on kindnet | Error and duration | The node's rules at the call's start | Where the connect went |
|---|---|---|---|
| 13: 6 on port 80, 7 on port 81 | `Connection refused` after 1015 to 1070 ms | no backend, a REJECT rule | nowhere: no connection-tracking event |
| 2, on port 81, in hand-overs 2 and 3 | `download timed out` after 2002 ms | changing: neither a REJECT rule nor, in hand-over 2, a backend | to the Service address itself, not translated |

The mechanism behind the second of delay and the mechanism of the two timeouts are read, not established: no packet capture was taken, and kube-proxy's order of writing its two tables was not verified.
The two experiments that close the gap were not run on kindnet.

So the two rollout tests can fail on kindnet by the same cause, with a single lost call.
The earlier runs on kindnet that showed a sample without a ready endpoint of acme and lost nothing are what these two points predict for most hand-overs.

### The measurements of this plan

Task 1 ran the three measurements whose answers the investigation knew, on both CNIs (Review Focus 5).
The lines of the hand-overs:

```text
kindnet
measure: rollout round=1 min_ready=- order=w2,w3,w1,w4 adjacent=true pod_ready_to_delete_ms=9 pod_ready_to_endpoint_ms=-117 api_gap_ms=0 overlap_ms=143 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=2 min_ready=- order=w1,w4,w2,w3 adjacent=false pod_ready_to_delete_ms=22047 pod_ready_to_endpoint_ms=334 api_gap_ms=0 overlap_ms=21732 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=3 min_ready=- order=w4,w2,w1,w3 adjacent=true pod_ready_to_delete_ms=11 pod_ready_to_endpoint_ms=914 api_gap_ms=885 overlap_ms=- node_empty_ms=1067..1130 failed_80=1 failed_81=1 errors=Connection_refused=2
measure: handover round=1 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=19 pod_ready_to_endpoint_ms=679 api_gap_ms=633 overlap_ms=- node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: handover round=2 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=28 pod_ready_to_endpoint_ms=235 api_gap_ms=190 overlap_ms=- node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: handover round=3 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=23 pod_ready_to_endpoint_ms=1134 api_gap_ms=1094 overlap_ms=- node_empty_ms=1013..1070 failed_80=0 failed_81=1 errors=Connection_refused=1

Cilium
measure: rollout round=1 min_ready=- order=w3,w4,w1,w2 adjacent=false pod_ready_to_delete_ms=14158 pod_ready_to_endpoint_ms=366 api_gap_ms=0 overlap_ms=13826 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=2 min_ready=- order=w3,w1,w2,w4 adjacent=true pod_ready_to_delete_ms=11 pod_ready_to_endpoint_ms=280 api_gap_ms=249 overlap_ms=- node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=3 min_ready=- order=w1,w2,w4,w3 adjacent=false pod_ready_to_delete_ms=20136 pod_ready_to_endpoint_ms=1242 api_gap_ms=0 overlap_ms=18918 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: handover round=1 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=17 pod_ready_to_endpoint_ms=923 api_gap_ms=887 overlap_ms=- node_empty_ms=970..1033 failed_80=10 failed_81=43 errors=Host_is_unreachable=53
measure: handover round=2 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=19 pod_ready_to_endpoint_ms=416 api_gap_ms=377 overlap_ms=- node_empty_ms=469..540 failed_80=4 failed_81=22 errors=Host_is_unreachable=26
measure: handover round=3 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=19 pod_ready_to_endpoint_ms=-870 api_gap_ms=0 overlap_ms=909 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-

Cilium, with E2E_MEASURE_MIN_READY=3
measure: rollout round=1 min_ready=3 order=w3,w1,w2,w4 adjacent=true pod_ready_to_delete_ms=3022 pod_ready_to_endpoint_ms=739 api_gap_ms=0 overlap_ms=2302 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=2 min_ready=3 order=w1,w2,w4,w3 adjacent=false pod_ready_to_delete_ms=33184 pod_ready_to_endpoint_ms=-1426 api_gap_ms=0 overlap_ms=34636 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=3 min_ready=3 order=w4,w2,w1,w3 adjacent=true pod_ready_to_delete_ms=3024 pod_ready_to_endpoint_ms=111 api_gap_ms=0 overlap_ms=2932 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=4 min_ready=3 order=w1,w2,w3,w4 adjacent=false pod_ready_to_delete_ms=13987 pod_ready_to_endpoint_ms=424 api_gap_ms=0 overlap_ms=13577 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-

Cilium, with E2E_MEASURE_HANDOVER_WAIT=slice-ready
measure: handover round=1 wait=slice-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=1682 pod_ready_to_endpoint_ms=1665 api_gap_ms=0 overlap_ms=115 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: handover round=2 wait=slice-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=928 pod_ready_to_endpoint_ms=910 api_gap_ms=0 overlap_ms=35 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: handover round=3 wait=slice-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=176 pod_ready_to_endpoint_ms=167 api_gap_ms=0 overlap_ms=26 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
```

These lines have the form of Task 1's first commit, without the key `gap_at`, which a later commit added.

| What the investigation knew | What these runs showed |
|---|---|
| Every round with failed calls is adjacent and has an API gap (K33) | the same, in four lossy rounds: gaps of 885 and 1094 ms on kindnet, 887 and 377 ms on Cilium |
| An adjacent round with a gap can lose nothing, when the node never is without a backend | three such rounds: 633 and 190 ms on kindnet, 249 ms on Cilium |
| `minReadySeconds: 3` leaves no gap (K33) | 4 rollouts, 2 adjacent: no gap, no failed call of 15919, overlap 2302 and 2932 ms |
| A hand-over that waits for the endpoint leaves no gap (K33) | 3 hand-overs: no gap, no failed call of 7187, overlap 26 to 115 ms |
| A failed call on Cilium: `Host is unreachable`; on kindnet: `Connection refused` after about 1 s (K37) | 79 and 3 such calls; the three on kindnet took 1011 to 1023 ms |
| A lone change reaches kube-proxy's rules after 16 to 64 ms (K36) | upper bounds of 16 to 50 ms in 40 changes |
| A change 100 ms after another reaches them after a second (K36) | 80 changes: median 937.5 ms, at most 983 ms; 16 of them shorter |
| A lone change reaches Cilium's map after 16 to 526 ms (K36) | upper bounds of 8 to 487 ms in 40 changes |

The gate's lines of the same measurements are under [The measurements of the gate](#the-measurements-of-the-gate).

### The two rollout tests while this plan ran

Finding 1 was not remedied then, so `TestRolloutLosesNoCall` and `TestRolloutWaitsForADownNode` could fail by it.
The table holds every run of the two tests in this plan that logged its hand-over, from the tests' `measure: rollout test=` lines.
Times are in ms.

| Run | CNI | Test | Order of the deletes | Adjacent for acme | Pod Ready to the second delete | Pod Ready to endpoint ready | API gap | Failed calls to acme | Verdict |
|---|---|---|---|---|---|---|---|---|---|
| Task 1, first run | kindnet | `TestRolloutLosesNoCall` | w2, w3, w1, w4 | yes | 15 | -114 | none | 0 | pass |
| Task 1, first run | kindnet | `TestRolloutWaitsForADownNode` | w4, w2, w3, w1 | yes | 7 | 1695 | 1671 | 0 | pass |
| Task 1, first run | Cilium | `TestRolloutLosesNoCall` | w3, w4, w2, w1 | no | 23048 | 887 | none | 0 | pass |
| Task 1, first run | Cilium | `TestRolloutWaitsForADownNode` | w4, w2, w3, w1 | yes | 6 | 306 | 273 | 5 of 1460 | fail |
| Task 1, second run | Cilium | `TestRolloutLosesNoCall` | w1, w4, w2, w3 | no | 22281 | 231 | none | 0 | pass |
| Task 1, second run | Cilium | `TestRolloutWaitsForADownNode` | w4, w2, w1, w3 | yes | 8 | 1380 | 1351 | 15 of 1513 | fail |
| Task 1, third run | Cilium | `TestRolloutLosesNoCall` | w2, w4, w3, w1 | yes | 6 | 1329 | 1306 | 10 of 808 | fail |
| Task 1, third run | Cilium | `TestRolloutWaitsForADownNode` | w4, w2, w1, w3 | yes | 8 | 485 | 460 | 5 of 1473 | fail |
| A later run, after the review's fixes | kindnet | `TestRolloutLosesNoCall` | w3, w4, w2, w1 | no | 18238 | 824 | none | 0 | pass |
| A later run, after the review's fixes | kindnet | `TestRolloutWaitsForADownNode` | w4, w1, w2, w3 | no | 6336 | 1362 | none | 0 | pass |
| The gate | kindnet | `TestRolloutLosesNoCall` | w1, w3, w4, w2 | yes | 8 | 876 | 851 | 0 of 780 | pass |
| The gate | kindnet | `TestRolloutWaitsForADownNode` | w4, w2, w3, w1 | yes | 9 | -243 | none | 0 of 1520 | pass |
| The gate | Cilium | `TestRolloutLosesNoCall` | w1, w4, w2, w3 | no | 18816 | 333 | none | 0 of 790 | pass |
| The gate | Cilium | `TestRolloutWaitsForADownNode` | w4, w1, w2, w3 | no | 6796 | -455 | none | 0 of 1482 | pass |

Every run that lost calls was adjacent and had an API gap, and no run without a gap lost a call.
On kindnet the down-node test passed once with a gap of 1671 ms, in which the caller's node held no backend of acme for 1009 to 1061 ms.
In the gate both tests passed on both CNIs: on Cilium neither rollout was adjacent, and on kindnet one had no gap and the other a gap of 851 ms without a lost call.
Of the eight runs on Cilium in this table, four were adjacent, and all four lost calls.

Five more runs of `TestRolloutLosesNoCall` are not in the table, four on Cilium and one on kindnet.
They were made to show the paths on which the line says `unavailable`, and they printed it so.
Four of them lost no call.
One on Cilium lost 10 of its 786 calls to acme and failed.
Its hand-over is not on record with the line's numbers.
The test's samples, one a second, show worker-1's pod taken right after worker-3's, and no ready endpoint of acme in the second of the failed calls.

### The remedy

The maintainer decided on 2027-01-01 that a pod reports Ready only when the endpoints of its sites are written with a probe result.
That is candidate B of the [open points](#open-points-for-the-maintainer).
It is built in, without a switch and without `minReadySeconds` (C97).

A pod now waits, after its takeover has allowed readiness, for the first probe results of every site of which it holds a peer (C96).
It reports Ready after a slice sync that carries them.
A failed probe is a result too, and the wait ends after 4 s with the defaults.

`TestRolloutHandsOverBetweenASitesServers` is the test of it (C98).
It forces the order of a rollout that lost calls, four times in a row: the pod on one server of acme is replaced, and the pod on the other server is deleted as soon as the first new pod is Ready.
No call to acme may fail, and the API may not show acme without a ready endpoint.

**Before the remedy** the test ran on Cilium on 2027-01-01 and 2027-01-02.

| Run | Rounds | Rounds that lost calls | API gap in them, ms | Failed calls, port 80 and port 81 |
|---|---|---|---|---|
| Second run of the test | 4 | 2 | 698, 1766 | 5 and 21, 19 and 81 |
| The measurement, two rounds | 2 | 2 | 1004, 574 | 9 and 38, 5 and 19 |
| Third run of the test | 4 | 4 | 931, 632, 1500, 636 | 9 and 41, 10 and 36, 14 and 55, 4 and 19 |
| Fourth run, with the recorder of the API alone | 4 | 2 | 279, 931 | 5 and 18, 10 and 41 |
| The measurement, one round | 1 | 1 | 438 | 5 and 18 |

Together 11 of 15 rounds lost calls.
The first run of the test is left out: other load on the machine ended it in its second round.
In the first three runs the test also read the caller's node, and the reader went without a sample for too long in the first and the second of them.
The test therefore reads the API alone, as the two rollout tests do (C91).
The lines of the fourth run:

```text
measure: handover round=1 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=25 pod_ready_to_endpoint_ms=325 api_gap_ms=279 gap_at=00:34:08.406 overlap_ms=- node_empty_ms=- failed_80=5 failed_81=18 errors=Host_is_unreachable=23
measure: handover round=2 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=22 pod_ready_to_endpoint_ms=-146 api_gap_ms=0 gap_at=- overlap_ms=194 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=3 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=28 pod_ready_to_endpoint_ms=972 api_gap_ms=931 gap_at=00:35:38.614 overlap_ms=- node_empty_ms=- failed_80=10 failed_81=41 errors=Host_is_unreachable=51
measure: handover round=4 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=39 pod_ready_to_endpoint_ms=-629 api_gap_ms=0 gap_at=- overlap_ms=698 node_empty_ms=- failed_80=0 failed_81=0 errors=-
```

**With the remedy** the test and the two rollout tests ran once together on Cilium, on 2027-01-02, and all three passed.
The pods did not write their own slice of the UDP Service yet in that run.
The lines:

```text
measure: rollout test=TestRolloutLosesNoCall order=w2,w4,w1,w3 adjacent=true pod_ready_to_delete_ms=9 pod_ready_to_endpoint_ms=-1973 api_gap_ms=0 gap_at=- overlap_ms=2009 node_empty_ms=- failed=0
measure: rollout test=TestRolloutWaitsForADownNode order=w4,w2,w3,w1 adjacent=true pod_ready_to_delete_ms=13 pod_ready_to_endpoint_ms=-1833 api_gap_ms=0 gap_at=- overlap_ms=1885 node_empty_ms=- failed=0
measure: handover round=1 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=18 pod_ready_to_endpoint_ms=-1744 api_gap_ms=0 gap_at=- overlap_ms=1783 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=2 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=33 pod_ready_to_endpoint_ms=-710 api_gap_ms=0 gap_at=- overlap_ms=760 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=3 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=34 pod_ready_to_endpoint_ms=-1497 api_gap_ms=0 gap_at=- overlap_ms=1559 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=4 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=26 pod_ready_to_endpoint_ms=-1533 api_gap_ms=0 gap_at=- overlap_ms=1591 node_empty_ms=- failed_80=0 failed_81=0 errors=-
```

All six hand-overs were adjacent for acme, and both rollouts took acme's two servers one right after the other.
In each, acme's new endpoint was ready 710 to 1973 ms before its pod, and the two endpoints of acme overlapped for 760 to 2009 ms.
The call loops of the forced hand-overs made 8649 calls, 1800 on port 80 and 6849 on port 81, and none failed.
By the odds of the runs before, 4 of 15 rounds without a loss, four such rounds in a row come by chance in about 1 of 200 runs.
That is reasoned, and it treats the rounds as independent.

On kindnet the three tests ran in [the gate of the two remedies](#the-gate-of-the-two-remedies), with both remedies, and no call to acme failed there either.

## Finding 2: a call fails right after the calls have settled

### The cause

Established by the investigation, on both CNIs (K39, K41):

1. The settle step of `awaitFailover` ended on two observations: the API shows the gone pod's slice deleted or not ready, and N calls in a row answered.
   Neither says that the caller's node has stopped sending connects to the gone pod.
2. The caller's node follows the API late (K36).
   From the API's change until the node's drop, the window, each connect still goes to a gone pod with the gone pods' share of the backends.
   That share is one in two in every use of the helper.
3. A connect to a gone pod fails by the kind of the pod.
   A paused pod does not answer, and the call times out after 2 s.
   A pod that has withdrawn from the site refuses, and the call fails with `Connection reset by peer` (`Proxy.admit` in `internal/proxy/proxy.go`).
4. N answered calls in a row inside the window say no more than (1/2)^N.
   When they all happen to reach a live pod, the step ends inside the window, and one of the next calls goes to the gone pod.

The failure is a weakness of the test's step and no loss of the product: the calls that fail are sent to a pod that the API has already taken out.
For the one original run, on Cilium and without a recorder, the level is "likely": see [The original run](#the-original-run).

### The six uses of the helper

| Test, step | Site | Fault | Slice change | Backends on the caller's node at the change | Calls in a row, calls after |
|---|---|---|---|---|---|
| `TestNodeOutageStopsCalls` | acme | worker-1 paused | deleted by another gateway pod | 1 live, 1 paused | 3, 20 |
| `TestZoneOutageKeepsRedundantSites` | acme | zone-b paused | deleted | 1 live, 1 paused | 3, 20 |
| `TestTwoInterfacesSurviveAZone` | dual | zone-b paused | deleted | 1 live, 1 paused | 3, 20 |
| `TestCrosswiseHostsSurviveAZoneAndAHost`, zone outage | crosswise | zone-b paused | deleted, on two nodes | 2 live, 2 paused | 5, 20 |
| `TestCrosswiseHostsSurviveAZoneAndAHost`, host kill | crosswise | host E killed | not ready: the pod withdraws | 1 live, 1 withdrawn | 3, 20 |
| `TestPacketLossLetsGoAndRecovers` | acme | packets to worker-1 dropped | not ready | 1 live, 1 withdrawn | 3, 0 |

### The mechanism in one run

Cilium, the host kill of the crosswise scenario, with the default buffer.
No call after the settle failed in this run; it shows how close the step came.

| Time | Source | Event |
|---|---|---|
| 11:58:47.260 | test | host E killed |
| 11:58:54.877 | pod's log | worker-1's pod: `port stopped passing` for both ports; the pod refuses from here |
| 11:58:55.468 | calls, flows | the background loop's first `Connection reset by peer`, with an RST from worker-1's pod |
| 11:58:55.889 | API | worker-1's slice of crosswise is not ready, 1012 ms after the pod stopped |
| 11:58:56.036 | test | the poll sees the slice not ready, 147 ms after the API; settle call 1 answers `remote-f wg1` |
| 11:58:56.121 | test | settle call 2 answers |
| 11:58:56.197 | calls | the loop's last reset by worker-1's pod, 308 ms after the API |
| 11:58:56.200 | test | settle call 3 answers |
| 11:58:56.254 to 11:58:56.292 | node | the node drops worker-1's pod, 365 to 403 ms after the API |
| 11:58:56.276 | test | settled after 3 calls in a row; call 1 of 20 answers |

The three settle calls ran while the caller's node still sent every second connect to the pod that refused.
The settle ended inside the sample of the node that first showed the drop.

### A failed call with every boundary

kindnet, `TestTwoInterfacesSurviveAZone`'s sequence, without any change.
The investigation ran it 30 times with the recorder.
The window was about a second in 28 runs (992 to 1225 ms) and short in 2.
In the 28, a settle call inside the window timed out in 21 and carried the settle past the window.
The settle passed inside the window in 7, and a call after it failed in 6 of the 7.

| Time | Source | Event |
|---|---|---|
| 13:41:15.380 | test | zone-b paused |
| 13:41:26.561 | API | worker-3's slice of acme is deleted |
| 13:41:26.566 | API | worker-3's slice of dual is deleted, 11.2 s after the fault: the window starts |
| 13:41:26.584 | API | worker-4's slice of other is deleted |
| 13:41:26.638 | test | the poll sees dual's slice gone, 72 ms later; settle calls 1 to 3 answer, each sent to worker-1's pod |
| 13:41:27.043 | test | settled, 477 ms after the API; calls 1 and 2 of 20 answer, sent to worker-1's pod |
| 13:41:27.334 | test | call 3 of 20 fails after 2145 ms: `wget: download timed out` |
| 13:41:27.472 | connection tracking | that connect was sent to worker-3's paused pod, 906 ms after the API |
| 13:41:27.648 to 13:41:27.726 | node | kube-proxy's rules of dual lose worker-3's pod, 1082 to 1160 ms after the API |

In all six runs, the connection-tracking event of the failed call names worker-3's paused pod, 614 to 906 ms after the API's deletion and before the rules dropped it.

Why the window of dual is a second on kindnet: one call of the gateway (`epslices.DeletePod`) deletes a dead member's slices in the order of their names, 2 to 13 ms apart.
kube-proxy applies the first at once and the others a second later (K36).
Acme's slice comes first by name, and dual's follows.

### The experiments

| Experiment | Runs | Window | Settle passed inside the window | Runs with a failed call after the settle |
|---|---|---|---|---|
| kindnet, the two-interface sequence, nothing changed | 30 | 992 to 1225 ms in 28, at most 81 ms in 2 | 7 | 6: 6 calls, each timed out |
| kindnet, the same with kube-proxy's `iptables.minSyncPeriod` at 100 ms | 10 | 113 to 387 ms | 0 | 0 |
| Cilium, the host kill of the crosswise scenario, nothing changed | 10 | 0 to 406 ms | 1: all 3 counted calls started before the node's drop and were answered | 0 |
| Cilium, the same with the agent's `lb-reflector-wait-time` at 2 s | 6 | 596 to 1934 ms | 3 | 3: 18 calls, each reset |
| Cilium, 40 more faults of the other uses, and kindnet, 40 more | 80 | Cilium 11 to 527 ms; kindnet 0 to 1109 ms | | 0 |

In the three lossy runs with the 2 s buffer, the caller's SYNs that left its node went to worker-1's withdrawn pod only: 36, 4 and 51, which is the number of failed calls of the test and the loop together.
That pod's counter `dialin_proxy_connections_total{result="no-peer"}` rose by 33, 3 and 49.
No counter of a live pod with a result other than `ok` moved in any run.
In all 142 faults, the experiments included, no connect went to a gone pod after the sample of the node that showed the drop.

One of the 2 s runs repeats the pattern of the original run: settled 347 ms after the slice's change with 3 calls in a row and no miss, call 1 of 20 answered, and call 2 was reset 419 ms after the change, 800 ms before the node's drop.

Both experiments were undone in the cluster that ran them, and no value of them entered the repository.

One more thing the step does not see (K39): a pod that withdraws refuses connections from about 1.0 s before its slice turns not ready in the API, 1004 to 1016 ms in 35 of 40 withdrawals.
The slice follows at the pod's next slice round.
The loops' calls that the node sent to that pod in this second were reset.
That second lies before the step, as before: the loops in the background log those calls, and no test asserts on them.

### The node step

`awaitFailover` now has three steps:

1. **The slice step.**
   The slice of every faulty node for the site is deleted or not ready within 15 s of the fault (C73).
   The step lists the site's slices every 50 ms (C87).
2. **The node step.**
   The caller's node holds none of the gone pods as a backend of the site's Service, within 3 s of the last slice's change (C85).
   A reader on the node gives the backends (C89).
   A gone address that no sample of the reader ever showed fails the step at once (C86).
3. **The calls.**
   N calls in a row answer from the servers that are left, within 5 s of the last slice's change, and then every further call answers (C73, C88).

The calls count only after the node has dropped the gone pods, so they no longer have to outlast the window.
C73's 15 s and 5 s are unchanged, so a failover still ends within 20 s.

The proof, from Task 2's runs (C94):

| Run | CNI | Change to the cluster or the tree | Runs | Failed |
|---|---|---|---|---|
| The crosswise test, before the node step | Cilium | the agent's buffer at 2 s | 6 | 5: each at "host kill: call 1 of 20 after the settle", four reset and one `Invalid argument` |
| The crosswise test, with the node step | Cilium | the agent's buffer at 2 s | 10 | 0 |
| The five tests of the six uses, with the node step | Cilium | none | 1 each | 0 |
| The two-interface test, the node step taken out of the tree | kindnet | none | 10 | 4: "zone outage: call 1 of 20" three times and "call 2 of 20" once, each timed out |
| The two-interface test, with the node step | kindnet | none | 30 | 0 |
| The five tests of the six uses, with the node step | kindnet | none | 1 each | 0 |

The tree without the node step was not committed, and the buffer was removed again in the same task.
With the buffer at 2 s the ten passing runs logged windows with upper bounds of 24 to 1872 ms.
No run ended at the step's limit of 3 s.

The step can fail, shown once each on Cilium (Review Focus 1 and 2):

- With the address of a live server in place of the gone pod's, the step failed at its deadline.
  Its message names the address, the node and the newest sample: "the caller's node is not seen to drop the gone pods 10.244.4.76 of acme within 3s of the last slice being deleted: cloud-dialin-cilium-worker2 still holds 10.244.4.76 as a backend of acme at the deadline".
- With an address that no sample shows, 192.0.2.1, the step failed at once: "no sample of the reader of cloud-dialin-cilium-worker2's backends (cilium) showed 192.0.2.1 as a backend of acme, so it cannot tell when the node dropped it (C86)".

Both edits were removed again and not committed.

A later commit made the helper return what its reader could not do: a reader that cannot start, or that stops while the step waits, fails the test with that reason ("test: the failover helper returns what its reader could not do").
Both paths were shown once each on kindnet, with an edit that was removed again.

### The window per use and CNI

The investigation counted the window from the API's watch event to the node's drop.
The `measure: window` lines count from the stamp of the slice step's poll, which is taken when its list has returned.
A line therefore reads shorter by up to 50 ms plus one list's time, and a negative number means that the node was ahead of that stamp (C87).
All values are in ms.

Cilium:

| Use | Investigation, from the watch event | Task 2's run of all uses | The gate |
|---|---|---|---|
| `TestNodeOutageStopsCalls` | 278..498 in one run of 10 rounds; any value up to about 530 between runs | -79..3 | 328..408 |
| `TestZoneOutageKeepsRedundantSites` | not measured apart | -89..-3 | -54..22 |
| `TestTwoInterfacesSurviveAZone` | 63..524 in 10 runs | -65..16 | 226..304 |
| `TestCrosswiseHostsSurviveAZoneAndAHost`, zone outage | 11..527 in 10 runs | worker-3 388..469, worker-4 221..302 | worker-3 354..434, worker-4 354..434 |
| the same, host kill | 0..406 in 10 runs | 182..262 | 284..362 |
| `TestPacketLossLetsGoAndRecovers` | 84..151 in one run of 10 rounds; any value up to about 530 between runs | -99..-12 | 142..220 |

kindnet:

| Use | Investigation, from the watch event | Task 2's run of all uses | A later run | The gate |
|---|---|---|---|---|
| `TestNodeOutageStopsCalls` | 0..101 in 10 rounds | -96..-67 | 1..42 | -49..-17 |
| `TestZoneOutageKeepsRedundantSites` | not measured: derived as short | -6..25 | 885..927 | -17..11 |
| `TestTwoInterfacesSurviveAZone` | 992..1225 in 28 of 30 runs, 0..81 in 2 | 1010..1047 | 890..923 | 1012..1051 |
| `TestCrosswiseHostsSurviveAZoneAndAHost`, zone outage | 916..1109 in 10 runs | worker-3 1025..1066, worker-4 636..664 | worker-3 970..999, worker-4 970..999 | worker-3 997..1033, worker-4 949..985 |
| the same, host kill | 0..101 in 10 runs | -40..-6 | -34..-3 | -47..-13 |
| `TestPacketLossLetsGoAndRecovers` | 0..102 in 10 rounds | -36..-5 | -46..-16 | -9..21 |

The later run is the run on kindnet after the review's fixes, on the code of the gate.

Three observations of these runs differ from what the investigation gave, and the logs win:

- **Acme's window in a zone outage on kindnet.**
  The investigation did not measure it and derived it as short, because acme's slice was the first deleted in 18 of 20 zone outages.
  The later run measured 885..927 ms once; Task 2's run and the gate measured it short, at -6..25 and -17..11 ms.
  So a window of about a second occurs in that use as well.
- **Two classes on kindnet.**
  K41 gives 0 to 102 ms for a slice that changes alone and 916 to 1225 ms after another change.
  Task 2's 30 runs of the two-interface test logged 29 windows with upper bounds of 917 to 1044 ms and one of 540..568 ms.
  Its run of all uses logged 636..664 ms for worker-4 in the zone outage of the crosswise test.
  Windows between the two classes occur.
- **The 2 s buffer on Cilium.**
  K41 gives 596 to 1934 ms from six runs.
  Of Task 2's ten host-kill windows under that buffer, four had upper bounds below 160 ms: -56..24, -41..35, 72..152 and 76..158.
  The zone-outage windows of the same runs all had upper bounds of 828 ms or more.
  Why is not determined.

### The original run

The level is "likely", not "established".
The run cannot be read again: it had no recorder.
Its numbers fit the window measured with the default buffer: the reset came about 0.3 s after the slice's change, and the host kill's windows were 0 to 406 ms in 10 runs.
A reset can only come from the withdrawn pod: no live pod refused a connection in any run.
That pod gets connects only while the caller's node holds it.
With the default buffer the failure did not show in 50 faults on Cilium.
Three times all counted settle calls ran inside the window, and once a call after the settle started inside it and was answered.
A rough estimate from an even spread of the window up to 500 ms and of the poll up to 250 ms gives 2 to 3 runs in 100 for the host kill; it is reasoned and not measured.

## The two runs of the CI runner on 2026-12-28

Two runs of the e2e job on the CI runner passed tests that had failed on the machine of the gate, and failed one that had passed.
Both ran the code before this plan, so they have no `measure:` line.

| Run | Job | Result |
|---|---|---|
| 52207794253 | Cilium | 18 of 18 pass |
| 52207816084 | Cilium | 18 of 18 pass |
| 52207816084 | kindnet | 17 pass; `TestTwoInterfacesSurviveAZone` fails |

**The rollouts on Cilium lost nothing because three of the four had no adjacent hand-over** (K38):

| Run | Test | Order of the deletes | Adjacent for acme | Calls to acme |
|---|---|---|---|---|
| 52207794253 | `TestRolloutLosesNoCall` | w3, w2, w4, w1 | no | 799 ok |
| 52207794253 | `TestRolloutWaitsForADownNode` | w4, w1, w2, w3 | no | 1412 ok |
| 52207816084 | `TestRolloutLosesNoCall` | w1, w4, w3, w2 | no | 771 ok |
| 52207816084 | `TestRolloutWaitsForADownNode` | w4, w1, w3, w2 | yes | 1539 ok |

A rollout without an adjacent hand-over cannot lose a call to acme by this cause.
The fourth was adjacent and lost nothing.
Its log samples once a second and cannot show whether the API had a gap: worker-1's new pod turned Ready, its slice turned ready and worker-3's pod went, all between two samples.
Of the 16 adjacent hand-overs of the investigation on Cilium without a change, 7 lost nothing: 3 without an API gap, and 4 with a gap that the node skipped.
The four rollouts of the earlier runs on the machine of the gate were all adjacent.
With four nodes a plain rollout is adjacent for acme in one case of two, and the down-node test in two of three, because the returned node goes first.

**The failure on kindnet is finding 2.**
The job's log reads: the slice deleted 10.3 s after the fault, settled 0.2 s after the deletion with 3 calls in a row and no miss, then "zone outage: call 2 of 20 after the settle" with `wget: download timed out`.
That is the sequence of the six failed runs above, line for line.
The CI log has no API events, so the connect's target is not on record for that run.

Whether the CI runner changes the odds of an API gap, for example through a later pod Ready, is not determined.
The rollout tests now log their hand-over, so a run of the CI runner on this branch shows it.

## Finding 3: a returning node

### What the measurement does

`TestMeasureReturningNode` repeats the scenario of `TestRolloutWaitsForADownNode`: worker-4 is paused, a rollout starts while it is down, and worker-4 is unpaused about 61 s later.
Five sites run call loops throughout: acme, other, and the three pair sites of C92.
Site other has one server, worker-4.
Each pair site has one server on worker-4 and one on another node, so each has a peer on the returning node.
The measurement asserts the end state only: after the rollout every peer of the five sites answers within 240 s (C93).

Task 3 ran six rounds per CNI, twelve in all.
All twelve passed.
Every peer answered at most 199.7 s after the return and at most 146.7 s after the rollout's end.

### The two forms of the line

The lines of Task 3's twelve rounds have the **old form**: `next`, `next_after_ms` and `both_down_ms` stand on every site's line and describe the round.
`both_down_ms` there is the time in which neither worker-4 nor `next` had a Ready gateway pod, counted from the deletion of `next`'s pod.
On the line of a site whose servers are not worker-4 and `next`, that number says nothing about the site.

A later commit ("test: the returning node's line holds the site's own numbers") gave the lines the **new form**, which the gate's runs print:

```text
measure: returning-next round=<i> next=<worker-N|-> next_after_ms=<n|->
measure: returning round=<i> site=<name> servers=<worker-N,..> both_down_ms=<n> api_gap_ms=<n> node_empty_ms=<lo>..<hi> failed_pause=<n> failed_return=<n> calls=<n>
```

In the new form `both_down_ms` is the site's own number: the time between the return and the round's end in which none of the site's servers had a Ready gateway pod.
`api_gap_ms`, `node_empty_ms`, `failed_pause`, `failed_return` and `calls` mean the same in both forms and are the site's own.
`failed_pause` counts the failed calls from the pause to the return, and `failed_return` those from the return to the round's end.

One line of each form, both of the site of `next`, both on kindnet:

```text
old form, Task 3, round 2
measure: returning round=2 site=pair-w2 servers=worker-4,worker-2 next=worker-2 next_after_ms=6165 both_down_ms=15892 api_gap_ms=15833 node_empty_ms=14745..14822 failed_pause=4 failed_return=9 calls=2200

new form, a later run on the code of the gate, round 1
measure: returning-next round=1 next=worker-2 next_after_ms=6600
measure: returning round=1 site=pair-w2 servers=worker-4,worker-2 both_down_ms=14336 api_gap_ms=10503 node_empty_ms=10256..10321 failed_pause=5 failed_return=12 calls=1315
```

The tables below say for every number which form it comes from.

### The rounds

From the old-form lines of Task 3, one row a round.
The last three columns come from the raw events of the same runs.
Times are in ms after the return unless a unit is given.

kindnet:

| Round | `next` | `next_after_ms` | worker-4 and `next` both without a Ready pod (`both_down_ms`, old form) | worker-4's new pod Ready | Rollout done | Every peer answered |
|---|---|---|---|---|---|---|
| 1 | worker-3 | 5237 | 15780 | 21018 | 50.0 s | 53.6 s |
| 2 | worker-2 | 6165 | 15892 | 43022 | 72.0 s | 141.6 s |
| 3 | worker-3 | 37027 | 0 | 37007 | 76.0 s | 148.3 s |
| 4 | worker-2 | 6193 | 12462 | 27040 | 52.0 s | 59.6 s |
| 5 | worker-1 | 6163 | 14118 | 41006 | 70.0 s | 131.6 s |
| 6 | worker-3 | 6200 | 14074 | 21023 | 54.0 s | 199.7 s |

Cilium:

| Round | `next` | `next_after_ms` | worker-4 and `next` both without a Ready pod (`both_down_ms`, old form) | worker-4's new pod Ready | Rollout done | Every peer answered |
|---|---|---|---|---|---|---|
| 1 | worker-1 | 6171 | 13996 | 21017 | 52.0 s | 68.7 s |
| 2 | worker-2 | 6195 | 14384 | 22050 | 48.0 s | 194.7 s |
| 3 | worker-1 | 21026 | 0 | 21017 | 64.0 s | 66.7 s |
| 4 | worker-3 | 6184 | 14833 | 21018 | 52.0 s | 61.7 s |
| 5 | worker-1 | 5275 | 12876 | 21045 | 50.0 s | 194.7 s |
| 6 | worker-3 | 6254 | 15784 | 22039 | 52.0 s | 61.7 s |

**On both CNIs the DaemonSet took the next node while worker-4 had no ready pod, in 5 of 6 rounds each.**
It took `next` 5237 to 6200 ms after the return on kindnet and 5275 to 6254 ms on Cilium.
That was 14.8 to 36.9 s before worker-4's new pod was Ready.
Neither of the two nodes had a Ready pod for 12462 to 15892 ms on kindnet and 12876 to 15784 ms on Cilium.
In round 3 of each CNI it waited: it took `next` 20 ms and 10 ms after worker-4's new pod was Ready.

Fact K42 of the plan said that the DaemonSet does this on kindnet and waits on Cilium.
The measurement does not confirm a difference between the CNIs, and the plan's K42 now says so.
The two runs on Cilium that the earlier text rested on can have been the one round in six; that is reasoned.

### Every pair site of every round

From the old-form lines of Task 3: `api_gap_ms`, `node_empty_ms`, `failed_pause`, `failed_return` and `calls` are the site's own in both forms.
The last column comes from the raw events: the time after the return at which the site's endpoint on worker-4's new pod was first ready.

kindnet:

| Round | Site | Its other server is | `api_gap_ms` | `node_empty_ms` | `failed_pause` | `failed_return` | `calls` | Endpoint on worker-4's new pod first ready |
|---|---|---|---|---|---|---|---|---|
| 1 | pair-w1 | | 0 | 0..0 | 5 | 0 | 1454 | 21952 |
| 1 | pair-w2 | | 0 | 0..0 | 5 | 0 | 1455 | 14942 |
| 1 | pair-w3 | `next` | 9664 | 8614..8679 | 5 | 5 | 1366 | 14947 |
| 2 | pair-w1 | | 0 | 0..0 | 6 | 6 | 2251 | 16111 |
| 2 | pair-w2 | `next` | 15833 | 14745..14822 | 4 | 9 | 2200 | 27106 |
| 2 | pair-w3 | | 0 | 0..0 | 5 | 0 | 2328 | 27111 |
| 3 | pair-w1 | | 0 | 0..0 | 5 | 0 | 2315 | 17857 |
| 3 | pair-w2 | | 0 | 0..0 | 5 | 0 | 2314 | 17864 |
| 3 | pair-w3 | `next`, taken after the wait | 0 | 0..0 | 5 | 0 | 2313 | 17875 |
| 4 | pair-w1 | | 0 | 0..0 | 6 | 10 | 1453 | 16127 |
| 4 | pair-w2 | `next` | 9916 | 9428..9491 | 5 | 15 | 1383 | 16132 |
| 4 | pair-w3 | | 52 | 0..0 | 5 | 0 | 1529 | 27123 |
| 5 | pair-w1 | `next` | 9655 | 9459..9536 | 6 | 12 | 1968 | 15843 |
| 5 | pair-w2 | | 13887 | 13300..13368 | 6 | 11 | 2032 | 130838 |
| 5 | pair-w3 | | 0 | 0..0 | 7 | 0 | 2144 | 26845 |
| 6 | pair-w1 | | 13896 | 14300..14361 | 5 | 9 | 2664 | 192092 |
| 6 | pair-w2 | | 12017 | 11165..11232 | 5 | 8 | 2702 | 33080 |
| 6 | pair-w3 | `next` | 14890 | 14578..14642 | 5 | 9 | 2662 | 38079 |

Cilium:

| Round | Site | Its other server is | `api_gap_ms` | `node_empty_ms` | `failed_pause` | `failed_return` | `calls` | Endpoint on worker-4's new pod first ready |
|---|---|---|---|---|---|---|---|---|
| 1 | pair-w1 | `next` | 9697 | 9426..9593 | 5 | 92 | 1567 | 15894 |
| 1 | pair-w2 | | 0 | 0..0 | 5 | 0 | 1571 | 15899 |
| 1 | pair-w3 | | 0 | 0..0 | 5 | 0 | 1564 | 21880 |
| 2 | pair-w1 | | 11954 | 11942..12121 | 4 | 116 | 2780 | 192179 |
| 2 | pair-w2 | `next` | 14967 | 14894..15068 | 4 | 145 | 2789 | 22174 |
| 2 | pair-w3 | | 0 | 0..0 | 4 | 0 | 2777 | 22179 |
| 3 | pair-w1 | `next`, taken after the wait | 0 | 0..0 | 5 | 0 | 1623 | 20472 |
| 3 | pair-w2 | | 0 | 0..0 | 4 | 0 | 1649 | 22016 |
| 3 | pair-w3 | | 0 | 0..0 | 4 | 0 | 1643 | 22022 |
| 4 | pair-w1 | | 0 | 0..0 | 4 | 0 | 1531 | 15978 |
| 4 | pair-w2 | | 0 | 0..0 | 4 | 0 | 1536 | 15984 |
| 4 | pair-w3 | `next` | 15771 | 15430..15606 | 5 | 150 | 1514 | 21977 |
| 5 | pair-w1 | `next` | 14038 | 14453..14642 | 5 | 140 | 2812 | 129051 |
| 5 | pair-w2 | | 15034 | 14914..15108 | 5 | 144 | 2830 | 191044 |
| 5 | pair-w3 | | 0 | 0..0 | 5 | 0 | 2810 | 15052 |
| 6 | pair-w1 | | 0 | 0..0 | 4 | 0 | 1556 | 16213 |
| 6 | pair-w2 | | 0 | 0..0 | 5 | 0 | 1545 | 16219 |
| 6 | pair-w3 | `next` | 9945 | 9935..10108 | 4 | 96 | 1560 | 16224 |

What the two tables say:

- **The site of `next` had no ready endpoint in the API for 9655 to 15833 ms on kindnet and 9697 to 15771 ms on Cilium,** in each of the ten rounds in which the DaemonSet did not wait.
  The caller's node held no backend of it for up to 14822 ms and 15606 ms.
  The gap ended when the first of the site's two new endpoints was ready: the one on worker-4's new pod, or the one on `next`'s.
- **It lost 5 to 15 calls on kindnet and 92 to 150 on Cilium.**
  The time is the same; the count differs because a failed call takes 1 to 2 s on kindnet and a few milliseconds on Cilium, where the loop then fails about ten times a second (K37).
- **A second loss, which the old `both_down_ms` cannot show.**
  In 4 of the 12 rounds a pair site that was not the site of `next` had a like gap and a like loss: kindnet round 5 (pair-w2: 13887 ms, 11 calls), kindnet round 6 (pair-w1: 13896 ms, 9 calls; pair-w2: 12017 ms, 8 calls), Cilium round 2 (pair-w1: 11954 ms, 116 calls) and Cilium round 5 (pair-w2: 15034 ms, 144 calls).
  In each the rollout took the site's other server after worker-4's new pod was Ready, as `maxUnavailable: 1` allows, but that pod did not serve the site yet: the site's peer had not come back to it.
  Checked in the raw events for kindnet round 6: worker-4's new pod was Ready at 21:05:18.440, worker-2's pod was deleted 10 ms later, and pair-w2's endpoint on worker-4 was not ready until 21:05:30.497.
  Endpoints on worker-4's new pod came back as late as 129 to 192 s after the return: see the last column.
  **A Ready gateway pod does not mean that its peers are back.**
- The old `both_down_ms` counts the pods of worker-4 and `next` only.
  It is 0 for a round in which the rollout waited, and it says nothing of a site whose endpoint on a Ready pod is not ready.
  In round 3 of each CNI it is 0 and no pair site had a gap; in the four rounds of the second loss it does not show the loss.
- In kindnet round 4, pair-w3 had a gap of 52 ms without a lost call: the rollout took worker-3 10 ms after worker-4's new pod was Ready, and pair-w3's endpoint on that pod turned ready 83 ms after the pod.
- On kindnet a pair site without an API gap still lost calls after the return: pair-w1 lost 6 in round 2 and 10 in round 4.
  The caller's node sent all 16 to worker-4's new pod, in the two rounds in which pair-w1's endpoint on that pod turned ready and then not ready again: see [The same pattern in the other rounds on kindnet](#the-same-pattern-in-the-other-rounds-on-kindnet).
  So the 5 to 15 lost calls of the site of `next` on kindnet are not, by themselves, the cost of the time without a server.

Site other and site acme, per round:

| CNI | Site | `api_gap_ms`, rounds 1 to 6 | `failed_pause`, rounds 1 to 6 | `failed_return`, rounds 1 to 6 |
|---|---|---|---|---|
| kindnet | other | 21941, 139090, 138845, 15083, 14834, 191069 | 90, 91, 86, 93, 88, 85 | 17, 98, 102, 22, 21, 127 |
| Cilium | other | 14875, 191136, 19451, 20947, 15045, 21179 | 919, 938, 1016, 948, 997, 977 | 156, 1847, 193, 209, 148, 208 |
| kindnet | acme | 0, 0, 0, 726, 0, 0 | 0 in every round | 0, 0, 0, 1, 0, 0 |
| Cilium | acme | 0, 0, 0, 0, 0, 390 | 0 in every round | 0, 0, 0, 0, 0, 5 |

Site other, with its one server on worker-4, had no ready endpoint for 14.8 to 191 s after the return.
The pause itself cost each pair site 4 to 7 calls, site other 85 to 93 calls on kindnet and 919 to 1016 on Cilium, and acme none.
That is the outage behaviour and not this finding (C93).
Acme's two gaps are finding 1 inside this measurement: the rollout that went on after the return had an adjacent hand-over for acme in kindnet round 4 (the node without a backend for 1041 to 1123 ms, 1 call) and in Cilium round 6 (415 to 582 ms, 5 calls).

### One round per CNI around the return

From the raw events of Task 3: the events of the pods of worker-4 and of `next`, and of their slices of the site of `next`.
Times are in ms after the return.

kindnet, round 2, return at 20:49:51.910, `next` is worker-2, the site is pair-w2:

| ms | Source | Event |
|---|---|---|
| -111095 | test | worker-4 paused |
| -101667 | API | worker-4's slice of pair-w2 is deleted by another gateway pod |
| -61434 | API | worker-4's pod is not ready |
| -61066 | test | the rollout starts: the probe interval is set to 3 s |
| -61029 | API | worker-4's pod has a deletion timestamp; it stays in phase Running, because its kubelet is paused |
| 0 | test | worker-4 unpaused |
| 260 | API | worker-4's old pod writes its slice of pair-w2 again, ready |
| 1011 | API | worker-4's old pod is ready, with its deletion timestamp |
| 1026 | API | worker-4's old pod deletes its slice of pair-w2: its drain starts |
| 6157 | API | worker-4's old pod has phase Succeeded |
| 6166 | API | worker-2's pod has a deletion timestamp, 9 ms later: the DaemonSet takes `next` |
| 6192 | API | worker-2's slice of pair-w2 is deleted: pair-w2 has no ready endpoint from here |
| 7033 | API | worker-4's old pod leaves the API |
| 10372 | API | worker-4's new pod is created, 3339 ms after the old pod left |
| 10990 | API | worker-4's new pod runs |
| 11323 | API | worker-2's old pod has phase Succeeded; its new pod shows on worker-2 14 ms later |
| 22025 | API | worker-2's new endpoint of pair-w2 is ready: the gap of 15833 ms ends |
| 22058 | API | worker-2's new pod is Ready |
| 27106 | API | worker-4's new endpoint of pair-w2 is ready |
| 43022 | API | worker-4's new pod is Ready; the DaemonSet takes worker-1 6 ms later |
| 72002 | test | the rollout is done |
| 141564 | test | every peer of the five sites has answered |

Cilium, round 6, return at 21:35:35.974, `next` is worker-3, the site is pair-w3:

| ms | Source | Event |
|---|---|---|
| -111108 | test | worker-4 paused |
| -102545 | API | worker-4's slice of pair-w3 is deleted by another gateway pod |
| -61838 | API | worker-4's pod is not ready |
| -61069 | test | the rollout starts: the probe interval is set to 3 s |
| -61002 | API | worker-4's pod has a deletion timestamp; it stays in phase Running |
| 0 | test | worker-4 unpaused |
| 263 | API | worker-4's old pod writes its slice of pair-w3 again, ready |
| 493 | API | worker-4's old pod is ready, with its deletion timestamp |
| 1045 | API | worker-4's old pod deletes its slice of pair-w3: its drain starts |
| 6247 | API | worker-4's old pod has phase Succeeded |
| 6254 | API | worker-3's pod has a deletion timestamp, 7 ms later: the DaemonSet takes `next` |
| 6279 | API | worker-3's slice of pair-w3 is deleted: pair-w3 has no ready endpoint from here |
| 7033 | API | worker-4's old pod leaves the API |
| 10346 | API | worker-4's new pod is created, 3313 ms after the old pod left |
| 11092 | API | worker-4's new pod runs |
| 11457 | API | worker-3's old pod has phase Succeeded; its new pod shows on worker-3 25 ms later |
| 16224 | API | worker-4's new endpoint of pair-w3 is ready: the gap of 9945 ms ends |
| 22039 | API | worker-4's new pod is Ready |
| 22852 | API | worker-3's new pod is Ready |
| 23280 | API | worker-3's new endpoint of pair-w3 is ready |
| 52003 | test | the rollout is done |
| 61684 | test | every peer of the five sites has answered |

The same moments in all twelve rounds, from the raw events:

| Quantity | kindnet, rounds 1 to 6 | Cilium, rounds 1 to 6 |
|---|---|---|
| worker-4's old pod has phase Succeeded, ms after the return | 5219, 6157, 6143, 6185, 6155, 6189 | 6155, 6182, 6191, 6175, 5266, 6247 |
| `next`'s pod gets its deletion timestamp, ms after that | 18.1, 9.0, (30885), 8.6, 8.0, 11.0 | 16.3, 13.0, (14836), 9.3, 10.1, 7.7 |
| worker-4's old pod leaves the API, ms after Succeeded | 798, 877, 885, 870, 864, 840 | 867, 890, 843, 854, 777, 786 |
| worker-4's new pod is created, ms after the old pod left the API | 4220, 3339, (before it left), 3374, 3105, 3350 | 3039, 3308, (before it left), 3124, 4159, 3313 |
| worker-4's new pod is created, ms after the return | 10237, 10372, 6154, 10429, 10125, 10379 | 10062, 10380, 6205, 10153, 10202, 10346 |

The values in brackets are round 3 of each CNI, in which the DaemonSet waited.
In those two rounds worker-4's new pod was created 11.7 ms and 14.6 ms after the old pod showed phase Succeeded, while the old pod was still in the API.
In the ten other rounds `next`'s pod got its deletion timestamp 7.7 to 18.1 ms after the old pod showed Succeeded, and worker-4's new pod was created 3.0 to 4.2 s after the old pod had left the API.
"Created" is the pod's first event in the API watch, which carries no node name yet; the first event that names worker-4 follows 5 to 15 ms later.

### Why the DaemonSet does that

Read from source: the DaemonSet controller of Kubernetes v1.36.1, the version of the cluster's nodes, in `pkg/controller/daemon/` of the Kubernetes repository.
No run tested this reading by a change; it fits every one of the ten rounds in which the DaemonSet did not wait.

- `rollingUpdate` builds its map of nodes to pods with `getNodesToDaemonPods(ctx, ds, false)` (`update.go`, line 46).
  That call leaves out every pod that is terminal and has a deletion timestamp (`daemon_controller.go`, lines 802 to 807).
- The count of unavailable nodes walks only the nodes in that map (`update.go`, line 73).
  A node whose one pod is terminal and deleting adds nothing to the count, so `maxUnavailable` looks free, and the next old pod is deleted.
- The source states the intent (`update.go`, line 64): "Deleted pods do not count as unavailable so that updates make progress when nodes are down".
- While the old pod is deleting but still Running, the node is in the map with neither an old nor a new pod, and it counts as unavailable (`findUpdatedPodsOnNode`, `update.go`, line 266, skips a pod with a deletion timestamp).
  That is why the rollout waits for a down node (K28).
  It stops waiting the moment the kubelet is back and the old pod turns Succeeded.
- `updateDaemonSet` (`daemon_controller.go`, line 968) first calls `manage`, which creates the pods that are missing, and calls `rollingUpdate` only when no creation or deletion of its own is pending.
  That fits round 3 of each CNI: there worker-4's new pod was created within 15 ms of the old pod's Succeeded, and `next` was taken only after that pod was Ready.

This is the DaemonSet controller's design and no defect of a CNI or of cloud-dialin.
The consequence: **`maxUnavailable: 1` is no promise that a site keeps a server while a node returns.**
The spec's "Rollouts and outages" says that the DaemonSet updates one server at a time; this record leaves that sentence as it is.

Not determined: why worker-4's new pod exists only 3 to 4 s after the old pod has left the API in the ten rounds, and at once in the two others.
A reading of the same source, without a run: the controller creates a pod only on a node that should run it (`NodeShouldRunDaemonPod`, `daemon_controller.go`, line 1378).
A daemon pod tolerates the not-ready and the unreachable taint with the effect NoExecute, and the unschedulable taint (`AddOrUpdateDaemonPodTolerations` in `util/daemonset_util.go`).
A node that still carries the unreachable taint with the effect NoSchedule would therefore get no pod until that taint is gone.
The raw events hold no node taints, so they cannot confirm it.
In all ten rounds the new pod was created 10.06 to 10.43 s after the return.
One round with a watch on worker-4's taints would settle it.

### The lines of the new form

A later run on kindnet, on the code of the gate, two rounds:

```text
measure: returning-next round=1 next=worker-2 next_after_ms=6600
measure: returning round=1 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=180 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1584
measure: returning round=1 site=other servers=worker-4 both_down_ms=23047 api_gap_ms=17071 node_empty_ms=16473..16537 failed_pause=90 failed_return=30 calls=307
measure: returning round=1 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=7 failed_return=0 calls=1450
measure: returning round=1 site=pair-w2 servers=worker-4,worker-2 both_down_ms=14336 api_gap_ms=10503 node_empty_ms=10256..10321 failed_pause=5 failed_return=12 calls=1315
measure: returning round=1 site=pair-w3 servers=worker-4,worker-3 both_down_ms=0 api_gap_ms=7908 node_empty_ms=7372..7441 failed_pause=5 failed_return=23 calls=1361
measure: returning-next round=2 next=worker-3 next_after_ms=6173
measure: returning round=2 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1713
measure: returning round=2 site=other servers=worker-4 both_down_ms=37013 api_gap_ms=14959 node_empty_ms=14622..14698 failed_pause=88 failed_return=25 calls=450
measure: returning round=2 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=5911 node_empty_ms=5025..5089 failed_pause=7 failed_return=4 calls=1529
measure: returning round=2 site=pair-w2 servers=worker-4,worker-2 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=6 failed_return=5 calls=1559
measure: returning round=2 site=pair-w3 servers=worker-4,worker-3 both_down_ms=14051 api_gap_ms=9780 node_empty_ms=8753..8823 failed_pause=6 failed_return=8 calls=1455
```

Both rounds took `next` early, 6600 and 6173 ms after the return.
The sites of `next` were without a Ready pod on either server for 14336 and 14051 ms, site other for 23047 and 37013 ms, and every other pair site for 0 ms.
A replay of the raw events by hand gave the same values for the nine lines it checked.
Both rounds also show the second loss, on a site whose `both_down_ms` is 0: pair-w3 in round 1 (a gap of 7908 ms, 23 calls) and pair-w1 in round 2 (5911 ms, 4 calls).
In round 2, pair-w2 lost 5 calls without an API gap.
The run logged the error texts of the failed calls after the return: `Connection refused`, `download timed out` and `Connection reset by peer`.
A reset comes from a pod that refuses a connection because it has no usable peer of the site (K39).
Which pod refused was not looked into.
The gate's lines are under [The measurements of the gate](#the-measurements-of-the-gate).

## The returned pod's timeouts on kindnet

In 6 of 11 returning-node rounds on kindnet, calls through the returned node's new pod timed out for 10 to 17 s, although the pod had its tunnels back: see [The same pattern in the other rounds on kindnet](#the-same-pattern-in-the-other-rounds-on-kindnet).
An investigation on 2027-01-01 found the cause, and a trial on the same day showed what prevents it.
The [plan of the two remedies](../plans/2027-01-01-p4c-remedies.md) then built the remedy.

Three sources give the numbers of this section, and each paragraph or table names its own:

- **the investigation:** four rounds of `TestMeasureReturningNode` and eight trials by hand, with captures on worker-4 and on the remotes, the node's connection tracking and kube-proxy's log at `--v=4`;
- **the trial:** a second NodePort Service with a slice written by hand, five runs;
- **the plan's runs:** the two new tests before the remedy and after it, and a rehearsal of the Service's change.

All ran on one machine with `kindest/node:v1.36.1`, on kindnet with kube-proxy in its iptables mode where no row names Cilium.

### The cause of the timeouts

1. A pod that starts is not Ready until its takeover has every listed peer back, or 30 s have passed.
   The peers come back one by one, as each remote sends its keepalive.
   So a starting pod carries tunnels while it is not Ready.
2. The gateway's UDP Service had a selector and `publishNotReadyAddresses: true`.
   The control plane wrote `ready=true, serving=false` for such a pod (K44).
   Measured in the slice; the rule is read from source.
3. kube-proxy's rules go by `ready`, so the remotes' datagrams reached the pod.
   Its cleanup of the node's connection tracking goes by `serving` since v1.32.
   It deletes every UDP flow of a Service that leads to an endpoint which does not serve, in each sync in which some Service with a UDP port changed its endpoints (K43).
   Read from source, and measured in kube-proxy's log and counter.
4. In the returning-node rounds that change was the next gateway pod that turned Ready.
5. After the deletion the pod was the first to send.
   The node sent its datagrams from port 51820 and no longer from the NodePort 31820.
   The remote's NAT knows the NodePort only and answered each with an ICMP error (K45).
   Measured in the captures on both sides.
6. The tunnel worked in one direction until the remote sent by itself, 10 or 15 s later by WireGuard's timers.
   That made a new flow through the NodePort.

The sites that lost calls were those whose ports had passed before the change, because only a flow that exists can be deleted.
A remote whose keepalive came later made a flow that lived, as site other's did in round 3 of the gate.
Cilium ran in place of kube-proxy in the e2e clusters, so nothing there deletes flows by this rule; the nine rounds on Cilium show none of it.

What was ruled out by measurement: a new session, because no handshake took place at the break; the end of the takeover, because the same break hit pods whose takeover had ended minutes before; and the remotes, whose interfaces did not change.

### The rounds that fit it

The raw events of the rounds on record were read again for a change of the UDP Service's slice while worker-4's new pod had passing ports and did not serve.

| Rounds | With such a change | First failing dial after it |
|---|---|---|
| The 6 rounds of December 2026 that lost calls through the pod | 6, one change in each | 79, 330, 595, 663, 809 and 1171 ms |
| The 5 rounds that lost none | 0 | |

The investigation's own four rounds of `TestMeasureReturningNode`:

| Round | Such a change | First failing dial after it | Flows of the new pod deleted | One-way time of the tunnels | Every peer answered, after the return |
|---|---|---|---|---|---|
| 1 | none | | 0 | | 62.9 s |
| 2 | one | 801 ms | 3 | 14.8, 14.8 and 9.8 s | 62.9 s |
| 3 | one | 450 ms | 3 | 15.2, 15.2 and 15.2 s | 200.8 s |
| 4 | one | 468 ms | 4, one of them in use | 14.9 s | 194.7 s |

Together 9 of 9 rounds with the loss have the change, and none of the 6 without the loss has it.

### One round at the node

Round 2 of the investigation, in ms from the first deletion on worker-4:

| ms | Where | What |
|---:|---|---|
| -9410 | worker-4's connection tracking | three remotes' keepalives make flows through the NodePort to the new pod |
| -9173 | the new pod's status | 3 of 4 listed peers recovered, the pod is not Ready |
| -767 | the API | worker-2's new pod turns Ready, and the slice of the UDP Service changes; worker-4's pod is in it with `ready=true, serving=false` |
| -38 | kube-proxy on worker-4 | its cleanup of the connection tracking starts |
| 0 to +1 | worker-4's connection tracking | the three flows are deleted |
| +2 | kube-proxy on worker-4 | `entriesDeleted=3`; its counter goes from 11 to 14 |
| +52 to +90 | worker-4's connection tracking | the pod's own datagrams make new entries, with the node's port 51820 |
| +90 to +13346 | the capture on worker-4 | 28 datagrams to one remote leave from port 51820, and each is answered by an ICMP error |
| +1971 | the new pod's log | `gateway ready` |
| +5052 | the new pod's log | the first `dial failed`; the dials started 5 s before |
| +8346 | the new pod's log | `port stopped passing`: the pod withdraws the sites' endpoints |
| +10047 | worker-4's connection tracking | one remote's keepalive makes a flow through the NodePort again, with a source port that the node chose |
| +15165 | the captures and the pod's log | the two other remotes start a handshake, and the pod answers |

The callers saw failed calls from +50 to +17532 ms for site other, from +89 to +16509 ms for pair-w1 and from +88 to +9729 ms for pair-w2.

### The trials by hand

The investigation made the same break without a frozen node, one fault at a time.
Five of its eight trials:

| What was done | Result |
|---|---|
| Three changes of an unrelated UDP Service's endpoints, every pod Ready | kube-proxy's cleanup ran three times and deleted nothing; no call failed |
| The four flows on worker-4 deleted by hand, the pod Ready | the same break without kube-proxy: 15.1, 15.1, 16.2 and 16.2 s one-way |
| The pod deleted with one remote cut off, which keeps the takeover open, then one change of the unrelated UDP Service | kube-proxy deleted the new pod's 3 live flows: 11.0, 11.0 and 14.9 s one-way |
| The flows deleted by hand, with a rule on the node that sends the pod's datagrams from the NodePort | no call to the three sites behind it failed |
| The flows deleted by hand, with one remote behind a NAT that accepts any source | no loss for that remote, 15.0 s for the three others |

So the loss needs no frozen node.
It needs a pod that is not Ready and carries tunnels, and a change of any Service with a UDP port.
It also needs a node that sends the pod's own datagrams from another port than the NodePort, and a remote whose NAT refuses them.

### The rewritten port

A lost flow has a second effect.
The remote's datagram that ends the break meets the entry that the pod's own datagrams made.
The node then gives the remote's new flow another source port, and the pod stores that port as the peer's endpoint.
The takeover of the next start waits for a datagram from exactly the stored endpoint, up to 180 s after the peer's last handshake.
That datagram never comes, and the peer returns when its remote starts a handshake by itself.

Measured by the investigation:

- In its rounds 3 and 4 the takeover recovered the three peers whose stored port was true and none of the five whose stored port was rewritten.
  The peers were all back after 200.8 and 194.7 s, against 62.9 s in the two rounds before.
- A pod was deleted with four rewritten ports in its address state.
  The takeover recovered 0 of 4 peers, they came back 11.5, 88.4, 88.4 and 119.0 s after the deletion, and the calls to site other failed for 119.7 s.

The remedy below prevents the lost flow and with it this rewrite.
It does not change the takeover: a flow that is lost for another reason has the same effect.
That is open, see the [carry-over](../plans/p4c-carryover-for-later.md#open-points-of-the-two-remedies).

### The only pod of a gateway

kube-proxy's cleanup leaves a Service alone that has no serving endpoint at all.
With one gateway pod, that was the case while the new pod was not Ready.
The remote's flow to the former pod's address stayed, and its datagrams went there.
The new pod heard nobody until it turned Ready at the takeover's deadline of 30 s (K47).

The trial met this by accident, with a slice that named one pod only: the takeover stood at 0 of 4 until the pod was Ready 36.8 s after the deletion, and the sites came back 7 s later.
The plan's test measured it with the product's Service, see [below](#the-tests-before-and-after-the-remedy).

### An endpoint that always serves

The trial put a second NodePort Service without a selector beside the product's, with a slice written by hand for the gateway's four pods.
In each run one remote was cut off and the pod on worker-4 deleted.
21.5 to 21.7 s later the new pod was not Ready and had 3 of 4 peers back; then an unrelated UDP Service changed its endpoints.

| | `serving=false`, as the control plane writes it | `serving=true` |
|---|---|---|
| Runs | 2 | 3 |
| Flows deleted at the change | 3 and 3 | 0, 0 and 0 |
| `dial failed` lines of the pod in the next 20 s | 9 and 11 | 0, 0 and 0 |
| Failed calls to the three sites whose remotes were not cut off, in the next 20 s | 25 and 24 | 0, 0 and 0 |
| The peers' stored ports afterwards | rewritten | true |

The table leaves out the calls to the site of the remote that was cut off: 18 of them failed in the 20 s of each of the five runs.
Of the 25, 5 failed after a second deletion, 16.5 s after the change, when the pod turned Ready.
That deletion comes from the trial having two Services for the gateway.

One run before these five was thrown out, the one with a single pod in the slice.

### The remedy of the timeouts

The UDP Service has no selector any more.
Each gateway pod writes one slice of it, which says from its first write to its deletion that the pod is ready and serves (C100, C101).
The slice is named by the node (C111).
The plan first named it by the pod's start, as the site slices are.
A container that restarts in place would then have deleted the slice and written a new one, and the remotes' flows could have gone in between (K52).
So a start now takes the node's slice over as it is, or updates it in place.

The controller removes the selector of an existing Service in two steps (C110).
The plan first had one step.
While Task 4 was built, the control plane's source showed that the Service's `Endpoints` object stays when the selector goes, and that the control plane then mirrors it into one more slice with every address in it (K51).
The label `endpointslice.kubernetes.io/skip-mirror` on that object prevents the mirror, and the control plane copies it from the Service as long as the selector is there.
The selector goes only when the Service carries the label and the object has it or does not exist.
So the label always comes first, also without an object: the control plane may be writing one at that moment, and nobody would copy the label to it once the selector is gone.

The [spec](../specs/2026-12-09-cloud-dialin-design.md#services) describes both as they are built.

### The tests before and after the remedy

Two tests pin the two causes (C106).
`TestRestartingPodKeepsItsTunnelsBeforeReady` restarts a pod with one remote cut off and changes an unrelated UDP Service while the pod is not Ready.
`TestRestartRecoveryOfTheOnlyPod` restarts the only pod of a gateway twice, with the bounds of `TestRestartRecovery`: the remote's datagram within 16 s and the tunnel within 18 s.
Both ran again with both remedies and on both CNIs in [the gate of the two remedies](#the-gate-of-the-two-remedies).

**The pod that is not Ready.**
"By `wg0`" counts the answered calls that went through the restarted pod, the other calls went to the site's second server.
The runs before the remedy ended after round 1, because a round that fails ends the test.
The first two of them did not count the calls by `wg0`.

| Run | Round | Site | Answered | By `wg0` | Failed | Stored port before | Stored port after |
|---|---|---|---|---|---|---|---|
| kindnet, before, run 1 | 1 | pair-w1 | 114 | | 4 | 49542 | 44644 |
| | | pair-w2 | 116 | | 4 | 39873 | 26339 |
| | | pair-w3 | 117 | | 4 | 46189 | 55147 |
| kindnet, before, run 2 | 1 | pair-w1 | 113 | | 4 | 58146 | 46201 |
| | | pair-w2 | 114 | | 4 | 50751 | 35136 |
| | | pair-w3 | 132 | | 6 | 60092 | 19482 |
| kindnet, before, run 3 | 1 | pair-w1 | 133 | 21 (16 %) | 4 | 44549 | 40087 |
| | | pair-w2 | 114 | 11 (10 %) | 4 | 51051 | 40131 |
| | | pair-w3 | 112 | 38 (34 %) | 8 | 57152 | 4271 |
| Cilium, before | 1 | pair-w1 | 191 | 94 (49 %) | 0 | 49880 | 49880 |
| | | pair-w2 | 193 | 96 (50 %) | 0 | 36942 | 36942 |
| | | pair-w3 | 193 | 111 (58 %) | 0 | 46670 | 46670 |
| | 2 | pair-w1 | 191 | 98 (51 %) | 0 | 49880 | 49880 |
| | | pair-w2 | 193 | 106 (55 %) | 0 | 36942 | 36942 |
| | | pair-w3 | 194 | 107 (55 %) | 0 | 46670 | 46670 |
| kindnet, with the remedy | 1 | pair-w1 | 193 | 90 (47 %) | 0 | 54722 | 54722 |
| | | pair-w2 | 194 | 95 (49 %) | 0 | 60490 | 60490 |
| | | pair-w3 | 195 | 103 (53 %) | 0 | 54498 | 54498 |
| | 2 | pair-w1 | 193 | 100 (52 %) | 0 | 54722 | 54722 |
| | | pair-w2 | 196 | 103 (53 %) | 0 | 60490 | 60490 |
| | | pair-w3 | 196 | 93 (47 %) | 0 | 54498 | 54498 |

A control run before the remedy, on kindnet and without the change of the unrelated Service, lost none of its calls in two rounds and kept every port.
So the change alone made the test fail.

**The only pod.**
Times are in seconds from the takeover's start.

| Run | Restart 1: datagram, tunnel | Restart 2: datagram, tunnel | Verdict |
|---|---|---|---|
| kindnet, before, run 1 | 38.5, 38.6 | 39.8, 39.9 | fail |
| kindnet, before, run 2 | 39.4, 39.5 | 39.6, 39.7 | fail |
| kindnet, before, run 3 | 34.5, 34.6 | 39.6, 39.7 | fail |
| Cilium, before | 8.5, 8.6 | 6.8, 6.9 | pass |
| kindnet, with the remedy | 6.9, 7.0 | 6.9, 7.0 | pass |

In runs 1 and 2 before the remedy, the pods logged `gateway ready` with 0 of 1 peers recovered 30.0 s after their start, and the datagram came 8.6 to 9.9 s after that.

**The other tests of the two targets** passed on kindnet with the remedy, in one run each of `make test-restart` and `make test-slices` on 2027-01-02:

- `TestRestartRecovery` had the tunnel back after 8.3, 6.8 and 8.8 s; earlier runs on kindnet had 4.8 to 9.4 s.
- `TestRestartWithoutTakeover` passed.
- `TestContainerRestartInPlace` also requires now that the restart leaves the node's slice of the UDP Service as it was.
  The slice had the same UID and the resource version 7766 before the kill and when the new start was ready, 17.8 s after it.
  In a run with an image that names the slice by the pod's start, this was the one requirement that failed.
- The same test counted 11 failed calls of 168 in the first run and 7 of 224 in the run that had to fail, all in the first 2 s after the kill.
  The test logs them and sets no bound.
  Earlier runs on kindnet had 2 to 8.
  No cause is established.
- `TestTwoSlicesForOnePod` passed without a failed call.

**A restart while the controller is away** ran once, on kindnet with the remedy.
`make test-restart` cannot run without a controller, because the setup of its tests needs one.
The compiled test was held after its setup, the controller was scaled to zero, and the test went on.
`TestRestartRecovery` passed with no controller pod there: the datagram after 6.9, 7.0 and 7.2 s and the tunnel after 7.0, 7.1 and 7.3 s.
The drain deleted worker-1's slice, and the new pod wrote it 0.9 to 1.0 s later.

### The Service of the released version

The change of an existing Service was rehearsed once on kindnet, with a real control plane, on 2027-01-02.
The Service was given the form of v0.1.0 by hand: the selector and `publishNotReadyAddresses`, and no label.
Within 3 s the control plane had written an `Endpoints` object and a slice of its own, each with the four pods.
Then the controller started.

| Step | What the objects showed |
|---|---|
| 1 | The Service has the label and keeps its selector and `publishNotReadyAddresses` |
| 2 | The `Endpoints` object has the label |
| 3 | The selector and `publishNotReadyAddresses` are gone, 1.04 to 1.06 s after the controller's first reconcile |

- No slice by `endpointslicemirroring-controller.k8s.io` appeared in 1036 samples, one every 50 ms, which cover the whole rehearsal, 21 s of it after the selector went.
- The control plane's slice stayed with its four addresses, as K48 says.
- The controller logged its line about the wait twice, and the API server's warning that `Endpoints` is deprecated three times, once per read.
- The DaemonSet was not written, because its template was already that of this version.

The rehearsal does not show a rollout after the selector went, in which each new pod takes its node's endpoint out of the control plane's slice.
No remote was connected.
It has no counter-check without the label.
The gate of the two remedies ran what it lacks: see [The upgrade from the released 0.1.0](#the-upgrade-from-the-released-010) and [The mirrored slice, without the product](#the-mirrored-slice-without-the-product).
It had an `Endpoints` object from the start; a Service without the label and without an object ran against the test API server only, where no control plane writes one.

While the controller waits for the label, it logs one line per reconcile, about one per second, and the deprecation warning once per read.
The gateway's `Ready` condition stays as it was.
`status.observedGeneration` follows the gateway's generation, although the DaemonSet has not followed yet.
In a cluster where nothing copies the label, the wait does not end, and only the log shows it: see the [carry-over](../plans/p4c-carryover-for-later.md#open-points-of-the-two-remedies).

The upgrade from the released v0.1.0 itself, from its chart and with calls running, ran in the gate of the two remedies (C108): see [The upgrade from the released 0.1.0](#the-upgrade-from-the-released-010).

## The gate of the two remedies

The gate of the [plan of the two remedies](../plans/2027-01-01-p4c-remedies.md) ran on 2027-01-02 on the commit "docs: the pages and the records after the whole-range check".
It has a second part of the same day, which the plan had not asked for: `make test-stickiness` on both CNIs and `make test-controller-memory` on kindnet.
The second part ran on the commit "docs: the gate of the two remedies" on kindnet, and on "docs: the upgrade section sends a reader of 0.1.0 to its check first" on Cilium.
The commits after the first one change files under `docs/` only, so both parts ran with the same product.
The gate ran on one machine, with one kind cluster at a time and `kindest/node:v1.36.1`.
Every e2e target, every measurement and the upgrade ran once, and none was repeated.

| Gate | CNI | Result | Time of `go test` | Wall time |
|---|---|---|---|---|
| `make test` | | pass | | 218 s |
| `make test` again, without Go's cache of test results | | pass | | 264 s |
| `make lint` | | pass, 0 issues | | 1 s |
| `make lint-e2e` | | pass, 0 issues | | 1 s |
| `make docs` | | pass, no warning | | under 1 s |
| `make docs-lint` | | pass, no finding | | 2 s |
| `make test-slow` | | pass | | 153 s |
| `make e2e-cluster` | kindnet | pass | | 105 s |
| `make test-e2e` | kindnet | pass, 21 of 21 | 2276.129 s | 2438 s |
| `make test-measure`, `TestMeasureRollout` and `TestMeasureReturningNode`, 4 rounds each | kindnet | pass, 2 of 2, every round with its line | 1215.050 s | 1233 s |
| `make e2e-cluster` for the upgrade and the mirror | kindnet | pass | | 77 s |
| The upgrade from 0.1.0, by hand | kindnet | no failed call, see [The upgrade from the released 0.1.0](#the-upgrade-from-the-released-010) | | |
| The mirrored slice, by hand | kindnet | three parts of K51 as read, see [The mirrored slice, without the product](#the-mirrored-slice-without-the-product) | | |
| `make e2e-cluster` | Cilium | pass, datapath verified | | 286 s |
| `make test-e2e` | Cilium | pass, 21 of 21 | 2280.623 s | 2324 s |
| `make test-measure`, `TestMeasureRollout`, 4 rounds | Cilium | pass, every round with its line | 326.280 s | 343 s |
| `make e2e-cluster` for the second part | kindnet | pass | | 104 s |
| `make test-stickiness` | kindnet | pass, 3 of 3 | 460.175 s | 502 s |
| `make test-controller-memory` | kindnet | pass | 430.396 s | 448 s |
| `make e2e-cluster` for the second part | Cilium | ended at its limit for a slow download, see [The failures of this gate](#the-failures-of-this-gate) | | 335 s |
| The rest of its steps, by hand | Cilium | pass, datapath verified | | 43 s |
| `make test-stickiness` | Cilium | pass, 3 of 3 | 394.563 s | 439 s |
| `make docs` and `make docs-lint`, on the tree with this section | | pass, no warning, no finding | | |

The first `make test` took the results of 27 of its 28 packages from Go's cache.
So it ran again with `GOFLAGS=-count=1`, and every package ran.

The verdict and the duration of every test, from the `--- PASS` and `--- FAIL` lines of the logs:

| Test | Target | kindnet | Cilium |
|---|---|---|---|
| `TestChangingOneSiteKeepsAnother` | `make test-e2e` | pass, 44.63 s | pass, 44.02 s |
| `TestCallersOutsideAllowedFromAreRefused` | `make test-e2e` | pass, 46.59 s | pass, 46.55 s |
| `TestSiteStatusShowsTheTunnels` | `make test-e2e` | pass, 39.10 s | pass, 39.75 s |
| `TestServiceReachesSite` | `make test-e2e` | pass, 37.47 s | pass, 35.21 s |
| `TestLargeDownload` | `make test-e2e` | pass, 34.52 s | pass, 37.39 s |
| `TestIsolation` | `make test-e2e` | pass, 44.41 s | pass, 43.12 s |
| `TestDrainKeepsCallsWorking` | `make test-e2e` | pass, 68.16 s | pass, 69.46 s |
| `TestNodeOutageStopsCalls` | `make test-e2e` | pass, 60.77 s | pass, 63.30 s |
| `TestTwoInterfacesSurviveAZone` | `make test-e2e` | pass, 73.73 s | pass, 73.42 s |
| `TestCrosswiseHostsSurviveAZoneAndAHost` | `make test-e2e` | pass, 70.02 s | pass, 70.31 s |
| `TestRestartRecoveryOfTheOnlyPod` | `make test-e2e` | pass, 74.33 s | pass, 72.07 s |
| `TestRestartingPodKeepsItsTunnelsBeforeReady` | `make test-e2e` | pass, 127.80 s | pass, 128.32 s |
| `TestRestartRecovery` | `make test-e2e` | pass, 328.02 s | pass, 324.32 s |
| `TestRestartWithoutTakeover` | `make test-e2e` | pass, 356.60 s | pass, 356.43 s |
| `TestRolloutLosesNoCall` | `make test-e2e` | pass, 122.65 s | pass, 127.49 s |
| `TestRolloutWaitsForADownNode` | `make test-e2e` | pass, 188.59 s | pass, 206.41 s |
| `TestRolloutOfTheControllerLosesNoCall` | `make test-e2e` | pass, 96.23 s | pass, 98.56 s |
| `TestRolloutHandsOverBetweenASitesServers` | `make test-e2e` | pass, 245.41 s | pass, 240.40 s |
| `TestContainerRestartInPlace` | `make test-e2e` | pass, 64.15 s | pass, 49.38 s |
| `TestTwoSlicesForOnePod` | `make test-e2e` | pass, 86.91 s | pass, 89.10 s |
| `TestZoneOutageKeepsRedundantSites` | `make test-e2e` | pass, 66.03 s | pass, 65.58 s |
| `TestMeasureRollout` | `make test-measure` | pass, 329.15 s | pass, 326.27 s |
| `TestMeasureReturningNode` | `make test-measure` | pass, 885.88 s | not asked for |
| `TestMoveByEndpointChange` | `make test-stickiness` | pass, 145.57 s | pass, 147.53 s |
| `TestMoveByInterfaceRestart` | `make test-stickiness` | pass, 157.65 s | pass, 159.48 s |
| `TestPacketLossLetsGoAndRecovers` | `make test-stickiness` | pass, 156.94 s | pass, 87.54 s |
| `TestControllerMemoryAtTheCapacityTarget` | `make test-controller-memory` | pass, 430.38 s | not asked for |

Every test that ran on a CNI passed there.
Of `make test-measure` the gate asked for the rollouts on both CNIs and for the returning node on kindnet.
Its second part added `make test-stickiness` on both CNIs and `make test-controller-memory` on kindnet.

### The rollouts with both remedies

The lines of the two rollout tests, of the forced hand-overs and of `TestMeasureRollout`, verbatim.

kindnet:

```text
measure: rollout test=TestRolloutLosesNoCall order=w4,w1,w2,w3 adjacent=false pod_ready_to_delete_ms=6688 pod_ready_to_endpoint_ms=-363 api_gap_ms=0 gap_at=- overlap_ms=7069 node_empty_ms=- failed=0
measure: rollout test=TestRolloutWaitsForADownNode order=w4,w1,w2,w3 adjacent=false pod_ready_to_delete_ms=6694 pod_ready_to_endpoint_ms=-1337 api_gap_ms=0 gap_at=- overlap_ms=8051 node_empty_ms=- failed=0
measure: calls acme80: 1811 ok, 0 failed
measure: calls acme81: 6926 ok, 0 failed
measure: handover round=1 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=36 pod_ready_to_endpoint_ms=-1120 api_gap_ms=0 gap_at=- overlap_ms=1172 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=2 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=19 pod_ready_to_endpoint_ms=-1557 api_gap_ms=0 gap_at=- overlap_ms=1592 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=3 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=31 pod_ready_to_endpoint_ms=-1841 api_gap_ms=0 gap_at=- overlap_ms=1889 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=4 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=13 pod_ready_to_endpoint_ms=-1527 api_gap_ms=0 gap_at=- overlap_ms=1555 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handovers=4 wait=pod-ready delay=0s acme80_ok=1811 acme80_failed=0 acme81_ok=6926 acme81_failed=0
measure: calls acme80: 2659 ok, 0 failed
measure: calls acme81: 10058 ok, 0 failed
measure: rollout round=1 min_ready=- order=w3,w1,w4,w2 adjacent=true pod_ready_to_delete_ms=12 pod_ready_to_endpoint_ms=-1907 api_gap_ms=0 gap_at=- overlap_ms=1955 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=2 min_ready=- order=w1,w3,w4,w2 adjacent=true pod_ready_to_delete_ms=14 pod_ready_to_endpoint_ms=-852 api_gap_ms=0 gap_at=- overlap_ms=900 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=3 min_ready=- order=w1,w3,w4,w2 adjacent=true pod_ready_to_delete_ms=12 pod_ready_to_endpoint_ms=-1871 api_gap_ms=0 gap_at=- overlap_ms=1917 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=4 min_ready=- order=w1,w3,w4,w2 adjacent=true pod_ready_to_delete_ms=22 pod_ready_to_endpoint_ms=-2006 api_gap_ms=0 gap_at=- overlap_ms=2054 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: node samples=8403 failed=0 longest_ms=63
measure: rollouts=4 min_ready=- acme80_ok=2659 acme80_failed=0 acme81_ok=10058 acme81_failed=0
```

Cilium:

```text
measure: rollout test=TestRolloutLosesNoCall order=w3,w4,w2,w1 adjacent=false pod_ready_to_delete_ms=22519 pod_ready_to_endpoint_ms=-1533 api_gap_ms=0 gap_at=- overlap_ms=24079 node_empty_ms=- failed=0
measure: rollout test=TestRolloutWaitsForADownNode order=w4,w2,w3,w1 adjacent=true pod_ready_to_delete_ms=8 pod_ready_to_endpoint_ms=-1450 api_gap_ms=0 gap_at=- overlap_ms=1480 node_empty_ms=- failed=0
measure: calls acme80: 1769 ok, 0 failed
measure: calls acme81: 6653 ok, 0 failed
measure: handover round=1 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=29 pod_ready_to_endpoint_ms=-1109 api_gap_ms=0 gap_at=- overlap_ms=1158 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=2 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=30 pod_ready_to_endpoint_ms=-1097 api_gap_ms=0 gap_at=- overlap_ms=1155 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=3 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=24 pod_ready_to_endpoint_ms=-1854 api_gap_ms=0 gap_at=- overlap_ms=1909 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handover round=4 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=10 pod_ready_to_endpoint_ms=-223 api_gap_ms=0 gap_at=- overlap_ms=250 node_empty_ms=- failed_80=0 failed_81=0 errors=-
measure: handovers=4 wait=pod-ready delay=0s acme80_ok=1769 acme80_failed=0 acme81_ok=6653 acme81_failed=0
measure: calls acme80: 2628 ok, 0 failed
measure: calls acme81: 9813 ok, 0 failed
measure: rollout round=1 min_ready=- order=w3,w4,w1,w2 adjacent=false pod_ready_to_delete_ms=16568 pod_ready_to_endpoint_ms=-874 api_gap_ms=0 gap_at=- overlap_ms=17464 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=2 min_ready=- order=w4,w1,w2,w3 adjacent=false pod_ready_to_delete_ms=8191 pod_ready_to_endpoint_ms=-1148 api_gap_ms=0 gap_at=- overlap_ms=9357 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=3 min_ready=- order=w1,w3,w2,w4 adjacent=true pod_ready_to_delete_ms=6 pod_ready_to_endpoint_ms=-1981 api_gap_ms=0 gap_at=- overlap_ms=2006 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=4 min_ready=- order=w1,w3,w4,w2 adjacent=true pod_ready_to_delete_ms=11 pod_ready_to_endpoint_ms=-1028 api_gap_ms=0 gap_at=- overlap_ms=1060 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: node samples=3520 failed=0 longest_ms=144
measure: rollouts=4 min_ready=- acme80_ok=2628 acme80_failed=0 acme81_ok=9813 acme81_failed=0
```

**No call to acme failed, in any of them.**
`TestRolloutOfTheControllerLosesNoCall` lost none of its 559 calls on kindnet and none of its 569 on Cilium either.

| | kindnet | Cilium |
|---|---|---|
| Hand-overs between acme's two servers that were adjacent | 8: the 4 forced ones and the 4 of `TestMeasureRollout` | 7: the 4 forced ones, 2 of the 4 of `TestMeasureRollout`, and the one of `TestRolloutWaitsForADownNode` |
| API gap in them | none | none |
| Overlap of acme's two endpoints in them | 900 to 2054 ms | 250 to 2006 ms |
| Acme's new endpoint ready before its pod, in all hand-overs | 363 to 2006 ms | 223 to 1981 ms |
| Calls to acme, in the two rollout tests | 808 and 1455 | 839 and 1598 |
| Calls to acme on port 80 and port 81, in the forced hand-overs | 1811 and 6926 | 1769 and 6653 |
| Calls to acme on port 80 and port 81, in `TestMeasureRollout` | 2659 and 10058 | 2628 and 9813 |

Before the remedy, 11 of 15 forced hand-overs on Cilium lost calls: see [The remedy](#the-remedy).
The caller's node, which `TestMeasureRollout` reads, held a backend of acme in every sample.

### The returning node with both remedies

`TestMeasureReturningNode` ran four rounds on kindnet.
Its lines, verbatim:

```text
measure: calls acme: 7562 ok, 0 failed
measure: calls other: 2937 ok, 413 failed
measure: calls pair-w1: 7031 ok, 31 failed
measure: calls pair-w2: 7056 ok, 26 failed
measure: calls pair-w3: 6938 ok, 34 failed
measure: returning-next round=1 next=worker-2 next_after_ms=5248
measure: returning round=1 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1556
measure: returning round=1 site=other servers=worker-4 both_down_ms=17072 api_gap_ms=15106 node_empty_ms=15929..15963 failed_pause=93 failed_return=11 calls=501
measure: returning round=1 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=1464
measure: returning round=1 site=pair-w2 servers=worker-4,worker-2 both_down_ms=11823 api_gap_ms=9844 node_empty_ms=9752..9823 failed_pause=5 failed_return=6 calls=1377
measure: returning round=1 site=pair-w3 servers=worker-4,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=1459
measure: returning-next round=2 next=worker-3 next_after_ms=6270
measure: returning round=2 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1577
measure: returning round=2 site=other servers=worker-4 both_down_ms=23057 api_gap_ms=20890 node_empty_ms=20786..20895 failed_pause=87 failed_return=16 calls=518
measure: returning round=2 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=4 failed_return=0 calls=1490
measure: returning round=2 site=pair-w2 servers=worker-4,worker-2 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=1481
measure: returning round=2 site=pair-w3 servers=worker-4,worker-3 both_down_ms=15995 api_gap_ms=10661 node_empty_ms=9828..9928 failed_pause=5 failed_return=6 calls=1391
measure: returning-next round=3 next=worker-3 next_after_ms=21045
measure: returning round=3 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=2767
measure: returning round=3 site=other servers=worker-4 both_down_ms=21032 api_gap_ms=15247 node_empty_ms=15274..15323 failed_pause=89 failed_return=13 calls=1746
measure: returning round=3 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=16154 node_empty_ms=15296..15389 failed_pause=4 failed_return=13 calls=2546
measure: returning round=3 site=pair-w2 servers=worker-4,worker-2 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=2660
measure: returning round=3 site=pair-w3 servers=worker-4,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=4 failed_return=0 calls=2680
measure: returning-next round=4 next=worker-3 next_after_ms=6306
measure: returning round=4 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1612
measure: returning round=4 site=other servers=worker-4 both_down_ms=24050 api_gap_ms=16365 node_empty_ms=16289..16389 failed_pause=92 failed_return=12 calls=535
measure: returning round=4 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=1510
measure: returning round=4 site=pair-w2 servers=worker-4,worker-2 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=1511
measure: returning round=4 site=pair-w3 servers=worker-4,worker-3 both_down_ms=14747 api_gap_ms=14077 node_empty_ms=13992..14090 failed_pause=5 failed_return=9 calls=1387
measure: node samples=23673 failed=0 longest_ms=77
measure: other: 104 failed calls from 07:37:30.741 to 07:39:38.060 (127319 ms), by error map[wget: can't connect to remote host (10.96.122.243): Connection refused:96 wget: download timed out:8]
measure: other: 87 failed calls from 07:40:21.870 to 07:42:06.807 (104938 ms), by error map[wget: can't connect to remote host (10.96.122.243): Connection refused:83 wget: download timed out:4]
measure: other: 16 failed calls from 07:42:08.962 to 07:42:29.208 (20246 ms), by error map[wget: can't connect to remote host (10.96.122.243): Connection refused:14 wget: download timed out:2]
measure: other: 102 failed calls from 07:43:15.113 to 07:45:17.272 (122159 ms), by error map[wget: can't connect to remote host (10.96.122.243): Connection refused:97 wget: download timed out:5]
measure: other: 104 failed calls from 07:48:21.298 to 07:50:29.265 (127967 ms), by error map[wget: can't connect to remote host (10.96.122.243): Connection refused:97 wget: download timed out:7]
measure: pair-w1: 5 failed calls from 07:37:30.852 to 07:37:41.593 (10741 ms), by error map[wget: download timed out:5]
measure: pair-w1: 4 failed calls from 07:40:21.972 to 07:40:32.417 (10445 ms), by error map[wget: download timed out:4]
measure: pair-w1: 4 failed calls from 07:43:15.048 to 07:43:25.371 (10323 ms), by error map[wget: download timed out:4]
measure: pair-w1: 13 failed calls from 07:45:55.065 to 07:46:09.943 (14878 ms), by error map[wget: can't connect to remote host (10.96.38.29): Connection refused:13]
measure: pair-w1: 5 failed calls from 07:48:21.588 to 07:48:33.243 (11656 ms), by error map[wget: download timed out:5]
measure: pair-w2: 5 failed calls from 07:37:30.853 to 07:37:41.487 (10635 ms), by error map[wget: download timed out:5]
measure: pair-w2: 6 failed calls from 07:39:27.915 to 07:39:36.600 (8685 ms), by error map[wget: can't connect to remote host (10.96.100.103): Connection refused:4 wget: download timed out:2]
measure: pair-w2: 5 failed calls from 07:40:21.918 to 07:40:33.416 (11499 ms), by error map[wget: download timed out:5]
measure: pair-w2: 5 failed calls from 07:43:15.268 to 07:43:26.919 (11651 ms), by error map[wget: download timed out:5]
measure: pair-w2: 5 failed calls from 07:48:21.298 to 07:48:32.968 (11670 ms), by error map[wget: download timed out:5]
measure: pair-w3: 5 failed calls from 07:37:30.740 to 07:37:41.379 (10639 ms), by error map[wget: download timed out:5]
measure: pair-w3: 5 failed calls from 07:40:21.918 to 07:40:33.094 (11176 ms), by error map[wget: download timed out:5]
measure: pair-w3: 6 failed calls from 07:42:14.193 to 07:42:23.827 (9634 ms), by error map[wget: can't connect to remote host (10.96.181.67): Connection refused:3 wget: download timed out:3]
measure: pair-w3: 4 failed calls from 07:43:15.052 to 07:43:24.853 (9802 ms), by error map[wget: download timed out:4]
measure: pair-w3: 5 failed calls from 07:48:21.602 to 07:48:33.460 (11858 ms), by error map[wget: download timed out:5]
measure: pair-w3: 9 failed calls from 07:50:19.611 to 07:50:32.663 (13052 ms), by error map[wget: can't connect to remote host (10.96.181.67): Connection refused:6 wget: download timed out:3]
```

**No call through the returned pod failed.**
The connection tracking of the caller's node names the pod of every connect.
After the return, 1104, 1254, 3421 and 1188 calls of the four sites on worker-4 went to its new pod in the four rounds, and every one of them was answered.
The 27 other connects to it lie in calls that were answered as well, or in no call of the loops.
None of the new pod's endpoints turned ready and then not ready, and its log has no `dial failed`.
In December 2026 calls through the returned pod timed out in 6 of 11 rounds on kindnet, and in 3 of the 4 rounds of the investigation: see [The rounds that fit it](#the-rounds-that-fit-it).
By the odds of these 15 rounds, 6 without the loss, four such rounds in a row come by chance in about 1 of 40 runs.
That is reasoned, and it treats the rounds as independent.
`TestRestartingPodKeepsItsTunnelsBeforeReady` is the test that forces the cause.

What is left is what the maintainer deferred:

- **The early take.**
  The DaemonSet took the next node 5.2, 6.3 and 6.3 s after the return in rounds 1, 2 and 4, before the returned node had a new pod, and waited in round 3.
  The site with its other server on that next node had no ready endpoint for 9.8, 10.7 and 14.1 s and lost 6, 6 and 9 calls.
- **The Ready pod whose peer is not back.**
  In round 3 the new pod's takeover had 3 of 4 peers back when its window of time ended, and the pod turned Ready without pair-w1's peer.
  The rollout then took worker-1, the other server of pair-w1, and the site had no ready endpoint for 16.2 s and lost 13 calls.
  The peer's endpoint on the new pod was ready 191 s after the return.
  This is one more of [the cases of loss 3](#the-cases-of-loss-3).
  Whether the peer's stored port was rewritten is not on record: the pod's log names no port.

Acme, with no server on worker-4, lost none of its 7562 calls.
Every peer answered 60.0, 68.0, 199.1 and 66.0 s after the return.

### The pod that is not Ready, and the only pod, on both CNIs

`TestRestartingPodKeepsItsTunnelsBeforeReady` restarts a pod with one remote cut off, and changes an unrelated UDP Service while the pod is not Ready and has 3 of 4 peers back.
"By `wg0`" counts the answered calls that went through the restarted pod.

| CNI | Round | Change after the delete | Site | Answered | By `wg0` | Failed | Stored port before | Stored port after |
|---|---|---|---|---|---|---|---|---|
| kindnet | 1 | 16.5 s | pair-w1 | 193 | 107 | 0 | 39699 | 39699 |
| | | | pair-w2 | 195 | 98 | 0 | 55796 | 55796 |
| | | | pair-w3 | 196 | 88 | 0 | 44792 | 44792 |
| | 2 | 16.5 s | pair-w1 | 193 | 92 | 0 | 39699 | 39699 |
| | | | pair-w2 | 194 | 95 | 0 | 55796 | 55796 |
| | | | pair-w3 | 195 | 110 | 0 | 44792 | 44792 |
| Cilium | 1 | 18.0 s | pair-w1 | 192 | 91 | 0 | 44194 | 44194 |
| | | | pair-w2 | 194 | 93 | 0 | 38328 | 38328 |
| | | | pair-w3 | 194 | 93 | 0 | 54617 | 54617 |
| | 2 | 14.9 s | pair-w1 | 191 | 112 | 0 | 44194 | 44194 |
| | | | pair-w2 | 194 | 88 | 0 | 38328 | 38328 |
| | | | pair-w3 | 194 | 95 | 0 | 54617 | 54617 |

`TestRestartRecoveryOfTheOnlyPod` restarts the only pod of a gateway twice, and `TestRestartRecovery` restarts one of four pods three times.
Both have the bounds of 16 s for the remote's datagram and 18 s for the tunnel.
Times are in seconds from the takeover's start.

| Test | CNI | Restart 1: datagram, tunnel | Restart 2: datagram, tunnel | Restart 3: datagram, tunnel |
|---|---|---|---|---|
| `TestRestartRecoveryOfTheOnlyPod` | kindnet | 7.6, 7.7 | 9.1, 9.2 | |
| `TestRestartRecoveryOfTheOnlyPod` | Cilium | 8.8, 8.9 | 7.8, 7.9 | |
| `TestRestartRecovery` | kindnet | 9.1, 9.2 | 8.7, 8.8 | 8.7, 8.8 |
| `TestRestartRecovery` | Cilium | 9.3, 9.4 | 5.7, 5.8 | 7.6, 7.7 |

### The container restart in this gate

`TestContainerRestartInPlace` passed on both CNIs, with its requirement that the restart leaves the node's slice of the UDP Service as it was.

| | kindnet | Cilium |
|---|---|---|
| The slice's UID before the kill and when the new start was ready | f9629897-46fd-43bc-a289-ee9f6163c8cd, both times | 0d9027d2-8cce-4017-ba73-33826d2a47a9, both times |
| Its resource version | 16739, both times | 18742, both times |
| The site's new slice ready, after the kill | 16.6 s | 12.0 s |
| A call at remote A, after the kill | 26.8 s | 19.1 s |
| The new start ready, after the kill | 27.0 s | 19.4 s |
| Failed calls, without a bound | 6 of 255, within about 1 s | 6 of 182, within about 1 s |

The failed calls have no established cause, as before: see point 18 of [What is not determined](#what-is-not-determined).

### The windows of the failover helper in this gate

The time from the slice's change until the caller's node held none of the gone pods, per use of the helper in `make test-e2e`, verbatim:

```text
kindnet
measure: window test=TestNodeOutageStopsCalls phase=outage site=acme gone=worker-1 ms=-33..5
measure: window test=TestTwoInterfacesSurviveAZone phase=zone-outage site=dual gone=worker-3 ms=939..989
measure: window test=TestCrosswiseHostsSurviveAZoneAndAHost phase=zone-outage site=crosswise gone=worker-3 ms=970..1011
measure: window test=TestCrosswiseHostsSurviveAZoneAndAHost phase=zone-outage site=crosswise gone=worker-4 ms=51..81
measure: window test=TestCrosswiseHostsSurviveAZoneAndAHost phase=host-kill site=crosswise gone=worker-1 ms=-34..2
measure: window test=TestZoneOutageKeepsRedundantSites phase=zone-outage site=acme gone=worker-3 ms=-40..-2

Cilium
measure: window test=TestNodeOutageStopsCalls phase=outage site=acme gone=worker-1 ms=178..267
measure: window test=TestTwoInterfacesSurviveAZone phase=zone-outage site=dual gone=worker-3 ms=352..454
measure: window test=TestCrosswiseHostsSurviveAZoneAndAHost phase=zone-outage site=crosswise gone=worker-3 ms=390..470
measure: window test=TestCrosswiseHostsSurviveAZoneAndAHost phase=zone-outage site=crosswise gone=worker-4 ms=390..470
measure: window test=TestCrosswiseHostsSurviveAZoneAndAHost phase=host-kill site=crosswise gone=worker-1 ms=-27..58
measure: window test=TestZoneOutageKeepsRedundantSites phase=zone-outage site=acme gone=worker-3 ms=83..173
```

The slice step ended 8.4 to 10.0 s after the fault on kindnet and 8.9 to 10.5 s on Cilium, of its 15 s.
The node step ended 0.0 to 1.0 s after the last slice's change on kindnet and 0.1 to 0.5 s on Cilium, of its 3 s.
The calls settled 0.2 to 1.2 s and 0.3 to 0.8 s after it, of their 5 s, and no settle call missed.

### The stickiness and the controller's memory

The second part of the gate ran `make test-stickiness` on both CNIs and `make test-controller-memory` on kindnet.
The stickiness tests move a remote between gateway servers through the UDP Service, whose endpoints the pods now write themselves.
Every test passed.
The lines, verbatim:

```text
kindnet
measure: move=endpoint-change from=worker-1 to=worker-2 remote_endpoints=worker-1>worker-2>worker-1 holders=worker-1 gateway_endpoint_changes=0 released=0 settled_after=2s failed_calls=0 sample_interval=2s
measure: move=interface-restart from=worker-1 to=worker-2 remote_endpoints=worker-1>worker-2 holders=worker-1>worker-1+worker-2>worker-2 gateway_endpoint_changes=0 released=1 settled_after=46s failed_calls=3 sample_interval=2s
measure: window test=TestPacketLossLetsGoAndRecovers phase=packet-loss site=acme gone=worker-1 ms=-65..-23
measure: loss=46s settle_after=7s recovery_after_heal=1m14s holders=worker-1 failed_calls=4
measure: sites=500 peers=1500 ports=1500 create_peak=60.1MiB steady_peak=66.4MiB restart_peak=39.6MiB limit=192MiB

Cilium
measure: move=endpoint-change from=worker-1 to=worker-2 remote_endpoints=worker-1>worker-2>worker-1 holders=worker-1 gateway_endpoint_changes=0 released=0 settled_after=2s failed_calls=0 sample_interval=2s
measure: move=interface-restart from=worker-1 to=worker-2 remote_endpoints=worker-1>worker-2 holders=worker-1>worker-1+worker-2>worker-2 gateway_endpoint_changes=0 released=1 settled_after=46s failed_calls=3 sample_interval=2s
measure: window test=TestPacketLossLetsGoAndRecovers phase=packet-loss site=acme gone=worker-1 ms=384..486
measure: loss=47s settle_after=9s recovery_after_heal=3s holders=worker-1 failed_calls=4
```

**The stickiness,** beside the [gate of December 2026](#the-stickiness-measurements-in-the-gate) and the seven runs of each move and six of the packet loss in the [plan 4c results](2026-12-m4c-e2e.md#all-runs-on-record):

| | kindnet, this gate | kindnet, December | Cilium, this gate | Cilium, December | The plan 4c results, both CNIs |
|---|---|---|---|---|---|
| Live move: back at its server | 2 s | 2 s | 2 s | 2 s | 0 to 2 s |
| Live move: failed calls | 0 of 1153 | 0 of 1180 | 0 of 1146 | 0 of 1178 | 0 on both CNIs in its gate |
| Interface restart: changes of the remote's endpoint, and pods that let go | 1 and 1 | 1 and 1 | 1 and 1 | 1 and 1 | 1 and 1 |
| Interface restart: settled on the new server after | 46 s | 48 s | 46 s | 46 s | 46 to 48 s |
| Interface restart: failed calls | 3, within 4 s | 3, within 4 s | 3, within 5 s | 9, within 6 s | 4 on kindnet, 6 on Cilium |
| Packet loss: the caller's node dropped the pod, after the slice's change | 0.0 s | 0.0 s | 0.5 s | 0.2 s | not measured |
| Packet loss: the calls settled after | 7.0 s | 8.8 s | 8.7 s | 8.3 s | 7 to 10 s |
| Packet loss: the pod let go after | 46.2 s | 47.0 s | 46.9 s | 46.5 s | 44.7 to 47.3 s |
| Packet loss: acme answers through remote A after the heal | 74.1 s | 2.1 s | 3.1 s | 4.1 s | 3.2 to 77.1 s |
| Packet loss: failed calls | 4, within 7 s | 4, within 6 s | 4, within 7 s | 4, within 7 s | 3 to 7 |

On kindnet every value of the table is inside the range on record there.
On Cilium two are below the two earlier runs there: the interface restart cost 3 calls, where those had 6 and 9, and the recovery after the heal took 3.1 s, where those had 5.1 and 4.1 s.
One is above the only earlier value there: the caller's node dropped the pod 0.5 s after the slice's change (384 to 486 ms), where the gate of December 2026 had 0.2 s (142 to 220 ms).
The same step took 0.1 to 0.5 s in this gate's `make test-e2e` on Cilium, and its bound is 3 s.
The 74.1 s on kindnet are the fourth recovery above 73 s on record.
In each of these four runs 3 packets of 180 bytes in all were dropped on the way to the node during the loss, and in the six runs with a recovery of up to 10.1 s it was 6 to 12 packets.
The logs show no more than that, as before, and the cause was not looked for.

**The controller's memory,** beside the [six runs of plan 4c](2026-12-m4c-e2e.md#the-controllers-memory), which ran on kindnet too; the gate of December 2026 did not run it:

| | This gate | The six runs |
|---|---|---|
| The 500 sites created in | 101.8 s | 20.4 to 71.8 s |
| Working set before the sites | 14,118,912 bytes | 11,554,816 to 15,712,256 bytes |
| Peak, create | 63,000,576 bytes | 46,723,072 to 68,337,664 bytes |
| Peak, steady | 69,599,232 bytes | 55,517,184 to 68,337,664 bytes |
| Peak, restart | 41,480,192 bytes | 35,647,488 to 39,120,896 bytes |
| Largest peak | 66.4 MiB | 52.95 to 65.17 MiB |
| The new controller leads after the restart | 31.3 s | 26.8 to 30.2 s, in the last three |

The largest peak is 29.6 MiB below the test's bound of 96 MiB, and no container restarted.
Twice this peak is 132.8 MiB, so the rule that set the limit of 192Mi still gives 192Mi.

Four numbers are above every run of this test on record: the time of the creation, the largest peak, the peak of the restart and the time until the new controller leads.
What is known about them:

- The 101.8 s went into the 500 creates, which the test sends one after another, and not into the wait after the last create: the controller had accepted the last site 2.0 s after it.
- The controller's own work is inside the 101.8 s.
  The API server passes every create of a site through the controller's validating webhook, which reads the gateway, lists all sites of the namespace and reads a Service, each from the API server and not from a cache.
  While the webhook does not answer, the test tries the create again every 2 s.
  That is read in the code.
  The log shows neither how long the webhook took nor whether a create was tried again, because the test logs no retry.
- In the six runs too, the three with a creation of more than 60 s had peaks of 64.9 MB and more, and two of the three faster runs stayed below 57 MB.
- The gateway of this test has no node, and its UDP Service never had a selector.
  So the controller wrote the Service once without a wait and read no `Endpoints` object; that is read in the code.

Whether the remedies add to the peak is not determined: it is one run, and nothing recorded what holds the memory.
Nor is it determined whether the controller or something else made the creates slower; the remedies changed nothing in the webhook's own code.

### The upgrade from the released 0.1.0

The upgrade ran once, by hand, in a fresh kindnet cluster, as the page [Install cloud-dialin](../../sources/how-to/install.md) describes it (C108).

**The setup.**
Chart 0.1.0 came from `oci://ghcr.io/bluedynamics/charts/cloud-dialin`, with the images of that release and the default values, so the controller had two replicas.
One gateway ran on two nodes, worker-1 and worker-3, behind a NodePort.
One site had two peers, one remote container behind a NAT for each of the two nodes.
A pod on a third node called the site through its Service, every 100 ms on port 80 and every 20 ms on port 81.
Both gateway pods were Ready before the upgrade.

The new version is not released.
Its chart was packaged from the tree with `helm package --version 0.1.1-gate.1 --app-version 0.1.1-gate.1`, as the release workflow does it, and its images were built from the tree and loaded into the nodes.
That stands in for the page's `helm pull` and for the registry address in its `helm upgrade`.
Every other command ran as the page prints it, and each of them worked.

Watches on the objects and a sample of all of them every 100 ms give the numbers, with the logs of the controllers and of the gateway pods.
One read of the sample took 1883 ms, at 07:54:37.2, about 20 s before `helm upgrade`, so the samples have a gap there.
No result depends on it: from the start of `helm upgrade` on, no two samples were more than 102 ms apart.
Times are local:

| Time | What |
|---|---|
| 07:54:57.06 | `helm upgrade` starts, right after the apply of the two resource definitions; it returns after 0.7 s |
| 07:55:09.10 | the old leader has ended |
| 07:55:19.99 | `kubectl rollout status` of the controller returns, 22.3 s after its start |
| 07:55:25.67 | a new controller holds the lease |
| 07:55:25.895 | the first step: the Service has the label and keeps its selector and `publishNotReadyAddresses` |
| 07:55:25.896 | the controller logs that the Service keeps its selector, and again at 07:55:25.905 |
| 07:55:25.904 | the control plane has copied the label to the `Endpoints` object |
| 07:55:26.921 | the second step: the Service has neither selector nor `publishNotReadyAddresses` |
| 07:55:26.929 | the DaemonSet has the new image, and 12 ms later the pod on worker-1 is deleted |
| 07:55:32.090 | the old pod on worker-1 has ended |
| 07:55:32.842 | its new pod has taken worker-1's endpoint out of the control plane's slice |
| 07:55:32.852 | the new pod has written the slice `main-wireguard.<node>` |
| 07:55:42.899 | the new pod on worker-1 is Ready, and 10 ms later the pod on worker-3 is deleted |
| 07:55:48.095 | the old pod on worker-3 has ended |
| 07:55:48.929 | its new pod has deleted the control plane's slice, which had no other endpoint left |
| 07:55:48.947 | the new pod has written its own slice |
| 07:55:56.875 | the new pod on worker-3 is Ready |

What the gate asked of it:

| Question | Answer |
|---|---|
| Failed calls | 0 of 2225 on port 80 and 0 of 8709 on port 81, over 4 minutes; the longest time between two answers was 154 ms |
| Time without an endpoint of the UDP Service, per node | 10 ms on worker-1 and 18 ms on worker-3, from the watch; none of the 2382 samples shows it |
| Did a pod carry tunnels in that time | no: the old pod had let go of its peer, and had ended 0.75 and 0.83 s before; the new pod had heard no peer yet |
| An address in two slices | in no sample |
| A slice by `endpointslicemirroring-controller.k8s.io` | in no sample and in no event of the watch |
| The labels of the `Endpoints` object | without `endpointslice.kubernetes.io/skip-mirror` before the upgrade, with it 9 ms after the Service |
| The controller's wait (C110) | 1.0 s between the two steps, two lines in the log |
| The read of `Endpoints` | never refused; the role and the Deployment changed in one upgrade, and no controller logged an error after it |
| The control plane's slice | it kept both addresses when the selector went (K48), lost each at its node's new pod, and was gone with the second |
| The leftover at the end | none: one slice per node |
| The `Endpoints` object at the end | there, with the label and the addresses of the two old pods |

The `Endpoints` object was then deleted by hand, as the page offers it.
It did not come back, and the two slices kept their resource versions until the last sample, 97 s later.

Each peer was back at its new pod by the takeover, 7.4 and 5.7 s after that pod's start.
Its stored port was the same before and after.
The calls went to the other server meanwhile.

**The page's statements that nobody had measured:**

- "If it still prints a selector after a minute": the Service had its selector for 30 s after the start of `helm upgrade` and for 7 s after the controller's rollout status had returned.
  16.6 s of the 30 passed between the end of the old leader and the new holder of the lease.
  So a reader who runs the page's command right after the command before it sees the selector, as this run did, and its minute covers the wait.
- "More than a minute" for the message of the wait: here the message came twice, 9 ms apart, and the wait ended after 1.0 s.
- The slice with another name "goes with the last gateway pod of version 0.1.0": yes, 42 ms after that pod had left the API.
  The new pod on its node deletes it, not the control plane.

The page tells its reader to check that every gateway pod is ready before `helm upgrade`, in the section after the one that prints the `helm upgrade`.
A reader who works from top to bottom comes to it too late.
That is the page as the run used it.
After the gate the page got a reference to the check at the start of its section "Upgrade", before the first command.

The run has limits.
It is one upgrade, on kindnet, with every node healthy and every pod Ready.
No upgrade ran on Cilium, with a pod that is not Ready, or with a site whose only peer is on the node that is replaced.

### The mirrored slice, without the product

Fact K51 was read and not run.
Three parts of it ran in the same cluster, in a namespace of its own and without cloud-dialin: a Deployment with two pods and two Services with a selector and a UDP port.
Each Service had an `Endpoints` object and a slice with both pods' addresses before the change.
Both were sampled every 100 ms and watched for 32 s and more after the change.

| Service | What was done | What the control plane did |
|---|---|---|
| without the label | the selector was removed | 9 ms later a second slice by `endpointslicemirroring-controller.k8s.io`, with both addresses and no zone, `ready=true` and no value for `serving`; both slices stayed, so every address was in two slices, in all 694 samples until the namespace was deleted |
| with the label | the label was set on the Service, the control plane copied it to the `Endpoints` object 6 ms later, then the selector was removed | no mirrored slice in any sample; the control plane's own slice and the `Endpoints` object stayed as they were |

The run showed three parts of K51: the `Endpoints` object stays when the selector goes, the control plane mirrors it with every address in it, and the label prevents the mirror.
It also showed that the control plane copies a new label of the Service to the object, and that its own slice stays (K48).
The rest of K51 stays read:

- The control plane writes the mirrored slice again when somebody changes or deletes it.
- It deletes a slice that it has already mirrored when the object gets the label.
- It writes an `Endpoints` object again at once when somebody deletes it while the Service has a selector.
- It deletes the object with the Service.

The two steps of C110 are needed: without the label, a UDP Service that loses its selector gets a second slice with every address of its old `Endpoints` object.
The namespace was deleted after the run.

### The failures of this gate

There is nothing to sort: no test failed on either CNI, and no test was repeated.
C99's exception for the returning node was not used.

One setup of a cluster failed, before any test.
In the second part `make e2e-cluster` for Cilium ended after 335 s, because its wait of 300 s for the Cilium agents ran out while the nodes were still pulling the images.
The events show the pulls: the agent's image, 258 MB, took 6.0 to 7.1 minutes on each of the five nodes.
When all agents were ready, the target's remaining steps ran by hand in the same cluster, from the install script of Cilium with its check of the datapath to the load of the images.
It is a slow download and says nothing about the product or the tests.

Calls that failed in the passing runs, and why they are no finding:

- **`TestRolloutLosesNoCall`, site other:** 12 of 679 calls on kindnet and 145 of 843 on Cilium.
  The site has one server, which the rollout replaces, and the test logs its calls without a bound.
  The gate of December 2026 had 11 and 125.
- **The crosswise and the zone outage tests:** 10 and 5 calls on each CNI, between the fault and the time when the calls had settled.
- **`TestContainerRestartInPlace`:** 6 calls on each CNI, without an established cause, see [above](#the-container-restart-in-this-gate).
- **`TestMeasureReturningNode`:** the failed calls of the pause, of site other with its only server on worker-4, and of the two losses that the maintainer deferred.

After the gate no kind cluster, no remote container and no process of the gate was left.

## The three steps of a failover

`awaitFailover` checks every failover in three steps.
The values of the gate's runs, per CNI, from the helper's log lines:

| Step | Bound | kindnet, the gate | Cilium, the gate | Before the gate |
|---|---|---|---|---|
| 1. The slice of each faulty node is deleted or not ready | 15 s after the fault (C73) | 6.3 to 9.9 s | 6.9 to 11.6 s | 7.0 to 10.0 s in a later run on kindnet; 5.6 to 11.8 s in the fifteen uses of the CI runner's jobs |
| 2. The caller's node holds none of the gone pods | 3 s after the last slice's change (C85) | 0.0 to 1.1 s | 0.0 to 0.4 s | 0.0 to 1.1 s on kindnet and 0.0 to 0.3 s on Cilium in Task 2's runs; up to 1.9 s with the 2 s buffer |
| 3. N calls in a row answer from the servers left, then every further call | 5 s after the last slice's change (C73) | 0.2 to 1.3 s | 0.2 to 0.8 s | 0.2 to 1.3 s in a later run on kindnet |

The limit of the node step rests on the longest windows measured: 1283 ms on Cilium (K36) and 1225 ms on kindnet (K41).
The longest wait of the node step on record without a change to the cluster is 1.1 s on kindnet, in Task 2's runs and in the gate, and 0.4 s on Cilium, in the gate.

The reader of the caller's node runs from the helper's start to its return, 7 to 14 s a use in Task 2's runs.
It takes 0.82 of a core with Cilium and 0.25 with kube-proxy; those two numbers are the plan's (C91) and were measured while Task 1 ran.

## The scenarios of the gate

The gate ran every target once per CNI, on a fresh cluster each: `make test-e2e`, `make test-stickiness` and `make test-measure`, one after the other.
The table gives the verdict and the duration of every test, from the `--- PASS` and `--- FAIL` lines of the logs.

| Test | Target | kindnet | Cilium |
|---|---|---|---|
| `TestChangingOneSiteKeepsAnother` | `make test-e2e` | pass, 45.25 s | pass, 42.83 s |
| `TestCallersOutsideAllowedFromAreRefused` | `make test-e2e` | pass, 46.27 s | pass, 47.40 s |
| `TestSiteStatusShowsTheTunnels` | `make test-e2e` | pass, 33.78 s | pass, 38.71 s |
| `TestServiceReachesSite` | `make test-e2e` | pass, 35.26 s | pass, 37.23 s |
| `TestLargeDownload` | `make test-e2e` | pass, 36.14 s | pass, 34.08 s |
| `TestIsolation` | `make test-e2e` | pass, 41.19 s | pass, 42.18 s |
| `TestDrainKeepsCallsWorking` | `make test-e2e` | pass, 68.06 s | pass, 66.63 s |
| `TestNodeOutageStopsCalls` | `make test-e2e` | pass, 65.29 s | pass, 60.95 s |
| `TestTwoInterfacesSurviveAZone` | `make test-e2e` | pass, 73.67 s | pass, 73.48 s |
| `TestCrosswiseHostsSurviveAZoneAndAHost` | `make test-e2e` | pass, 60.01 s | pass, 68.23 s |
| `TestRestartRecovery` | `make test-e2e` | pass, 327.00 s | pass, 329.83 s |
| `TestRestartWithoutTakeover` | `make test-e2e` | pass, 351.25 s | pass, 351.01 s |
| `TestRolloutLosesNoCall` | `make test-e2e` | pass, 115.55 s | pass, 117.26 s |
| `TestRolloutWaitsForADownNode` | `make test-e2e` | pass, 193.30 s | pass, 187.33 s |
| `TestRolloutOfTheControllerLosesNoCall` | `make test-e2e` | pass, 103.33 s | pass, 95.12 s |
| `TestContainerRestartInPlace` | `make test-e2e` | pass, 61.17 s | pass, 55.95 s |
| `TestTwoSlicesForOnePod` | `make test-e2e` | pass, 87.73 s | pass, 89.89 s |
| `TestZoneOutageKeepsRedundantSites` | `make test-e2e` | pass, 64.97 s | pass, 65.19 s |
| `TestMoveByEndpointChange` | `make test-stickiness` | pass, 158.36 s | pass, 156.36 s |
| `TestMoveByInterfaceRestart` | `make test-stickiness` | pass, 153.33 s | pass, 159.34 s |
| `TestPacketLossLetsGoAndRecovers` | `make test-stickiness` | pass, 84.37 s | pass, 88.08 s |
| `TestMeasureRollout` | `make test-measure` | pass, 235.57 s | pass, 243.77 s |
| `TestMeasureHandover` | `make test-measure` | pass, 189.55 s | pass, 190.16 s |
| `TestMeasureDataplaneLag` | `make test-measure` | pass, 122.58 s | pass, 121.49 s |
| `TestMeasureReturningNode` | `make test-measure` | pass, 569.35 s | pass, 702.41 s |

Every test passed on both CNIs.
That includes the two rollout tests, and it does not show a remedy: see [The two rollout tests in the gate](#the-two-rollout-tests-in-the-gate).
No target was run a second time, and no failure had to be sorted by C95.

### The steps of every failover in the gate

Six uses of the failover helper ran per CNI.
The table is built from the helper's log lines and its `measure: window` lines.
The slice step counts from the fault, and the two other steps count from the change of the last slice.

| CNI | Test, step | Slices gone after the fault | Node step after the last slice's change | Calls settled after the last slice's change | Window, ms | Reader ran |
|---|---|---|---|---|---|---|
| kindnet | `TestNodeOutageStopsCalls`, outage | 9.8 s | 0.0 s | 0.2 s, 3 in a row after 0 that missed | worker-1 -49..-17 | 11.3 s, 430 samples |
| kindnet | `TestTwoInterfacesSurviveAZone`, zone outage | 9.5 s | 1.1 s | 1.3 s, 3 in a row after 0 that missed | worker-3 1012..1051 | 12.1 s, 452 samples |
| kindnet | `TestCrosswiseHostsSurviveAZoneAndAHost`, zone outage | 8.8 and 8.8 s | 1.0 s | 1.3 s, 5 in a row after 0 that missed | worker-3 997..1033; worker-4 949..985 | 11.6 s, 433 samples |
| kindnet | `TestCrosswiseHostsSurviveAZoneAndAHost`, host kill | 6.3 s | 0.0 s | 0.2 s, 3 in a row after 0 that missed | worker-1 -47..-13 | 7.7 s, 285 samples |
| kindnet | `TestZoneOutageKeepsRedundantSites`, zone outage | 9.9 s | 0.0 s | 0.2 s, 3 in a row after 0 that missed | worker-3 -17..11 | 11.3 s, 428 samples |
| kindnet | `TestPacketLossLetsGoAndRecovers`, packet loss | 8.6 s | 0.0 s | 0.2 s, 3 in a row after 0 that missed | worker-1 -9..21 | 8.8 s, 324 samples |
| Cilium | `TestNodeOutageStopsCalls`, outage | 9.4 s | 0.4 s | 0.6 s, 3 in a row after 0 that missed | worker-1 328..408 | 11.4 s, 214 samples |
| Cilium | `TestTwoInterfacesSurviveAZone`, zone outage | 9.3 s | 0.3 s | 0.5 s, 3 in a row after 0 that missed | worker-3 226..304 | 11.1 s, 211 samples |
| Cilium | `TestCrosswiseHostsSurviveAZoneAndAHost`, zone outage | 11.6 and 11.6 s | 0.4 s | 0.8 s, 5 in a row after 0 that missed | worker-3 354..434; worker-4 354..434 | 13.7 s, 261 samples |
| Cilium | `TestCrosswiseHostsSurviveAZoneAndAHost`, host kill | 6.9 s | 0.4 s | 0.6 s, 3 in a row after 0 that missed | worker-1 284..362 | 8.6 s, 162 samples |
| Cilium | `TestZoneOutageKeepsRedundantSites`, zone outage | 9.8 s | 0.0 s | 0.2 s, 3 in a row after 0 that missed | worker-3 -54..22 | 11.4 s, 218 samples |
| Cilium | `TestPacketLossLetsGoAndRecovers`, packet loss | 7.9 s | 0.2 s | 0.4 s, 3 in a row after 0 that missed | worker-1 142..220 | 8.3 s, 156 samples |

The slice step ended 6.3 to 9.9 s after the fault on kindnet and 6.9 to 11.6 s on Cilium, of its 15 s.
The node step ended 0.0 to 1.1 s after the last slice's change on kindnet and 0.0 to 0.4 s on Cilium, of its 3 s.
The calls settled 0.2 to 1.3 s after it on kindnet and 0.2 to 0.8 s on Cilium, of their 5 s, and no settle call missed.
No call after a settle failed.
The reader ran 7.7 to 12.1 s a use on kindnet and 8.3 to 13.7 s on Cilium.
Its samples were at most 35 to 40 ms apart on kindnet and 60 to 71 ms on Cilium.

### The two rollout tests in the gate

The lines that the two tests log from the API watch (C91), verbatim.

kindnet:

```text
measure: rollout test=TestRolloutLosesNoCall order=w1,w3,w4,w2 adjacent=true pod_ready_to_delete_ms=8 pod_ready_to_endpoint_ms=876 api_gap_ms=851 gap_at=00:03:07.191 overlap_ms=- node_empty_ms=- failed=0
measure: rollout test=TestRolloutWaitsForADownNode order=w4,w2,w3,w1 adjacent=true pod_ready_to_delete_ms=9 pod_ready_to_endpoint_ms=-243 api_gap_ms=0 gap_at=- overlap_ms=272 node_empty_ms=- failed=0
```

Both rollouts were adjacent for acme.
`TestRolloutLosesNoCall` had an API gap of 851 ms and lost no call of its 780 to acme.
That fits K37: kindnet refuses a connect without a backend only about a second after its start, so a gap below a second can pass without a failed call.
`TestRolloutWaitsForADownNode` had no API gap: the new pod's endpoint was ready 243 ms before the pod, and the two servers' endpoints overlapped by 272 ms.
It lost none of its 1520 calls.
`TestRolloutOfTheControllerLosesNoCall` lost none of its 546 calls.

Cilium:

```text
measure: rollout test=TestRolloutLosesNoCall order=w1,w4,w2,w3 adjacent=false pod_ready_to_delete_ms=18816 pod_ready_to_endpoint_ms=333 api_gap_ms=0 gap_at=- overlap_ms=18498 node_empty_ms=- failed=0
measure: rollout test=TestRolloutWaitsForADownNode order=w4,w1,w2,w3 adjacent=false pod_ready_to_delete_ms=6796 pod_ready_to_endpoint_ms=-455 api_gap_ms=0 gap_at=- overlap_ms=7269 node_empty_ms=- failed=0
```

Neither rollout was adjacent for acme on Cilium: worker-2 was taken between worker-1 and worker-3 in both.
`TestRolloutLosesNoCall` lost none of its 790 calls to acme, `TestRolloutWaitsForADownNode` none of its 1482, and `TestRolloutOfTheControllerLosesNoCall` none of its 567.
A rollout without an adjacent hand-over cannot lose a call by the cause of finding 1.
The two tests therefore passed in this gate by the order of the rollout on Cilium, and on kindnet because one rollout had no gap and the gap of the other cost no call.
It says nothing about a remedy, and none existed then: see [The remedy](#the-remedy).
Every run of the two tests in this plan is under [The two rollout tests while this plan ran](#the-two-rollout-tests-while-this-plan-ran).

### The stickiness measurements in the gate

The three tests of `make test-stickiness` print their numbers as `measure:` lines.

kindnet:

```text
measure: move=endpoint-change from=worker-1 to=worker-2 remote_endpoints=worker-1>worker-2>worker-1 holders=worker-1 gateway_endpoint_changes=0 released=0 settled_after=2s failed_calls=0 sample_interval=2s
measure: move=interface-restart from=worker-1 to=worker-2 remote_endpoints=worker-1>worker-2 holders=worker-1>worker-1+worker-2>worker-2 gateway_endpoint_changes=0 released=1 settled_after=48s failed_calls=3 sample_interval=2s
measure: loss=47s settle_after=9s recovery_after_heal=2s holders=worker-1 failed_calls=4
```

Cilium:

```text
measure: move=endpoint-change from=worker-1 to=worker-2 remote_endpoints=worker-1>worker-2>worker-1 holders=worker-1 gateway_endpoint_changes=0 released=0 settled_after=2s failed_calls=0 sample_interval=2s
measure: move=interface-restart from=worker-1 to=worker-2 remote_endpoints=worker-1>worker-2 holders=worker-1>worker-1+worker-2>worker-2 gateway_endpoint_changes=0 released=1 settled_after=46s failed_calls=9 sample_interval=2s
measure: loss=47s settle_after=8s recovery_after_heal=4s holders=worker-1 failed_calls=4
```

On both CNIs the live move was back at its server within one sample, with no failed call of 1180 and 1178.
The interface restart settled on the new server with one change of the remote's endpoint; the old pod had let go at the sample 48 s and 46 s after the move.
It cost 3 calls on kindnet, within 4 s, and 9 on Cilium, within 6 s; the runs of the [plan 4c results](2026-12-m4c-e2e.md#all-runs-on-record) had 4 on kindnet and 6 on Cilium.
In the packet loss the pod let go after 47.0 s and 46.5 s, and acme answered through remote A again 2.1 s and 4.1 s after the heal.
Four calls failed on each CNI.
The three tests assert the end state only.

## The measurements of the gate

`make test-measure` ran once per CNI with its default rounds: 3 rollouts, 3 forced hand-overs, 10 rounds of the lag and 3 rounds of the returning node.
All four measurements passed on both CNIs, and every round printed its line.
The lines below are verbatim, without the lines that count the calls, the node's samples and the events.
The returning node's lines have the new form.

### The measurements on kindnet

The hand-overs:

```text
measure: rollout round=1 min_ready=- order=w1,w3,w4,w2 adjacent=true pod_ready_to_delete_ms=10 pod_ready_to_endpoint_ms=1423 api_gap_ms=1393 gap_at=00:20:49.654 overlap_ms=- node_empty_ms=1020..1085 failed_80=0 failed_81=0 errors=-
measure: rollout round=2 min_ready=- order=w3,w4,w2,w1 adjacent=false pod_ready_to_delete_ms=18080 pod_ready_to_endpoint_ms=1207 api_gap_ms=0 gap_at=- overlap_ms=16888 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=3 min_ready=- order=w4,w2,w1,w3 adjacent=true pod_ready_to_delete_ms=7 pod_ready_to_endpoint_ms=65 api_gap_ms=24 gap_at=00:23:16.884 overlap_ms=- node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollouts=3 min_ready=- acme80_ok=1900 acme80_failed=0 acme81_ok=8147 acme81_failed=0
measure: handover round=1 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=25 pod_ready_to_endpoint_ms=1684 api_gap_ms=1643 gap_at=00:24:46.003 overlap_ms=- node_empty_ms=1026..1085 failed_80=0 failed_81=1 errors=Connection_refused=1
measure: handover round=2 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=17 pod_ready_to_endpoint_ms=979 api_gap_ms=944 gap_at=00:25:30.193 overlap_ms=- node_empty_ms=1021..1090 failed_80=0 failed_81=3 errors=Connection_refused=1,download_timed_out=2
measure: handover round=3 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=25 pod_ready_to_endpoint_ms=1259 api_gap_ms=1217 gap_at=00:26:17.126 overlap_ms=- node_empty_ms=1045..1104 failed_80=0 failed_81=2 errors=Connection_refused=1,download_timed_out=1
measure: handovers=3 wait=pod-ready delay=0s acme80_ok=1325 acme80_failed=0 acme81_ok=5477 acme81_failed=6
measure: acme81: 1 failed calls from 00:24:46.785 to 00:24:47.819 (1034 ms), by error map[wget: can't connect to remote host (10.96.137.158): Connection refused:1]
measure: acme81: 2 failed calls from 00:25:30.312 to 00:25:33.361 (3049 ms), by error map[wget: can't connect to remote host (10.96.137.158): Connection refused:1 wget: download timed out:1]
measure: acme81: 1 failed calls from 00:25:57.956 to 00:25:59.958 (2001 ms), by error map[wget: download timed out:1]
measure: acme81: 2 failed calls from 00:26:17.416 to 00:26:20.465 (3049 ms), by error map[wget: can't connect to remote host (10.96.137.158): Connection refused:1 wget: download timed out:1]
```

- Rollout round 1 was adjacent, with an API gap of 1393 ms and the node without a backend for 1020 to 1085 ms, and lost no call.
  That fits K37: of the calls that start while the node has no backend, only one that starts in the first 40 to 160 ms is refused.
- The three forced hand-overs had gaps of 1643, 944 and 1217 ms, the node without a backend for about a second each, and 1, 3 and 2 failed calls on port 81.
  The loop on port 80, which the two rollout tests use, lost none.
- Two of the six failed calls are the second mechanism of K37, which the investigation had seen twice: `download timed out` after 2001 ms, at 00:25:31.359 and 00:26:18.463.
  The connection-tracking event of each shows a connect that was not translated: its reply is expected from the Service address itself.
  Each started within 35 ms of the sample of the node that first showed the new backend.
- **One failed call is explained by none of this.**
  At 00:25:57.956, in round 2, a call on port 81 timed out after 2001 ms.
  Both servers of acme had been ready in the API since 00:25:47.109, 10.8 s before, and the node held both backends.
  The connection tracking of the caller's node shows no connect for it: the last one on port 81 before it started at 00:25:57.934, and the next at 00:25:59.981.
  No pod's counter with a result other than `ok` moved.
  It was not looked into further.
  A call whose name lookup gets no answer in time would look like this; that is reasoned.

The lag, with strict bounds in ms per change:

```text
measure: lag round=1 precede_ms=- not_ready_ms=-9..21 ready_ms=1..34 deleted_ms=-2..30 created_ms=6..34
measure: lag round=2 precede_ms=- not_ready_ms=14..42 ready_ms=-5..25 deleted_ms=-7..23 created_ms=1..35
measure: lag round=3 precede_ms=- not_ready_ms=2..44 ready_ms=6..37 deleted_ms=4..46 created_ms=6..43
measure: lag round=4 precede_ms=- not_ready_ms=-20..19 ready_ms=-21..22 deleted_ms=-1..28 created_ms=-2..26
measure: lag round=5 precede_ms=- not_ready_ms=-9..19 ready_ms=-13..21 deleted_ms=-17..19 created_ms=6..43
measure: lag round=6 precede_ms=- not_ready_ms=14..52 ready_ms=-11..20 deleted_ms=11..48 created_ms=-4..24
measure: lag round=7 precede_ms=- not_ready_ms=-7..20 ready_ms=5..43 deleted_ms=-4..23 created_ms=2..39
measure: lag round=8 precede_ms=- not_ready_ms=5..45 ready_ms=-9..19 deleted_ms=2..44 created_ms=-9..18
measure: lag round=9 precede_ms=- not_ready_ms=-14..23 ready_ms=6..36 deleted_ms=12..56 created_ms=12..45
measure: lag round=10 precede_ms=- not_ready_ms=-25..17 ready_ms=0..28 deleted_ms=4..56 created_ms=12..54
```

The upper bounds are 17 to 56 ms in 40 lone changes, where K36 has 16 to 64 ms.

The returning node:

```text
measure: returning-next round=1 next=worker-3 next_after_ms=21013
measure: returning round=1 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1734
measure: returning round=1 site=other servers=worker-4 both_down_ms=21003 api_gap_ms=21041 node_empty_ms=21814..21849 failed_pause=89 failed_return=18 calls=604
measure: returning round=1 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=6 failed_return=0 calls=1617
measure: returning round=1 site=pair-w2 servers=worker-4,worker-2 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=6 failed_return=0 calls=1618
measure: returning round=1 site=pair-w3 servers=worker-4,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=1636
measure: returning-next round=2 next=worker-3 next_after_ms=6282
measure: returning round=2 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1650
measure: returning round=2 site=other servers=worker-4 both_down_ms=16041 api_gap_ms=15138 node_empty_ms=15417..15490 failed_pause=91 failed_return=11 calls=536
measure: returning round=2 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=1545
measure: returning round=2 site=pair-w2 servers=worker-4,worker-2 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=6 failed_return=0 calls=1535
measure: returning round=2 site=pair-w3 servers=worker-4,worker-3 both_down_ms=9759 api_gap_ms=9870 node_empty_ms=9374..9437 failed_pause=5 failed_return=5 calls=1456
measure: returning-next round=3 next=worker-2 next_after_ms=5240
measure: returning round=3 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=729 node_empty_ms=1004..1082 failed_pause=0 failed_return=0 calls=1671
measure: returning round=3 site=other servers=worker-4 both_down_ms=21016 api_gap_ms=22945 node_empty_ms=23308..23337 failed_pause=94 failed_return=18 calls=484
measure: returning round=3 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=6000 node_empty_ms=6631..6702 failed_pause=5 failed_return=10 calls=1420
measure: returning round=3 site=pair-w2 servers=worker-4,worker-2 both_down_ms=14236 api_gap_ms=10690 node_empty_ms=9592..9669 failed_pause=5 failed_return=11 calls=1383
measure: returning round=3 site=pair-w3 servers=worker-4,worker-3 both_down_ms=0 api_gap_ms=1734 node_empty_ms=2028..2109 failed_pause=5 failed_return=6 calls=1461
measure: other: 107 failed calls from 00:29:40.358 to 00:31:48.234 (127876 ms), by error map[wget: can't connect to remote host (10.96.52.118): Connection refused:102 wget: download timed out:5]
measure: other: 102 failed calls from 00:32:41.124 to 00:34:48.002 (126878 ms), by error map[wget: can't connect to remote host (10.96.52.118): Connection refused:95 wget: download timed out:7]
measure: other: 112 failed calls from 00:35:33.825 to 00:37:49.514 (135688 ms), by error map[wget: can't connect to remote host (10.96.52.118): Connection refused:106 wget: download timed out:6]
measure: pair-w1: 5 failed calls from 00:29:40.312 to 00:29:51.347 (11036 ms), by error map[wget: download timed out:5]
measure: pair-w1: 1 failed calls from 00:31:12.558 to 00:31:14.559 (2002 ms), by error map[wget: download timed out:1]
measure: pair-w1: 5 failed calls from 00:32:41.323 to 00:32:53.264 (11941 ms), by error map[wget: download timed out:5]
measure: pair-w1: 5 failed calls from 00:35:34.137 to 00:35:45.778 (11642 ms), by error map[wget: download timed out:5]
measure: pair-w1: 10 failed calls from 00:37:47.206 to 00:38:03.339 (16132 ms), by error map[wget: can't connect to remote host (10.96.184.166): Connection refused:5 wget: download timed out:5]
measure: pair-w2: 5 failed calls from 00:29:40.373 to 00:29:50.890 (10517 ms), by error map[wget: download timed out:5]
measure: pair-w2: 1 failed calls from 00:30:07.232 to 00:30:09.233 (2001 ms), by error map[wget: download timed out:1]
measure: pair-w2: 5 failed calls from 00:32:41.117 to 00:32:52.166 (11049 ms), by error map[wget: download timed out:5]
measure: pair-w2: 1 failed calls from 00:34:07.338 to 00:34:09.339 (2002 ms), by error map[wget: download timed out:1]
measure: pair-w2: 5 failed calls from 00:35:33.928 to 00:35:46.011 (12082 ms), by error map[wget: download timed out:5]
measure: pair-w2: 5 failed calls from 00:37:33.191 to 00:37:42.667 (9475 ms), by error map[wget: can't connect to remote host (10.96.213.228): Connection refused:1 wget: download timed out:4]
measure: pair-w2: 6 failed calls from 00:37:47.163 to 00:37:57.785 (10622 ms), by error map[wget: download timed out:5 wget: error getting response: Connection reset by peer:1]
measure: pair-w3: 5 failed calls from 00:29:40.330 to 00:29:51.160 (10829 ms), by error map[wget: download timed out:5]
measure: pair-w3: 5 failed calls from 00:32:41.125 to 00:32:52.993 (11868 ms), by error map[wget: download timed out:5]
measure: pair-w3: 5 failed calls from 00:34:39.549 to 00:34:48.074 (8525 ms), by error map[wget: can't connect to remote host (10.96.150.84): Connection refused:2 wget: download timed out:3]
measure: pair-w3: 5 failed calls from 00:35:34.025 to 00:35:45.590 (11566 ms), by error map[wget: download timed out:5]
measure: pair-w3: 5 failed calls from 00:37:47.204 to 00:37:57.725 (10521 ms), by error map[wget: download timed out:5]
measure: pair-w3: 1 failed calls from 00:38:02.530 to 00:38:04.531 (2001 ms), by error map[wget: download timed out:1]
```

The three returns were at 00:31:27.366, 00:34:32.135 and 00:37:26.873.
Every peer answered 73.6 s, 61.6 s and 62.7 s after the return.

- In round 1 the DaemonSet waited: it took worker-3 21013 ms after the return, 10 ms after worker-4 had a Ready pod again (`both_down_ms=21003` of site other).
  No pair site had a gap or lost a call after the return.
- In rounds 2 and 3 it took `next` early, 6282 and 5240 ms after the return.
  The site of `next` had no Ready pod on either server for 9759 and 14236 ms and no ready endpoint for 9870 and 10690 ms, and it lost 5 and 11 calls.
- Round 3 has two more gaps, on sites whose `both_down_ms` is 0: pair-w1 (6000 ms, 10 calls) and pair-w3 (1734 ms, 6 calls).
  Both follow from endpoints on worker-4's new pod that were ready in the API and did not serve: see the time line below.
- Acme had an API gap of 729 ms in round 3, with the node without a backend for 1004 to 1082 ms, and lost no call: an adjacent hand-over of the rollout that went on.
- Three calls timed out alone during the pauses, like the unexplained call of the hand-overs above: pair-w2 at 00:30:07.232 and at 00:34:07.338, and pair-w1 at 00:31:12.558.
  Each failed after 2001 or 2002 ms, and the node's connection tracking shows no connect for any of them.
  They are the sixth failed call in the `failed_pause` of their lines.
  In the rounds of Task 3, `failed_pause` is 6 or 7 on 5 of the 18 lines of the pair sites on kindnet, and 4 or 5 on all 18 on Cilium.

Round 3 on kindnet around the return, from the raw events of the gate.
Times are in ms after the return.

| ms | Source | Event |
|---|---|---|
| 5229 | API | worker-4's old pod has phase Succeeded |
| 5241 | API | worker-2's pod has a deletion timestamp, 12 ms later: the DaemonSet takes `next` |
| 10237 | API | worker-4's new pod is created |
| 10934 | pod's log | worker-4's new pod: `gateway starting` |
| 14939 | pod's log | the same pod: `port passes` for the peers of pair-w1, pair-w2 and pair-w3 |
| 15952 to 15964 | API | its endpoints of the three pair sites are ready |
| 16022 to 20185 | connection tracking, calls, pod's counter | the caller's node sends 68 connects of the three pair sites to that pod, and all are answered |
| 19960 | pod's log | the same pod: `takeover result` with `recovered=true` for the peers of the three pair sites and with `takeover window passed` for the peer of site other, then `gateway ready` with `reason=takeover ended` |
| 20290 to 28851 | calls, connection tracking | the next 15 calls of the three pair sites that the node sends to that pod, 5 of each site, time out after 2 s |
| 21016 | API | worker-4's new pod is Ready |
| 21026 | API | worker-1's pod has a deletion timestamp, 10 ms later |
| 21056 | API | worker-1's slice of pair-w1 is deleted: pair-w1 has its endpoint on worker-4 only, which the API shows as ready |
| 21940 | pod's log | worker-4's new pod: `port passes` for the peer of site other |
| 22945 | API | its endpoint of site other is ready |
| 23794 to 37733 | connection tracking, calls | the node sends 134 connects of site other to that pod, and the call of each is answered |
| 25292 to 33852 | pod's log, pod's counter | the same pod: 15 lines `dial failed` of its proxy with `context deadline exceeded`, each 5.0 s after the start of a call that timed out; its counter counts 5 connections with `result="dial-error"` for each pair site |
| 28940 and 29939 | pod's log | the same pod: `port stopped passing` with `reason=timeout`, from its probes |
| 29947 to 29985 | API | its endpoints of the three pair sites are not ready, 14.0 s after they turned ready: pair-w1 has no ready endpoint from here |
| 29981 | node | the caller's node has dropped the pod for pair-w1 |
| 30911 | calls, connection tracking, pod's counter | the 16th failed call that the node sends to that pod, of pair-w2: `Connection reset by peer` after 2 ms; the pod counts it with `result="no-peer"` |
| 31001 | node | the caller's node has dropped the pod for pair-w2 and pair-w3 |
| 35177 | API | worker-1's new pod is Ready; worker-3's pod has a deletion timestamp 9 ms later |
| 35218 | API | worker-3's slice of pair-w3 is deleted: pair-w3 has no ready endpoint from here |
| 35939 | pod's log | worker-4's new pod: `port passes` again |
| 35948 | API | worker-1's new endpoint of pair-w1 is ready: the gap of 6000 ms ends |
| 36952 | API | worker-4's endpoint of pair-w3 is ready again: the gap of 1734 ms ends |
| 37760 | calls, connection tracking | the first call of a pair site that the node sends to that pod again is answered |
| 37946 and 37951 | API | worker-4's endpoints of pair-w1 and pair-w2 are ready again |

Of the 68 connects that were answered first, 67 follow the start of their call within 20 ms.
The 68th belongs to a call of pair-w2 that started 1049 ms before its connect and was answered.
The pod's counter `dialin_proxy_connections_total` rose by 68 with `result="ok"` for the three sites in that time.

What the time line says.
Every point is measured, except where a sentence says that it is read or reasoned.
"After the first timeout" counts from the start of the first call that timed out, at 20290.

- The calls of the three pair sites were answered through worker-4's new pod for 4.2 s.
  Then 15 calls through it timed out, 5 of each site, the last of them 8.6 s after the first.
  A 16th was reset, 10.6 s after the first timeout.
  The last answered call started 0.2 s after the pod logged the end of its takeover, and the first that timed out 0.3 s after it.
- The pod took each of the 15 connects, and its dial to the site's host timed out.
  Its proxy logged `dial failed` 5.0 s after the start of each call, and its counter rose by 5 with `result="dial-error"` for each of the three sites.
  Read in the source: 5 s is the default of the gateway's `--proxy-dial-timeout` (`cmd/gateway/config.go`).
  The 16th call came after the pod's probes had withdrawn the endpoints: the pod counted it with `result="no-peer"`, and the caller saw the reset after 2 ms.
- The caller's node sent calls to the pod until it dropped it: 9.7 s after the first timeout for pair-w1, and 10.7 s for pair-w2 and pair-w3.
  The pod's probes passed again 15.6 s after the first timeout.
  The first call of a pair site through the pod was answered again 17.5 s after it.
- The API showed the three endpoints as ready for the first 9.7 s after the first timeout, until the pod's probes withdrew them.
- Site other's calls through the same pod were all answered while those of the pair sites failed: 134 connects, from 3.5 s after the first timeout until the first call of a pair site was answered again.
  The pod's takeover had recovered the peers of the three pair sites and not the peer of site other.
  That peer's port passed its probe 1.6 s after the first timeout, so the pod began to serve site other while it did not reach the hosts of the three pair sites.
- Of the failed calls after the return, 16 were sent to that pod: 5 of pair-w1's 10, 6 of pair-w2's 11 and 5 of pair-w3's 6.
  The connection-tracking event of each names the pod.
  Fifteen started while the API showed the pod's endpoint as ready, and the last before the caller's node had dropped the pod.
- The rollout took worker-1 when pair-w1's other endpoint was ready in the API and did not serve.
  Reasoned: a rollout that reads the API alone could not have known.
- The rollout took worker-3 when pair-w3's other endpoint was not ready: the second loss of [Finding 3](#finding-3-a-returning-node).

Why the pod stopped reaching the hosts of the three sites was found later: see [The returned pod's timeouts on kindnet](#the-returned-pods-timeouts-on-kindnet).

### The same pattern in the other rounds on kindnet

Round 3 of the gate is not the only round with endpoints on worker-4's new pod that turned ready and then not ready again.
The raw events of every returning-node round on record show them in 6 of the 11 rounds on kindnet and in none of the 9 on Cilium.
The 11 are the six rounds of Task 3, the two of the later run and the three of the gate; the 9 are the six of Task 3 and the three of the gate.
The calls and their pod are taken from the call loops and the node's connection tracking, as in the time line above.
Times are in ms after the return.

| Run | Round | Sites whose endpoint on worker-4's new pod turned ready and then not ready again | First failed call that the node sent to that pod | Failed calls that the node sent to that pod | Of them, per site |
|---|---|---|---|---|---|
| Task 3 | 2 | pair-w1 | 23233 | 6: 3 timed out, 3 reset | pair-w1 6 |
| Task 3 | 4 | pair-w1, pair-w2, other | 18739 | 24: 10 timed out, 13 reset, 1 `Resource temporarily unavailable` | pair-w1 10, pair-w2 10, other 4 |
| Task 3 | 5 | pair-w1, other | 20616 | 12: 10 timed out, 2 reset | pair-w1 7, other 5 |
| The later run | 1 | pair-w2, pair-w3, other | 21604 | 37: 12 timed out, 25 reset | pair-w2 5, pair-w3 18, other 14 |
| The later run | 2 | pair-w2, pair-w3, other | 20833 | 11: 8 timed out, 3 reset | pair-w2 5, pair-w3 3, other 3 |
| The gate | 3 | pair-w1, pair-w2, pair-w3 | 20290 | 16: 15 timed out, 1 reset | pair-w1 5, pair-w2 6, pair-w3 5 |

What the six rounds have in common, all of it measured:

- The first failed call came 18.7 to 23.2 s after the return.
- In every round, the sites that lost calls through the pod are the sites whose endpoint on the pod was ready before that first failed call, and each of these endpoints turned not ready again.
  An endpoint of the pod that turned ready later stayed ready, and its site lost no call through the pod.
- The pattern is not one of the hosts with two interfaces alone: site other, whose host has one, is among the sites in four of the six rounds.
  In round 3 of the gate and in round 2 of Task 3 its endpoint on the pod turned ready only after the first failed call, and its calls through the pod were all answered.
- The lost calls of a pair site without an API gap are of this kind.
  The 6 and 10 calls of pair-w1 in rounds 2 and 4 of Task 3, and the 5 of pair-w2 in round 2 of the later run, were all sent to that pod.
- The pod's `gateway ready` line does not mark the start.
  It came 0.3 and 0.4 s before the first failed call in two rounds, and 6.8 to 20.2 s after it in the four others.

Worker-4's new pod logged `dial failed` and `port stopped passing` lines in each of the six rounds.
The `dial failed` lines are as many as the calls through the pod that timed out in five of them (3, 10, 12, 8 and 15), and 9 for 10 calls in round 5 of Task 3.
The pod logged neither line in the five other rounds on kindnet and in the nine on Cilium.
Every other connect to the pod in the six rounds belongs to an answered call of a loop, or comes after the rollout's end, when the test itself calls every peer.
What stopped the pod from reaching the hosts was found later: see [The returned pod's timeouts on kindnet](#the-returned-pods-timeouts-on-kindnet).

### The measurements on Cilium

The hand-overs:

```text
measure: rollout round=1 min_ready=- order=w3,w4,w2,w1 adjacent=false pod_ready_to_delete_ms=20504 pod_ready_to_endpoint_ms=-694 api_gap_ms=0 gap_at=- overlap_ms=21223 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=2 min_ready=- order=w1,w4,w2,w3 adjacent=false pod_ready_to_delete_ms=18860 pod_ready_to_endpoint_ms=-409 api_gap_ms=0 gap_at=- overlap_ms=19289 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollout round=3 min_ready=- order=w1,w2,w4,w3 adjacent=false pod_ready_to_delete_ms=23472 pod_ready_to_endpoint_ms=1441 api_gap_ms=0 gap_at=- overlap_ms=22055 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: rollouts=3 min_ready=- acme80_ok=1985 acme80_failed=0 acme81_ok=8228 acme81_failed=0
measure: handover round=1 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=17 pod_ready_to_endpoint_ms=3 api_gap_ms=0 gap_at=- overlap_ms=30 node_empty_ms=0..0 failed_80=0 failed_81=0 errors=-
measure: handover round=2 wait=pod-ready delay_ms=0 order=w3,w1 adjacent=true pod_ready_to_delete_ms=30 pod_ready_to_endpoint_ms=951 api_gap_ms=896 gap_at=01:31:50.028 overlap_ms=- node_empty_ms=937..1106 failed_80=10 failed_81=43 errors=Host_is_unreachable=53
measure: handover round=3 wait=pod-ready delay_ms=0 order=w1,w3 adjacent=true pod_ready_to_delete_ms=40 pod_ready_to_endpoint_ms=644 api_gap_ms=585 gap_at=01:32:34.741 overlap_ms=- node_empty_ms=454..616 failed_80=5 failed_81=21 errors=Host_is_unreachable=26
measure: handovers=3 wait=pod-ready delay=0s acme80_ok=1319 acme80_failed=15 acme81_ok=5459 acme81_failed=64
measure: acme80: 10 failed calls from 01:31:50.140 to 01:31:51.071 (931 ms), by error map[wget: can't connect to remote host (10.96.18.245): Host is unreachable:10]
measure: acme80: 5 failed calls from 01:32:35.125 to 01:32:35.538 (413 ms), by error map[wget: can't connect to remote host (10.96.18.245): Host is unreachable:5]
measure: acme81: 43 failed calls from 01:31:50.100 to 01:31:51.084 (984 ms), by error map[wget: can't connect to remote host (10.96.18.245): Host is unreachable:43]
measure: acme81: 21 failed calls from 01:32:35.112 to 01:32:35.578 (466 ms), by error map[wget: can't connect to remote host (10.96.18.245): Host is unreachable:21]
```

- None of the three rollouts was adjacent for acme, and none had a gap or lost a call.
- The first forced hand-over had no gap: the new endpoint was ready 3 ms after its pod and 30 ms before the old one left.
- The two others had gaps of 896 and 585 ms.
  The node held no backend of acme for 937 to 1106 ms and for 454 to 616 ms.
  53 and 26 calls failed, all with `Host is unreachable`; the loop on port 80 lost 10 and 5.
- The failed calls began 72 and 371 ms after the gap opened and ended 160 and 252 ms after it closed.
- That is the loss of finding 1 on the code of the gate.
  The two rollout tests did not show it in this gate only because their rollouts were not adjacent.

The lag, with strict bounds in ms per change:

```text
measure: lag round=1 precede_ms=- not_ready_ms=231..307 ready_ms=52..128 deleted_ms=141..217 created_ms=460..543
measure: lag round=2 precede_ms=- not_ready_ms=75..152 ready_ms=207..285 deleted_ms=292..367 created_ms=79..154
measure: lag round=3 precede_ms=- not_ready_ms=338..414 ready_ms=293..368 deleted_ms=81..157 created_ms=21..98
measure: lag round=4 precede_ms=- not_ready_ms=187..264 ready_ms=222..300 deleted_ms=292..367 created_ms=62..141
measure: lag round=5 precede_ms=- not_ready_ms=50..127 ready_ms=190..272 deleted_ms=434..511 created_ms=64..142
measure: lag round=6 precede_ms=- not_ready_ms=220..300 ready_ms=94..177 deleted_ms=109..185 created_ms=-11..65
measure: lag round=7 precede_ms=- not_ready_ms=214..290 ready_ms=103..180 deleted_ms=400..477 created_ms=278..352
measure: lag round=8 precede_ms=- not_ready_ms=232..310 ready_ms=264..341 deleted_ms=140..218 created_ms=64..140
measure: lag round=9 precede_ms=- not_ready_ms=327..401 ready_ms=7..82 deleted_ms=311..388 created_ms=96..173
measure: lag round=10 precede_ms=- not_ready_ms=108..185 ready_ms=-56..17 deleted_ms=233..312 created_ms=256..330
```

The upper bounds are 17 to 543 ms in 40 lone changes, where K36 has 16 to 526 ms.
A bound is 73 to 83 ms wide in this run, so the longest lag lies between 460 and 543 ms.

The returning node:

```text
measure: returning-next round=1 next=worker-1 next_after_ms=15025
measure: returning round=1 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1745
measure: returning round=1 site=other servers=worker-4 both_down_ms=15017 api_gap_ms=14998 node_empty_ms=14884..15046 failed_pause=977 failed_return=154 calls=1675
measure: returning round=1 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=960 node_empty_ms=891..1053 failed_pause=5 failed_return=10 calls=1650
measure: returning round=1 site=pair-w2 servers=worker-4,worker-2 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=4 failed_return=0 calls=1677
measure: returning round=1 site=pair-w3 servers=worker-4,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=4 failed_return=0 calls=1668
measure: returning-next round=2 next=worker-2 next_after_ms=6254
measure: returning round=2 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=267 node_empty_ms=468..635 failed_pause=0 failed_return=5 calls=2873
measure: returning round=2 site=other servers=worker-4 both_down_ms=21042 api_gap_ms=14984 node_empty_ms=14934..15103 failed_pause=974 failed_return=150 calls=2803
measure: returning round=2 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=2778
measure: returning round=2 site=pair-w2 servers=worker-4,worker-2 both_down_ms=11997 api_gap_ms=13006 node_empty_ms=12913..13071 failed_pause=5 failed_return=126 calls=2788
measure: returning round=2 site=pair-w3 servers=worker-4,worker-3 both_down_ms=0 api_gap_ms=17023 node_empty_ms=16949..17124 failed_pause=5 failed_return=164 calls=2781
measure: returning-next round=3 next=worker-3 next_after_ms=6276
measure: returning round=3 site=acme servers=worker-1,worker-3 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=0 failed_return=0 calls=1625
measure: returning round=3 site=other servers=worker-4 both_down_ms=21038 api_gap_ms=14122 node_empty_ms=13884..14057 failed_pause=937 failed_return=137 calls=1551
measure: returning round=3 site=pair-w1 servers=worker-4,worker-1 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=5 failed_return=0 calls=1529
measure: returning round=3 site=pair-w2 servers=worker-4,worker-2 both_down_ms=0 api_gap_ms=0 node_empty_ms=0..0 failed_pause=4 failed_return=0 calls=1554
measure: returning round=3 site=pair-w3 servers=worker-4,worker-3 both_down_ms=14762 api_gap_ms=15836 node_empty_ms=15404..15568 failed_pause=5 failed_return=149 calls=1532
measure: acme: 5 failed calls from 01:41:30.150 to 01:41:30.567 (417 ms), by error map[wget: can't connect to remote host (10.96.144.247): Host is unreachable:5]
measure: other: 1131 failed calls from 01:35:56.116 to 01:38:03.567 (127451 ms), by error map[wget: can't connect to remote host (10.96.66.52): Host is unreachable:1126 wget: download timed out:5]
measure: other: 1124 failed calls from 01:39:01.030 to 01:41:08.073 (127043 ms), by error map[wget: can't connect to remote host (10.96.66.52): Host is unreachable:1119 wget: download timed out:5]
measure: other: 1074 failed calls from 01:44:05.840 to 01:46:08.044 (122203 ms), by error map[wget: can't connect to remote host (10.96.66.52): Host is unreachable:1069 wget: download timed out:5]
measure: pair-w1: 5 failed calls from 01:35:56.183 to 01:36:06.600 (10417 ms), by error map[wget: download timed out:5]
measure: pair-w1: 10 failed calls from 01:38:02.635 to 01:38:03.567 (932 ms), by error map[wget: can't connect to remote host (10.96.134.14): Host is unreachable:10]
measure: pair-w1: 5 failed calls from 01:39:01.189 to 01:39:11.710 (10521 ms), by error map[wget: download timed out:5]
measure: pair-w1: 5 failed calls from 01:44:05.811 to 01:44:16.655 (10843 ms), by error map[wget: download timed out:5]
measure: pair-w2: 4 failed calls from 01:35:56.360 to 01:36:04.989 (8629 ms), by error map[wget: download timed out:4]
measure: pair-w2: 5 failed calls from 01:39:01.111 to 01:39:12.582 (11471 ms), by error map[wget: download timed out:5]
measure: pair-w2: 126 failed calls from 01:40:58.596 to 01:41:11.562 (12966 ms), by error map[wget: can't connect to remote host (10.96.196.193): Host is unreachable:126]
measure: pair-w2: 4 failed calls from 01:44:06.193 to 01:44:15.235 (9042 ms), by error map[wget: download timed out:4]
measure: pair-w3: 4 failed calls from 01:35:56.575 to 01:36:04.997 (8422 ms), by error map[wget: download timed out:4]
measure: pair-w3: 5 failed calls from 01:39:01.083 to 01:39:11.815 (10733 ms), by error map[wget: download timed out:5]
measure: pair-w3: 164 failed calls from 01:41:13.618 to 01:41:30.518 (16900 ms), by error map[wget: can't connect to remote host (10.96.77.149): Host is unreachable:164]
measure: pair-w3: 5 failed calls from 01:44:05.807 to 01:44:16.443 (10637 ms), by error map[wget: download timed out:5]
measure: pair-w3: 149 failed calls from 01:45:59.701 to 01:46:15.040 (15339 ms), by error map[wget: can't connect to remote host (10.96.77.149): Host is unreachable:149]
```

The three returns were at 01:37:47.186, 01:40:52.040 and 01:45:52.862.
Every peer answered 73.7 s, 193.7 s and 64.7 s after the return.

- In round 1 the DaemonSet waited: it took worker-1 15025 ms after the return, 8 ms after worker-4 had a Ready pod again (`both_down_ms=15017` of site other).
  Worker-4's new pod was created 11 ms after its old pod showed phase Succeeded, as in the two rounds of Task 3 that waited.
- Round 1 still lost calls: pair-w1 had an API gap of 960 ms and lost 10 calls.
  Worker-4's new pod was Ready 998 ms before its endpoint of pair-w1 was ready, and the rollout took worker-1 at the pod's Ready.
  That is the mechanism of finding 1, between the returned node's new pod and the site's other server.
  The pod's probes of the site's peer passed 12 ms before the pod was Ready, so the peer was back.
  The open points still count the round among [the cases of loss 3](#the-cases-of-loss-3), because the rollout took the site's other server while the site's endpoint on the Ready pod was not ready.
- In rounds 2 and 3 the DaemonSet took `next` early, 6254 and 6276 ms after the return.
  The site of `next` had no Ready pod on either server for 11997 and 14762 ms and no ready endpoint for 13006 and 15836 ms, and it lost 126 and 149 calls.
- Round 2 shows the second loss of [Finding 3](#finding-3-a-returning-node) on pair-w3, whose `both_down_ms` is 0: an API gap of 17023 ms and 164 calls.
  From the raw events: worker-4's new pod was Ready 21043 ms after the return, and the rollout took worker-3 11 ms later.
  That pod's endpoint of pair-w3 was ready only 192.0 s after the return.
  The gap ended when worker-3's new endpoint was ready.
- Acme had an API gap of 267 ms in round 2, with the node without a backend for 468 to 635 ms, and lost 5 calls: an adjacent hand-over of the rollout that went on, 9 ms after worker-3's new pod was Ready.
- No endpoint on worker-4's new pod turned ready and then not ready again in the three rounds on Cilium.

## Leftover loops and the kill check

The reader of a node's backends is a loop that runs on the node, or in Cilium's agent pod on that node.
The test starts it through `docker exec` or `kubectl exec`.
The loop ends when its input ends, and a `timeout` of 7200 s bounds it (`e2e/restart/backends.go`).
With `E2E_MEASURE_DIR` the text sources of the recorder run as loops of the same kind.
Two checks ran per CNI, after the three targets and before the cluster was deleted.

**The scan after the normal runs.**
It lists the processes of the five nodes, and on Cilium those of the five agent pods, and counts the loops of the reader and of the text sources.
It also counts, on the machine, the clients of such loops, the remote containers and the paused nodes.

- kindnet: no loop on any node, no client, no remote container, no paused node.
- Cilium: no loop on any node or in any agent pod, no client, no remote container, no paused node.

**The kill check.**
`TestMeasureDataplaneLag` ran alone; it pauses no node.
Once the reader's loop ran on the caller's node, the `go test` process and the test binary were killed with SIGKILL.
A scan right before the kill is the positive control: it shows the loops that the later scans look for.
The scans after the kill ran 5 s and about a minute later.
The check ran twice per CNI: once as the gate runs the test, and once with `E2E_MEASURE_DIR`, which adds the loops of the text sources.

| CNI | Run | Right before the kill | 5 s after the kill | A minute after the kill |
|---|---|---|---|---|
| kindnet | as the gate runs it | the reader's loop on worker-2 (`iptables-save -t nat` under `timeout 7200`), one client on the machine | no loop, no client | no loop, no client |
| kindnet | with `E2E_MEASURE_DIR` | the reader's loop and the loop of the node's connection tracking on worker-2, two clients | no loop, no client | no loop, no client |
| Cilium | as the gate runs it | the reader's loop in the agent pod on worker-2 (`cilium-dbg bpf lb list` under `timeout 7200`), one client on the machine | no loop, no client | no loop, no client |
| Cilium | with `E2E_MEASURE_DIR` | the reader's loop and the loops of three text sources in the same agent pod (two of `hubble observe`, one of `cilium-dbg shell -- db/watch frontends`), four clients | no loop, no client | no loop, no client |

A killed test left no loop on either CNI: every loop and every client was gone at the scan 5 s after the kill.
The killed test left its namespace, which was deleted by hand before the cluster was deleted.
It left no remote container, because this test starts none.

## Where the plan's facts and the logs differ

The K-facts of the plan come from the investigation.
The runs of this plan differ from them in these points, and the logs win.

| Fact | What the plan says | What the logs of this plan show |
|---|---|---|
| K42 | on kindnet the DaemonSet takes the next node early; in two runs on Cilium it waited | on both CNIs it took the next node early in 5 of 6 rounds: see [Finding 3](#finding-3-a-returning-node); the plan's K42 is amended |
| K33 | the next pod is deleted 8 to 19 ms after the last new pod is Ready | 6 to 15 ms in the adjacent rollouts of Tasks 1 to 3; 7 to 10 ms in the four adjacent rollouts of the gate, all on kindnet |
| K33 | the API gap was 434 to 1532 ms in the rounds that lost calls | on Cilium a rollout with a gap of 273 ms lost 5 calls, and a forced hand-over with a gap of 377 ms lost 26; in the gate on Cilium, forced hand-overs with gaps of 896 and 585 ms lost 53 and 26 calls, and a rollout's hand-over with a gap of 267 ms lost 5 |
| K34 | a new pod's endpoint was ready at most 1274 ms before the pod | one new pod of Task 1's rollouts with `minReadySeconds: 3`: 1426 ms before |
| K35 | a leaving pod deletes its slices 21 to 38 ms after its deletion | in the 36 pods of Task 3's rounds that were deleted while ready, the first slice went 15 to 51 ms after the pod's deletion, and the last up to 71 ms; from the raw events |
| K36 | a lone change reaches Cilium's map after 16 to 526 ms | upper bounds from 8 ms in Task 1's run; in the gate the upper bounds were 17 to 543 ms, with bounds 73 to 83 ms wide |
| K41 | on kindnet the window is 0 to 102 ms for a slice that changes alone and 916 to 1225 ms after another change | windows between the two: 540..568 ms once in Task 2's 30 runs, and 636..664 ms once for worker-4 in the crosswise test |
| K41 | acme's window in a zone outage on kindnet is short (derived, not measured) | 885..927 ms in one run of three; -6..25 and -17..11 ms in the two others |
| K41 | with the agent's buffer at 2 s the window was 596 to 1934 ms, and 3 of 6 runs failed | four of ten host-kill windows had upper bounds below 160 ms; before the node step, 5 of 6 runs failed |
| C94 | on kindnet 6 of 30 runs failed without the node step | 4 of 10, with the reader running and only the node step taken out |

## What is not determined

1. **The odds of an API gap on the CI runner.**
   Its earlier logs sample once a second.
   The two rollout tests now log their hand-over there.
2. **`minReadySeconds: 2`,** and a new pod whose first probe fails.
   A wait of 3 s left 1877 ms at the least; no fixed wait covers a first probe that fails.
   Nothing depends on it since the remedy, which sets no `minReadySeconds` (C97).
3. **K40 without an experiment:** the endpoint is ready 1.0 s after `port passes` because the probe loop and the slice loop tick in phase.
   That is read from the numbers and the code.
4. **The two experiments of K33 on kindnet:** the hand-over that waits for the endpoint, and `minReadySeconds`.
   Both ran on Cilium only.
5. **The two mechanisms of K37 on kindnet:** the second before a connect without a backend is refused, and the two calls that timed out while kube-proxy swapped its rules.
   Both are read: no packet capture was taken.
6. **The one lag of 1255 to 1283 ms on Cilium** (K36).
   Its cause was not looked for.
7. **Acme's window in a zone outage on kindnet.**
   The investigation derived it as short.
   The runs of this plan measured it short and, in one of three runs, at about a second.
   What decides between the two was not looked into.
8. **The windows on the CI runner.**
   The `measure: window` lines of its runs now show them; no run of the CI runner on this branch is on record yet.
9. **Why worker-4's new pod exists only 3 to 4 s after its old pod has left the API** in the ten rounds in which the DaemonSet did not wait.
   The reading under [Why the DaemonSet does that](#why-the-daemonset-does-that) is not confirmed: the raw events hold no node taints.
   It changes nothing in the cause of the early take.
10. **The second loss of the returning node:** a Ready pod whose peers are not back, with endpoints as late as 129 to 192 s after the return.
    It was seen in 4 of the 12 rounds of Task 3, in both rounds of a later run on kindnet, in round 3 of the gate on kindnet and in round 2 of the gate on Cilium.
    [The cases of loss 3](#the-cases-of-loss-3) lists them, with two more whose endpoint was only a short time behind its pod: one of 52 ms that cost no call, and round 1 of the gate on Cilium with 960 ms and 10 calls.
    A part of its timing on kindnet has an explanation since: the takeover of a pod waits up to 3 minutes for a peer whose stored port the node had rewritten, see [The rewritten port](#the-rewritten-port).
    Whether that port was wrong in the cases listed was not checked, and it says nothing about Cilium.
    The gate of the two remedies had one more case, in round 3 of its returning node on kindnet.
    So the remedies do not end this loss, and why that peer's takeover ran out of time is not on record.
11. **The low windows under the 2 s buffer on Cilium.**
    Four of ten host-kill windows were below 160 ms, where K41 has 596 to 1934 ms.
    A change that arrives late in a buffer period that is already open would be applied sooner; that is a reading and was not tested.
12. **Reasoned and not shown by a run:** the node step's message when the reader's call into the node stalls at the deadline, and the path of `TestMeasureReturningNode` on which a peer does not answer in time.
13. **Not verified: the reader on a third data plane.**
    kube-proxy in its IPVS mode has the chain that the reader looks for, and the reader would read nothing there.
    The guard of C86 then fails the test at its node step, later than at its start.
14. **The original run of finding 2** is "likely" and not "established": see [The original run](#the-original-run).
15. **Two splits of the investigation that are far from one in two,** taken for chance without a test.
    On Cilium, 9 of the 11 settle calls inside the window of one outage run went to the paused pod, where the loop's calls in the same state split 41 to 48.
    On kindnet, the three settle calls all reached the live pod in 7 of 28 runs, where one run in eight is expected.
16. **Four calls of the gate's measurements on kindnet that timed out alone:** one in the hand-over measurement and three during the pauses of the returning-node measurement, see [the measurements of the gate](#the-measurements-on-kindnet).
    No hand-over was near them, and the node's connection tracking shows no connect for any of them.
    A name lookup without an answer would look like this; that is reasoned.
    The ten call loops of `make test-e2e` that assert no failed call lost none of their 4224 calls on kindnet in the gate.
    It was not looked into.
17. **The interface restart of `make test-stickiness` cost 9 calls on Cilium in the gate,** where the runs on record had 6 on Cilium and 3 or 4 on kindnet.
    It is one run, and the test asserts the end state only.
    It was not looked into.
    In the gate of the two remedies it cost 3 calls on each CNI.
18. **The failed calls of a container that restarts in place.**
    `TestContainerRestartInPlace` counted 11 of 168 and 7 of 224 failed calls on kindnet on 2027-01-02, where earlier runs on kindnet had 2 to 8: see [The tests before and after the remedy](#the-tests-before-and-after-the-remedy).
    In the gate of the two remedies, later that day, it counted 6 of 255 on kindnet and 6 of 182 on Cilium.
    No cause is established.
19. **What the mirroring of an `Endpoints` object does to the UDP Service** (K51).
    The gate of the two remedies settled one half: without the label the control plane writes a second slice with every address of the object.
    Other parts of K51 stay read, see [The mirrored slice, without the product](#the-mirrored-slice-without-the-product).
    What a data plane does with such a slice beside the pods' own was not run.
    The label keeps the product from it (C110).
20. **That a remote's flow survives a container restart in place** (K52).
    The test shows that the pod's slice of the UDP Service gets no write; no cluster test looks at the flows.
21. **kube-proxy in its nftables and ipvs modes, and Kubernetes versions other than v1.36.1.**
    That the same code serves the three modes from v1.32.0 to v1.36.1 is read.
22. **The targets outside `make test-e2e` with the two remedies.**
    The gate of the two remedies ran the whole of `make test-e2e` with them on both CNIs, see [The gate of the two remedies](#the-gate-of-the-two-remedies).
    It ran `make test-stickiness` on both CNIs and `make test-controller-memory` on kindnet, see [The stickiness and the controller's memory](#the-stickiness-and-the-controllers-memory).
    Of `make test-measure` it ran the rollouts on both CNIs and the returning node on kindnet.
    The returning node has not run with the remedies on Cilium.
23. **Whether the remedies add to the controller's memory.**
    The one run with them had the largest peak on record, 66.4 MiB, where six earlier runs had 52.95 to 65.17 MiB.
    The creation of its sites was also the slowest on record, and the slow runs had high peaks before.
    Every create waits for the controller's webhook, and the log does not show whether the controller made the creation slower.

## The gates

The gate ran on 2026-12-28 and 2026-12-29 on one machine, with one kind cluster at a time.
It ran on the commit "docs: say who can add an e2e label".
The commits after it change files under `docs/design/` only.
The machine was not suspended during the gate: the system's journal shows no suspend in that time, and every test ran its usual time.

| Gate | CNI | Result | Time of `go test` | Wall time |
|---|---|---|---|---|
| `make lint` | | pass, 0 issues | | 1 s |
| `make lint-e2e` | | pass, 0 issues | | 1 s |
| `make lint-workflows` | | pass | | under 1 s |
| `make test` | | pass | | 207 s |
| `make check-generated` | | pass | | 4 s |
| `make helm-lint` | | pass, both lints | | under 1 s |
| `make helm-unittest` | | pass, 46 tests in 6 suites | | under 1 s |
| `make docs` | | pass, no warning | | 2 s |
| `make docs-lint` | | pass, no finding | | 1 s |
| `make e2e-cluster` | kindnet | pass | | 86 s |
| `make test-e2e` | kindnet | pass, 18 of 18 | 1809.251 s | 1853 s |
| `make test-stickiness` | kindnet | pass, 3 of 3 | 396.086 s | 413 s |
| `make test-measure` | kindnet | pass, 4 of 4, every round with its line | 1117.070 s | 1135 s |
| The scan for leftover loops | kindnet | no loop | | |
| The kill check, twice | kindnet | no loop left | | |
| `make e2e-cluster-delete` | kindnet | pass | | 2 s |
| `make e2e-cluster` | Cilium | pass, datapath verified | | 174 s |
| `make test-e2e` | Cilium | pass, 18 of 18 | 1803.323 s | 1847 s |
| `make test-stickiness` | Cilium | pass, 3 of 3 | 403.792 s | 421 s |
| `make test-measure` | Cilium | pass, 4 of 4, every round with its line | 1257.844 s | 1275 s |
| The scan for leftover loops | Cilium | no loop | | |
| The kill check, twice | Cilium | no loop left | | |
| `make e2e-cluster-delete` | Cilium | pass | | 3 s |
| `make docs` and `make docs-lint`, on the tree with this record | | pass, no warning, no finding | | |

The wall time of an e2e target includes the build of the images and the install of the chart.
`make docs` builds the published documentation under `docs/sources/` and does not build `docs/design/`.
The relative links and the anchors of this record were checked apart from that build.

The plan's gate asks for the three e2e targets on kindnet and on Cilium, with every failure sorted by C95.
All three passed on both CNIs, in one run each, so there was nothing to sort.
The pass of `make test-e2e` on Cilium does not show that finding 1 is gone.
Neither rollout of the two rollout tests was adjacent there.
In the same cluster the forced hand-overs of `make test-measure` lost calls, and so did the one rollout of the returning-node measurement that was adjacent for acme: 5 calls, with a gap of 267 ms.

Cilium's datapath check printed this line for the cluster of the gate:

```text
install-cilium.sh: datapath verified on cloud-dialin-cilium-worker cloud-dialin-cilium-worker2 cloud-dialin-cilium-worker3 cloud-dialin-cilium-worker4: kube-proxy replacement, native routing, BPF host routing, BPF masquerading, TCX, WireGuard with node encryption, NodePort SNAT, full socket LB
```

After the gate no kind cluster, no paused node and no container of the tests was left.

## Open points for the maintainer

The maintainer decided points 1 to 4 on 2027-01-01.
Each keeps its earlier text under the decision, because the decision rests on it.

1. **The remedy for the rollout's loss** (finding 1).
   **Decided:** candidate B, built in and without `minReadySeconds` beside it; one probe result is enough, pass or fail.
   It is built: see [The remedy](#the-remedy).
   When this point was written, nothing of a remedy was built.
   The follow-up plan names four places where a remedy could act; the returning node's measurement raises a fifth.
   The table says, per candidate, what a measurement shows and what is only reasoned, against three losses.
   Loss 1 is the adjacent hand-over of finding 1.
   Loss 2 is the returning node's early take: the DaemonSet takes `next` while the returned node has no pod that counts.
   Loss 3 is the Ready pod whose peers are not back: the rollout takes a site's other server while the site's endpoint on the Ready pod is not ready, or is ready in the API and does not serve.

   | Candidate | Loss 1, the adjacent hand-over | Loss 2, the early take | Loss 3, a Ready pod whose peers are not back |
   |---|---|---|---|
   | A. `minReadySeconds` on the DaemonSet | **Measured:** with 3 s no API gap and no failed call, in 10 rollouts of the investigation (7 adjacent) and 4 of this plan (2 adjacent), on Cilium; the new endpoint was ready 1877 to 3851 ms before the old one left. Not measured: 2 s, kindnet, and a new pod whose first probe fails. | **Reasoned** from the source: no change. The returned node is not in the DaemonSet's count until its new pod exists, whatever makes a pod available. | **Reasoned** from measured times: the endpoints of the five lossy cases of Task 3 were ready 12 to 171 s after their pod's Ready, more than a wait of some seconds covers. |
   | B. The pod is Ready only when the endpoints of its sites are written with a probe result | **Measured** for the same condition in another place: a forced hand-over that waited for the endpoint had no gap and lost nothing, in 8 rounds of the investigation and 3 of this plan, on Cilium. **Reasoned:** a readiness of the pod that waits for the same would make the DaemonSet wait likewise. No run changed the pod's readiness. | **Reasoned:** no change, for the reason of row A. | **Reasoned:** an endpoint that is written as not ready, because its peer is not back, still lets the pod be Ready. |
   | C. The leaving pod keeps its endpoint serving while it terminates | Not measured. **Read:** the leaving pod serves for 5 s after it deleted its slices (K35), and the flows of the investigation show connects reaching it until the caller's node dropped it. **Reasoned:** the longest wait of an endpoint behind its pod was 1941 ms, less than those 5 s. Whether each data plane sends connects to an endpoint that is serving and terminating, when no ready one is left, was not verified. | **Reasoned** from measured times: the site of `next` had no ready endpoint for 9.7 to 15.8 s, longer than the 5 s. | **Reasoned** from measured times: the gaps were 0.96 to 17.0 s in the eleven cases on record that lost calls, and nine of them were longer than the 5 s; see [The cases of loss 3](#the-cases-of-loss-3). |
   | D. A slice is written at once when its state changes | Not measured. **Read** (K40): in 89 of 95 new pods the endpoint turned ready 1.00 to 1.02 s after `port passes`, the wait for the next slice round. **Reasoned:** the gap shrinks by up to that second and stays where the pod is Ready before its probe has passed. | **Reasoned:** no change. | **Reasoned:** the endpoint is ready up to a second sooner, of 12 to 171 s. |
   | E. A rollout that the operator drives itself, with the update strategy `OnDelete`: it takes a server only when each of its sites has another server that serves it | **Measured** for one site: the forced hand-overs ran with `OnDelete` and, when they waited for the other server's endpoint, had no gap and lost nothing (the 8 and 3 rounds of row B). | **Reasoned:** the condition does not use the DaemonSet's count, so it would hold `next` back while the returned node's endpoint is not ready. No run. | **Reasoned:** the same condition covers an endpoint that is not ready. **Measured** against a condition that reads the API alone: in round 3 of the gate on kindnet the rollout took worker-1 while the API showed pair-w1's endpoint on the returned node's new pod as ready, and the calls through it timed out. What such a rollout does for a site that has no other server, or whose other peer does not come back, is open. No run. |

2. **Whether the two rollout tests may stay red until then.**
   **Ended** with the remedy (C99): a call that one of the two tests loses is a finding again, whatever its logged hand-over says.
   `TestRolloutWaitsForADownNode` still meets the returning node (K42).
   Acme has no server on that node, so the return alone cannot cost acme a call.
   A failure of the test counts as the returning node's only when its log shows that the DaemonSet took one of acme's two servers, worker-1 and worker-3, while the other had no ready pod, after the line `down node: <node> unpaused`.
   Either of two lines shows it:
   - The lines `rollout log` name each gateway node's live pod with its readiness, once a second when something changed.
     The first line without the old pod of one of the two servers then has no pod with `ready=true` on the other.
   - The line `measure: rollout test=TestRolloutWaitsForADownNode` has a negative `pod_ready_to_delete_ms`: the pod on the server that came second was deleted before the new pod on the first one was Ready.

   Any other failure of the test is a finding, also one whose log shows neither line.
   The log has three limits: the rollout log can miss a state shorter than a second, its last line counts the nodes without a ready pod and does not name them, and the hand-over's line says `unavailable` when the recorder lacks a part of the hand-over.
   Before the remedy it was open:
   `TestRolloutLosesNoCall` and `TestRolloutWaitsForADownNode` keep their assertion of no failed call for acme.
   They can fail by the established cause on both CNIs, and C95 says when such a failure is no new finding.
   Both are part of `make test-e2e`, which the weekly e2e job runs.
   In the runs of this plan that logged their hand-over, the two tests failed in four of eight on Cilium and in none of six on kindnet.
   In the gate both passed on both CNIs; on Cilium neither rollout was adjacent.
3. **The node step's limit of 3 s** (C85).
   **Decided:** the 3 s stay.
   It rests on the longest windows measured without a change to the cluster: 1283 ms on Cilium and 1225 ms on kindnet.
   The step waited at most 1.1 s on kindnet and 0.4 s on Cilium in the runs without a change to the cluster, and up to 1.9 s with the agent's buffer at 2 s.
4. **The returning node** (finding 3).
   **Deferred:** a rollout that the operator drives, and a test that asserts on the two losses.
   `maxUnavailable: 1` is no promise that a site keeps a server while a node returns, and a Ready gateway pod does not mean that its peers are back.
   The spec's "Rollouts and outages" now says that its sentence on the waiting rollout holds for healthy nodes and not for a node that returns (C109).
5. **The calls C85 to C95 of the follow-up plan and C96 to C111 of the plan of the two remedies.**
   Both plans ask the maintainer to check them.

### The cases of loss 3

The cases of loss 3 on record, from the `measure: returning` lines of every returning-node round.
A case is a pair site with an API gap after the return, unless it is the site of `next` in a round in which the DaemonSet did not wait: that gap is loss 2.

| Run | CNI | Round | Site | `api_gap_ms` | `failed_return` |
|---|---|---|---|---|---|
| Task 3 | kindnet | 4 | pair-w3 | 52 | 0 |
| Task 3 | kindnet | 5 | pair-w2 | 13887 | 11 |
| Task 3 | kindnet | 6 | pair-w1 | 13896 | 9 |
| Task 3 | kindnet | 6 | pair-w2 | 12017 | 8 |
| Task 3 | Cilium | 2 | pair-w1 | 11954 | 116 |
| Task 3 | Cilium | 5 | pair-w2 | 15034 | 144 |
| The later run | kindnet | 1 | pair-w3 | 7908 | 23 |
| The later run | kindnet | 2 | pair-w1 | 5911 | 4 |
| The gate | kindnet | 3 | pair-w1 | 6000 | 10 |
| The gate | kindnet | 3 | pair-w3 | 1734 | 6 |
| The gate | Cilium | 1 | pair-w1 | 960 | 10 |
| The gate | Cilium | 2 | pair-w3 | 17023 | 164 |

The table holds the rounds of December 2026.
The gate of the two remedies adds one case: kindnet, round 3, pair-w1, with an `api_gap_ms` of 16154 and a `failed_return` of 13.

Eleven of the twelve cases lost calls, and the one with a gap of 52 ms lost none.
Two cases are the mechanism of finding 1 at the returned node: the probe of the site's peer had passed before the pod was Ready, and the endpoint was ready after the pod.
In the case of 52 ms the probe passed 923 ms before the pod's Ready and the endpoint was ready 83 ms after it.
In round 1 of the gate on Cilium, where the DaemonSet had waited and the site is that of `next`, they were 12 ms and 998 ms.
The ten others have gaps of 1.7 to 17.0 s.
In round 3 of the gate on kindnet, the rollout took pair-w1's other server while the API showed the site's endpoint on the Ready pod as ready and the pod's dials to the site's host timed out.
The gap of 6000 ms opened when the pod's probes withdrew that endpoint.
