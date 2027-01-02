# Plan 4c findings: the settle step, the returning node, the measurements, implementation plan

**Goal:** Close what the three open findings of plan 4c leave to the tests. The failover helper waits until the caller's node has dropped the gone pods, so that no call after the settle can reach one (finding 2, solved). A measurement shows what a rollout that meets a returning node costs a site with a peer on that node (finding 3, data for a new decision). The recorder that established the causes becomes an on-demand measurement of the repository; it will prove the remedy for the lost calls of a rollout (finding 1), which is not in this plan. The causes are recorded.

**Architecture:** No change to the operator or the chart. The parts, by place:

- `e2e/restart/backends.go`: one reader of the backends that a node's data plane holds for a Service, for Cilium and for kube-proxy;
- `e2e/restart/calls.go`: `awaitFailover` gets a node step between the slice step and the calls;
- `e2e/restart/measure_record.go` and `measure_test.go`: the recorder and four measurements, `TestMeasure*`;
- `Makefile`: the target `test-measure`, outside `test-e2e`;
- `docs/sources/how-to/develop.md`: the two labels of the e2e job and the new target;
- `docs/design/`: a results file for the findings, the carry-over, and the spec's testing text.

```mermaid
flowchart LR
    fault["fault"] --> slice["slice step: the slices are gone, 15 s"]
    slice --> node["node step: the caller's node dropped the gone pods, 3 s"]
    node --> settle["N calls in a row, 5 s from the slice change"]
    settle --> calls["the calls after them"]
    reader["backends.go: reader on the caller's node"] --> node
    reader --> measure["test-measure: measure lines"]
```

**Tech Stack:** as plan 4c: Go 1.27, client-go v0.37.4, testify v1.12.1, kind v0.32.0 with `kindest/node:v1.36.1` (kube-proxy in its iptables mode), Cilium 1.20.2, Docker.

