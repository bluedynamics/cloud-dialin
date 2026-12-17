# Carry-over from plan 2 into plan 3

Draft input for writing plan 3, not a plan itself.
Sources: the "Carry-over from milestone 1" table of [plan 2](2026-12-10-p2-data-plane.md) and the spec items listed below it, the per-task reviews of plan 2, and the final whole-branch review of plan 2 (79eed1a..975e828).
File and symbol names refer to the head of branch `feat/p2-data-plane` after the final review's fix wave.
That fix wave removed the items it fixed from this list, added the review's own findings that wait for plan 3, and moved the items it closed without a change to [Closed without action](#closed-without-action).

## What plan 3 should do first

1. The EndpointSlice work of items 21 and 22: at the capacity target the slice API calls miss three time bounds, and a dead-member delete can take a restarted pod out of its Services for 5 minutes.
   The project owner accepted these limits for now; they stay the first data-plane items of plan 3.
   Plan 3 should add a scale check with an API server (envtest, or a fake with latency) when it does this work, because the capacity check of plan 2 has no API server and measured none of it.
2. The missing tests of items 15, 18 and 19 (proxy, member Leases, slice writer), before plan 3 changes these packages for changes at run time.
3. The metric cardinality at the capacity target (item 24): estimate it, and design a reduction before the metrics are in use at that scale.

## From milestone 1, waiting for plan 3

Items of [m1-carryover-for-plan-2.md](m1-carryover-for-plan-2.md) that plan 2 left for plan 3, with the reason the plan gives:

1. **Informer sync before the watch list.**
   A controller-fed gateway must wait for informer sync before it builds the list of watched endpoints, because the watch set is fixed when the device is created.
   Plan 2 has no informer before the CRD watch.
2. **Duplicate tunnel addresses.**
   `internal/sites` (`Config.Validate`) rejects an address used twice in the static file.
   For dynamic peers the webhook of plan 3 must reject them, or they become an isolation problem.
3. **Narrow the Role** to the gateway's own ConfigMap names.
   The controller creates the Role and knows the names.
4. **`/status` without authentication.**
   It shows peer endpoints.
   The NetworkPolicy of plan 3 limits the status port; C10 already moved the metrics to their own port, 9090, so the policy can open the metrics port alone.

Finding 10 of milestone 1, the explanation page in the present tense (`docs/sources/explanation/gateway-data-plane.md`), waits for plan 4: the Sphinx docs are reviewed there against the finished code.

## Spec items of the data plane that wait for plan 3

- **Owner references on slices, release reason `removed`, peers of sites that are not `Accepted`:** they need the `DialinSite` object and changes at run time.
  `epslices.Build` writes no owner reference (C12); `hold.ReasonRemoved` exists but nothing uses it yet.
- **Probe results in the address state:** the controller is their only reader and fixes the format.
  `addrstate.PeerState` holds the public key, the endpoint and the last handshake only.
- **State keyed by node for `service.type: LoadBalancer`, waiting for the node's public address, `DuplicateAddress`:** the controller decides them per gateway and passes the result to the pod.
- **Kubernetes Events:** an Event needs the `DialinSite` or `DialinGateway` as its object.
- **Deleting expired member Leases:** the controller owns them.
- **Per-site connection limit (C8):** decided by the project owner, plan 3 adds it.
  The proxy has no idle timeout, and the 2,000-connection limit per pod is shared by all sites on that pod.
  One slow or hung site with retrying callers could fill it, and the pod would then refuse new connections for every site.
  A per-site limit contains that to the one site.
  It is preferred over an idle timeout, which could cut off legitimately long requests.
  Normal use, a handful of concurrent requests per site, never comes near the default.
  - **Field:** an optional per-site connection limit on the site resource, with a default of about 200 connections.
  - **Counter:** the proxy (`internal/proxy`, `Proxy.admit` and `Proxy.release`) counts active connections per site next to its pod-wide count and refuses a connection above the site's limit with the result `limit`.
    `dialin_proxy_active_connections{site,port}` already shows the count per port.
  - **Test idea:** one site holds as many connections as its limit; a further connection to it is refused with `limit`, while a connection to another site on the same pod still succeeds.
    Also test that closing a connection frees its place, and that a site's own limit overrides the default.
- **The static site file (C1):** `--config-file`, read once at start (`cmd/gateway` `readSites`, `sites.Parse`).
  The CRD watch replaces it and brings changes at run time: peers added and removed with `IpcSet`, listeners and probe entries added and removed, slices of removed sites deleted.
  `sites.Config`, `hold.New`, `probe.New` and `proxy.New` take a fixed configuration today.

