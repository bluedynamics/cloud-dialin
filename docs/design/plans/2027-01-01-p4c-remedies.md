# Plan 4c remedies: readiness after the first probe results, the gateway's own slice, implementation plan

**Goal:** Remedy the two defects that plan 4c and its follow-up plan established. A rollout that takes a site's two servers one right after the other loses no call, because a pod reports Ready only when its sites' endpoints are written with a first probe result (finding 1). A gateway pod that is not Ready keeps its tunnels on a cluster with kube-proxy, and the only pod of a gateway takes its tunnels back after a restart, because each pod writes its own EndpointSlice for the gateway's WireGuard Service and says in it that it serves (the cause of the returned pod's timeouts, found on 2027-01-01). The causes and the results are recorded.

**Architecture:** Two changes to the product, each proven by an e2e test that failed before it.

- `internal/probe`: the prober says whether a site has its first probe results;
- `internal/gateway`: the slice loop opens the readiness gate only after these results, and the drain deletes the pod's slice of the WireGuard Service at its end;
- `internal/epslices`: the writer keeps one more slice, the pod's endpoint of the gateway's WireGuard Service, and takes its node's endpoint over from a slice that another manager left;
- `internal/render` and `internal/controller`: the WireGuard Service has no selector; the controller's readers and its sweep know the new slice;
- `e2e/restart`: three tests, one per defect; the rollout tests lose their exception;
- `docs/`: the spec, the published pages that describe readiness and the WireGuard Service, the findings record and the carry-over.

```mermaid
flowchart LR
    start["pod starts, device open"] --> first["first slice sync"]
    first --> clear["delete the node's slices, take the node's endpoint over"]
    clear --> own["write the slice of the WireGuard Service: serving"]
    own --> takeover["takeover: peers come back, probes run"]
    takeover --> results["every held site has a first probe result, or the wait has passed"]
    results --> sync["one slice sync that started after that"]
    sync --> ready["pod Ready: the rollout may take the next server"]
```

**Tech Stack:** as plan 4c: Go 1.27, client-go v0.37.4, controller-runtime as in `go.mod`, testify v1.12.1, kind v0.32.0 with `kindest/node:v1.36.1` (kube-proxy in its iptables mode), Cilium 1.20.2 (without kube-proxy), Docker.

**Spec:** [../specs/2026-12-09-cloud-dialin-design.md](../specs/2026-12-09-cloud-dialin-design.md). Read before starting: "Gateway data plane" (restart takeover, EndpointSlices), "Services", "Rollouts and outages", "Testing". Also read the [follow-up plan](2026-12-28-p4c-findings.md) (K33 to K42, C91, C95) and the [findings record](../milestones/2026-12-m4c-findings.md).

**Preconditions:** stop if one is missing.
1. The branch `test/p4c-e2e` is at `5be1bc9` or later, its tree is clean, and pull request 12 is a draft.
2. The maintainer's decisions of 2027-01-01 (below) stand.
3. No other kind cluster runs on the machine (`bin/kind get clusters`), and the host has Docker and the `wireguard` kernel module.

File references name symbols, not lines: the plan was written against `test/p4c-e2e` at `5be1bc9`. The numbers of K43 to K47 are those of an investigation and a trial on 2027-01-01, on one machine, with kindnet. Their raw data stay on the machine that ran them; Task 6 writes the numbers and the tables into the findings record.

**Place in the sequence:** the follow-up plan ended with the cause of the rollout's lost calls established and its remedy open, and with a returned pod whose calls timed out for a reason that was not determined. The maintainer chose the remedy on 2027-01-01, and an investigation found the reason of the timeouts. This plan is the amendment that the follow-up plan announced, as a plan of its own. The tasks push nothing. After the gate (Task 7) the branch is pushed and pull request 12 gets the new text; it stays a draft.

## Decided by the maintainer on 2027-01-01

1. **The remedy for the rollout's lost calls:** a pod reports Ready only when the endpoints of its sites have been written with a probe result. It is built in: no switch, and no `minReadySeconds` beside it. One result is enough, pass or fail.
2. **The remedy is built on this branch,** before pull request 12 is merged.
3. **The returning node** (a rollout that the operator drives) is deferred.
4. **The timeouts of the returned pod were to be investigated.** The cause is found (K43 to K45). Its remedy, the pod's own slice for the WireGuard Service, is built on this branch too.
5. **The node step's limit of 3 s stays** (C85).

## Not in this plan