**Spec:** [../specs/2026-12-09-cloud-dialin-design.md](../specs/2026-12-09-cloud-dialin-design.md). Read before starting: "Design": "Testing" and "Rollouts and outages". Also read [plan 4c](2026-12-23-p4c-e2e.md) (K28, K29, C73, C74, C78, C82), the [findings of its results](../milestones/2026-12-m4c-e2e.md#findings), and findings 1 to 3 of its [carry-over](p4c-carryover-for-later.md).

**Preconditions:** stop if one is missing.
1. The branch `test/p4c-e2e` is at `3d7587d` or later, and pull request 12 is a draft.
2. The worktree holds the two files of the investigation, uncommitted: `e2e/restart/measure_record.go` and `e2e/restart/measure_test.go`. With them, `make lint-e2e` reports 17 findings.
3. The maintainer's decisions of 2026-12-28 (below) stand.
4. No other kind cluster runs on the machine (`bin/kind get clusters`), and the host has Docker and the `wireguard` kernel module.

File references name symbols, not lines: the plan was written against `test/p4c-e2e` at `3d7587d`. The numbers below are those of an investigation on 2026-12-28, on one machine and both CNIs. Its raw events and its analysis scripts stay on the machine that ran it; Task 5 writes the numbers and the tables into the results file.

**Place in the sequence:** plan 4c ended with pull request 12 as a draft and three open findings. The investigation established the causes of findings 1 and 2 (K33 to K41). This plan solves finding 2, measures finding 3, and brings the measurements into the repository. The remedy for finding 1 follows as an amendment to this plan, when the maintainer has decided how a rollout waits: it is the [plan of the two remedies](2027-01-01-p4c-remedies.md). Until then the two rollout tests can fail by the established cause (C95). The gate is Task 5. The tasks push nothing. After the gate the branch is pushed and pull request 12 gets the new text; it stays a draft.

## Decided by the maintainer on 2026-12-28

1. **Pull request 12 stays a draft.** The cause of the lost calls of a rollout is established first; then the maintainer decides how the rollout waits. That decision is pending.
2. **The lost call after the settle step must be solved.**
3. **The returning node:** at least tests are added; then its relevance is looked at; then the maintainer decides anew.
4. **The controller's memory limit of 192Mi and its request of 96Mi stand.**
5. **Plan files need not follow the documentation style rules** as long as they are not part of the published documentation.
6. **The labels `e2e` and `e2e-cilium` exist in the repository** and are on pull request 12.

## Not in this plan

- **The remedy for the lost calls of a rollout** (decision 1). An amendment adds its tasks. The four places where a remedy could act, as candidates: `minReadySeconds` on the DaemonSet; the pod reporting Ready only when the endpoints of its sites have been written with a probe result; the leaving pod keeping its endpoint as serving and terminating during its drain; writing a slice at once when its state changes, instead of at the next round.
- **What the spec says and what the two rollout tests assert until the remedy exists.** `TestRolloutLosesNoCall` and `TestRolloutWaitsForADownNode` keep their assertions (C95).
- **A guard in the operator against the returning node's second server, and an assertion on it** (decision 3). Task 3 delivers the data.
- **The points the investigation did not determine,** apart from what Task 2's log and Task 3 measure. Task 5 lists them as rows of the carry-over.
- **The analysis scripts and the raw events of the investigation.** The `measure:` lines carry the quantities instead (C90).

## Behaviour this plan relies on

Tasks cite these facts by number; K1 to K32 are the earlier plans'. Each fact says how it is known. **Established** means events of all boundaries on one clock and, where one is named, an experiment that changes one thing. **Read** means taken from the numbers and the code, without an experiment. A hand-over is the moment a rollout goes from one node to the next; it is adjacent for a site when the two nodes are the site's two servers.

- **K33 The API gap and its two edges (established).** In a rollout the DaemonSet controller deletes the next node's pod 8 to 19 ms after the API shows the last node's new pod Ready. In an adjacent hand-over the API then shows no ready endpoint of the site from the deletion of the leaving pod's slice (K35) until the new pod's endpoint is ready (K34): 434 to 1532 ms in the rounds that lost calls. The gap has two edges: the moment the rollout takes the next server, which follows the pod's readiness, and the moment the leaving pod's endpoint leaves the API. Experiments on Cilium: a forced hand-over at pod Ready lost calls in 3 of 8 rounds; one that waited for the endpoint lost none in 8; `minReadySeconds: 3` lost none in 10 rollouts, 7 of them adjacent, and the new endpoint was ready 1877 to 3851 ms before the old one left.
- **K34 A new pod is Ready before its endpoint (established).** In 65 of 95 new pods the endpoint of the site turned ready after the pod's Ready, by up to 1.9 s (from 1274 ms before to 1941 ms after). Readiness says that the takeover ended and the slices were written once (K28), not that an endpoint is ready.
- **K35 A leaving pod deletes its slices first (established).** It is the first step of the drain (`internal/gateway/drain.go`), 21 to 38 ms after the pod's deletion. The pod serves for `DrainDelay`, 5 s, after that.
- **K36 The caller's node follows the API late (established).** Cilium: the agent buffers the API's events for up to its `lb-reflector-wait-time`, 500 ms by default: 16 to 526 ms in 159 of 160 lone changes, and once 1255 to 1283 ms, whose cause was not looked for. With the buffer at 50 ms: 8 to 79 ms. kindnet: kube-proxy has `iptables.minSyncPeriod: 1s` in a kind cluster: 16 to 64 ms for a lone change (160 changes), and a median of 951 ms, at most 1055 ms, for a change 100 ms after another (80 changes).
- **K37 A connect to a Service without a backend.** Cilium: it fails within 5 ms with "Host is unreachable", and no SYN leaves the node (established: all 413 failed calls of the rollouts). kindnet: it is refused only after about 1.0 s (1003 to 1070 ms), and it is answered when a backend is there by then (established for what the call sees; the mechanism is read, without a packet capture). kindnet, seen twice: a connect that is neither rejected nor translated while kube-proxy swaps its rules times out after 2 s (read).
- **K38 The order of a rollout is random, and the loss needs an adjacent hand-over (established).** The DaemonSet controller takes the nodes in the order of a Go map. With four nodes a plain rollout is adjacent for acme in one case of two, and the down-node test in two of three, because the returned node goes first. Of the adjacent hand-overs, in rollouts and forced, 9 of 16 lost calls on Cilium and 8 of 13 on kindnet, there 15 of 46691 calls in all (K37). No rollout without an adjacent hand-over lost a call, 3 on Cilium and 5 on kindnet.
- **K39 A withdrawing pod refuses before its slice says so (established).** The proxy refuses connections for the site (`dialin_proxy_connections_total{result="no-peer"}`) from about 1.0 s before the slice turns not ready in the API (1004 to 1016 ms in 35 of 40 withdrawals). The slice follows at the pod's next slice round.
- **K40 An endpoint is ready 1.0 s after "port passes" (read).** In 89 of 95 new pods the endpoint turned ready 1.00 to 1.02 s after the pod's log line. The probe loop (`runPeriod` in `internal/probe/prober.go`) and the slice loop (`sliceInterval` in `internal/gateway/serve.go`) both tick every second, in phase.
- **K41 The window of a failover (established).** From the API's change of a gone pod's slice until the caller's node has dropped the pod, a connect still reaches it with its share of the backends, one in two in every use of `awaitFailover`. Cilium: 0 to 527 ms in 50 faults. kindnet: 0 to 102 ms when the slice changes alone, and 916 to 1225 ms in 38 of 40 faults in which another slice of the same dead member was deleted just before: one `epslices.DeletePod` deletes a dead member's slices in the order of their names, 2 to 13 ms apart, and kube-proxy applies the first at once and the others a second later (K36). N answered calls in a row say no more than (1/2)^N. In 142 faults no connect went to a gone pod after the sample of the node that showed the drop. Experiment on Cilium: with the buffer at 2 s the window was 596 to 1934 ms, and 3 of 6 runs of the crosswise scenario lost calls after the settle.
- **K42 A returning node (measured by Task 3 in twelve rounds, six per CNI; this text supersedes the earlier one, which said that the CNIs differ).** When a paused node returns during a rollout, the DaemonSet deletes the next node's pod while the returned node has no ready pod, on kindnet and on Cilium alike: in 5 of 6 rounds on each CNI it took the next node 5.2 to 6.3 s after the return, and the two gateway servers were both without a ready pod for 12.5 to 15.9 s. In the sixth round on each CNI it waited until the returned node's new pod was Ready. The earlier text rested on six runs on kindnet, with 6 to 16 s, and on two runs on Cilium in which the DaemonSet waited; it took that for a difference between the CNIs. The reason is read from the DaemonSet controller's source (Kubernetes v1.36.1, `rollingUpdate` in `pkg/controller/daemon/update.go`): a pod that is terminal and has a deletion timestamp does not count as unavailable, so the count is free the moment the returned node's old pod turns Succeeded. K28 does not say this. The rounds are in the [results](../milestones/2026-12-m4c-findings.md#finding-3-a-returning-node).

## Calls made while planning (please check)

They continue the numbering after C84.

- **C85 The node step and its limit.** After the slice step, `awaitFailover` waits until the caller's node holds none of the gone pods as a backend of the site's Service, read from the node (C89). The limit is 3 s from the last slice change, the point from which C73's 5 s count. It rests on the longest windows measured, 1283 ms on Cilium (K36) and 1225 ms on kindnet (K41): 3 s is more than twice that, and it leaves 2 s for the N calls, which took 0.65 s at most in the investigation. C73's 15 s and 5 s stay, so a failover still ends within 20 s. A node that needs longer is a finding. [Task 2]
- **C86 The gone pods need no new field.** In all six uses they are the gateway pods on `failover.nodes`. The helper reads their addresses and starts the reader when it begins, while they are still backends. A gone address that no sample ever showed as a backend fails the step: a reader that parses nothing would otherwise pass at once. The margin that keeps this guard from racing: in the fifteen uses of the CI runner's jobs of 2026-12-28, on both CNIs, the first slice change came 5.6 to 11.8 s after the fault; in the investigation the node's first sample started at most 0.4 s after the recorder did (89 to 316 ms in 36 runs on Cilium, 39 to 360 ms in 56 on kindnet). No test of the parsers alone: no make target would run it. [Task 2]
- **C87 The slice step polls the slices of the site on all of `failover.nodes` in one loop every 50 ms** instead of node after node every 250 ms, so that each slice's change is stamped to 50 ms and one list's time. The logged window counts from that sample's stamp, which is taken when its list has returned, not from the watch event as K41's numbers do, so it reads up to 50 ms plus one list's time shorter. A negative number means that the node was ahead of that stamp: the run of Task 2 on kindnet logged an upper bound of -67 ms. [Task 2]
- **C88 The N calls in a row keep their count per use** (3; 5 for the zone outage of the crosswise test) and their deadline. They no longer have to outlast the window. They show that the servers left answer within C73's 5 s, and unchanged counts keep the runs comparable with the records. [Task 2]
- **C89 One reader, two data planes; another one fails.** `startNodeBackends` reads the agent's load-balancing map on the node when the DaemonSet `cilium` exists in `kube-system` (`harness.cilium`), and kube-proxy's rules when the node's `nat` table has the chain `KUBE-SERVICES`. On any other data plane the test that needs the read fails at its start and names what it looked for. That holds for the failover tests and for the measurements: a fixed wait in its place would bring the weakness back, and a skipped measurement would let `make test-measure` pass with nothing measured. [Tasks 1, 2 and 3]
- **C90 The measurements.** Their names start with `TestMeasure`, which no other target's pattern matches, and `test-measure` stays outside `test-e2e` (C82). The quantities of the `measure:` lines come from two typed sources, the API watch and the node reader, and are computed in Go. The text sources (the pods' logs and counters, the agent's table and flows, the node's connection tracking) feed the events file only, so they run only when `E2E_MEASURE_DIR` is set. One variable, `E2E_MEASURE_ROUNDS`, sets the rounds of every measurement and replaces `E2E_MEASURE_ROLLOUTS` and `E2E_MEASURE_HANDOVERS`; the defaults are 3, and 10 for the lag. A value below 1 is rejected: the measurement fails and names the variable (`measureRounds`). The variables of the experiments stay: `E2E_MEASURE_MIN_READY`, `E2E_MEASURE_HANDOVER_WAIT`, `E2E_MEASURE_HANDOVER_DELAY_MS`, `E2E_MEASURE_LAG_PRECEDE_MS`. Measurements assert the end state only (C78). [Tasks 1 and 3]
- **C91 The two rollout tests log their hand-over** with the line of `TestMeasureRollout`, from the API watch alone: their recorder does not read the caller's node, and the line prints `node_empty_ms=-`. The reader of the caller's node takes 0.82 of a core with Cilium (1.35 without its pause; 0.25 with kube-proxy), too much for the whole time of two tests of the gate on a runner with four cores. C95 sorts by `adjacent`, `api_gap_ms` and `gap_at`, which the watch alone gives. And a reader that a slow runner starves would turn the line into `unavailable`. Their rollout log samples once a second and cannot show an API gap; C95 needs it. No assertion changes, and the line never changes the verdict: when the watch cannot start or the line cannot be computed from it, the test logs `measure: rollout test=<name> unavailable: <why>` and goes on. The measurements keep the reader and stay strict: a round without its line fails. [Task 1]
- **C92 The three sites of the returning-node measurement.** Site `pair-w<N>`, for N = 1, 2, 3, has one remote host with two interfaces: `wg0` dials worker-4, and `wg1` dials worker-N. The hosts are `dialin-remote-g`, `-h` and `-i` with the bodies `remote-g`, `remote-h` and `remote-i`. The tunnel addresses continue C76: 10.33.0.50 and .51, .60 and .61, .70 and .71; the routing tables are 120 and 121. The ports are the harness's `sitePorts`, through `addHostSite`; the controller allocates the gateway ports. [Task 3]
- **C93 The returning-node measurement asserts the end state only:** after the rollout every peer of the five sites answers within 240 s, C78's limit for a peer after a takeover. It counts the failed calls of the pause and those after the return apart: the pause itself costs calls until the paused pod's slices are gone, which is the outage behaviour and not the finding. [Task 3]
- **C94 The proof of the node step.** Red on Cilium is an experiment in the cluster (K41): the buffer of the agent on the caller's node at 2 s, never in the repository, undone in the same task. A run that ends at the node step's limit under that buffer is counted apart: the limit rests on the default buffer. Red on kindnet is a run with the node step taken out, not committed: the baseline of 6 failed runs in 30 was measured with the recorder's copy of the steps, which Task 1 drops. [Task 2]
- **C95 A failure of the two rollout tests is no new finding when its hand-over explains it:** the logged line (C91) shows `adjacent=true` and an `api_gap_ms` above 0, and the failed calls begin at or after the line's `gap_at` and end within 3 s of the gap's end, which is `gap_at` plus `api_gap_ms`. The calls trail the gap because the caller's node follows the API late (K36), and on kindnet a connect without a backend is refused a second later (K37). Seen in three lossy rounds on Cilium: the failed calls began 196 to 250 ms after `gap_at` and ended 262 to 462 ms after the gap's end. The two tests log their failed calls to the second, so the comparison is to the second. It is recorded with that line. A failure whose line is `unavailable` cannot be sorted this way and is recorded as such. Any other failure of any test is a finding, as C74 says. [Task 5]

## Global Constraints

- The Global Constraints of plan 4c hold as written there. Those that bind most here: the repository is public, and the text says "the maintainer"; e2e code lives in `e2e/restart` behind the build tag `restart`, and `make lint-e2e` passes; a new test's name matches its target's `-run` pattern and no other's; a test that pins behaviour shows that it can fail; no bound is loosened to pass; a test registers a `t.Cleanup` for what it changes outside the namespace `dialin-restart`; one kind cluster at a time; no new Go dependency; the commit form.
- No change under `internal/`, `cmd/`, `api/` or `charts/`, and none to an existing test's assertions, bounds or counts. `awaitFailover` changes as Task 2 says, and the two rollout tests gain a log line (C91).
- An experiment changes the cluster, never the repository. The task that starts it undoes it and shows the undo.
- No analysis script and no raw events file enters the repository.
- `docs/sources/how-to/develop.md` follows the documentation rules of plan 4c, and `make docs docs-lint` pass. The files under `docs/design/` follow decision 5.
- The tasks push nothing. After the gate the branch is pushed and pull request 12 gets the new text; it stays a draft.

## Review Focus

The conditions most likely to make the new step or a measurement say more than it knows:

1. **A reader that reads nothing,** for example after a version bump that changes the output it parses. Expected: every failover test fails at the node step with the last raw sample in the message (C86). Task 2 shows it once.
2. **A node that never drops a gone pod.** Expected: the step fails after 3 s and names the address and the node. Task 2 shows it once.
3. **The step hides a loss.** It waits only for what the caller's node does anyway, and the 20 s of C73 stay. The calls that a withdrawing pod resets before its slice changes (K39) lie before the step, as before: the loops in the background log them.
4. **A measurement runs in CI by accident, or passes with nothing measured.** Expected: `TestMeasure` matches no pattern of `test-e2e`; a round without its `measure:` line fails the measurement (C89, C90).
5. **A `measure:` line that disagrees with the investigation.** Task 1 runs three measurements whose answer is known (K33, K36) and compares.

---

### Task 1: The recorder becomes an on-demand measurement

**Files:**
- Create: `e2e/restart/backends.go`
- Modify: `e2e/restart/measure_record.go` and `e2e/restart/measure_test.go` (both new to the repository), `e2e/restart/diagnostics.go`, `e2e/restart/rollout_test.go`, `Makefile`

**Interfaces:**
- Consumes: `setup`, `newHarness`, `setProbeInterval`, `waitRollout`, `gatewayPodUIDs`, `scaleController`, `waitSiteSlices`, `inCaller`, `shortNode`.
- Produces:
  - In `diagnostics.go`: `func (h *harness) ciliumAgent(ctx context.Context, node string) ([]string, error)`, the `kubectl exec` prefix into the container `cilium-agent` of the agent's pod on `node`. `logCiliumConntrack` and `logSiteBackends` use it.
  - In `backends.go`:
    - `type nodeSample struct { prevStart, start, end time.Time; backends map[string][]string }`: one read of a node. The key is `<service>:<port name>`, the value the pod addresses, sorted. `prevStart` is the start of the last sample that showed the state before. A read shows the node at one moment between its start and its end, so the bounds of a change are strict: the node took a sample's state after `prevStart` and before `end`.
    - `func (h *harness) startNodeBackends(t *testing.T, node string, services ...string) *nodeBackends`: picks the reader (C89) and runs one loop on the node that stamps each sample there. Cilium: `cilium-dbg bpf lb list` in the agent, the entries of each Service's cluster address without the head entry. kube-proxy: `iptables-save -t nat` in the node's container, the rules that jump to a `KUBE-SEP-` chain with the comment `<namespace>/<service>:<port name> -> <address>:<port>`. Both loops pause 20 ms between two reads. A `t.Cleanup` stops it.
    - `func (n *nodeBackends) changes() []nodeSample`: the first sample and every sample that differs from the one before. `func (n *nodeBackends) density() (samples int, longest time.Duration)`. `func (n *nodeBackends) stop()`.
  - In `measure_record.go`:
    - `func (h *harness) startRecorder(t *testing.T, name string, services ...string) *recorder`: the typed sources always, the text sources and the file `<E2E_MEASURE_DIR>/<name>.events.log` only when the variable is set (C90). `func (h *harness) tryRecorder(t *testing.T) (*recorder, error)` starts a recorder of the API alone, without the reader of the caller's node and without the text sources, and returns the error where `startRecorder` fails the test (C91). `func (r *recorder) stop()`.
    - `type apiEvent struct { at time.Time; kind, verb, node, service, name, address string; uid types.UID; ready, deleting bool }`, for the gateway's pods (`kind` "pod") and the namespace's EndpointSlices ("slice"), and `func (r *recorder) apiEvents() []apiEvent`.
    - `func (r *recorder) deleteOrder(from, to time.Time) []string`: the gateway nodes, as `shortNode` names them, in the order their pods got a deletion timestamp.
    - `func (r *recorder) apiGap(service string, from, to time.Time) (longest time.Duration, at time.Time)`: the longest time in which the API showed no ready endpoint of the Service, and when it began; both zero for none.
    - `func (r *recorder) nodeEmpty(service, port string, from, to time.Time) (lo, hi time.Duration)`: the longest time in which the caller's node held no backend, as the strict bounds that the samples give. `func (r *recorder) nodeWatched(service, port string, from, to time.Time) error` says whether these numbers hold: nil when the reader's samples cover that time, no two of them more than 250 ms apart, and one of them showed a backend of the port. `handover` returns its error in place of the numbers.
    - `func (r *recorder) handover(service string, from, to time.Time) handoverStats` and `func (s handoverStats) String() string`, which prints `order=<w4,w2,w3,w1> adjacent=<bool> pod_ready_to_delete_ms=<n> pod_ready_to_endpoint_ms=<n> api_gap_ms=<n> gap_at=<15:04:05.000|-> overlap_ms=<n|-> node_empty_ms=<lo>..<hi>`, and `node_empty_ms=-` from a recorder of the API alone (C91). `gap_at` is the local time of day at which the API's longest gap began, and `-` without a gap (C95). The two differences from pod Ready are those of the new pod on the Service's server that the rollout took first: to the deletion of the pod on its other server (K33), and to its own endpoint's readiness (K34; negative when the endpoint was first). `overlap_ms` is the time for which the new endpoint was ready before the old one left, and `-` when there is a gap. `node_empty_ms` is that of the port `http`.
    - `func (c *callLoopRec) failedIn(from, to time.Time) (failed, total int, errs map[string]int)`.
    - `func envInt(t *testing.T, name string, def int) int`, as today. In `measure_test.go`: `func measureRounds(t *testing.T, def int) int`, the value of `E2E_MEASURE_ROUNDS`, which fails the measurement below 1 (C90).
  - The target `test-measure` and `E2E_MEASURE_TESTS = TestMeasure`.

- [ ] **Step 1: One lookup of the Cilium agent.** A structural change in `diagnostics.go` only. The recorder's own lookup in the uncommitted `measure_record.go` is a method of `recorder`, another type, so the package builds with both; Step 3 makes the recorder use the harness's.
Run: `make lint-e2e`
Expected: it fails, and every finding left is in `measure_record.go` or `measure_test.go`. Commit: `refactor: one lookup of the Cilium agent in the e2e diagnostics`.
- [ ] **Step 2: Write `backends.go`.** The recorder's sources `bpf` and `ipt` become its one typed source `node`.
- [ ] **Step 3: Cut the recorder down.** Drop `TestMeasureCrosswise`, `TestMeasureTwoInterfaces`, `TestMeasureOutage` and `TestMeasureWithdraw` with `timedCalls`, `describeCall` and `measuredFailover` (Task 2 logs the window in every run). Keep the core, `TestMeasureRollout`, `TestMeasureHandover` and `TestMeasureDataplaneLag`. The measurements no longer skip without `E2E_MEASURE_DIR`. The lint findings go without a `//nolint`.
- [ ] **Step 4: Print one `measure:` line per round,** at the latest when the test ends. A round whose line cannot be computed fails the measurement.
  - `measure: rollout round=<i> min_ready=<n|-> <handoverStats of acme> failed_80=<n> failed_81=<n> errors=<text=count,...>`;
  - `measure: handover round=<i> wait=<pod-ready|slice-ready> delay_ms=<n>` and the same keys;
  - `measure: lag round=<i> precede_ms=<n|-> not_ready_ms=<lo>..<hi> ready_ms=<lo>..<hi> deleted_ms=<lo>..<hi> created_ms=<lo>..<hi>`: from each change's watch event to the node's sample that shows it, as strict bounds: `lo` to the start of the last sample with the state before, `hi` to the end of the first sample with the change;
  - per test, `measure: node samples=<n> failed=<n> longest_ms=<n>`, and the totals lines as today.
- [ ] **Step 5: Log the hand-over in `TestRolloutLosesNoCall` and `TestRolloutWaitsForADownNode`** (C91): a recorder of the API alone from `tryRecorder`, and after the rollout `t.Logf("measure: rollout test=%s %s failed=%d", ...)`, with `node_empty_ms=-`. The line never changes the verdict: when the watch cannot start or the line cannot be computed from it, the test logs `measure: rollout test=<name> unavailable: <why>` and goes on.
- [ ] **Step 6: Add the target.**
```makefile
# The measurements of a rollout's hand-overs and of the data plane's lag; test-e2e leaves them out.
E2E_MEASURE_TESTS = TestMeasure
.PHONY: test-measure
test-measure: kind lint-e2e docker-build docker-build-gateway e2e-remote-image ## Measure a rollout's hand-overs and the data plane's lag (on demand, not part of test-e2e) in the CNI=kindnet|cilium cluster; E2E_MEASURE_TESTS=<pattern> selects, E2E_MEASURE_ROUNDS=<n> sets the rounds, E2E_MEASURE_DIR=<absolute directory> keeps the raw events.
	$(call e2e-go-test,$(E2E_MEASURE_TESTS),90m)
```
A comment above it names the four variables of the experiments (C90). The help text and the comment name the two measurements that exist; Task 3 adds the third. Variables on the make command line reach the tests through the environment.
- [ ] **Step 7: Check the build, the lint and the names.**
Run: `make lint-e2e`
Expected: `0 issues.`
Run: `go test -tags restart ./e2e/restart/ -list 'TestMeasure'`
Expected: `TestMeasureRollout`, `TestMeasureHandover`, `TestMeasureDataplaneLag`, and no other test.
- [ ] **Step 8: Run on kindnet, and compare with what is known.**
Run: `make e2e-cluster CNI=kindnet && make test-measure CNI=kindnet`
Expected: `ok`; 3, 3 and 10 `measure:` lines of the three kinds; every upper bound of a lag at most about 150 ms (K36: 16 to 64 ms, and one sample).
Run: `make test-measure CNI=kindnet E2E_MEASURE_TESTS=TestMeasureDataplaneLag E2E_MEASURE_ROUNDS=20 E2E_MEASURE_LAG_PRECEDE_MS=100`
Expected: 20 lines; the upper bounds are about one second (K36: median 951 ms).
Then: `make test-zones CNI=kindnet E2E_ZONE_TESTS=TestRollout`, which prints two lines `measure: rollout test=`; a failure under C95 does not stop the task. Then `make e2e-cluster-delete CNI=kindnet`.
- [ ] **Step 9: Run on Cilium, and compare.**
Run: `make e2e-cluster CNI=cilium && make test-measure CNI=cilium`
Expected: `ok`; every upper bound of a lag at most about 600 ms, apart from a rare longer one (K36); a round with `failed_80` above 0 has `adjacent=true` and an `api_gap_ms` above 0 (K33).
Run: `make test-measure CNI=cilium E2E_MEASURE_TESTS=TestMeasureRollout E2E_MEASURE_ROUNDS=4 E2E_MEASURE_MIN_READY=3`
Expected: every round has `api_gap_ms=0` and no failed call; an adjacent round has an `overlap_ms` of about 1.9 s or more (K33).
Run: `make test-measure CNI=cilium E2E_MEASURE_TESTS=TestMeasureHandover E2E_MEASURE_HANDOVER_WAIT=slice-ready`
Expected: every round has `api_gap_ms=0` and no failed call (K33). Keep the cluster for Task 2.
- [ ] **Step 10: Commit.**
```bash
git add e2e/restart/ Makefile
git commit -m "test: measure a rollout's hand-overs and the data plane's lag on demand"
```

### Task 2: The failover helper reads the caller's node

**Files:**
- Modify: `e2e/restart/calls.go`, `e2e/restart/backends.go`

**Interfaces:**
- Consumes: `startNodeBackends`, `nodeSample` (Task 1); `gatewayPodOn`, `siteSlices`, `callsSettleIn`, `logSite`, `shortNode`.
- Produces:
  - `const failoverNodeLimit = 3 * time.Second` beside the two limits of C73, with a comment that names C85 and K41.
  - `type dropSpan struct { lastWith, firstWithout time.Time }` and `func (n *nodeBackends) awaitDropped(ctx context.Context, service string, addrs []string, deadline time.Time) (map[string]dropSpan, error)`: returns once the newest sample shows none of `addrs` among the backends of any port of `service`, with the start of the last sample that showed each address (`lastWith`) and the end of the first that did not (`firstWithout`): the strict bounds of the moment the node dropped it (`nodeSample`). Its errors: the deadline passed, with the addresses still held and the last raw sample; an address that no sample showed (C86).
  - `awaitFailover` and `failover` keep their signatures; no caller changes. The steps: the helper reads the addresses of the gateway pods on `f.nodes` and starts the reader for `f.site` on `h.worker2`; the slice step (C87; 15 s from `f.since`); the node step (`failoverNodeLimit` from the last slice change); `f.settle` calls in a row (5 s from the last slice change, as today); `f.calls` calls. After the node step it logs, per gone pod, `measure: window test=<t.Name()> phase=<phase> site=<site> gone=<worker-N> ms=<lo>..<hi>`: from the pod's slice change to the two times of its `dropSpan`, `lo` to `lastWith` and `hi` to `firstWithout`. On a failure it logs the site, as today.

The gone pods of the six uses, each the pods on `f.nodes` (C86):

| Test, phase | Site | Gone pods |
|---|---|---|
| `TestNodeOutageStopsCalls`, outage | acme | worker-1's, paused |
| `TestZoneOutageKeepsRedundantSites`, zone outage | acme | worker-3's, paused; worker-4 holds no peer of acme |
| `TestTwoInterfacesSurviveAZone`, zone outage | dual | worker-3's, paused |
| `TestCrosswiseHostsSurviveAZoneAndAHost`, zone outage | crosswise | worker-3's and worker-4's, paused |
| the same, host kill | crosswise | worker-1's; it runs and has withdrawn |
| `TestPacketLossLetsGoAndRecovers`, packet loss | acme | worker-1's; it runs and has withdrawn |

- [ ] **Step 1: See it fail on Cilium, before the change.** The cluster is Task 1's, with the images loaded and the chart deployed. Set the buffer of the agent on the caller's node to 2 s (C94); if `wait` finds no pod yet, run it again:
```bash
k="kubectl --context kind-cloud-dialin-cilium -n kube-system"
agent="pod -l k8s-app=cilium --field-selector spec.nodeName=cloud-dialin-cilium-worker2"
$k patch configmap cilium-config --type merge -p '{"data":{"lb-reflector-wait-time":"2s"}}'
$k delete $agent --wait=true && $k wait $agent --for=condition=Ready --timeout=180s
KIND_CLUSTER=cloud-dialin-cilium REMOTE_IMG=cloud-dialin-remote:dev go test -tags restart ./e2e/restart/ -v -count=6 -run 'TestCrosswiseHostsSurviveAZoneAndAHost' -timeout 60m
```
Expected: at least one `--- FAIL` with `call <n> of 20 after the settle` (K41: 3 of 6). If none fails, run the last command once more. If the repeat shows no failure either, stop, undo the buffer as Step 4 does, and report that the baseline does not reproduce; the green runs are then no proof.
- [ ] **Step 2: Write the node step,** `awaitDropped`, and the comments of `awaitFailover` and of the limits.
Run: `make lint-e2e`
Expected: `0 issues.`
- [ ] **Step 3: See it pass on Cilium with the same buffer.**
Run: the last command of Step 1 with `-count=10`.
Expected: 10 lines `--- PASS`; 30 lines `measure: window`, three a run, the longest about 2 s. A run that ends at the node step's limit is counted apart and repeated (C94).
- [ ] **Step 4: Undo the experiment, and show the undo.**
```bash
$k patch configmap cilium-config --type json -p '[{"op":"remove","path":"/data/lb-reflector-wait-time"}]'
$k delete $agent --wait=true && $k wait $agent --for=condition=Ready --timeout=180s
$k get configmap cilium-config -o jsonpath='{.data.lb-reflector-wait-time}'
```
Expected: the last command prints nothing.
- [ ] **Step 5: Show that the step can fail** (Review Focus 1 and 2), each run not committed: with the address of a live server's pod in place of a gone one, a run fails after 3 s and names the address and the node; with an address that no sample shows, which stands in for a reader that parses nothing, it fails with the message of C86 and the last raw sample.
- [ ] **Step 6: Run all six uses on Cilium.**
Run: `KIND_CLUSTER=cloud-dialin-cilium REMOTE_IMG=cloud-dialin-remote:dev go test -tags restart ./e2e/restart/ -v -count=1 -run 'TestNodeOutage|TestZoneOutage|TestTwoInterfaces|TestCrosswise|TestPacketLoss' -timeout 30m`
Expected: `ok` for the five tests of the table, which are all that the pattern matches; seven `measure: window` lines, none above about 600 ms apart from the rare longer one of K36. Then `make e2e-cluster-delete CNI=cilium`.
- [ ] **Step 7: See it fail and pass on kindnet.**
Run: `make e2e-cluster CNI=kindnet && make test-zones CNI=kindnet E2E_ZONE_TESTS=TestTwoInterfaces`, then, with the node step taken out and not committed (C94): `KIND_CLUSTER=cloud-dialin-kindnet REMOTE_IMG=cloud-dialin-remote:dev go test -tags restart ./e2e/restart/ -v -count=10 -run 'TestTwoInterfacesSurviveAZone' -timeout 60m`
Expected: at least one `--- FAIL` with `call <n> of 20 after the settle`. If none fails, run it once more. Put the step back. If the repeat showed no failure either, stop and report that the baseline does not reproduce; the green runs are then no proof.
Run: the same command with `-count=30 -timeout 120m`.
Expected: 30 lines `--- PASS` and none `--- FAIL`; 30 `measure: window` lines, most of them about one second (K41: 992 to 1225 ms in 28 of 30).
Run: the command of Step 6 with `cloud-dialin-kindnet`.
Expected: `ok`, and seven lines. Keep the cluster for Task 3.
- [ ] **Step 8: Commit.**
```bash
git add e2e/restart/
git commit -m "test: the failover helper waits for the caller's node"
```

### Task 3: Measure the returning node

**Files:**
- Modify: `e2e/restart/measure_test.go`, `e2e/restart/measure_record.go`, `Makefile`

**Interfaces:**
- Consumes: `startRecorder`, `startCalls`, `deleteOrder`, `apiGap`, `nodeEmpty`, `nodeWatched`, `failedIn`, `envInt`, `measureRounds`, `runName` (Task 1); `newHost`, `newIface`, `addHostSite`, `ifaceBody`, `pauseNodes`, `unpauseNode`, `waitPodNotReady`, `gatewayPodOn`, `setProbeInterval`, `waitRollout`, `waitAnswer`.
- Produces: `func (r *recorder) noneReady(servers []string, from, to time.Time) time.Duration`: the time in which none of the nodes had a Ready gateway pod. `TestMeasureReturningNode`, part of `test-measure` by its name.

- [ ] **Step 1: Write `TestMeasureReturningNode`:** the scenario of `TestRolloutWaitsForADownNode` with the recorder and five sites.
```go
h := setup(t) // acme and other
// C92: hosts g, h, i; site pair-w<N> has wg0 on h.worker4 and wg1 on worker-N
rec := h.startRecorder(t, h.runName("returning"), siteName, otherSiteName, "pair-w1", "pair-w2", "pair-w3")
// one call loop per site, port 80, every 100 ms
for round := 1; round <= measureRounds(t, 3); round++ {
    // pause worker-4; wait up to 120 s for its pod's Ready false (K28)
    // setProbeInterval: 4 s and 3 s in turn; 60 s, as the test
    // unpause worker-4: the return; waitRollout
    // end state (C93): every body of every site answers within 240 s of the rollout's end
    // one line per site
}
```
The lines: per round `measure: returning-next round=<i> next=<worker-N|-> next_after_ms=<n|->`, and per round and site `measure: returning round=<i> site=<name> servers=<worker-N,..> both_down_ms=<n> api_gap_ms=<n> node_empty_ms=<lo>..<hi> failed_pause=<n> failed_return=<n> calls=<n>`. `next` is the first node other than worker-4 whose pod the DaemonSet deletes after the return, and `next_after_ms` counts from the return; both are `-` when no such pod is deleted before the round's end. They describe the round, so they stand on a line of their own. A site's line holds the site's own numbers, from the return to the end of the round: `both_down_ms` is `noneReady` of the site's servers, the time in which none of them had a Ready gateway pod, and always a number; `api_gap_ms` and `node_empty_ms` are the site's. For the site of worker-4 and `next`, `both_down_ms` equals what the earlier line printed, the time from `next`'s deletion on in which neither of the two had a Ready pod, as long as `next`'s pod was Ready from the return to its deletion. A round in which a watch of the API listed again between the return and the round's end prints no line and fails: `both_down_ms`, `api_gap_ms` and the `returning-next` line come from the watch, while `failed_pause`, `failed_return` and `calls` come from the call loops and `node_empty_ms` from the node's reader. Before `nodeEmpty`, the test asks `nodeWatched` for the site's port `http` over that window: a round whose window the reader did not watch fails with that error and prints no line. No assertion on a loss.
In the `Makefile`, the help text of `test-measure` and the comment above `E2E_MEASURE_TESTS` gain "a returning node" as the third measurement.
- [ ] **Step 2: Check the lint and the names.**
Run: `make lint-e2e && go test -tags restart ./e2e/restart/ -list 'TestMeasure'`
Expected: `0 issues.`, and four tests.
- [ ] **Step 3: Run six rounds on kindnet,** with the raw events kept in a directory outside the repository. K42 rests on six runs on kindnet and two on Cilium; six rounds more on each make the frequencies firmer. The default stays 3.
Run: `make test-measure CNI=kindnet E2E_MEASURE_TESTS=TestMeasureReturningNode E2E_MEASURE_ROUNDS=6 E2E_MEASURE_DIR=<absolute directory outside the repository>`
Expected: `ok`; 6 lines `measure: returning-next` and 30 lines `measure: returning` of six rounds. By K42 `both_down_ms` of the site `pair-w<N>` of `next` is above 0. Whether that site loses calls is what the run finds out. Then `make e2e-cluster-delete CNI=kindnet`.
- [ ] **Step 4: Run six rounds on Cilium.**
Run: `make e2e-cluster CNI=cilium`, then the command of Step 3 with `CNI=cilium`, then `make e2e-cluster-delete CNI=cilium`.
Expected: `ok`, 6 lines `measure: returning-next` and 30 lines `measure: returning`. By K42 `both_down_ms` of the site of `next` was 0 in two runs; another value is recorded, not asserted.
- [ ] **Step 5: Commit.**
```bash
git add e2e/restart/ Makefile
git commit -m "test: measure a rollout that meets a returning node"
```

### Task 4: The developer page names the two labels and the new target

**Files:**
- Modify: `docs/sources/how-to/develop.md`

- [ ] **Step 1: Extend the section "Run the end-to-end tests".** How to run the e2e job on a pull request, as the step `select` of `.github/workflows/e2e.yml` decides it: the label `e2e` runs it with kindnet, and `e2e-cilium` with Cilium; both labels run both; a later commit to a labelled pull request runs it again; without a label no e2e job runs. Outside pull requests, a commit to `main` runs kindnet, and the weekly run both. Then `make test-measure`, in the form of the page's two paragraphs on measurements: what it measures (the hand-overs of a rollout, the lag of the node's data plane, a rollout that meets a returning node), that it prints lines that start with `measure:`, the three variables of the target's help, and that `make test-e2e` does not include it.
- [ ] **Step 2: Check the page.**
Run: `make docs docs-lint`
Expected: both pass without output from the linter. One sentence per line, and at most 25 words a sentence.
- [ ] **Step 3: Commit.**
```bash
git add docs/sources/how-to/develop.md
git commit -m "docs: name the e2e labels and the measurements for developers"
```

