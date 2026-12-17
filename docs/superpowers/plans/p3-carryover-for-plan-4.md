# Carry-over from plan 3 into plan 4

Draft input for writing plan 4, not a plan itself.
Sources: the "Carry-over from plan 2" table of [plan 3](2026-12-11-p3-api-controller.md), the per-task reviews of plan 3 and their deferred findings, and the open points of the [plan 3 results](../milestones/2026-12-m3-api-controller.md).
File and symbol names refer to the head of branch `feat/p3-api-controller` before the final whole-branch review: 5d61dda, which adds R55's test change, R56's `test-slow` fix and R57's comment fix to 12ae5a1, whose product code is unchanged; line counts are taken there.
The final review's fix wave (0d385bc to cdb5ca0) fixes some of these items, ticks them off in [Before the merge](#before-the-merge), amends items 41, 44 and 45, and adds items 53 to 59.

## Before the merge

Three findings are flagged for the merge of plan 3, not for plan 4.
The final review's fix wave fixes or decides them and ticks them off here.

- [x] Item 1, **fix before merge:** duplicate probe series during an Apply make `/metrics` answer HTTP 500.
  Fixed in 3da2ba1: the collector emits the per-peer series of the later entry only.
- [x] Item 2, **fix before merge:** no lower bound on `memberLease.renewInterval` or `probe.interval`.
  Fixed in d724310: a floor of 1 s in the CRD, `internal/validate` and the gateway's `checkLeaseFlags`.
- [x] Item 3, **decide before merge:** the pods check sites against `spec.tunnelAddress`, not against their own tunnel.
  Decided and fixed in 0d385bc: `tunnelAddress` and `service.type` are immutable, so the spec's tunnel is always the pods' own.

## What plan 4 should do first