- **The takeover's wait for a stored endpoint that a NAT rewrote** (K45, second effect). With the own slice the rewrite no longer arises on the way this plan closes; it can arise whenever a flow is lost for another reason. Task 6 records it as an open finding with the test that would pin it.
- **A rollout that the operator drives,** and with it a guard against the returning node's second server (decision 3, K42).
- **Writing a slice at once when a probe result changes,** instead of at the slice loop's next round. Readiness waits for that round, at most 1 s (K40).
- **A change of kube-proxy.** The behaviour is reported to its project by the maintainer, outside the repository.
- **A way back to the former version.** A downgrade of the operator puts the selector back while pods still write their own slices (C104).
- **nftables and ipvs mode of kube-proxy, and other Kubernetes versions.** Read in source, not run (K43).

## Behaviour this plan relies on

Tasks cite these facts by number; K1 to K42 are the earlier plans'. **Established**, **read** and **reasoned** are used as in the follow-up plan; reasoned means derived from established and read facts, without a run.

- **K43 kube-proxy deletes the UDP flows of an endpoint that does not serve (established on kind v1.36.1 with kindnet; read for the rest).** Since v1.32 kube-proxy reconciles the node's connection tracking at every sync in which a Service with a UDP port changed its endpoints, any such Service (`pkg/proxy/conntrack/cleanup.go`). For each UDP Service it collects the endpoints whose condition `serving` is true and deletes every UDP entry that is addressed to the Service (cluster address, load balancer address, external address or NodePort) and translated to another endpoint. A Service without any serving endpoint is skipped. The same code serves the iptables, nftables and ipvs modes, from v1.32.0 to v1.36.1 (read). Its rules use the condition `ready` instead.
- **K44 What the control plane writes for a gateway pod that is not Ready (established).** With `publishNotReadyAddresses` the EndpointSlice controller writes `ready=true, serving=false` (`k8s.io/endpointslice`, `utils.go`: `serving` is the pod's readiness, `ready` is `publishNotReadyAddresses` or serving and not terminating). So kube-proxy's rules send new datagrams to the pod, and its reconciler deletes the pod's flows (K43). The window is every time in which a pod carries tunnels and is not Ready: from the first recovered peer to Ready at a start, and any later loss of readiness.
- **K45 What a deleted flow costs (established).** The pod's next datagram to the remote makes a new entry of its own, and the node sends it from the pod's port, 51820, instead of the NodePort. The remote's NAT knows the NodePort only and drops it. The tunnel works in one direction until the remote sends by itself, after 10 or 15 s by WireGuard's timers; calls through the pod failed for 10 to 17 s. Second effect: the remote's new flow collides with the pod's entry, the node rewrites the remote's source port, and the pod stores that port in its address state. The takeover of the next start waits for a datagram from exactly the stored endpoint: the peers stayed away 195 and 201 s in two rounds, against 63 s without the effect. Reproduced without a frozen node: a pod restart with an open takeover and one endpoint change of an unrelated UDP Service (once), and by deleting the flows by hand (4 of 4 peers). No loss when the pod's datagrams leave from the NodePort, and none behind a NAT that accepts any source.
- **K46 `serving=true` keeps the flows (established by a trial).** On a second NodePort Service without a selector, with a hand-written slice, a pod that was not Ready and had 3 of 4 peers back: with `serving=false` the trigger of K45 deleted the 3 flows, 9 and 11 dials failed in 20 s, and the stored ports were rewritten (2 of 2 runs); with `serving=true` nothing was deleted, no dial failed, and the ports stayed (3 of 3 runs). That the gateway's own Service behaves the same without its selector is reasoned; Task 5 runs it.
- **K47 The only pod of a gateway (measured on the trial's Service, reasoned for the product's).** With one pod the Service has no serving endpoint while the new pod is not Ready, so the reconciler skips it (K43) and the flows to the old pod's address stay. The remote's datagrams follow them, the new pod hears nobody, and its takeover runs into its deadline: the pod was Ready 36.8 s after the deletion, with 0 of 4 peers back, and the flows went only then. Task 3 measures it with the product's Service.
- **K48 A Service that loses its selector keeps its slices (read).** The EndpointSlice controller returns before it looks at the slices of a Service without a selector (`pkg/controller/endpointslice`, `syncService`, v1.36.1). The slices it wrote stay as they are, with the pods' addresses and conditions of that moment.
- **K49 A newly held peer's first probe often has no session (read, and K40).** The pod holds a peer from the first authenticated packet and may send to it from the first transport data, which the tracker sees at its next poll. A probe before that ends with `no-session` without a dial; the prober dials at its next round, 1 s later (`due` and `sessionCameUp` in `internal/probe/prober.go`).
- **K50 Two slices for one pod address (established in plan 4c, `TestTwoSlicesForOnePod`).** Cilium 1.20.2 releases a backend that two slices of a Service name as soon as one of them goes. kube-proxy keeps one entry per address, the one it reads last that is not terminating, whatever the other says (`addEndpoints` in `pkg/proxy/endpointslicecache.go`, v1.36.1, read). So the product never lets two slices of one Service name the same pod address.

## Calls made while planning (please check)

They continue the numbering after C95.

- **C96 What the first probe results are, and how long the pod waits for them.** A port of a site has its result at a held peer when a probe of it has dialed since the pod holds the peer, with either outcome: the connection opened, was refused, or timed out. `no-session` is no result (K49). A site is decided when each of its ports passes at some held peer or has its result at every held peer of the site. The readiness gate opens at the first slice sync that started when the takeover had allowed readiness and every site of which the pod holds a peer was decided, and that returned without error. The wait for the results ends 2 rounds of the probe loop plus one probe timeout after the takeover allowed readiness, 4 s with the defaults: the first round can end with `no-session`, the second dials, and the dial ends within the timeout. A site that is still undecided then does not hold the pod back. So a site whose service is down delays readiness by one probe at most, which bounds C13, and a peer that never gets a session costs 4 s. A pod that holds no peer waits for nothing. [Task 2]
- **C97 No switch and no second mechanism** (decision 1). `minReadySeconds` stays unset: it would delay every start by a fixed time and help only while that time is longer than the gap. [Task 2]
- **C98 The rollout's risky order becomes a test of the gate.** `TestRolloutHandsOverBetweenASitesServers` forces what a rollout does in one order of two (K38): with the controller scaled to zero and the update strategy `OnDelete`, it deletes the pod on one server of acme, waits until the API shows the new pod Ready, and deletes the pod on acme's other server at once; 4 rounds, the order swapped each round. It requires that no call of the two call loops fails and that the API never shows acme without a ready endpoint. It shares its round with `TestMeasureHandover`, which stays a measurement. Before the remedy it must fail: the forced hand-over at pod Ready lost calls in 3 of 8 rounds on Cilium (K33). [Tasks 1 and 2]
- **C99 C95 ends.** With the remedy a failure of `TestRolloutLosesNoCall`, `TestRolloutWaitsForADownNode` or the new test is a finding, whatever their logged hand-over says. The line stays as a log. `TestRolloutWaitsForADownNode` can still meet the returning node (K42), whose loss this plan does not remedy; a failure of it is recorded with its line and sorted by K42. [Tasks 6 and 7]
- **C100 The pod writes the slice, not the controller.** A gateway pod restarts and takes its tunnels back while the controller is away; that holds today and must stay. The pod knows the moment its device listens, and it has the writer, the rights and the cleanup for its site slices already. [Task 4]
- **C101 The slice says one thing from its first write to its deletion:** the pod's address with its node and zone, the UDP port of the device, `ready=true, serving=true, terminating=false`. It is written in the first slice sync, before the takeover hears a peer. It does not change while the pod drains: the tunnels carry the running connections until the drain's end, and kube-proxy deletes the flows of an endpoint that leaves (K43). `terminating=true` would change nothing for a data plane that sends to `ready` endpoints, and it would cost a write in the drain's first step. [Task 4]
- **C102 Who deletes the slice.** The pod itself as the last act of its drain, after the last save and within that step's 3 s, so that the drain's bound of 28 s stays; the next start on the node, which deletes the node's slices before it writes its own; the controller's sweep when the node has left the gateway; the garbage collector when the gateway is deleted (owner reference to the gateway, as the member Lease has it). Not the other pods when the member Lease has expired, and not the sweep while the node only failed: a pod whose node was away for a while still carries tunnels when it is back, and deleting its endpoint would delete their flows (K43). A slice that is left names an address on its own node only, which that node's data plane alone uses (`externalTrafficPolicy: Local`). [Tasks 4 and 5]
- **C103 Name and labels.** The slice is named `<gateway>-wireguard.<identity>`, by `epslices.Name`. It carries the Service's name, the managed-by value, the gateway and the node. It carries no pod label, so that the deletes by a pod's identity (the drain's first step, the cleanup for a dead member) leave it, and no site label. Every reader of the gateway's slices that expects a site label skips a slice without one; the controller's port allocation is one. The Service's name and the name of its port come from one place that the controller and the pod share. [Tasks 4 and 5]
- **C104 The upgrade from a version with a selector.** The controller writes the Service without a selector before it changes the DaemonSet, as the order of its reconcile has it. The control plane then leaves its slice as it was (K48), so the pods of the former version stay reachable through it until the rollout replaces them. Each new pod, in its first slice sync and before it writes its own slice, removes its node's endpoints from every slice of the WireGuard Service that it does not manage, and deletes such a slice when no endpoint is left. So no address is ever in two slices (K50), and the leftover is gone when the last pod has been replaced. The controller and the gateway image must be of one version: a new pod under a Service that still has a selector would be named twice. There is no way back (see "Not in this plan"). [Tasks 4, 5 and 7]
- **C105 `publishNotReadyAddresses` goes with the selector.** It tells the control plane how to write the slices of a Service with a selector and has no effect on one without. [Task 5]
- **C106 The two tests of the own slice.** `TestRestartRecoveryOfTheOnlyPod`: a gateway whose `nodeSelector` matches one node, one site, one remote; two restarts of the pod under `TestRestartRecovery`'s bounds, the remote's datagram at the new pod within 16 s and the tunnel back within 18 s. `TestRestartingPodKeepsItsTunnelsBeforeReady`: a pod with four listed peers of which one remote is cut off, so that the takeover stays open; when the new pod is not Ready and has the other three back, the test changes the slice of a Service with a UDP port that has nothing to do with the gateway, and requires that no call to the three sites fails in the next 20 s and that the pod's endpoints of the three peers stay as they were; two rounds. It uses the three sites of C92. Both names match the pattern of `test-restart` and no other. Both must fail on kindnet before the remedy (K45, K47) and pass on Cilium before it, where no kube-proxy runs. [Tasks 3 and 5]
- **C107 K47 is reasoned.** If `TestRestartRecoveryOfTheOnlyPod` passes on kindnet before the remedy, the reasoning was wrong. The test then stays as a plain regression test, the result is recorded, and the plan goes on: the own slice rests on K45 and K46. [Task 3]
- **C108 The upgrade is run once, by hand, in the gate:** the released v0.1.0 from its chart, a site with two servers under calls, then the upgrade to this branch's chart and images. It is a recorded run, not a test of the repository: a test would pin the repository to a released version's images. If the release cannot be installed into the kind cluster, the gate records what was tried, and the upgrade stays an open point of the pull request. [Task 7]
- **C109 The spec's sentence on the rollout is narrowed.** "So the next server waits" holds for a rollout of healthy nodes. It does not hold when a node returns during a rollout (K42); the sentence says so and points to the carry-over. [Task 6]

## Global Constraints

- The Global Constraints of plan 4c hold as written there. Those that bind most here: the repository is public, and the text says "the maintainer"; e2e code lives in `e2e/restart` behind the build tag `restart`, and `make lint-e2e` passes; a new test's name matches its target's `-run` pattern and no other's; a test that pins behaviour shows that it can fail; no bound is loosened to pass; a test registers a `t.Cleanup` for what it changes outside the namespace `dialin-restart`; one kind cluster at a time; no new Go dependency; the commit form.
- Product code changes test first: the unit test is written, run and seen to fail for the reason the step names, then the code follows. `make test` and `make lint` pass at every commit. A structural change and a change of behaviour are separate commits.
- No existing test's assertions, bounds or counts change, except where a task names the test. A unit test that asserted the former behaviour (the Service's selector, readiness right after the takeover) changes with the behaviour, in the same commit.
- No new flag, no new field of the API, no new chart value (C97).
- An experiment changes the cluster, never the repository. The task that starts it undoes it and shows the undo.
- The pages under `docs/sources/` follow the documentation rules of plan 4c, and `make docs docs-lint` pass. The files under `docs/design/` need not (decision 5 of 2026-12-28).
- The tasks push nothing. After the gate the branch is pushed and pull request 12 gets the new text; it stays a draft.

## Review Focus

The conditions most likely to bite a person who runs the product:

1. **A site whose service is down, or a peer without a session, holds a pod not Ready.** Expected: Ready at the latest 4 s after the takeover allowed it, with the site's endpoint not ready (C96). Task 2 pins both in unit tests.
2. **A pod is named in two slices of the WireGuard Service,** during an upgrade or after a container restart in place. Expected: never; the old entry goes before the new slice is written (C104, K50). Task 4 pins the order in a unit test.
3. **A pod leaves and its slice stays,** because the pod crashed or its drain's delete failed. Expected: the next start on the node deletes it first; a node that left the gateway loses it at the controller's next sweep; a node that only failed keeps it (C102). Tasks 4 and 5 pin each case.
4. **The controller is away while a gateway pod restarts.** Expected: the pod writes its slice and takes its tunnels back as before (C100). The restart tests run with the controller in place; Task 5 runs `TestRestartRecovery` once with the controller scaled to zero, as an experiment.
5. **A reader of the gateway's slices meets the new slice** and takes it for a site's: the controller's port allocation, its status, the e2e helpers. Expected: each skips it (C103). Task 5 lists the readers it checked.

---

### Task 1: The forced hand-over becomes a test of the gate

**Files:**
- Modify: `e2e/restart/measure_test.go`, `e2e/restart/rollout_test.go`; `e2e/restart/measure_record.go` only if the round needs a typed result it lacks.

**Interfaces:**
- Consumes: `TestMeasureHandover`'s round (the two deletes, the waits, the quiet 15 s), `startRecorder`, `startCalls`, `handover`, `failedIn`, `scaleController`, `patchDaemonSet`.
- Produces: `func TestRolloutHandsOverBetweenASitesServers(t *testing.T)` in `rollout_test.go`, and one helper that runs a forced hand-over round and returns its hand-over line and the failed calls of the two loops, used by the measurement and by the test.

- [ ] **Step 1: Extract the round.** A structural change: `TestMeasureHandover` runs its rounds through the helper and prints what it printed before. Run: `make lint-e2e`. Commit: `refactor: one forced hand-over round for the measurement and a test`.
- [ ] **Step 2: Write the test** (C98): 4 rounds at pod Ready with no delay, the order swapped each round. Per round it logs the `measure: handover` line and requires `failed == 0` for both call loops and `api_gap_ms == 0`. A round that cannot compute its line fails the test. The controller's scale and the update strategy are set back in a `t.Cleanup`, as the measurement does. Run: `make lint-e2e`.
- [ ] **Step 3: See it fail.** `make e2e-cluster CNI=cilium`, then `make test-zones CNI=cilium E2E_ZONE_TESTS=TestRolloutHandsOver`. Expected: FAIL, with at least one round that lost calls and shows an API gap above 0 (K33). Up to three runs; note every round's line. If no run fails, stop and report: the test does not show what it pins.
- [ ] **Step 4: Delete the cluster** (`make e2e-cluster-delete CNI=cilium`) and commit: `test: a rollout that hands over between a site's two servers`.

### Task 2: A pod reports Ready after the first probe results

**Files:**
- Modify: `internal/probe/prober.go`, `internal/probe/prober_test.go`, `internal/gateway/serve.go`, `internal/gateway/gateway.go` (the comment of `Run` and what the gate needs), `internal/gateway/serve_test.go`, `internal/gateway/gateway_test.go` where a test asserted readiness right after the takeover.

**Interfaces:**
- Consumes: `sliceGate`, `sliceLoop`, `desiredSlices`, `Prober.SiteReady`, `hold.Tracker.Held`.
- Produces:
  - `func (p *Prober) SiteDecided(s sites.Site) bool`: C96's "decided" for the ports that `s` lists. A site without ports is decided.
  - `func (p *Prober) FirstResultWait() time.Duration`: two of the probe loop's periods plus the probe timeout.
  - In `sliceLoop`: `gate.synced` closes after the first sync that returned without error and that started when `gate.takeoverDone` was closed and either every site of the desired slices was decided or `FirstResultWait` had passed since the loop first saw `takeoverDone` closed. The decision and the desired slices come from one look at the prober, so that the sync that opens the gate writes the results it waited for.

- [ ] **Step 1: The prober's tests.** `TestSiteDecided`, a table: no probe yet; a probe that ended with `no-session`; a dial that passed; a dial that was refused; a dial that timed out; two held peers of which one has dialed; a peer that is not held beside one that has dialed; a peer that the pod let go of and holds again before a new dial. `TestFirstResultWait` with the defaults and with a set timeout. Run: `go test ./internal/probe/ -run 'TestSiteDecided|TestFirstResultWait'`. Expected: FAIL, the methods do not exist.
- [ ] **Step 2: Implement `SiteDecided` and `FirstResultWait`.** Run the package's tests. Expected: PASS. Commit: `feat: the prober says whether a site has its first probe results`.
- [ ] **Step 3: The gateway's tests,** in `serve_test.go` beside `TestReadyWaitsForTheFirstSliceSync`:
  - `TestReadyWaitsForTheFirstProbeResults`: a restart with one listed peer whose probe's dial is held open. The takeover ends; `/readyz` stays 503. The dial passes; the pod turns ready, and the site's slice in the API is ready at that moment.
  - `TestReadyDoesNotWaitForAFailingSite`: the dial is refused; the pod turns ready after that result, with the site's slice not ready.
  - `TestReadyAfterTheWaitWithoutASession`: the peer is held and never sends transport data; the pod turns ready once `FirstResultWait` has passed, not before. The test sets a short probe timeout and may take the wait's real length.
  Run them. Expected: the first and the third FAIL (ready too early); the second passes already and stays as a guard.
- [ ] **Step 4: Implement the gate** in `sliceLoop`. Run: `make test`. Expected: PASS; `TestFreshStartIsReadyAtOnce` and `TestReadyWhenTakeoverEndsEarly` pass unchanged. Update the comments of `sliceGate` and `Run`. Commit: `feat: a pod reports Ready after its sites' first probe results`.
- [ ] **Step 5: See the e2e test pass.** `make e2e-cluster CNI=cilium`, then `make test-zones CNI=cilium E2E_ZONE_TESTS='TestRolloutHandsOver|TestRolloutLosesNoCall|TestRolloutWaitsForADownNode'`. Expected: PASS; every `measure:` line of the new test shows `api_gap_ms=0` and a `pod_ready_to_endpoint_ms` of 0 or below. Note all lines. A failure of `TestRolloutWaitsForADownNode` is sorted by C99. Delete the cluster.

### Task 3: Two tests for a pod that is not Ready and for the only pod

**Files:**
- Create: `e2e/restart/notready_test.go`
- Modify: `e2e/restart/fixtures.go` or `e2e/restart/hosts.go` for what the two fixtures need; `Makefile` only if `test-restart` needs a longer timeout, with the measured duration in the commit message.

**Interfaces:**
- Consumes: `setup`, `newRemote`, `startRemote`, `addHostSite` and the three sites of C92, `gatewayPodOn`, `deletePod`, `waitNewRunningPod`, `waitTakeoverDone`, `status`, the call loops of `calls.go`.
- Produces: `func TestRestartRecoveryOfTheOnlyPod(t *testing.T)` and `func TestRestartingPodKeepsItsTunnelsBeforeReady(t *testing.T)` (C106), and the fixture of a gateway with one node, which the test creates and removes.

- [ ] **Step 1: Write `TestRestartingPodKeepsItsTunnelsBeforeReady`.** The bystander is a Service with one UDP port and no selector in the namespace `dialin-restart`, with a hand-written slice whose address the test changes. The cut-off remote drops its UDP in its own container, and a `t.Cleanup` lifts that. Before the trigger the test requires that the new pod is not Ready and that its status shows three of the four listed peers recovered; otherwise the round fails as not run. After 20 s it requires no failed call to the three sites and, for each of the three peers, the endpoint that the pod's status showed before the trigger.
- [ ] **Step 2: Write `TestRestartRecoveryOfTheOnlyPod`** with a gateway of its own, so that the other tests' gateway is untouched: its key, its NodePort, one node, one site, one remote. Two restarts, the bounds of `TestRestartRecovery`.
- [ ] **Step 3: See them fail on kindnet.** `make e2e-cluster CNI=kindnet`, then `make test-restart CNI=kindnet E2E_RESTART_TESTS='TestRestartingPod|TestRestartRecoveryOfTheOnlyPod'`. Expected: both FAIL. The first shows failed calls and changed endpoints after the trigger (K45). The second shows no datagram at the new pod within 16 s (K47); if it passes, C107 applies. Note the numbers of every round: the failed calls, the ports before and after, the seconds to the source and to the tunnel.
- [ ] **Step 4: Run the whole target once** (`make test-restart CNI=kindnet`) for its duration with the two new tests, and for the two old tests still passing. Delete the cluster. Commit: `test: a pod that is not Ready keeps its tunnels, and the only pod recovers`.

### Task 4: The pod writes its slice of the WireGuard Service

**Files:**
- Modify: `internal/epslices/slices.go`, `internal/epslices/labels.go` if the shared names live there, `internal/epslices/slices_test.go`, `internal/gateway/gateway.go` (options), `internal/gateway/serve.go`, `internal/gateway/drain.go`, `internal/gateway/serve_test.go`, `internal/gateway/drain_test.go`, `cmd/gateway/main.go` and its test for the wiring.

**Interfaces:**
- Consumes: `epslices.Writer`, `Options`, `Name`, `selector`, the drain's steps, `Gateway.Options.Owner`.
- Produces:
  - `func epslices.GatewayServiceName(gateway string) string` (`<gateway>-wireguard`) and `const epslices.GatewayPortName = "wireguard"`, the one place of C103.
  - `epslices.Options` gains `GatewayPort int32` (the device's UDP port; 0 means that the writer keeps no slice of the WireGuard Service and takes nothing over) and `Owner *metav1.OwnerReference` (on the slice of the WireGuard Service only).
  - `func epslices.BuildGateway(o Options) *discoveryv1.EndpointSlice`: C101 and C103.
  - `Writer.Sync`: with `GatewayPort` set, each sync writes the slice of the WireGuard Service before the site slices and never removes it as unwanted. The first sync, after it deleted the node's slices, takes the node's endpoint over (C104): in every slice labelled with the WireGuard Service's name whose managed-by value is not `epslices.ManagedBy`, it removes the endpoints whose `nodeName` is this node, and deletes the slice when none is left. Only when both steps succeeded does it write a slice; a failure is returned and the next sync starts over.
  - `func (w *Writer) DeleteGateway(ctx context.Context) error`: deletes the pod's slice of the WireGuard Service by its name; one that is gone is no error.
  - The drain calls `DeleteGateway` as its last act (C102), also when the state loop never ran. `DeleteAll` keeps its selector and so leaves the slice.

- [ ] **Step 1: The writer's tests** in `slices_test.go`: the built slice's name, labels, owner, endpoint, conditions and port; the first sync writes it before any site slice and after the node's slices were deleted; a later sync with unchanged state writes nothing; a slice deleted behind the writer returns after `Resync`; `DeleteAll` leaves it and `DeleteGateway` deletes it; with `GatewayPort` 0 the writer does what it did. For the take-over: a foreign slice with this node's endpoint and another node's loses only this node's; one with this node's endpoint alone is deleted; the foreign slice changes before the own slice is created (the order of the calls on the fake client); a conflict on the foreign slice fails the sync, creates nothing, and the next sync succeeds; a slice of another Service is left alone. Run them. Expected: FAIL.
- [ ] **Step 2: Implement the writer's part.** Run: `go test ./internal/epslices/`. Expected: PASS. Commit: `feat: the slice writer keeps the pod's endpoint of the WireGuard Service`.
- [ ] **Step 3: The gateway's tests:** `TestGatewaySliceIsWrittenBeforeTheTakeoverEnds` (the slice exists, serving, while `/readyz` is 503 and a listed peer is not back); `TestGatewaySliceStaysThroughTheDrain` (it exists, unchanged, until the proxy has shut down and the last save is done, and is gone when `Run` returns); `TestDeadMembersCleanupLeavesTheGatewaySlice` beside `TestDeadMembersSlicesAreDeleted`; `TestRestartedContainerKeepsItsSlices` holds for the new slice too, with the new start's name. Run them. Expected: FAIL.
- [ ] **Step 4: Wire it:** the options, `startServing`, the drain, `cmd/gateway`. Run: `make test lint`. Expected: PASS. Commit: `feat: a gateway pod writes its own slice of the WireGuard Service`.

### Task 5: The WireGuard Service without a selector

**Files:**
- Modify: `internal/render/gateway.go`, `internal/render/gateway_test.go`, `internal/controller/sites.go`, `internal/controller/members_sweep.go` and their tests, any other reader of the gateway's slices under `internal/`, `cmd/` and `e2e/restart/` that Step 1 finds.

**Interfaces:**
- Consumes: `epslices.GatewayServiceName`, `epslices.GatewayPortName`, Task 3's tests.
- Produces: `render.WireGuardService` without `Selector` and without `PublishNotReadyAddresses` (C105), its name and port name from `epslices`; `slicePorts` skips a slice without a site label; `sweepSlices` deletes a slice without a site label only for a node that is no gateway node and has no live member, and site slices as before (C102).

- [ ] **Step 1: List the readers.** Every place that lists or watches the gateway's slices by the gateway or the managed-by label, with what it does with a slice that has no site label. The list goes into the commit message of Step 3. The e2e helpers count: a helper that takes every slice of a node for a site's is fixed here.
- [ ] **Step 2: The tests:** the rendered Service has no selector, does not publish not-ready addresses, and keeps its type, policy, port and NodePort; `slicePorts` ignores the new slice; the sweep leaves the new slice of a failed node and deletes that of a node that left, and treats site slices as before. Run them. Expected: FAIL.
- [ ] **Step 3: Implement.** Run: `make test lint lint-e2e`. Expected: PASS. Commit: `feat: the WireGuard Service takes its endpoints from the gateway pods`.
- [ ] **Step 4: See Task 3's tests pass on kindnet.** `make e2e-cluster CNI=kindnet`, then `make test-restart CNI=kindnet` and `make test-slices CNI=kindnet`. Expected: PASS, with the numbers of every round of the two new tests noted beside Task 3's.
- [ ] **Step 5: The controller away, as an experiment** (Review Focus 4): scale the controller to zero, run `make test-restart CNI=kindnet E2E_RESTART_TESTS='TestRestartRecovery$$'` (the quotes keep the two dollar signs for make, which turns them into the pattern's end), scale it back, show the scale. Expected: PASS. If the test itself needs the controller, say where, and run the restart by hand with the same bounds instead.
- [ ] **Step 6: Delete the cluster.** Commit what Steps 4 and 5 changed in the tests, if anything, with the reason.

### Task 6: The spec, the pages and the records

**Files:**
- Modify: `docs/design/specs/2026-12-09-cloud-dialin-design.md`, `docs/sources/explanation/finding-a-gateway-pod.md`, `docs/sources/explanation/redundancy-model.md`, `docs/sources/reference/gateway-pod.md`, `docs/sources/reference/permissions.md` if it lists what the pod writes, `docs/sources/how-to/install.md` (the upgrade section), `docs/design/milestones/2026-12-m4c-findings.md`, `docs/design/plans/p4c-carryover-for-later.md`, `docs/design/plans/2026-12-28-p4c-findings.md` (one pointer), `e2e/restart/measure_record.go` (the comment that cites C95).

- [ ] **Step 1: The spec.** "Gateway data plane": readiness as C96 says, in the two places that describe it; C13's sentence gets its bound. "Services": the UDP Service without a selector, who writes its slice and what the slice says, why (K43, K44), and what replaces the sentence on `publishNotReadyAddresses`. "Rollouts and outages": the drain's last act; the narrowed sentence of C109; what an upgrade from a version with a selector does (C104). "Testing": the three new tests, the end of the rollout tests' exception, and the text on the findings that "nothing remedies yet". "Decided by the maintainer": the decisions of 2027-01-01. "Calls made while designing": C21 and the call on the Service get their amendments, with a pointer to this plan's C96 to C109.
- [ ] **Step 2: The published pages.** `finding-a-gateway-pod.md`: the WireGuard Service has no selector either, what its slice says and why a pod that is not Ready must count as serving, when the pod reports ready, and the diagram that shows it. `redundancy-model.md`: when the pod reports ready, and what a rollout waits for. `gateway-pod.md`: the slices the pod writes and when it is ready. `install.md`: what an upgrade from 0.1 does to the WireGuard Service, that the controller and the gateway image are of one version, and that there is no way back to 0.1 without an interruption. Run: `make docs docs-lint`. Expected: PASS.
- [ ] **Step 3: The findings record.** A section for the returned pod's timeouts with the cause (K43 to K45), the trial (K46), the only pod (K47) and Task 3's and Task 5's numbers; "What is not determined" loses what is now determined; finding 1 gets its remedy and Task 1's and Task 2's lines. Every number names its source: the investigation, the trial, or a task's run.
- [ ] **Step 4: The carry-over.** Finding 1 and the returned pod's timeouts move to what is solved, each with its test. New open rows: the takeover's wait for a rewritten endpoint (K45), with the test that would pin it (delete a held peer's flows by hand, restart the pod, bound the peer's return); the returning node (K42), still deferred; kube-proxy's nftables and ipvs modes, not run; the report to kube-proxy's project, the maintainer's; the calls C96 to C109 to check. The row on C95 says that it ended (C99).
- [ ] **Step 5: The pointers.** The follow-up plan's sentence on the amendment links this plan. The comment in `measure_record.go` no longer says that a gap is held against a failure. Run: `make lint-e2e docs docs-lint`. Commit: `docs: the two remedies in the spec, the pages and the records`.

### Task 7: The gate

**Files:**
- Modify: `docs/design/milestones/2026-12-m4c-findings.md` (the gate's section), `docs/design/plans/p4c-carryover-for-later.md` if the gate finds something.

- [ ] **Step 1:** `make test lint lint-e2e docs docs-lint` and `make test-slow`. Expected: PASS.
- [ ] **Step 2: kindnet.** `make e2e-cluster CNI=kindnet`, `make test-e2e CNI=kindnet`. Expected: all pass. Note the duration and every `measure:` line. Then `make test-measure CNI=kindnet E2E_MEASURE_TESTS='TestMeasureRollout|TestMeasureReturningNode' E2E_MEASURE_ROUNDS=4`: note the lines; in the returning node's rounds, count the calls that failed after the return and compare with the follow-up plan's rounds, where the returned pod's calls timed out in 6 of 11. Delete the cluster.
- [ ] **Step 3: The upgrade, by hand** (C108), in a fresh cluster (`make e2e-cluster CNI=kindnet`): install release v0.1.0 as the install page says, create a gateway on two nodes and a site with a peer on each, start a call loop, upgrade to this branch's chart and images. Record: the failed calls; per node the time without an endpoint of the WireGuard Service, from the slices; that no address was in two slices at any sample; that the leftover slice is gone at the end. Delete the cluster.
- [ ] **Step 4: Cilium.** `make e2e-cluster CNI=cilium`, `make test-e2e CNI=cilium`, then `make test-measure CNI=cilium E2E_MEASURE_TESTS=TestMeasureRollout E2E_MEASURE_ROUNDS=4`. Expected: all pass; note the duration and the lines. Delete the cluster.
- [ ] **Step 5: Sort every failure:** a finding with its evidence, or `TestRolloutWaitsForADownNode` under C99 with its line. A red run is not repeated to make it green; a second run is a second data point, and both are recorded.
- [ ] **Step 6: Write the gate's section** of the findings record: the commands, the durations, the lines, the upgrade's record, the failures sorted. Commit: `docs: the gate of the two remedies`.
- [ ] **Step 7: Write the new text of pull request 12,** outside the repository: the two remedies with their tests, what the gate showed, the calls C96 to C109 to check, what stays open (the carry-over's new rows). The branch is pushed and the text is set after this task; the pull request stays a draft.