### Task 5: The gate and the records

**Files:**
- Create: `docs/design/milestones/2026-12-m4c-findings.md`
- Modify: `docs/design/milestones/2026-12-m4c-e2e.md` (links only), `docs/design/plans/p4c-carryover-for-later.md`, `docs/design/specs/2026-12-09-cloud-dialin-design.md`

- [ ] **Step 1: Run the static gates.**
Run: `make lint lint-e2e lint-workflows test check-generated helm-lint helm-unittest docs docs-lint`
Expected: every target passes.
- [ ] **Step 2: Run the e2e on kindnet,** one target after the other, so that a failure of one does not skip the next.
Run: `make e2e-cluster CNI=kindnet`, then `make test-e2e CNI=kindnet`, `make test-stickiness CNI=kindnet` and `make test-measure CNI=kindnet`, then `make e2e-cluster-delete CNI=kindnet`.
Expected: all pass, apart from a rollout test under C95. Note the duration of `test-e2e` and every `measure:` line.
- [ ] **Step 3: Run the same on Cilium,** with `CNI=cilium`.
- [ ] **Step 4: Sort every failure** by C95: a rollout test with its logged hand-over, or a new finding with its numbers and its timeline.
- [ ] **Step 5: Write the results file,** in the form of the [plan 4c results](../milestones/2026-12-m4c-e2e.md): the cause of each of the three findings with its evidence and its experiments (K33 to K42, with the tables behind them); the two runs of the CI runner on 2026-12-28 and why they differ from the runs before (K38: three of the four rollouts on Cilium had no adjacent hand-over, and the failure on kindnet is finding 2); the window per use and CNI, from the investigation and from the gate's `measure: window` lines; the returning node's lines per CNI, what they say about the site of the next node, and a time line of one round per CNI around the return (the events of the pods of worker-4 and of `next`), from the raw events of Task 3; the three steps of a failover with the measured value of each; what is not determined; the gates. Name commits by subject.
- [ ] **Step 6: Link it** from the three findings under "Findings" of the plan 4c results: one line each, and no other change to that record.
- [ ] **Step 7: Update the carry-over.** Finding 1: the cause is established, and the remedy is pending the maintainer's decision, with the four candidates. Finding 2: solved by the node step. Finding 3: measured, and the decision is pending. Finding 4: the limit stands (decision 4). The open points follow. The points that are not determined become rows: the odds of an API gap on the CI runner; `minReadySeconds: 2`, and a new pod whose first probe fails; K40 without an experiment; the two experiments of K33 on kindnet; the two mechanisms of K37 on kindnet that are read; the one lag of 1255 to 1283 ms on Cilium (K36); acme's window in a zone outage on kindnet, which is derived; the windows on the CI runner, which the `measure: window` lines of its runs now show.
- [ ] **Step 8: Update the spec.** In "Testing": every failover is checked in three steps, with the node step and its 3 s between the two; the result sentence points to the new results file for the causes; `make test-measure` gets its entry among the targets on demand. "Decided by the maintainer" gains the decisions of 2026-12-28.
- [ ] **Step 9: Write the new text of pull request 12,** outside the repository: the three findings with cause and state, the calls C85 to C95 as the points to check, and the gates that ran. The tasks push nothing. After the gate the branch is pushed and pull request 12 gets the new text; it stays a draft.
- [ ] **Step 10: Commit.**
```bash
git add docs/design/
git commit -m "docs: record the causes of the plan 4c findings"
```