## Open points from plan 2's results

These are not review findings, but plan 3 or the project owner decides them.

- **What the initiation gate does not close** (C4, Task 7): a rekey that falls into the 12 s after a remote moved away still leaves, and so does a handshake right after a process pause.
  The project owner decided that this stays a documented known rest.
  The stickiness scenarios of the plan 4 e2e layer measure how often it matters, and it is revisited then.
  See the [results](../milestones/2026-12-m2-data-plane.md#what-the-initiation-gate-does-not-close).
- **Round-robin skew** (`proxy.Proxy.pick`): with an unusable middle peer the next peer gets two turns.
  Parked in Task 9, because sites have one to three peers; revisit if the per-site metrics show skew.
- **IPv6 tunnel addresses:** `internal/netstack` `accepted` drops IPv6 packets with extension headers and unknown IP versions silently, because it reads only the fixed IPv6 header.
  Tunnel addresses are IPv4 in plan 2; an IPv6 site with extension headers would lose TCP.
  The ICMPv6 rule of the netstack (echo requests, and errors about the sender's own connections) is tested only in `internal/netstack`, not through a device.
- **`dialin_peer_transfer_bytes_total{direction="tx"}`** includes the 148 bytes of every initiation the gate blocked, because the bind reports them as sent.
  The metric's help text says so.
- **Commit trailers:** the commits of Tasks 2, 5 and 8 and their fix commits lack `Claude Opus 5.5` in their `Assisted-by:` trailer.
  Fix it when the history is squashed or rewritten for the public push.

## Deferred review findings of plan 2

Each item names its source (a task's review, or the final review), the file and the symbol.
None changes what the gateway does for a caller or a remote unless it says so.

### Takeover, gateway and binary

1. **`deviceHealthy` takes the write lock** (Task 2).
   `internal/gateway/status.go`, `Gateway.deviceHealthy`: `devMu.Lock` where the other readers of the `sync.RWMutex` use `RLock`.
2. **File sizes and test-bed duplication** (Task 13).
   `internal/gateway/gateway.go` (620 lines), `gateway_test.go` (775), `helpers_test.go` (597); near-duplicate test-bed option builders; `newAcmeBed` and `serveAcme` live in `serve_test.go` but `gateway_test.go` uses them.
   A structural follow-up.
3. **Test leftovers** (Task 13).
   `internal/gateway/gateway_test.go`: the failure message "a recovery sets ProbeOK at once" is stale, since ProbeOK follows the prober's ticks and comes within 2 s.
   The Info log "ignoring a peer of the address state" with reason `not configured` (`Gateway.listPeers`) is not asserted.
   `helpers_test.go`, `freePort`: a free-port race.
4. **Shared device read in the takeover's recovery probes** (Task 13, after fix commit 1ac1adc).
   `internal/gateway/loops.go`, `recoveryProbe` and `handshakeCache`; `Gateway.settleResults`.
   A handshake in the last 500 ms of a peer's window (refused dial) or the last 50 ms (deadline) can be missed; the peer then ends unrecovered, and `hold.Tracker.ResetIfNotHeld`, decided from a poll up to 1 s old, may reset a fresh session.
   The remote re-initiates about 15 s later.
   Proposed fix: `recoveryProbe` returns nil on `errors.Is(dialErr, netstack.ErrRefused)`, since a reset through the tunnel proves a session; first check that `ErrRefused` can never arise locally.
5. **Commit split in Task 14** (plan conflict).
   `loop`/`startLoop`, the `(writer, loop)` result of `Gateway.startServing`, `serveAcmeWith` and the runner helpers are behaviour-neutral and could have preceded `3b4e2f8` as a refactor commit.
   The final review agreed to leave the commit whole; split it in the rewrite for the public push.
6. **Placement of `loop` and `startLoop`** (Task 14).
   They live in `internal/gateway/drain.go` but belong in `loops.go`.
7. **A second signal is ignored during the drain** (final review).
   `cmd/gateway/main.go`, `main`: `signal.NotifyContext` keeps catching SIGTERM and SIGINT after the first, so a second signal cannot cut the drain short.
   Fix: call `stop()` once the first signal arrived.

### Hold tracker and initiation gate

8. **`TestMayInitiate` does not separate two causes** (Task 7).
   `internal/hold/gate_test.go`, `TestMayInitiate`: "transport data ends the expectation" and "an endpoint change ends it" are not told apart.
9. **No `make test` test sends a real initiation through the gate** (Task 7).
   Only the slow tests do (`internal/hold/gate_slow_test.go`), and nothing runs `make test-slow` in CI yet.
10. **Endpoint parsing duplicated** (Task 7).
    `internal/hold/gate.go`, `parseEndpoint` and `unmap`, against `internal/wgdev/watch.go`, `normalizeEndpoint`.

### Prober

11. **Dial error dropped** (Task 8).
    `internal/probe/prober.go`, `Prober.dial`: every error other than `netstack.ErrRefused` becomes reason `timeout`, and the error itself reaches no log (no `error` key).
    An ICMP host-unreachable (C6) is counted as `timeout`.
12. **Missing prober tests** (Task 8).
    `internal/probe/prober_test.go`: no tests for the transition logs, concurrent probes, `Result.Duration`, failure counts kept after a release, and a context cancel; a 300 ms real-time bound under `-race`.
13. **One slow probe delays all others** (final review).
    `internal/probe/prober.go`, `Prober.Tick`: it waits for every probe it started, so a port that times out holds the whole tick for the probe timeout (2 s), and no other entry is probed meanwhile.
    Fix: do not wait for the probes in `Tick`; keep a running flag per entry.
14. **Probe scans and bursts** (final review).
    `internal/probe/prober.go`, `Prober.Reachable` and `Prober.SiteReady` scan all entries per call, and `Gateway.desiredSlices` (`internal/gateway/serve.go`) calls them per site every second: at the target 500 sites times 4,500 entries.
    All entries probed in one tick share `startedAt` and fire in one burst per interval.
    Fix: an index by site, and a start offset per entry.

### Proxy

15. **Missing proxy tests** (Task 9). *First for plan 3.*
    `internal/proxy/proxy_test.go`: `MaxConnections` across sites, the shared round-robin across ports, `Snapshot` order over several ports, the Debug log levels, `Shutdown` cancelling a dialing connection, `Abort` during a retry, and a half close through gonet.
16. **Free-port race** (Task 9).
    `internal/proxy/proxy_test.go`, `TestStartOpensAllOrNothing`.

### Member Leases and EndpointSlices

17. **A node can appear twice in `Dead()`** (Task 10).
    `internal/member/member.go`, `Membership.read`: two Leases with the same node annotation each add the node.
18. **Missing member tests** (Task 10). *First for plan 3.*
    `internal/member/member_test.go`: a holder change with the same `renewTime`, a Lease that is gone, the own node never dead, the fields of a created Lease, a `LeaseName` cut that ends in `.` or `-`, the Warn logged once, and `Dead()` concurrent with `Step`; the fragile `ReactionChain[1:]`; `now` is taken before the API calls.
19. **Missing slice-writer tests** (Task 11). *First for plan 3.*
    `internal/epslices/slices_test.go`: the `Conflict` and `AlreadyExists` paths of `Writer.write`, joined partial failures of `Writer.Sync`, the remembered `resourceVersion` on update, the exact verbs of the update step, and calls after `Writer.Resync`.
20. **Writer polish** (Task 11).
    `internal/epslices/slices.go`: the client accessor is spelled three times (`Writer.slices`, `listNode`, `DeleteNode`); `Writer.remove` and `DeleteNode` log "deleted endpoint slice" also when the API answered NotFound; an unmanaged slice with the desired name gives `AlreadyExists` at every `Sync` (loud, acceptable).
21. **One API call per slice, in sequence, behind 50 requests per second** (Task 13 and the final review). *First for plan 3.*
    `internal/epslices/slices.go`, `DeleteNode` and `Writer.Sync`; `internal/gateway/drain.go`, `deleteSlicesTimeout` and `Gateway.deleteSlices`; `internal/gateway/serve.go`, `Gateway.memberLoop` and `Gateway.deleteDeadSlices`; `cmd/gateway/main.go`, `apiQPS` and `apiBurst`.
    A pod at the capacity target holds up to 500 slices, and its client allows a burst of 100 and then 50 requests per second.
    Not measured: the capacity check has no API server; the numbers follow from the limiter.
    - **Drain:** only about 250 deletes fit into `deleteSlicesTimeout` (3 s).
      The rest fail in the rate limiter, with one Warn each, and stay ready for a pod whose site ports close 5 s after the signal, until its member Lease expires 15 s to 40 s later.
      Above about 250 held sites per pod, a rollout therefore sends calls to a closed port (against Goal 6).
    - **Dead member:** 500 deletes take about 8 s after the 10 s to 12 s until the member is judged dead, so 18 s to 20 s in all, against Goal 5's 15 s and the spec's "about 12 s".
      Every surviving pod deletes the same list in the same order.
    - **Member loop:** the deletes run on the goroutine that renews the pod's own Lease, which leaves about 2 s of the 10 s duration.
    - **Start:** writing 500 slices after a restart takes about 8 s.

    Fix: a node label on the slices (hashed when the node name has more than 63 characters) and one `DeleteCollection` per node (RBAC verb `deletecollection`); the dead-member deletes off the member loop; the slices written in parallel or with a higher client limit.
22. **A dead-member delete can remove a restarted pod's fresh slices** (Task 13 and the final review). *First for plan 3.*
    `internal/gateway/serve.go`, `Gateway.deleteDeadSlices` and `Gateway.sliceLoop`; `internal/epslices/slices.go`, `DeleteNode`.
    Slice names are stable (`<serviceName>.<node>`), and the delete goes by name without a precondition.
    A new pod on the dead member's node that writes its slices while another pod's delete run is in progress, or within the up to 2 s by which the other pods' Lease reads differ, loses them.
    It still holds its peers and reports them ready in its own metrics, but the Service sends it no caller until its writer reads its slices again at the 5 min resync (`sliceResyncInterval`): the pod runs but does not serve, and no metric shows it.
    Not seen in the e2e node-outage runs.
    Fix: the owner verifies its own slices often (a list every 10 s to 15 s, or plan 3's informer); the `DeleteCollection` of item 21 shrinks the window.

### Metrics

23. **Metric test and guards** (Task 12).
    `internal/metrics/collector_test.go`, `TestNames`: assert the full list of fifteen names, not the count and two names.
    `internal/metrics/collector.go`, `collector.collectPeers`: clamp the handshake age at 0.
    The nil-source guards in `collector.Collect` are untested.
24. **Metric cardinality at the capacity target** (results of plan 2; the project owner cannot size the Prometheus budget yet and thinks it may become a problem). *Early for plan 3.*
    `internal/metrics/collector.go`, `allMetrics` and the `collect*` methods.
    Task: estimate the series per pod at the target (500 sites, 1,500 peers, 1,500 ports), measure them with a scrape of the capacity harness, and design a reduction, for example per-peer series that are optional or that exist only for peers with a problem.
    Estimate from the label sets, at 3 peers and 3 ports per site (4,500 probe entries):
    - per peer (`site`, `peer`): 5 series (`peer_connected`, `handshake_age_seconds`, two `transfer_bytes_total` directions, `endpoint_changes_total`), and one more for each release reason seen (`idle`, `removed`, `shutdown`), so 5 to 8;
    - per probe entry (`site`, `port`, `peer`): 2 series (`probe_success`, `probe_duration_seconds`), and one more for each failure reason seen (`timeout`, `refused`, `no-session`), so 2 to 5;
    - per port (`site`, `port`): 4 series (`port_reachable`, `proxy_active_connections`, two `proxy_bytes_total` directions), and one more for each connection result seen (`ok`, `dial-error`, `no-peer`, `limit`), so 5 to 8 in practice and at most 8;
    - per site: none of its own; the pod has 3 more series.
    At the target this is about 7,500 (peers) + 9,000 (probe entries) + 7,500 (ports) = 24,000 series per pod when few reasons occur, and up to about 12,000 + 22,500 + 12,000 = 46,500 when every reason occurs.
    The probe entries are the largest part: the per-peer-per-port series grow with sites times peers times ports, the others only with sites.
    The const labels `gateway` and `node` add no series, and one pod runs per node.

### Netstack and device

25. **gVisor's martian line in the wgdev tests** (Task 4).
    `internal/wgdev` tests print gVisor's "Martian packet dropped" line in glog format, because no test binary calls `netstack.SetLogger`.
    Fix: a `TestMain` in the wgdev tests that calls it.
26. **No test for a bind reopen** (Task 2).
    `internal/wgdev/bind.go`, `wrappedBind.Open` and `wrappedBind.Close`: nothing tests `Open` after `Close` and the per-`Open` closed flag.
27. **forbidigo scope** (Task 4).
    `.golangci.yml`: the rule that keeps test helpers out of production code also covers foreign `_test.go` files.
28. **gVisor's reassembly memory is shared by all peers** (re-review).
    `internal/netstack` (the stack's fragment reassembly limits: 4 MiB, 30 s).
    One peer can fill it with fragments and evict other peers' partial reassemblies.
    This was so before the branch, and it works with TCP fragments too.
    ICMP fragments are dropped now, so this leaves TCP fragments.
    Decide whether to accept it, to limit fragments per peer, or to drop fragments altogether.

### Site configuration

29. **`sites.Parse` polish** (Task 5; moot if plan 3 removes `--config-file`).
    `internal/sites/sites.go`, `Parse`: the trailing-data branch is unreachable, because `json.Unmarshal` rejects trailing data first (reorder or drop it); the field schema duplicates the wire structs' tags (`checkFieldNames`; add a pointer comment); `Port(p)` relies on identical struct layouts (build-safe); check the licence block next to the package comment against the other files.
30. **`sites` tests** (Task 5; moot if plan 3 removes `--config-file`).
    `internal/sites/sites_test.go`: a stale test comment; `siteJSON` and `siteBody` are near-duplicates; no test for an unknown field at the top level or in a peer, nor for an empty site name.
31. **Gateway ports below 1024** (final review).
    `internal/sites/sites.go`, `Config.Validate` accepts them, although the pod runs non-root.
    The webhook of plan 3 should reject them.

### Lease flags

32. **A renew interval of 0 s or less passes the check** (re-review).
    `cmd/gateway/config.go`, `checkLeaseFlags`: `--lease-renew-interval` of 0 s or less is accepted, and `orDefault` then makes it 2 s, which is above a third of a Lease duration of 1 s to 5 s.
    Fix: also reject `renewInterval <= 0`.
33. **The webhook must validate the Lease fields like the gateway** (re-review).
    Plan 3's CRD fields `memberLease.*` need the same validation in the webhook as the gateway's flags (`checkLeaseFlags`: whole seconds, at least 1 s, renew interval above 0 s and at most a third of the duration).
    Otherwise the controller can render flags that the gateway refuses at start.

### Logging

34. **The default logger differs between packages** (final review).
    A nil `Logger` means `slog.Default()` in `internal/probe`, `internal/proxy`, `internal/member` and `internal/epslices` (for example `epslices.DeleteNode`), but a discarding logger in `internal/hold` and `internal/gateway`.

### Test harness

35. **Capacity harness polish** (Task 15).
    `internal/wgtest/network.go`, `NewNetworkWithInbox`: a size of 0 or less makes the inboxes unbuffered, so every datagram overflows (guard or document).
    `internal/capacity/capacity_test.go`: `harnessInbox` of 64 Ki costs about 3 MB per socket, about 160 MB for 51 (comment, or 16 Ki); the hold step's `Eventually` timeout `holdLimit - time.Since(start)` can in theory reach 0 or less; the file has 555 lines.
36. **`make test-slow` also runs a fast test** (final review).
    `Makefile`, `test-slow`: the pattern `Silent|RekeyAfterTakeover` also matches `TestSilentPeerDoesNotBlockOthers` of `internal/takeover`.

### e2e

37. **e2e polish** (Task 16).
    `e2e/restart/calls.go`, `harness.startCalls`: the loop keeps running in the caller pod when a test fails before `stop`; add a `t.Cleanup`.
    `e2e/restart/dataplane_test.go`, `TestNodeOutageStopsCalls`: the 20 calls start right after the slice deletion is seen, with no wait for the data plane on worker-2 and a single `wget -T 2` each; if the test ever flakes, that lag is the first suspect.
    `e2e/restart/fixtures.go` has 662 lines and `dataplane_test.go` holds generic helpers; a `cluster.go` for the slice, pod and metrics helpers would help.

### Documents

38. **Long lines in the spec** (re-review).
    `docs/superpowers/specs/2026-12-09-cloud-dialin-design.md`: the line of "Holding a peer" (about 143 characters) is wrapped now, with no change of words.
    Other lines of more than 100 characters remain (for example lines 187, 223 and 791 to 808); wrap them if they are prose and not tables or code.
39. **The pod's UDP receive buffer, for the Sphinx documentation** (results of plan 2; the project owner decided that it must go into the user documentation). *For plan 4.*
    wireguard-go asks for a 7 MiB `SO_RCVBUF`, which the kernel caps at the node's `net.core.rmem_max` (kernel default 212,992 bytes), because the pod has no `CAP_NET_ADMIN` for `SO_RCVBUFFORCE`; a pod cannot raise its socket buffer above that value.
    The documentation names the node sysctl `net.core.rmem_max` and says why it matters: a small buffer drops UDP datagrams when a burst arrives faster than the pod reads, and WireGuard then sees packet loss.
    It also says that the capacity figure of the [results](../milestones/2026-12-m2-data-plane.md#capacity-check) does not cover bursts: it measures CPU throughput on a harness whose inboxes hold 64 Ki datagrams, not a real socket buffer.

## Closed without action

Findings of the per-task reviews that the final review closed without a change, each with its reason.

- **Tight margins in the takeover's settle tests** (Task 1), `TestCancelEndsSettle` and `TestUntilEndsSettle`: the task's brief set the 150 ms margins, and no run failed on them.
- **Readiness test limit** (Task 1), `TestReadyWhenTakeoverEndsEarly`: the brief set the 1.5 s limit, and no run failed on it.
- **No RED evidence for the binary's tests** (Task 13): evidence of a finished task's process; the tests exist and pass.
- **Timing margin in `TestLetGoStopsEverySend`** (Task 6): about 2 s over the release under `-race`, by the brief; nothing failed.
- **A peer let go during a probe still passes until the next tick** (Task 8), `Prober.probe`: bounded by that tick, within about 3 s (item 13), and the proxy is safe, because `selector.Usable` also asks `CanSend`, which a test now pins.
- **`CanSend` is checked before a dial that may retransmit its SYN** (Task 8): the initiation gate (C4) still requires transport data within 12 s, so no initiation leaves.
- **Logger built twice, redundant condition** (Task 8), `Prober.probe`, `Prober.setPassing` and `Prober.due`: cosmetic.
- **Loggers built at every connection end** (Task 9), `Proxy.release` and `connection.log`: a few allocations per connection, not per byte.
- **`SetLogger` is not synchronised** (Task 4), `internal/netstack/log.go`: documented as "not while gVisor logs"; the binary calls it once at start.
- **Two isolation tests pass without the change they guard** (Task 4), `TestNothingBehindTheGatewayIsReachable` and `TestSpoofedSourceIsDropped`: inherent, because WireGuard (W12) and gVisor drop those packets on their own.
- **A missing blank line before `TestParseKeyRejects`** (Task 2): cosmetic.
- **Task 12's RED run stopped at the `go.mod` update** (Task 12): evidence of a finished task's process.
- **`RawRemote` drain comment, `Network.Move` doc, packet builders that panic and a `Send` that blocks after close** (Task 3), `internal/wgtest`: test-harness wording and robustness that no test depends on.
- **A map printed with `%s%v` in a success log** (Task 16), `e2e/restart/dataplane_test.go`: cosmetic, in a test log.

## Deferred findings that a later task of plan 2 closed

Listed for completeness; nothing is left of them.

- Task 3, a full wgtest inbox drops without a counter: `Network.Overflows` and `NewNetworkWithInbox` (8b0be5c, Task 15).
- Task 4, `DialContext` no longer names the tunnel in its error: the proxy logs `site`, `port`, `peer`, `address` and `error` itself on a failed dial (a863ded, Task 9).
- Task 6, `dialEvery` duplicated: `wgtest.DialEvery` (6a378fd, Task 7).
- Task 6, the no-wait test pauses only `Peers()`: `TestQueriesDoNotWaitForTheDevice` also pauses `ResetPeer` (5ace895 and 6fa21da, Task 7).
- Task 6, `Snapshot`'s display fields not asserted by value: da1befe (Task 12).
- Task 7, a poll older than `ExpectTakeover` can clear the expectation: the gateway calls `ExpectTakeover` before the tracker's first poll (574f956, Task 13).
- Task 7, `ExpectTakeover` ignores an unknown peer: the gateway passes only configured peers and logs the others with reason `not configured` (574f956, Task 13); the method documents that it ignores an unknown peer.
- Task 9, the abort window between peer pick and registration, in admit and in retry: `Proxy.recheck` (a48d3dc, Task 13).
- Task 10, `Dead()` stays stale through a list outage: `Gateway.memberLoop` deletes slices only after a `Step` without error (574f956, Task 13).
- Task 11, `DeleteAll` changes the writer's state: the drain stops the slice loop before it (3b4e2f8, Task 14).
