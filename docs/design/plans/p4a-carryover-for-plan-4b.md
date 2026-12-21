# Carry-over from plan 4a into plan 4b

Draft input for writing plan 4b, the Sphinx documentation, not a plan itself.
Sources: the "Carry-over from plan 3" table of [plan 4a](2026-12-17-p4a-ship.md#carry-over-from-plan-3), the per-task reviews of plan 4a and their deferred findings, the maintainer's decisions of 2026-12-17, and the [plan 4a results](../milestones/2026-12-m4a-ship.md).
File and symbol names refer to the head of branch `feat/p4a-ship` before the final whole-branch review: e4d11bd, which adds the Cilium install with the pinned Helm to 72f7fe4.
The final whole-branch review runs after this file is written; it ticks off here the findings it fixes.

## What plan 4b should do first

1. The documentation obligations below, starting with the key guard (items 1, 17 and 18), which the maintainer asked to be documented well, and installing the chart (item 10).
2. Render the shipped Grafana dashboards once in a real Grafana while writing the monitoring pages (item 20): they were checked for JSON validity and metric names only (R82).
3. The two explanation pages that the spec names (item 15).
4. The release pages (item 12) wait for the maintainer's first GitHub run and first tag, which plan 4a left as STOP steps (see [Open points](../milestones/2026-12-m4a-ship.md#open-points-for-the-maintainer)).

## Documentation obligations

The Sphinx documentation needs these, beyond the CRD and metrics reference.
Each item names its source.

1. **The key guard and the key backup** (C47, the maintainer's decision and review of 2026-12-17; plan 3's R32).
   Without `privateKeySecretRef`, the controller generates the gateway's key into the Secret `<gateway>-key`, which names the gateway as its controller, so deleting the gateway deletes its key.
   The documentation says to back up `<gateway>-key`, or to bring the key with `privateKeySecretRef`, whose Secret the controller never modifies and does not guard, because a Secret the user manages may change on purpose.
   `status.publicKey` is the controller's memory that a key existed, and `KeyReady=False` names one of three reasons, documented well, with what each means:
   - `GeneratedKeyMissing`: the Secret is gone while `status.publicKey` is set; the controller creates nothing.
   - `SecretNotOwned`: another object controls the Secret, for example a deleted gateway of the same name whose Secret the garbage collector has not removed yet; the gateway does not use it and continues once the garbage collector has deleted it.
   - `GeneratedKeyChanged`: the Secret holds a key whose public key differs from `status.publicKey`, after a wrong backup was restored or the Secret was edited by hand; the controller neither uses nor adopts it.

   The two ways out, which the condition messages name: restore the Secret with the gateway's key from a backup, or delete the gateway and create it again for a new key, which changes every remote config.
   A restored Secret without a controller reference is adopted.
   Restore it with its owner references removed or naming the current gateway: a stale owner reference to the deleted gateway makes the garbage collector delete the restored Secret.
   While the Secret is missing, the running pods keep the key they read at start, and a gateway pod that restarts waits for the Secret and stays unready (item 4).
   With `KeyReady=False` the DaemonSet, the pods and `status.publicKey` stay, and the controller checks again every 10 s.
2. **Name limits** (the maintainer's decision; R29, R35, R44).
   A gateway name is a DNS-1035 label of at most 53 characters, so that `<gateway>-wireguard` and the other derived names stay valid.
   A site name is a DNS-1123 label of at most 63 characters, because it is a label value on the site's Service and slices, and a DNS-1035 label when `spec.service.name` is empty, because it then names the Service.
3. **A re-added peer** (the maintainer's decision; R52).
   Deleting a site and creating it again, or changing a peer's tunnel address, removes the peer from every device and adds it back without a session.
   It comes back when the remote starts a new handshake, at its rekey after up to about 2 minutes, or about 15 s later when the remote had unanswered data.
   The documentation says to edit sites in place.
   The pods give such a peer no takeover-style initiation: "never start a handshake" keeps its single exception, the restart takeover.
4. **What the pod answers while it waits at start** (plan 3, Task 16; C47).
   `/healthz` answers 200 and `/readyz` 503 while the start waits for the key Secret, the first sync of the API or its node's entry in the gateway's status, and the pod logs a warning every 30 s.
   This is deliberate: the kubelet must not restart a pod that waits for the API or for a restored key.
5. **The pod's UDP receive buffer** (plan 2's item 39).
   wireguard-go asks for a 7 MiB `SO_RCVBUF`, which the kernel caps at the node's `net.core.rmem_max` (kernel default 212,992 bytes), because the pod has no `CAP_NET_ADMIN` for `SO_RCVBUFFORCE`.
   The documentation names the sysctl, says why it matters (a small buffer drops datagrams under bursts, which WireGuard sees as packet loss), and says that the capacity figure measures CPU throughput on a harness, not bursts.
6. **The duration format** (plan 3's item 25; R30).
   Durations are written like `5s`, `1m30s` or `500ms` and are positive; `.5s`, `5.s`, a bare `0` and the Greek mu are refused.
   `5x` gets a CEL conversion error after the pattern error, and a huge duration that matches the pattern (`99999999999h`) fails with a CEL evaluation error instead of the rule's message.
7. **A port added to a site** (R54).
   The pods serve the site's other ports and peers on while the controller allocates the new port's gateway port, and add the port once the site's status has it, about 60 ms later in plan 3's e2e.
8. **CNIs that do not enforce NetworkPolicy** (plan 3's item 55).
   There the callers' NetworkPolicy and `spec.networkPolicy.metricsFrom` have no effect, and a pod's `/status` on 8080 is reachable from every pod.
   `spec.networkPolicy.enabled: false` turns the policy off for clusters that manage policies differently.
9. **A gateway in a namespace of its own** (plan 3's item 53; C50).
   The pod's Role updates only the member Leases of the gateway's nodes, by name, but it still reads and creates every Lease of its namespace, because RBAC cannot limit `list` or `create` by name.
   In a namespace of its own, that reach is the gateway's own Leases.
10. **Installing the chart** (C53, K14, R78, R79; the maintainer's review).
    cert-manager comes first: it is a required dependency, which the chart does not install, because a subchart would clash with clusters that already run it.
    The chart creates a self-signed Issuer for the webhook certificate unless `certManager.issuerRef` names an existing one.
    The chart is `oci://ghcr.io/bluedynamics/charts/cloud-dialin`; its values: `replicaCount`, `image.controller` and `image.gateway` (tags default to the chart's appVersion), `resources`, `nodeSelector`, `tolerations`, `affinity`, `topologySpreadConstraints`, `spreadOverZones`, `podDisruptionBudget`, `certManager.issuerRef`, `metrics.enabled` and `metrics.readerSubjects`, and the `monitoring` section (item 11).
    `values.schema.json` refuses unknown keys, except `global`.
    Two controller replicas run by default, spread over nodes (`kubernetes.io/hostname`, `maxSkew: 1`, `DoNotSchedule`, `nodeTaintsPolicy: Honor`), so a cordoned node holds no replica back and a one-node cluster still runs both; `spreadOverZones: true` adds a preference for `topology.kubernetes.io/zone` (`ScheduleAnyway`) for clusters that have zones.
    A PodDisruptionBudget of `minAvailable: 1` is rendered with more than one replica.
    Helm installs the CRDs in `crds/` at the first install only and never upgrades them, so an upgrade applies them first: `kubectl apply --server-side --force-conflicts -f charts/cloud-dialin/crds/` (Helm created the CRDs with its own field manager, so changed fields conflict without the flag), then `helm upgrade` (K14).
    The chart needs Kubernetes 1.31 or later.
11. **Monitoring** (C54, R81).
    The `PodMonitor` scrapes the gateway pods' port `metrics` in every namespace; `labels` set what the cluster's Prometheus selects monitors by.
    The `ServiceMonitor` scrapes the controller's `dialin_site_*` series over HTTPS with the scraping ServiceAccount's token; it needs `metrics.enabled`, and the ServiceAccount must be listed in `metrics.readerSubjects`, which binds it to the metrics-reader ClusterRole, or the scrape gets 403.
    It sets `honorLabels: true`, so the controller's series keep the gateway's `namespace` label.
    The recording rules average `dialin_site_ready` over 5 minutes first and then over 1, 7 and 30 days, so scrape gaps count as unknown, not as down.
    The records and the alerts aggregate by the metrics' identity labels with `max` (R87), so a controller rollout leaves one series per site.
    `DialinSiteNotZoneRedundant` fires for every site on a cluster with one zone: disable it there.
    The four example alerts each have `enabled`, `for` and `severity`; "site down" is one alert per (site, reason) series, so a change of the reason starts its `for` again.
    The two dashboards are one ConfigMap each with the Grafana sidecar label `grafana_dashboard: "1"`; Helm merges the labels with that default, so a sidecar that selects another label needs `grafana_dashboard: null`.
    The site dashboard shows each peer's server (node), not its zone: no metric carries a peer's zone; the site's zone count comes from `dialin_site_zones`.
12. **Releases** (C55, C57).
    A release has the images `ghcr.io/bluedynamics/cloud-dialin-controller` and `ghcr.io/bluedynamics/cloud-dialin-gateway` for `linux/amd64` and `linux/arm64`, tagged with the version without `v`; `latest` moves only with a final release, not with a pre-release such as `v1.0.0-rc.1`.
    The chart is pushed to `oci://ghcr.io/bluedynamics/charts` with `version` and `appVersion` from the tag.
    The GitHub release carries the archives `cloud-dialin_<version>_linux_amd64.tar.gz` and `cloud-dialin_<version>_linux_arm64.tar.gz`, each with the binaries `cloud-dialin-controller` and `cloud-dialin-gateway`, `LICENSE` and `README.md`, and `checksums.txt`; a pre-release tag becomes a GitHub pre-release.
13. **Slices named by the start** (C45).
    A gateway pod's slice is named `<serviceName>.<identity>`, where the identity is the pod's name plus a random suffix per process start.
    The documentation says to find a pod's slices by their labels (`kubernetes.io/service-name`, `dialin.bluedynamics.eu/node`, `dialin.bluedynamics.eu/pod`), not by their names.
    Slices of older versions, named `<serviceName>.<node>`, go by themselves: a pod's first sync deletes its node's slices by label, a dead member's delete selects by the pod label, and the controller's orphan sweep by the node label.
14. **An address change drains the pod only with `--state-key=address`** (R45).
    Behind a NodePort the address names the address state, so a changed address makes the pod drain and exit; behind a load balancer the state is keyed by node, so a new load balancer address drains nothing.
15. **The explanation pages that the spec names** (milestone 1's finding 10; the spec's "Packaging and project").
    The data-plane explanation, `docs/sources/explanation/gateway-data-plane.md`, checked against the code and written in the present tense, and the second explanation, "How calls find a gateway pod", with the contents the spec lists.
16. **Never copy a gateway's EndpointSlice by hand** (R72, Task 6).
    On Cilium, deleting one of two slices that name the same pod IP drops that pod from the Service until its remaining slice changes.
    The code never creates such a pair, because a start deletes its node's slices before it writes; that order is load-bearing on Cilium.
    Cilium tracks the behaviour as a bug: [cilium/cilium#49077](https://github.com/cilium/cilium/issues/49077).
17. **`KeyReady` reflects the Secret as of the gateway's last reconcile** (R73).
    Secrets are not watched, so a deleted or edited key Secret shows at the gateway's next reconcile, which node status updates (at least every few minutes per node) and pod, DaemonSet and site changes trigger; once `KeyReady` is False the controller checks every 10 s.
    The guard never replaces or changes a key, whatever the timing.
18. **A user Secret named `<gateway>-key` is adopted** (C47's adopt rule; Task 7 review).
    A Secret without a controller under that name, for a gateway without `privateKeySecretRef`, becomes the gateway's key and is deleted with the gateway.
    Removing `privateKeySecretRef` from a gateway switches it to `<gateway>-key`, which is generated when missing and adopted when present without a controller, so the public key changes unless that Secret holds the referenced key (R74).
19. **`make deploy` installs the chart's default images** (Task 15 review).
    The target runs `helm upgrade --install` with the chart's values, so `IMG` no longer changes the deployed image; another image is set with the chart's `image` values.
20. **The dashboards were not rendered** (R82, Task 14 review).
    The monitoring pages render both dashboards in a real Grafana and check what the tests cannot: the overview's Sites table, whose reason column depends on Grafana joining rows with different label sets, the site dashboard's Peers table, and the overview's "Peers connected", which shows no row instead of 0 for a site without a connected peer (deferred finding 33).
21. **The pages that the spec lists** (the spec's "Packaging and project").
    A tutorial that connects one `wg-quick` site; how-tos for spreading peers over zones, for moving a peer to another server, for monitoring sites with the shipped alerts and dashboards, for fixed gateway addresses on cloud providers and for migrating from an existing WireGuard setup; the reference for the CRDs, the metrics and the chart's values; the explanations of the redundancy model and of the gateway data plane.

## Plan 4c: the Chainsaw suite

The maintainer's decision of 2026-12-17: the Chainsaw suite of the spec's "Testing" becomes plan 4c, after plan 4a.
Plan 4a's e2e suites are Go tests on kind (`e2e/restart`, build tag `restart`); they cover what the [results](../milestones/2026-12-m4a-ship.md#e2e-tests-in-kind) list and not:

- stopping both nodes of a zone: zone-redundant sites keep working, the others are flagged;
- a rollout of the gateway DaemonSet with no failed call for sites with peers on several servers;
- the two stickiness scenarios, which measure instead of asserting a target: a peer moved live with `wg set … endpoint` (expected: pulled back to its server with a bounded number of endpoint changes), and a peer moved by restarting its interface (expected: settles on the new server with one endpoint change);
- 45 s of packet loss between a peer and its server, recording how long the tunnel needs after the path heals;
- the small probe binary that drives the network checks, so that Chainsaw handles only Kubernetes state.

**What the initiation gate does not close** (plan 2's open point; risk 6 of the spec): a rekey of the old pod, as the session's initiator after 120 s, that falls into the 12 s after a remote moved away still leaves towards the old endpoint, and so does a handshake right after a pause of the old pod's process, because its clock then runs behind.
The stickiness scenarios measure it; the decision on risk 6's candidate fixes ("newest handshake wins", "re-acquire") follows from that data and from `dialin_peer_endpoint_changes_total` and `dialin_peer_released_total`.

## Later

The rows of plan 4a's carry-over table whose place is "later" or "stays", with the item texts of [p3-carryover-for-plan-4.md](p3-carryover-for-plan-4.md).
"Later" means a plan after 4b; "stays" means decided to stay as it is.

### From plan 2

- **Round-robin skew** (`internal/proxy/proxy.go`, `Proxy.pick`): stays parked, because sites have one to three peers.
- **`dialin_peer_transfer_bytes_total{direction="tx"}` includes blocked initiations** (`internal/metrics/collector.go`): stays; the help text says so.
- **Item 4, shared device read in the takeover's recovery probes** (`internal/gateway/loops.go`, `recoveryProbe`): stays until someone checks that `netstack.ErrRefused` cannot arise locally.
- **Item 10, endpoint parsing duplicated** (`internal/hold/gate.go` `parseEndpoint`, `internal/wgdev/watch.go` `normalizeEndpoint`): stays, cosmetic.
- **Item 34, the default logger differs between packages:** stays, cosmetic.
- **Items 25, 26 and 27** (`internal/wgdev`): gVisor's martian line in the wgdev tests, no test for a bind reopen, and the forbidigo scope; later, because plan 4a did not change `internal/wgdev`.

### From plan 3's deferred findings

- **4, the capacity slice test copies the client limits** (`internal/capacity/slices_test.go`, `gatewayQPS` and `gatewayBurst`, against `cmd/gateway/main.go`, `apiQPS` and `apiBurst`): later, cosmetic.
- **7, a peer held again waits for its running probe** (`internal/probe/prober.go`, `Prober.due`): later; bounded by the probe timeout of 2 s.
- **8, a port with a new target port is judged by its old target** (`internal/probe/prober.go`, `Prober.SiteReady`; `internal/gateway/apply.go`, `Gateway.applyRunning`): later; bounded by about the probe timeout.
- **9, the second probes spread over five buckets** (`internal/probe/prober.go`, `offset`): later.
- **10, prober tests** (`internal/probe/prober_test.go`: `TestSlowProbeDoesNotHoldOthers`, `TestTimeoutBoundsTheDial`, an inverted assertion message, `TestExtendWaitsForItsOwnEntries`; 1,131 lines): later.
- **11, tracker doc and test** (`internal/hold/tracker.go`, `Tracker.SetPeers`; `internal/hold/tracker_test.go`, `TestSetPeersWaitsForAPoll`; 1,026 lines): later.
- **12, `SetConfig` tests** (`internal/proxy/proxy_test.go`): later.
- **13, proxy polish** (`internal/proxy/proxy.go`, `Proxy.listen`, `Proxy.commit`, a moved port's counters starting from 0): later.
- **14, proxy tests from before** (`TestStartOpensAllOrNothing`'s port race; `Proxy.release` on the dial-error and abort paths untested): later.
- **15, collector polish** (`internal/metrics/collector.go`, `collector.collectProbes`, `collector.Collect`): later.
- **16, capacity series check** (`internal/capacity/capacity_test.go`, `pod.measureSeries`): later.
- **17, capacity harness polish** (`internal/capacity/capacity_test.go`, the `harnessInbox` comment and `pod.measureTick`; `internal/wgtest/network.go`, `NewNetworkWithInbox`; no test that `gateway.Options.NoPeerMetrics` reaches the collector): later.
- **18, takeover status after an Apply** (`internal/gateway/status.go`, `TakeoverStatus.Listed`; the "listed peers recovered" log in `internal/gateway/loops.go`): later.
- **19, a listed peer moved to another site** (`internal/gateway/loops.go`, `Gateway.settleResults` and its comment): later.
- **20, a narrow reset race** (`Gateway.settleResults`): later.
- **21, Apply tests** (`internal/gateway/apply_test.go`, including `cloneConfig`): later.
- **22, Apply doc** (`internal/gateway/apply.go`, steps 6 and 7 of the doc): later.
- **23, address-state test and allocation** (`internal/gateway/state_test.go`, `TestStateRecordsSiteHeldAndPorts`; `internal/gateway/loops.go`, `passingPorts`): later.
- **24, gateway package size** (`internal/gateway/gateway.go` 639 lines, `gateway_test.go` 814, `helpers_test.go` 652): later.
- **25, the CEL error messages of the duration format** (`api/v1alpha1`, the pattern on every `*metav1.Duration` field): later; the format itself is item 6 above.
- **27, envtestutil's port race and upstream's `Stop`** (`internal/envtestutil/envtestutil_test.go`, `TestStartStopsTheControlPlaneWhenItFails`; controller-runtime's `Environment.Stop`): later; the depguard rule is done.
- **29, validation drifts from the schema unnoticed** (`internal/validate` against the CRD's rules): later.
- **30, writes and noise per reconcile** (`internal/controller/gateway.go`, `GatewayReconciler.applyPodObjects`, the watches without predicates, `patchStatus` on a deleted gateway): later.
- **31, adoption and recorded metadata** (`GatewayReconciler.apply`, `mergeApplied`): later.
- **32, key gating** (`GatewayReconciler.reconcile`: the Service, the RBAC objects and `status.endpoints` wait for a valid key): stays; the duplicate nodes marker is gone (Task 7).
- **33, `noteLimit` cuts at a byte offset** (`internal/status/status.go`, `noteLimit` and its use): later; the conflict log is done (Task 1).
- **34, a site rejected for `PortRangeExhausted` keeps ports** (`internal/controller/sites.go`, `SitesReconciler.allocate`; `internal/ports/ports.go`, `Allocate`): later.
- **35, seed precedence** (`internal/controller/sites.go`, `seed`): later.
- **36, the rest of the sites reconciler polish** (the `dialinsites/status` marker grants `update`; `policyEnabled`; `SitesReconciler.states` and `SitesReconciler.observe` to their own file, `observe` exporting before the status write; `sites.go` 670 lines, `gateway.go` 693): later; R34 is replaced by C48 (Task 8).
- **37, callers' policy** (`SitesReconciler.callersPolicy`'s cached Get; `internal/render/policy.go`, `CallersPolicy` without an `ok` check): later.
- **38, controller tests** (`internal/controller/sites_test.go`, `internal/controller/suite_test.go`, `startManager` without the cache restriction of `cmd/controller/main.go`): later.
- **41, the order of a pass** (`worker.pass` deletes a Lease even when its member's slice delete failed): stays; the orphan sweep covers it.
- **42, `Members.Changes` is not idempotent** (`internal/controller/members.go`, `Members.Changes`): later; bounded by its two callers.
- **46, file sizes** (`cmd/gateway/main.go` 531 lines, `main_test.go` 1,035): later.
- **47, RBAC test without a union** (`internal/controller/rbac_test.go`, `covers`): stays, conservative and right.
- **48, the rest of the e2e polish** (`e2e/restart/diagnostics.go`, `harness.logCallerBackends` and `serviceEntries` without a test against captured output; `e2e/restart/controller_test.go`, the doc of the call interval, `harness.serveEcho`'s `pkill`, the "released totals" log, `maxConnections` checked through a log line): later; `harness.create`'s retries are done (Task 15).
- **49, `e2e/restart/dataplane_test.go`** (502 lines; the outage test's status helpers are the cut): later; `e2e/restart/controller.go` is done (Task 15).
- **50, log sinks duplicated** (the probe, member and gateway tests): later.
- **55, not checked by the final review** (gateway name collisions such as `a` and `a-member-x`; a site peer whose public key equals the gateway's own; a `forwardPortRange` that overlaps the node's ephemeral ports): later; the NetworkPolicy part is item 8 above.

### From plan 4a's calls

- **A zone label on the pods' series, for the site dashboard** (C54): later; the site dashboard shows each peer's node.
- **The controller's memory at the capacity target** (the chart keeps a limit of 128 MiB): later, not measured; the e2e controller used 20.5 MB in plan 3.

## Deferred review findings of plan 4a

Each item names its source (a task's review or re-review), the file and the symbol.
None changes what the gateway does for a caller or a remote unless it says so.

### Site updates and status (Tasks 1 and 2)

1. **A sleep finds the settled reconcile count** (Task 1).
   `internal/controller/sites_test.go`, `TestSitesReconcilerSkipsStatusOnlyUpdates`: a `time.Sleep(500 * time.Millisecond)` inside `Eventually` detects quiescence.
2. **The gateway reconciler's conflict retry has no test of its own** (Task 1).
   `internal/controller/gateway.go`, `GatewayReconciler.Reconcile` (the `statusConflictRetry` requeue); only the sites reconciler's is tested (`TestSiteStatusConflictIsRetried`).
3. **The conflict log formats the kind with `%T`** (Task 1).
   `internal/controller/gateway.go`, `patchStatus`, the `kind` field of the V(1) line.
4. **The capacity test's benchmark closure shadows `cfg`** (Task 2).
   `internal/capacity/sources_test.go`, `TestSiteUpdatesAtTheTarget`.
5. **The 8 patches per second are logged, not asserted** (Task 2).
   `internal/capacity/sources_test.go`, `TestSiteUpdatesAtTheTarget`.

### The member observer (Tasks 3 and 4)

6. **The re-delete test samples five times** (Task 3).
   `internal/controller/members_test.go`, `TestDeadMemberSlicesAreDeletedAgainEveryMinute`, samples +30, +59, +60, +119 and +120 s instead of every second.
7. **The four fake-client tests take about 25 s of real time** (Task 3).
   `internal/controller/members_test.go`, the tests on `timerFixture`; `t.Parallel` is possible if the shared metrics registry allows.
8. **The Lease reactor dereferences the preconditions without nil checks and assumes the delete order** (Task 3).
   `internal/controller/members_test.go`, `TestExpiredLeaseIsDeletedWithItsUIDAndVersion`.
9. **No test of a failure after a success** restarting the backoff at 5 s (Task 4).
   `internal/controller/members_test.go`, `TestFailedSweepBacksOff`; `internal/controller/members_sweep.go`, `worker.sweep`.
10. **Log wording and nested branches** (Task 4).
    `internal/controller/members.go`, `worker.deleteDeadSlices`.

### Slices named by the start (Tasks 5 and 6)

11. **`TestName` still says nodeA and nodeB** and repeats the first line of `TestSliceNameCarriesTheIdentity` (Task 5).
    `internal/epslices/slices_test.go`, `TestName`.
12. **A comment misfits an unmanaged slice** (Task 5).
    `internal/epslices/slices_test.go`, `TestCreateAlreadyExists`: "(a rerun of the same start)", and one overlong line.
13. **The restart-in-place poll drops errors** (Task 6).
    `e2e/restart/slices_test.go`, `TestContainerRestartInPlace`: errors of `siteSlices` and `memberHolder` end in a bare `continue`, and the fatal message lacks the last error.
14. **The 100 ms poll is a sleep plus two calls** (Task 6).
    `e2e/restart/slices_test.go`, `TestContainerRestartInPlace`: about 110 ms to 150 ms per round, and the sleep ignores `t.Context()`.
15. **`last` is empty in the fatal message** when the Lease holder never changes (Task 6).
    `e2e/restart/slices_test.go`, `TestContainerRestartInPlace`.
16. **The doc says "only records", but kindnet asserts** (Task 6).
    `e2e/restart/slices_test.go`, the doc comment of `TestTwoSlicesForOnePod`.
17. **The cleanup comment could say the annotation is incidental** (Task 15).
    `e2e/restart/slices_test.go`, `TestTwoSlicesForOnePod`, the `t.Cleanup` that touches the remaining slice: the `dialin.bluedynamics.eu/e2e-touched` annotation is unmanaged, and the writer may revert it, which is harmless.

### The key guard (Task 7)

18. **`TestRestoredKeyIsAdopted` has no name of its own** (Task 7).
    `internal/controller/gateway_test.go`: its steps continue inside `TestMissingGeneratedKeyIsNotReplaced` instead of a test or subtest of their own.
19. **A foreign-controlled Secret with invalid data reports `InvalidKey`** (Task 7), not `SecretNotOwned`, because the data checks run first.
    `internal/controller/gateway.go`, `GatewayReconciler.key` before `GatewayReconciler.guardGeneratedKey`.
20. **Round 2 of `TestChangedGeneratedKeyIsNotUsed` is satisfied by round 1** (Task 7).
    `internal/controller/gateway_test.go`, `TestChangedGeneratedKeyIsNotUsed`, its second `eventuallyWithin`.
21. **Test constants repeat code constants** (Task 7).
    `internal/controller/gateway_test.go`: `publicKeyAnno` duplicates `render.AnnotationPublicKey`, and `10*time.Second` repeats `keyRetryInterval` without a comment.
22. **`Members` lists nodes but relies on the gateway reconciler's marker** (Task 7).
    `internal/controller/members.go`, the RBAC markers of `Members`; the nodes marker is only in `internal/controller/gateway.go`.
23. **A stale cached DaemonSet keeps the guard on for one reconcile** right after a switch away from `privateKeySecretRef` (Task 7 re-review): a transient `GeneratedKeyChanged` or `GeneratedKeyMissing` that heals itself.
    `internal/controller/gateway.go`, `GatewayReconciler.remembersGeneratedKey`.

### Sites and their Services (Task 8)

24. **`require` inside `require.Never` conditions** would call `FailNow` off the test goroutine (Task 8).
    `internal/controller/sites_test.go`, the helpers `siteOf` and `storedConfig` used in `TestFailedServiceApplyKeepsTheOldService` and `TestRejectedRenameKeepsTheOldService`.
25. **The rejected-rename test does not assert that the other site's Service stays** (Task 8), and relies on `waitAccepted`'s default timeout.
    `internal/controller/sites_test.go`, `TestRejectedRenameKeepsTheOldService` (Service `shared`).
26. **Step 6 reads the in-memory status** (Task 8): the old Service can go just before the status write that names the new one; if that write conflicts, the 1 s conflict retry repairs it.
    `internal/controller/sites.go`, `SitesReconciler.deleteUnnamedServices`.

### Webhooks, Role and gateway flags (Tasks 9 to 11)

27. **A redundant check and a long doc line** (Task 9).
    `internal/webhook/webhook.go`, `skipDeleting`: the `oldObj != nil` check, and the first doc line.
28. **The Role invariant uses `t`, not `c`** (Task 10), deliberately, because a violation is final; a comment would say so.
    `internal/controller/gateway_test.go`, `TestRoleFollowsTheNodes`, the `assert.Contains(t, …)` inside `eventually`.
29. **The Role-before-status order is guarded by sampling only** (Task 10): a reordering would usually pass; a unit-level order test would be stronger.
    `internal/controller/gateway_test.go`, `TestRoleFollowsTheNodes`; `internal/controller/gateway.go`, `GatewayReconciler.reconcile` (`applyPodObjects` before the status).
30. **The named Lease rule is not checked to be a copy** of `MemberLeases` rather than an alias (Task 10).
    `internal/render/gateway_test.go`, `TestRoleUpdatesOnlyMemberLeases`.
31. **The 1 s floor is a literal** (Task 11, per R76); the doc comment names `internal/validate`'s timing.
    `cmd/gateway/config.go`, `checkProbeFlags`.

### The chart and monitoring (Tasks 13 and 14)

32. **The RBAC chart test guards a snapshot** (Task 13): it hard-codes 13 rules and samples two, so it does not test the `.Files.Get` link; a real guard would compare `helm template`'s rules and webhooks with `config/` (a Go test or a Makefile step).
    `charts/cloud-dialin/tests/rbac_test.yaml`.
34. **`make manifests` copies the two CRDs by name** (Task 13): a new CRD is not copied and not caught, a renamed one leaves a stale copy; copy `config/crd/bases/*.yaml` after clearing `crds/`.
    `Makefile`, target `manifests`.
35. **Chart test gaps** (Task 13): `sideEffects` is asserted only on `webhooks[0]`, `timeoutSeconds` only on `webhooks[1]`; the metrics-auth binding's subject and the leader-election RoleBinding's namespace are not asserted; the two Services have no test.
    `charts/cloud-dialin/tests/webhook_test.yaml`, `charts/cloud-dialin/tests/rbac_test.yaml`.
36. **The webhook template rebuilds `clientConfig.service`** from path, name and namespace only, so a key controller-gen adds later (such as `port`) would be dropped (Task 13).
    `charts/cloud-dialin/templates/validatingwebhook.yaml`.
37. **The metric-name test does not tie its list to the collectors** (Task 14): `assert.Len(MetricNames(), 5)` misses a new controller metric.
    `internal/controller/monitoring_test.go`, `TestMetricNamesAreExported`; `internal/controller/metrics.go`, `MetricNames`.
38. **The metric-name test reads the shared global registry** (Task 14), so a series left by an earlier test could satisfy it.
    `internal/controller/monitoring_test.go`, `TestMetricNamesAreExported`.
39. **The monitoring test is blind to labels** and does not check that each recording rule is used (Task 14), beyond the availability ratios.
    `internal/controller/monitoring_test.go`, `TestMonitoringUsesExportedMetrics`.
40. **The overview's reason column depends on Grafana's merge** joining rows with different label sets (Task 14); check when rendered (item 20 above).
    `charts/cloud-dialin/dashboards/overview.json`, the Sites table.
41. **User labels could repeat an `app.kubernetes.io/*` key** from the include (Task 14).
    `charts/cloud-dialin/templates/dashboards.yaml`.

### The Makefile, images and goreleaser (Tasks 15 and 16)

42. **`make deploy`'s help text** could say that the images come from the chart's values (Task 15); see item 19 above.
    `Makefile`, target `deploy`.
43. **`undeploy` has no `ignore-not-found` counterpart**, while `uninstall` honours it (Task 15).
    `Makefile`, target `undeploy`.
44. **`docker-buildx` cuts the tag with `${var%:*}`** (Task 16), which breaks for an image reference with a registry port and no tag (`localhost:5000/img`); the defaults carry a tag.
    `Makefile`, target `docker-buildx`.
45. **`GORELEASER_VERSION` sits between the two Helm versions** (Task 16).
    `Makefile`, the tool versions.
46. **The release binaries carry no version string** (Task 16): no ldflags set one, and the binaries may have no version variable at all.
    `.goreleaser.yaml`, `builds[].ldflags`; `cmd/controller/main.go`, `cmd/gateway/main.go`.

### CI and the release workflow (Tasks 17 and 18)

47. **`dump.sh`'s remote section mostly finds nothing on CI** (Task 17): the harness removes the remotes in `t.Cleanup` before the dump step; the in-test `dumpDiagnostics` already captures them; a comment, or accept.
    `e2e/setup/dump.sh`.
49. **No concurrency group in the e2e workflow** (Task 17): two labels start two runs, and a stale run keeps running.
    `.github/workflows/e2e.yml`.
50. **Runner prerequisites** `jq`, `docker` and `kubectl` come from the runner image, preinstalled on `ubuntu-24.04` (Task 17).
    `.github/workflows/e2e.yml`, `e2e/setup/dump.sh`.
51. **`|| true` on `git describe` also hides a genuine error** (Task 18), harmless with `fetch-depth: 0`.
    `.github/workflows/release.yml`, job `goreleaser`, step "Find the previous final tag".
52. **The `GORELEASER_PREVIOUS_TAG` comment sits in the computing step**, not at the `env` line (Task 18).
    `.github/workflows/release.yml`, job `goreleaser`.

## Deferred findings that a later task of plan 4a closed

Listed for completeness; nothing is left of them.

- Task 5, the e2e `waitSlice` could log an empty name when the first poll saw no slice: it logs "(none seen)" (Task 6).
- Task 6, on Cilium `TestTwoSlicesForOnePod` left worker-1's backend dropped until its slice changed, safe only because `slices_test.go` runs last: a `t.Cleanup` touches the remaining slice (Task 15); the Cilium run of the [results](../milestones/2026-12-m4a-ship.md#slices-named-by-the-start) records its effect.
- Task 9, the package doc of `internal/webhook` still said that updates of deleting objects are not checked: it says an update is skipped only while the spec is unchanged (Task 12).
- Task 9, the changed-gateway case passed on the base spec's invalid tunnel address alone: it asserts the `spec.memberLease` error (Task 12).
- Task 11, no test pinned `parseConfig`'s error classes: `TestParseConfigErrorClasses` in `cmd/gateway/main_test.go` (Task 12).
- Task 13, `values.schema.json` without a `global` property broke the chart as a subchart: `"global": {"type": "object"}` (Task 14).
- Task 17, `install-cilium.sh` called `helm` from the PATH instead of the Makefile's pinned Helm: the script runs `HELM`, which `make e2e-cluster` sets to `bin/helm` (e4d11bd, Task 19).
- Task 14, the overview's "Peers connected" showed no row instead of 0 for a site whose peers are all unheld: the query sums `dialin_peer_held_pods >= bool 1` per site (the commit "fix: aggregate the availability records and alerts by site").
- Task 17, CI dropped `make lint-config`: the `lint` job runs it again (the commit "ci: pin Go in the chart release job and verify the lint config").
- Task 19, deferred finding 53: `TestContainerRestartInPlace` killed worker-1's container right after the setup's ProbeOK, so a kill before the pod's next 5 s save of its address state (C14) left the new start nothing to take over, and the first Cilium run of the [results](../milestones/2026-12-m4a-ship.md#the-failed-kill-test-on-cilium) failed the 60 s bound: the test waits with `waitHandshakeYoungerThan` and `waitAddressStateListsPeer` before the kill, as `TestRestartRecovery` does (605c326, Task 19's fix round), and the slice tests passed on both CNIs after it.

## Findings of the final whole-branch review

54. **The README's status line ("not available yet") must change before the first tag.**
    `README.md`.
55. **A release tag that is not semver passes the image push and fails at `helm package`.**
    Validate the tag in the first job of the release workflow, or document it.
    `.github/workflows/release.yml`.
56. **A cert-manager capability check could fail fast.**
    `.Capabilities.APIVersions.Has "cert-manager.io/v1"` in the chart's templates gives a clear error at install time.
57. **The chart's default install has never run in a cluster**: two replicas, the PodDisruptionBudget, and leader election between two pods.
    Plan 4b runs a smoke install with the defaults.
58. **The controller's 128Mi memory limit is unmeasured** while Services and Nodes are cached cluster-wide.
    `charts/cloud-dialin/values.yaml`.
59. **The ClusterRole's cluster-wide Secret update** (for adopting a restored key Secret) deserves a sentence in the Security documentation, or a later narrowing.
    `config/rbac/`, `charts/cloud-dialin/files/`.
60. **The ServiceMonitor's `bearerTokenFile` is deprecated** in the Prometheus Operator; use an authorization secret reference.
    `charts/cloud-dialin/templates/servicemonitor.yaml`.
61. **No alert covers the controller itself being down**: an `absent()` rule on the controller's own series.
    `charts/cloud-dialin/templates/prometheusrule.yaml`.
62. **Documentation notes**: one install of the chart per cluster; a removed node's draining gateway pod is refused its Lease renewal (403) once the node has left the gateway's status, which is harmless because its Lease expires and the node is gone.