1. Item 44's site-update filter, with its measurement of 500 sites in steady state: today every site status write makes every gateway pod translate all sites again.
2. The documentation items of [Documents](#documents): the Sphinx documentation must say how to back up the generated key, what the pod answers while it waits at start, the name limits and the duration format, and must carry plan 2's UDP receive buffer note.
3. The decisions of the [open points](#open-points-from-plan-3s-results), once the project owner has made them; the re-added peer decides whether `TestChangingOneSiteKeepsAnother`'s bound of 150 s can shrink.
4. The missing tests of items 39 and 40 (the controller's member timers and its sweep without backoff), before plan 4's Chainsaw suite depends on the cleanup.
5. CI runs `make test-slow` and `make test-capacity` (plan 2's items 8 and 9), so the gate tests and the slice-call bounds run without a person.

## From plan 2, still open

Items of [p2-carryover-for-plan-3.md](p2-carryover-for-plan-3.md) that plan 3 did not close, with the reason its plan gives:

- **What the initiation gate does not close** (open point of plan 2): a decided known rest; the stickiness scenarios of plan 4's Chainsaw suite measure it.
- **Round-robin skew** (`proxy.Proxy.pick`): parked, because sites have one to three peers.
- **`dialin_peer_transfer_bytes_total{direction="tx"}`** includes blocked initiations: stays; the help text says so.
- **Commit trailers** of plan 2's Tasks 2, 5 and 8: the rewrite for the public push.
- **Item 4, shared device read in the takeover's recovery probes** (`internal/gateway/loops.go`, `recoveryProbe`): stays until someone checks that `netstack.ErrRefused` cannot arise locally.
- **Item 5, commit split of plan 2's Task 14:** the rewrite for the public push.
- **Items 8 and 9, gate tests:** plan 4's CI runs `make test-slow`.
- **Item 10, endpoint parsing duplicated** (`internal/hold/gate.go` `parseEndpoint`, `internal/wgdev/watch.go` `normalizeEndpoint`): stays, cosmetic.
- **Items 25, 26 and 27** (gVisor's martian line in the wgdev tests, no test for a bind reopen, forbidigo scope): plan 3 did not change `internal/wgdev`.
- **Item 34, default logger differs between packages:** stays, cosmetic.
- **Item 39, the pod's UDP receive buffer:** plan 4's Sphinx documentation; see [Documents](#documents).
- **Finding 10 of milestone 1**, the explanation page `docs/sources/explanation/gateway-data-plane.md` in the present tense: plan 4 reviews the Sphinx docs against the finished code.

Items 2 and 35 of plan 2 were done only in part; their rest is items 24 and 17 below.
Item 37's suspect, the outage test's calls that start before the caller's node has dropped the paused pod, caused plan 3's first Cilium run to fail; R55 resolved it (9b7b742): the test waits until 3 calls in a row reach remote B, at most 5 s after the slice deletion.
Item 38, the long lines of the spec, is done in plan 3's Task 20 for prose; the rows of the spec's tables stay longer than 100 characters, because a Markdown table row cannot wrap.
IPv6 tunnel addresses are moot: the CRD admits IPv4 peer addresses and an IPv4 tunnel only.

## Open points from plan 3's results

The project owner decides these; see the [results](../milestones/2026-12-m3-api-controller.md#open-points-for-the-project-owner) for the evidence.

- **A re-added peer recovers only at the remote's rekey.**
  A peer that the pod removes from its device and adds again, because its site was deleted and created again or its tunnel address changed, has no session afterwards.
  wireguard-go's keepalives do not arm the remote's new-handshake timer, so a stock remote starts a new handshake only at its rekey, about 120 s to 135 s later, unless it had unanswered data, which arms its 15 s timer (16.4 s in one e2e run against 117.4 s in the other).
  The decision: whether peers that this pod held within the session lifetime get a takeover-style initiation, which cuts this to seconds but widens the exceptions to "never start a handshake".
  `e2e/restart/controller_test.go`, `TestChangingOneSiteKeepsAnother`, waits 150 s for it (R52) and shrinks with the decision.
- **The dead-member delete can still remove a new pod's slice** (R12, plan 2's item 22 narrowed, not closed).
  `DeleteCollection` lists its matches and deletes each by name without a UID precondition, so a new pod's slice of the same name can go in a window of about 250 ms; it returns at the pod's next read of its slices, at the latest after 5 minutes (`internal/gateway/serve.go`, `sliceResyncInterval`).
  Closing it needs the pod in the slice name, or the owner reading its slices often.
- **A deleted generated key Secret means a new key** (R32).
  The controller regenerates `<gateway>-key` with a new key, which rolls the pods and invalidates every remote config.
  The documentation must say to back up `<gateway>-key` or to use `privateKeySecretRef`; whether the controller should refuse to regenerate is the decision.
- **Name limits:** a gateway name is a DNS-1035 label of at most 53 characters (R29), a site name a DNS-1123 label of at most 63 characters, and a DNS-1035 label when `spec.service.name` is empty (R35, R44).
  The documentation states them; the decision is whether they stay.
- **Mutable tunnel address:** decided by the fix wave (item 3): `tunnelAddress` and `service.type` are immutable.
- **Deviations from the plan's calls:** R24 (a peer moved to another site with the same address keeps its session), C29 and C30 as refined by R45 (an address change drains the pod only with `--state-key=address`), and R38 (the observer takes the time from its caller).

## Deferred review findings of plan 3

Each item names its source (a task's review or re-review), the file and the symbol.
None changes what the gateway does for a caller or a remote unless it says so.

### Flagged for the merge

1. **Duplicate probe series during an Apply make `/metrics` answer HTTP 500** (Task 7 re-review). **Fix before merge.**
   `internal/probe/prober.go`, `Prober.Extend` and `Prober.Snapshot`; `internal/metrics/collector.go`, `collector.collectProbes`; the metrics sources in `cmd/gateway/main.go`.
   During an Apply that gives a held peer's port another target port, `Extend` keeps the old and the new entry, both with the same `site`, `port` and `peer` labels.
   `collectProbes` then emits `dialin_port_probe_success`, `dialin_port_probe_duration_seconds` and the failure counters twice, the registry's `Gather` fails, and `/metrics` answers HTTP 500 for that window (milliseconds, up to the probe timeout).
   Since Task 16 the pod calls `Apply` at run time, so a scrape can meet it.
   Fix: `Snapshot` or the collector reports one result per (site, port, peer), the later entry winning, as the prober's own index does.
   **Done** in 3da2ba1, in the collector; `TestScrapeDuringExtend` scrapes during an `Extend`.
2. **No lower bound on `memberLease.renewInterval` or `probe.interval`** (Task 14). **Fix before merge.**
   `internal/validate/validate.go`, `memberLease` and `timing`; `cmd/gateway/config.go`, `checkLeaseFlags`; the CRD fields in `api/v1alpha1/dialingateway_types.go`.
   Validation accepts a renew interval of 2 µs (positive, and at most a third of the duration), so the pods and the controller's member observer would call the API server back to back.
   Proposed: a floor in the three places, for example a renew interval of at least 100 ms and a probe interval of at least 1 s, the prober's tick.
   **Done** in d724310 with a floor of 1 s for both, so the Lease duration is at least 3 s; the gateway binary has no check of `--probe-interval` (item 57).
3. **The pods check sites against `spec.tunnelAddress`, not against their own tunnel** (Task 16). **Decide before merge.**
   `internal/source/translate.go`, `Translate` (it calls `validate.Site` with the gateway object), against the pod's `--tunnel-address` flag, which its device and `Gateway.Apply` use.
   `tunnelAddress` is mutable (the CRD has no `oldSelf` rule).
   During a change of it, the pods not rolled yet fail every Apply (an Error every 5 s), and a pod that restarts in place with the old flag crash-loops.
   Options: check the sites against the pod's own tunnel, or make `tunnelAddress` immutable (CEL `self == oldSelf`); a product decision.
   **Done** in 0d385bc: CEL transition rules on `spec` make `tunnelAddress` and `service.type` (unset counts as `NodePort`) immutable, and the webhook refuses the same changes; changing either means deleting the gateway and creating it again.

### EndpointSlices and members

4. **The capacity slice test copies the client limits** (Task 2).
   `internal/capacity/slices_test.go`, `TestSliceCallsAtTheTarget`: QPS 50 and burst 100, copied from `cmd/gateway/main.go`, `apiQPS` and `apiBurst`; share them.
5. **`epslices.Options.Pod` holds the identity** (Task 2, cosmetic).
   `internal/epslices/slices.go`, `Options.Pod`, keeps its name although it holds the identity of the pod's start (R14), which `gateway.Options.Identity` names.
6. **`TestReadFailureWarnsOnce`** (Task 1).
   `internal/member/member_test.go`: the name says "once", the subtests check once per step.

### Hold tracker and prober

7. **A peer held again waits for its running probe** (Task 5, carried into Task 7 and not addressed there).
   `internal/probe/prober.go`, `Prober.due`: the check for a running probe comes before the probe at once of an unprobed entry.
   A peer that is let go and held again while its old probe still runs gets that probe only when the old one ends, up to the probe timeout (2 s).
8. **A port with a new target port is judged by its old target** (Task 7 re-review).
   `internal/probe/prober.go`, `Prober.SiteReady` over the entries `Extend` keeps; `internal/gateway/apply.go`, `applyRunning`.
   Until the final `SetConfig` of the Apply, the slice can say ready for a target port that no probe has passed yet, for up to about the probe timeout.
9. **The second probes spread over five buckets** (Task 5).
   `internal/probe/prober.go`, `offset`: the offset is a hash modulo the interval, but `Prober.Run` ticks every second, so the offsets fall into interval / 1 s buckets, 5 at the default.
10. **Prober tests** (Tasks 5 and 7).
    `internal/probe/prober_test.go`: `TestSlowProbeDoesNotHoldOthers` depends on 4 ticks within the slow dial's real 2 s; `TestTimeoutBoundsTheDial` has no lower bound; one assertion message near the end of the file is inverted (Task 5 cited line 1012); `TestExtendWaitsForItsOwnEntries` passes its assertion through the new `http@B` entry, so it does not show that the old `http@A` entry still counts.
    The file has 1,131 lines.
11. **Tracker doc and test** (Task 5).
    `internal/hold/tracker.go`, `Tracker.SetPeers`: the doc does not say that the carried base counts one poll late when a re-added peer receives at least the old base within one poll.
    `internal/hold/tracker_test.go`, `TestSetPeersWaitsForAPoll`, waits on `<-set` without a bound.
    The test file has 1,026 lines.

### Proxy

12. **`SetConfig` tests** (Task 6).
    `internal/proxy/proxy_test.go`: two vacuous `assert.Nil(p.Addr(...))` checks that cannot fail (dial instead); `TestSetConfigSwapsGatewayPorts` does not check that the old connections end; the rollback of fresh listeners after a failed reuse (`Proxy.SetConfig`) is untested; gateway port 0 counts as reusable (`held[0]` in `Proxy.SetConfig`), so `TestSetConfigOpensAndCloses` never runs the open-first path; `freePort` and its callers keep port-collision flake sources; the limits test pins "< 3" rather than the limit 1.
13. **Proxy polish** (Task 6).
    `internal/proxy/proxy.go`: `Proxy.listen` duplicates the listen-and-rollback loop of `Proxy.Start`; `Proxy.commit` keeps the caller's `Peers` slice (clone it); a moved port's `dialin_proxy_*` counters start again from 0, because the port gets a fresh `portState` (document it).
14. **Proxy tests from before** (Tasks 1 and 3).
    `TestStartOpensAllOrNothing` keeps a small port race on its first port; no test shows a site's connection slot freed on the dial-error or abort path (`Proxy.release`).

### Metrics and the capacity harness

15. **Collector polish** (Tasks 4 and 6).
    `internal/metrics/collector.go`: `collector.collectProbes` checks `NoPeerDetail` three times per entry and still formats `r.Address`; `collector.Collect` reads `c.config()` three times, so one scrape can mix two configurations.
16. **Capacity series check** (Task 4).
    `internal/capacity/capacity_test.go`, `measureSeries`: it does not require held peers, so the per-peer bound turns vacuous if the metric changes; the series of unheld peers are not bounded per unit on their own; the harness has no probe failures and no releases, so the measured per-unit maxima (5, 3, 4) are the few-reasons case, and the worst case is bounded only by the assertions (8, 5, 8).
17. **Capacity harness polish** (Tasks 4 and 5; the rest of plan 2's item 35).
    `internal/capacity/capacity_test.go`: a broken line wrap in the `harnessInbox` comment; `measureTick` polls every 10 ms, which quantizes the tick time; the file has 670 lines.
    `internal/wgtest/network.go`, `NewNetworkWithInbox`: no test for a size of 0 or less.
    No test shows `gateway.Options.NoPeerMetrics` reaching the collector.

### Gateway: Apply, takeover and address state

18. **Takeover status after an Apply** (Task 7).
    `internal/gateway/status.go`, `TakeoverStatus.Listed`, counts listed peers that an Apply removed, and `internal/gateway/loops.go` then logs "listed peers recovered" when all of them were removed.
19. **A listed peer moved to another site** (Task 7 review).
    `internal/gateway/loops.go`, `Gateway.settleResults`: its comment says "the device no longer has it as listed", which is false for a peer moved to another site (R24), whose reset is skipped; the takeover's endpoint stays, bounded by the gate; untested.
20. **A narrow reset race** (Task 7).
    `Gateway.settleResults` may reset a listed peer whose takeover ended just before an Apply moved it, after the device re-added it.
    The reset runs only while the pod does not hold the peer, so it drops at most an endpoint or a session not yet held.
21. **Apply tests** (Task 7 review).
    `internal/gateway/apply_test.go`: the Review Focus 2 test checks the other site's slice only at the end and makes no call to it during the Apply; no unit test of a site changed while another site holds connections; untested are an Apply that waits on `applyMu` while `Run` builds its parts, concurrent Applies, an Apply racing the drain under `-race`, and R23's "the tracker forgets before the device removes"; `TestApplyRemovesAPort` and `TestDrainDoesNotWaitForAnApplysProbe` also pass on the code before their fix (the drain test is pinned by mutation only); `cloneConfig` duplicates `cloneSites`.
22. **Apply doc** (Task 7 review).
    `internal/gateway/apply.go`: step 6 of the doc says the prober takes "every peer the device has", while step 7 passes the full configuration.
23. **Address-state test and allocation** (Task 8).
    `internal/gateway/state_test.go`, `TestStateRecordsSiteHeldAndPorts`, compares inside `Eventually` and then asserts only the key; `internal/gateway/loops.go`, `passingPorts`, allocates at every state tick, also with no held peer.
24. **Gateway package size** (Task 7; the rest of plan 2's item 2).
    `gateway.go` has 639 lines, `gateway_test.go` 814, `helpers_test.go` 652; the package takes about 190 s of `make test`, and five runs with `-race -count=5` need `-timeout 60m`.

### API, validation and webhooks

25. **Duration format** (Task 9).
    The pattern on every `*metav1.Duration` field in `api/v1alpha1` is stricter than `time.ParseDuration`: `.5s`, `5.s`, `0` and the Greek mu are refused, which `metav1.Duration` never writes.
    `5x` gets a CEL conversion error after the pattern error, and a huge duration that matches the pattern (`99999999999h`) fails with a CEL evaluation error instead of the rule's message.
    See [Documents](#documents).
26. **CRD test cases with an empty field** (Task 9).
    `api/v1alpha1/crd_test.go`: the cases of the root rules use the field `""`, for which `ErrorContains("")` passes trivially; the message substring carries the assertion.
    Add a comment.
27. **envtestutil** (Task 9).
    `.golangci.yml` has no depguard rule that keeps `internal/envtestutil` out of code that is not a test.
    `internal/envtestutil/envtestutil_test.go`, `TestStartStopsTheControlPlaneWhenItFails`, treats "a dial succeeds" as "still running", so a parallel envtest that gets the freed port would fail it.
    Upstream, controller-runtime's `Environment.Stop` returns before it stops the control plane when the webhook's cleanup fails.
28. **Webhook** (Task 10).
    `internal/webhook/webhook.go`, `ownedBySite`, compares the full `APIVersion`, not the group.
    Service-name conflicts are checked only among the sites of one gateway; two gateways' sites in one namespace collide only once one Service exists, which the controller's `ServiceNameConflict` then catches.
    Add a comment.
29. **Validation drifts from the schema unnoticed** (Task 10).
    `internal/validate` re-implements the CRD's schema rules by hand, and no test links the two.

### Controller: the gateway reconciler

30. **Writes and noise per reconcile** (Task 11).
    `internal/controller/gateway.go`, `GatewayReconciler.applyPodObjects`: the DaemonSet is updated at every reconcile, because the rendered template lacks the server's defaults (the API server sees a no-op); the `For` and Node watches have no predicates; a stale cache after a create gives AlreadyExists or conflict noise until the backoff; a NotFound on the status patch of a deleted gateway causes a retry (`client.IgnoreNotFound`).
31. **Adoption and recorded metadata** (Task 11).
    `GatewayReconciler.apply`: `SetControllerReference` adopts an unowned object of the same name and overwrites it.
    `mergeApplied`: a hand-edited record annotation that names a third party's key deletes that key once the spec lacks it; no test covers the DaemonSet's applied-template-annotations path directly.
32. **Key gating and RBAC markers** (Task 11).
    The Service, the RBAC objects and `status.endpoints` are not written until the key is valid, which is stricter than the brief asked; one RBAC marker repeats nodes `get`.
33. **Status patches** (Task 15).
    `internal/controller/gateway.go`, `patchStatus`, drops conflicts silently (add a debug log); `internal/status/status.go`, `noteLimit`, cuts a message at a byte offset, which can split a rune.

### Controller: sites, ports and the callers' policy

34. **A site rejected for `PortRangeExhausted` keeps ports** (Task 12).
    `internal/controller/sites.go`, `SitesReconciler.allocate`, and `internal/ports/ports.go`, `Allocate`: one bulk allocation after acceptance.
    A site rejected for `PortRangeExhausted` keeps the ports it got, which nobody uses and which still block newer conflicting sites; that allocation is lost on a controller restart (no status is written), so the outcome depends on restarts.
    A `Conflict` message can name a site that is later rejected for `PortRangeExhausted`.
35. **Seed precedence** (Task 12).
    `internal/controller/sites.go`, `seed`: a port recorded twice goes to the older site, even when one record is a moved site's from another gateway; the status wins over the slices without a log, and the slices never settle a conflict in the status.
36. **Sites reconciler polish** (Tasks 12, 13 and 15).
    The `dialinsites/status` RBAC marker grants `update`, the code only patches; `policyEnabled` is a free function in `sites.go` (watch for a second copy); the status plumbing (`SitesReconciler.states`, `SitesReconciler.observe`) could move to its own file; `observe` exports the metrics before the status write has succeeded (self-healing at the next reconcile).
    `sites.go` has 648 lines and `gateway.go` 592.
    Accepted in Task 12's review, still to revisit: `internal/controller/sites.go`, `SitesReconciler.deleteUnnamedServices` (R34), deletes the old Service of a renamed site also when the site is not accepted (`InvalidSpec`, `ServiceNameConflict`), so a rejected rename leaves the site without a Service until it is accepted again.
37. **Callers' policy** (Task 13).
    `SitesReconciler.callersPolicy` decides foreign or owned from a cached Get, so a stale cache could let it adopt a just-created foreign policy (add a comment).
    `internal/render/policy.go`, `CallersPolicy`, reads the allocation without an `ok` check, so a missing key would render port 0.
38. **Controller tests** (Tasks 12, 13 and 15).
    `internal/controller/sites_test.go` has a `require.Never` with a fixed 1 s window; `TestPolicyRepairsAHandEdit` covers only a truncated ingress; the policy test with `enabled: true` and a foreign policy proves some reconcile error, not the foreign-policy one, and depends on the controller name `dialinsite`; `TestRestartKeepsTheMemberStatus` reads the global `controller_runtime_reconcile_total`, which is right only while the controller tests do not run in parallel.
    Task 15's cannot-verify 2: `internal/controller/suite_test.go`, `startManager`, does not apply the cache restriction of `cmd/controller/main.go` (ConfigMaps only with the gateway label, EndpointSlices only managed by the gateway pods), so the controller tests run with a cache that sees every ConfigMap of their namespace, and no test shows that the restricted cache still holds every address state the controller reads.

### Controller: the member observer

39. **Untested timers and precondition** (Task 14 review, priority).
    `internal/controller/members.go`: no test pins the repeated delete of a dead member's slices every 60 s, the sweep period of 60 s, the send of `Members.send` that never blocks, or the precondition of the Lease delete (`preconditions`); the fake clock of the test harness makes them cheap.
40. **A failed sweep retries without backoff** (Task 14 review, priority).
    `worker.pass` and `worker.sweep`: a failed sweep runs again in full at every pass, so the API load and an error log come every `renewInterval` per gateway, and longer passes move toward the lapse of half the duration.
41. **Order and logs of a pass** (Task 14 review).
    `worker.pass` deletes a Lease even when its member's slice delete failed in the same pass (the orphan sweep then deletes the slices); `worker.deleteDeadSlices` logs the same Info line every 60 s for a member that stays dead, and an error at every pass while its delete fails.
    The third part, a dead member that shows alive for one duration, is fixed in b409d8c for all three triggers the final review found: a change of the Lease duration keeps the observer and its counts (`Observer.SetDuration`), and after the controller's start or a lapse a node the gateway's status carries as not ready counts as alive only once its Lease changed (`Observer.AliveAsCarried`).
    A side effect: a new gateway's members count as alive only from their first renewal after the worker's first read, at most one renew interval later.
42. **Member observer polish** (Tasks 14 and 15).
    The RBAC markers of `Members` omit configmaps `get` (it loads address state; the gateway reconciler's marker grants it); the label constants are defined a fourth time (`gatewayLabel` next to `epslices.LabelGateway`); `members.go` has 569 lines (move the sweeps to `members_sweep.go`); `Members.Changes` is not idempotent, because every call adds a subscriber channel that is never removed (bounded: two callers).
    `internal/controller/members_test.go`, `TestControllerDeletesDeadMembersSlices`, gives each pod one slice and checks `gw-new`'s slice with a single get, so it shows neither the deletion of several slices of one dead member nor that the new pod's slice survives for longer than one read.

### Gateway binary and source

43. **Flag parsing in tests** (Task 16).
    `cmd/gateway/config.go`, `parseConfig`, uses `flag.ExitOnError`, so a failing `TestParsesTheRenderedFlags` (`cmd/gateway/main_test.go`) exits the test binary and leaves envtest processes behind; the test loops without `t.Run`.
44. **Every site status write makes every pod translate all sites again; `Translate` is quadratic** (Task 16; the final review's Important 5). **Plan 4 does this first.**
    `internal/source/source.go`, the site handlers and the notify (lines 121 to 125 and 193 to 214), and `internal/controller/sites.go`, the site watch without a predicate (line 104): every update of a site, also of its status only, makes every gateway pod run `Translate` over all sites.
    Measured: one `Translate` of 500 sites takes 26 ms and allocates 7.3 MB, and at capacity about 8 status patches per second follow from `lastHandshake` changing at each rekey.
    `Translate` checks every site with `validate.Conflicts` against every site taken before it.
    Proposed: notify on a site update only when its generation, its `Accepted` condition, `status.ports` or `status.serviceName` changed; add a matching predicate on the controller's site watch; measure 500 sites in steady state.
45. **Test comments** (Task 16 re-review).
    `cmd/gateway/main_test.go`: `TestStoppedGatewayEndsTheApplies` lost its comment.
    The R26 comment heads `TestFailedApplyIsRetried` again since 6b17bc7.
46. **File sizes** (Task 16; polish).
    `cmd/gateway/main.go` has 516 lines and `main_test.go` 902; the start sequence and the two follow goroutines are the cuts.

### Manifests

47. **RBAC test without a union** (Task 17).
    `internal/controller/rbac_test.go`, `covers`, needs one rule that lists every wanted resource name; it does not join rules.
    Conservative, and right today.

### e2e

48. **e2e polish** (Tasks 18 to 20).
    `e2e/restart/diagnostics.go`, `harness.logCallerBackends` (R55): the dump of the caller node's backends runs only when the outage test's settle wait or a call fails, so no run has exercised it; `serviceEntries`, which cuts the Service's entries out of `cilium-dbg service list`, and the `iptables-save -t nat` filter on kindnet have no test against real output (a unit test with a captured sample would pin them).
    `e2e/restart/fixtures.go`, `harness.create`, retries only `IsInternalError`, while a webhook that is not up yet can surface as ServiceUnavailable or a timeout on other API server versions.
    `e2e/restart/controller_test.go`: the doc says "calls acme" and does not note that `startCalls` calls every 100 ms, not every 200 ms as the brief said; `harness.serveEcho`'s `pkill` depends on the remote image's exact httpd command line (it fails loudly); the "released totals" log prints the same value twice; `maxConnections` reaching the pods is checked only through a log line, because `/status` does not show it.
49. **e2e file sizes** (Tasks 18 and 19; polish).
    `e2e/restart/fixtures.go` has 701 lines (the controller scaling helpers, about 95 lines, are the cut: a `controller.go`); `e2e/restart/dataplane_test.go` has 502 lines (the outage test's status helpers, about 150 lines, to a `status_test.go`).

### Test style and history

50. **Log sinks duplicated** (Task 1): the probe, member and gateway tests each build their own log sink.
51. **One overlong comment line** (Task 3): the doc comment of `accepted` in `internal/netstack/tun.go`.
52. **Commits that mix structural and behavioural changes** (Tasks 2, 6 and 14): 3b87c5a (the slice client accessor, `loaded` renamed `cleared` and the selector, with the feature), bf14be2 (peers by value, the `pick` signature and the `Config` function, with the feature), and the refactor 7b6bcb8, which carries a small behaviour change (one log per node and holder) and the new `Observer.Alive`.
    Split them in the rewrite for the public push.

### From the final review

53. **The pod's Role may update every Lease of its namespace** (final review).
    `internal/render/gateway.go`, the Role's Lease rule (line 247): `update` is not narrowed to the member Lease names.
    Narrow it to the `<gateway>-member-<node>` names: RBAC matches whole names only, so the Role lists one name per gateway node and follows the nodes.
    Document running a gateway in a namespace of its own, where the rule's reach is the gateway's own Leases anyway.
54. **The sweeps read each ConfigMap twice** (final review).
    `internal/controller/members.go`, `sweepStates` (lines 463 to 530): it lists the address-state ConfigMaps and then gets each one again before it decides.
55. **Not checked by the final review** (final review).
    Clusters whose CNI does not enforce NetworkPolicy: a pod's `/status` on 8080 is then reachable from every pod; the documentation must say so.
    Gateway name collisions such as `a` and `a-member-x`, whose derived names can meet.
    A site peer whose public key equals the gateway's own key.
    A `forwardPortRange` that overlaps the node's ephemeral ports.
56. **Plan 4's chart must keep the webhooks' `matchConditions`** (fix wave, 71977f6).
    `config/webhook/manifests.yaml` has a `not-deleting` match condition on both webhooks, generated from the `patch=` of the webhook markers in `internal/webhook/webhook.go`, so the API server does not call a webhook for an update of an object being deleted and a webhook that is down does not block a deletion.
    A chart that writes its own `ValidatingWebhookConfiguration` must carry it.
57. **The gateway binary does not check `--probe-interval`** (fix wave, d724310).
    `cmd/gateway/config.go` checks the Lease flags (`checkLeaseFlags`, at least 1 s) but takes `--probe-interval` and `--probe-timeout` unchecked; the DaemonSet renders them from the validated spec.
    A check like `checkLeaseFlags` would make a hand-run pod fail the same way.
58. **The controller's readiness now waits for its webhook server** (fix wave, edac3b0).
    `cmd/controller/main.go`, `addHealthChecks`: the ready check is the webhook server's started check, and the controller logs JSON in production mode.
    Plan 4's chart must keep the readiness probe on `/readyz`.
59. **A failed Service apply during a rename drops the site's peers** (fix wave, 88bf688).
    `internal/controller/sites.go`: when step 5 fails to apply the Service of a site's new `spec.service.name`, the site keeps its earlier `Accepted=True`, and step 6 still deletes the old Service and clears `status.serviceName`.
    Since 88bf688 the pods skip an accepted site without a Service name, so they remove its peers until a reconcile serves the new Service, and the peers come back only at the remotes' rekey (the re-added peer of the open points).
    Before, the pods served the site under the spec's name; the callers had no Service in both cases.
    Proposed: step 6 keeps the old Service of an accepted site while its status still names it, so the switch happens with the status write of step 5.
60. **The webhooks skip every update of a deleting object** (final review, N2).
    `internal/webhook/webhook.go` (the `deleting` check) and the `matchConditions` in `config/webhook/manifests.yaml` skip every update of an object that is being deleted, not only the removal of a finalizer.
    A site held in deletion by a foreign finalizer can therefore get a spec update that takes another site's peer key or address, without the cross-object check.
    The controller's re-check then lets the older site win, so the newer, valid site loses `Accepted`.
    Proposed: skip only when the spec is unchanged, in the validators and in the match condition (`!has(object.metadata.deletionTimestamp) || object.spec != oldObject.spec`), with a test that a spec change on a deleting site is still checked.

### After plan 3

61. **Lint does not forbid the upstream `tun/netstack`** (2026-12-17).
    The rule that nothing imports `golang.zx2c4.com/wireguard/tun/netstack` lives only in the plans; `make lint` does not check it.
    `internal/netstack` is the copy whose `Close` is safe against a `WriteNotify` send that blocks, and every import must go there.
    Add a depguard rule to `.golangci.yml` that denies the upstream package in all files, tests included; the failover spike under `docs/superpowers/spikes/` is a module of its own and is not linted.
    Upstream state on 2026-12-17: the bug is still open on master; wireguard-go PR #134 fixes it. When a fix lands upstream, check whether `internal/netstack` can go back to the upstream package.

## Documents

Plan 4's Sphinx documentation needs these, beyond the CRD and metrics reference:

- **What the pod answers while it waits at start** (Task 16): `/healthz` answers 200 and `/readyz` 503 while the start waits for the key Secret, the first sync of the API or its node's entry in the gateway's status, and the pod logs a warning every 30 s.
  This is deliberate: the kubelet must not restart a pod that waits for the API.
- **Back up the generated key** (R32): without `privateKeySecretRef`, a deleted `<gateway>-key` is regenerated with a new key, which rolls the pods and invalidates every remote config.
  The documentation says to back up `<gateway>-key`, or to bring the key with `privateKeySecretRef`.
- **The pod's UDP receive buffer** (plan 2's item 39, unchanged): wireguard-go asks for a 7 MiB `SO_RCVBUF`, which the kernel caps at the node's `net.core.rmem_max` (kernel default 212,992 bytes), because the pod has no `CAP_NET_ADMIN` for `SO_RCVBUFFORCE`.
  The documentation names the sysctl, says why it matters (a small buffer drops datagrams under bursts, which WireGuard sees as packet loss), and says that the capacity figure measures CPU throughput on a harness, not bursts.
- **Name limits** (R29, R35, R44): a gateway name is a DNS-1035 label of at most 53 characters, so that `<gateway>-wireguard` and the other names stay valid; a site name is a DNS-1123 label of at most 63 characters, because it is a label value on the site's Service and slices, and a DNS-1035 label when `spec.service.name` is empty.
- **Duration format** (item 25): durations are written like `5s`, `1m30s` or `500ms`, positive (R30); `.5s`, `5.s` and a bare `0` are refused.
- **A port added to a site** (R54): the pods serve the site's other ports and peers on while the controller allocates the new port's gateway port, and add the port once the site's status has it, about 60 ms later in the e2e.
- **A re-added peer** (open point): a site deleted and created again, or a peer whose tunnel address changed, comes back at the remote's rekey, up to about two minutes, unless the decision on the open point changes it.

## Deferred findings that a later task of plan 3 closed

Listed for completeness; nothing is left of them.

- Task 1, plan 2's item 18 "`now` is taken before the API calls" (parked): `member.Observer.Observe(now, leases)` takes the time from its caller, who reads the clock before the list (R38, Task 14).
- Task 2, orphaned slices of a pod whose holder never reached its Lease: the controller's orphan sweep deletes every 60 s the gateway's slices whose node label names no gateway node (R37, Task 14), and the next pod on a node deletes its node's slices at its first sync.
- Task 2, `dialin_gateway_takeover_seconds` now includes the gated slice sync: the spec's Monitoring table says so (Task 20).
- Task 3, a negative `maxConnections` passed `sites.Validate`: moot, the CRD's minimum is 1 and Task 16 removed the static file.
- Task 3, `wireSite.MaxConnections` and `TestParseMaxConnections`: moot, Task 16 removed `sites.Parse` with them.
- Task 5, a new target port dropped the entry's passing result until the next probe: `Prober.Extend` probes the new entry at once and keeps the old one until the Apply ends (Task 7); its own rest is item 8.
- Task 8, `NodeConfigMapName` and `ConfigMapName` above 253 characters for a very long gateway name: the CRD and the webhook cap gateway names at 53 characters (R29, Task 9).
- Task 9, `envtestutil.WebhookPaths` had no test: Task 10's webhook tests exercise it.
- Task 11, a status patch without an optimistic lock could clobber a second writer's conditions: Task 15 patches with an optimistic lock, and every object has one status writer (R33, R39).
- Task 12, a site that is not accepted kept a stale `status.serviceName`: the status names only an existing owned Service and is cleared after an R34 delete (R39, Task 15).
- Task 14, the scaffold's leader election ID: `dialin.bluedynamics.eu` (Task 17).
- Task 17, the manager's memory limit of 128Mi might be tight: the controller used 20.5 MB in the e2e and never restarted (Task 18).
- Task 18, the controller could land on a gateway node that the outage test pauses: `config/e2e` schedules it on the control-plane node (R53, Task 19).
