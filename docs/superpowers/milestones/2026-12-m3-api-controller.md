# Milestone 3: API and controller results

Plan 3 ([2026-12-11-p3-api-controller.md](../plans/2026-12-11-p3-api-controller.md)) first closed the data-plane items of plan 2's results: slices that name their pod, deleted with one call; readiness gated on the first slice sync; a per-site connection limit; dropped IP fragments; switchable per-peer metrics; and a prober that does not wait for running probes.
Then it built the API (`DialinGateway`, `DialinSite`), validation in the CRD, a webhook and a shared package, and the controller: gateway, sites and ports, the callers' NetworkPolicy, the member observer and the status.
The gateway pod now takes its sites from the API and changes them at run time.
Its gate is this record: the e2e tests pass with kube-proxy and with Cilium's production datapath, milestone 1's restart tests pass with their bounds unchanged, and `make lint lint-e2e test`, `make test-slow` and `make test-capacity` pass.

Code: branch `feat/p3-api-controller`.
The kindnet run of all nine e2e tests ran on 12ae5a1 (Task 19).
Cilium's first run on 12ae5a1 failed in `TestNodeOutageStopsCalls` (see [The first Cilium run](#the-first-cilium-run)).
R55 changed that one test in 9b7b742; product code is unchanged since 12ae5a1.
On 9b7b742 ran: all nine e2e tests on Cilium, the four data-plane tests on kindnet, the unit and envtest gates and the capacity check.
R56 fixed the `test-slow` target in cc6d0c9, a Makefile change only; `make test-slow` ran on cc6d0c9.
The final review's fix wave, 0d385bc to cdb5ca0, changes product code; on cdb5ca0 ran all nine e2e tests on kindnet, the capacity check and the gates (see [The final review's fix wave](#the-final-reviews-fix-wave)).

The logs are in `.superpowers/sdd/2026-12-11-p3-api-controller/`, which stays local:

- `task-19-e2e-run2.log`: the kindnet run of all nine tests on 12ae5a1;
- `task-20-e2e-cilium.log` and `task-20-cilium-datapath.log`: the first Cilium run and the agents' status lines;
- `task-20-e2e-cilium-run2.log`: the Cilium run on 9b7b742;
- `task-20-e2e-kindnet-dataplane.log`: the kindnet data-plane run on 9b7b742;
- `task-20-step2.log`: lint, unit and envtest tests, the failing `test-slow` and the capacity check on 9b7b742;
- `task-20-slow-diagnostic.log` and `task-20-slow.log`: the slow tests with the assets on 9b7b742, and `make test-slow` on cc6d0c9;
- `final-fix-*.log` and `final-fix-report.md`: the fix wave's RED runs, gates, e2e run (`final-fix-e2e-kindnet.log`) and capacity check (`final-fix-capacity.log`).

The earlier kindnet numbers cited below come from `task-18-e2e-run1.log`, `task-18-e2e-run2.log`, `task-19-e2e-run1.log` and `task-19-focused-*.log`, and the controller's memory from Task 18's report.

## e2e tests in kind

Setup in both variants:

- kind with one control-plane node and four gateway nodes, worker-1 to worker-4; worker-1 and worker-2 in `zone-a`, worker-3 and worker-4 in `zone-b` (`topology.kubernetes.io/zone`).
- cert-manager v1.21.1 for the webhook's certificate (C35, R50); the controller from `config/e2e`, on the control-plane node, so that no paused gateway node freezes it (R53).
- One `DialinGateway` `main` in the namespace `dialin-restart`: `nodeSelector` on the four gateway nodes, tunnel `10.33.0.1`, key from `privateKeySecretRef`, `probe.interval: 3s` (R51), the callers' NetworkPolicy on; all other values are the defaults.
  The controller renders the DaemonSet `main-gateway`, the Role, the NodePort Service `main-wireguard` (31820/UDP, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`) and the NetworkPolicy `main-callers`.
- `DialinSite` `acme`: ports `http` (80 to 8080) and `alt` (81 to 8081), peers A (`10.33.0.5`) and B (`10.33.0.6`); the controller allocates gateway ports 20000 and 20001.
  `DialinSite` `other`: port `http`, peer C (`10.33.0.7`), gateway port 20002.
- Remote A is a NAT'd container on the `kind` network that dials worker-1, remote B dials worker-3, remote C dials worker-4.
  They run kernel WireGuard with a keepalive of 15 s and HTTP servers that answer `remote-a`, `remote-b` or `remote-c`.
- The caller is a pod on worker-2 that calls `http://acme/` with `wget -T 2`.
- The harness reads a pod's `/status` and `/metrics` from the pod's own node (C39), because the NetworkPolicy refuses the API server's pod proxy.
- Versions: kind v0.32.0, node image `kindest/node:v1.36.1`; Go 1.27.4; Cilium v1.20.2; the gateway image `sha256:c2e15028fa5b…` in the Cilium run on 9b7b742.

Command: `make e2e-cluster CNI=<variant> && make test-e2e CNI=<variant>; make e2e-cluster-delete CNI=<variant>`.
`make test-e2e` runs the three controller tests, the four data-plane tests and milestone 1's two restart tests in one `go test`; `make test-dataplane` runs the four data-plane tests.

What the tests check, with their bounds:

| Test | What it does | Bounds |
|---|---|---|
| `TestChangingOneSiteKeepsAnother` | while a held connection through acme echoes every 200 ms and a caller calls acme: adds a port to other, sets other's `maxConnections` to 50, removes other's peer and adds it back, deletes other and creates it again | no echo and no call to acme fails; no pod lets go of acme's peers; the pod that held remote C still holds it after the port add, and other answers within 10 s; other answers through its Service within 150 s after it is created again (R52) |
| `TestCallersOutsideAllowedFromAreRefused` | sets acme's `allowedFrom` to pods labelled `app=allowed`, then removes it | the caller gets no answer within 5 s, the labelled pod is answered; without `allowedFrom` the caller is answered and a pod in another namespace is refused |
| `TestSiteStatusShowsTheTunnels` | reads acme's status | `Accepted`, `Ready`, `ZoneRedundant`; 2 ready peers in 2 zones: A on worker-1 in zone-a, B on worker-3 in zone-b |
| `TestServiceReachesSite` | plan 2's test: 20 calls through the Service; one call to port 81; the metrics of worker-1's pod | both remotes answer; `:81` answers; `dialin_port_reachable` and `dialin_peer_connected` are 1 |
| `TestIsolation` | plan 2's test, from remote A's container | the ping to the gateway answers; the other four checks fail |
| `TestDrainKeepsCallsWorking` | plan 2's test: a call every 100 ms while worker-1's pod is deleted | the slice is gone within 2 s of the delete call; no call fails; some call reaches remote B |
| `TestNodeOutageStopsCalls` | `docker pause` on worker-1; after the slice deletion, 3 calls in a row to remote B (R55); 20 calls; `docker unpause` 25 s after the pause | the slice is gone within 15 s of the pause; the 3 calls in a row within 5 s of the deletion; all 20 calls reach remote B; within 30 s of the pause remote A `ServerDown`, acme `Degraded` (`PeerMissing`) and `ZoneRedundant=False`, worker-1's endpoint not ready, the gateway `Degraded` (`MemberDown`); after the unpause the slice back and ready, remote A `Connected`, and the pod still holds remote A without a release |
| `TestRestartRecovery` | milestone 1's test: three deletes of worker-1's pod, then `watchStable` for 240 s | the remote's first datagram at the new pod within 16 s, the tunnel back within 18 s, both from the takeover's start |
| `TestRestartWithoutTakeover` | milestone 1's control case: the controller scaled to 0 and `--takeover=false` patched into the DaemonSet (C36) | no handshake and no ProbeOK for 30 s after the container started; then the tunnel back on the remote's own timers within 240 s |

### kindnet (kube-proxy iptables)

Date: 2026-12-14, on 12ae5a1 (Task 19's second full run, after the fix of R54; log `task-19-e2e-run2.log`).
Result: pass, exit code 0, 1,013.5 s for all nine tests.

| Test | Result | Time | Numbers |
|---|---|---|---|
| `TestChangingOneSiteKeepsAnother` | pass | 45.6 s | remote C still held after the port add; other answered on http 0.1 s after the port add reached every pod; other answered 16.4 s after it was created again; 189 calls to acme and 99 echoes, 0 failed; released totals of A and B 0 and 0 |
| `TestCallersOutsideAllowedFromAreRefused` | pass | 46.4 s | as bounded; the outsider reaches the pod's `:9090` but not acme |
| `TestSiteStatusShowsTheTunnels` | pass | 38.8 s | as bounded |
| `TestServiceReachesSite` | pass | 35.4 s | 20 calls: 10 to remote A, 10 to remote B |
| `TestIsolation` | pass | 43.3 s | the four negatives fail; the call afterwards reached remote B |
| `TestDrainKeepsCallsWorking` | pass | 64.2 s | slice gone 0.12 s after the delete call; new pod ready 13.1 s after it; 274 calls, 0 failed |
| `TestNodeOutageStopsCalls` | pass | 60.9 s | slice gone 9.0 s after the pause; the 20 calls reached remote B by 10.5 s; the five outage statuses 10.8 s after the pause; unpaused at 25.1 s; slice back and ready 1.0 s after the unpause; remote A `Connected` 1.8 s after it; released total for A 0 |
| `TestRestartRecovery` | pass | 322.4 s | see [the restart table](#restart-recovery-against-milestone-1) |
| `TestRestartWithoutTakeover` | pass | 356.5 s | see below |

This run predates R55, so its outage test made the 20 calls right after the slice deletion; it passed.
The changed test ran on kindnet on 9b7b742 too, with the other data-plane tests (`make test-dataplane CNI=kindnet`):

Date: 2026-12-14, on 9b7b742.
Result: pass, exit code 0, 179.2 s for the four tests.

| Test | Result | Time | Numbers |
|---|---|---|---|
| `TestServiceReachesSite` | pass | 11.5 s | 20 calls: 9 to remote A, 11 to remote B; `:81` answered `remote-a`; both metrics 1 |
| `TestIsolation` | pass | 41.1 s | the four negatives fail; the call afterwards reached remote B |
| `TestDrainKeepsCallsWorking` | pass | 66.0 s | slice gone 0.11 s after the delete call; new pod ready 14.6 s after it; 289 calls, 0 failed |
| `TestNodeOutageStopsCalls` | pass | 60.6 s | slice gone 9.0 s after the pause; the caller's data plane settled 0.2 s after the deletion, 3 calls in a row to remote B with none missed before; the 20 calls reached remote B by 10.9 s; the five outage statuses 10.3 s after the pause; unpaused at 25.1 s; slice back and ready 1.0 s after the unpause; remote A `Connected` 1.3 s after it; released total for A 0 |

Earlier kindnet runs of plan 3 (Task 18's two runs, Task 19's first run and its focused runs) passed as well; their outage slice deletions took 11.0 s to 11.5 s.

### The first Cilium run

Date: 2026-12-14, on 12ae5a1.
The install script's datapath check passed on every gateway node.
Result: fail, exit code 1 after 995.5 s; eight of nine tests passed.

`TestNodeOutageStopsCalls` failed: worker-1's slice was gone 10.0 s after the pause, inside its 15 s bound, and calls 1 and 2 reached remote B, but call 3 of 20 timed out:

```text
dataplane_test.go:232: outage: slice acme.cloud-dialin-cilium-worker deleted 10.0s after the pause
dataplane_test.go:236: call 3 of 20 during the outage: body "", error call http://acme/: kubectl -n dialin-restart exec caller -- wget -q -T 2 -O - http://acme/: exit status 1: wget: download timed out
```

The diagnostics at the failure showed the API side as the test wants it:

- acme's EndpointSlices held only worker-3's slice, ready;
- the controller had set remote A `ServerDown`, acme `Degraded` (`PeerMissing`) and `ZoneRedundant=False`, worker-1's endpoint not ready and the gateway `Degraded` (`MemberDown`), in the same second as its log line "deleted the slices of a dead member";
- remotes B and C had handshakes 18 s and 17 s old; remote B dials worker-3, whose pod served the only slice left;
- CoreDNS ran on worker-2, the caller's node, so the timeout was not a lookup on the paused node.

The cause is the one that plan 2's carry-over item 37 named as the first suspect: the test began its calls the moment the API showed the slice gone, before Cilium's socket-LB map on worker-2 had dropped worker-1's pod.
A paused kind node's kernel still completes TCP handshakes for its pods, so a call to the stale backend connects and then times out instead of being refused.
No bound of milestone 1 or of the product failed.
The other eight tests' numbers were in the range of the run below: restarts 9.1 s and 9.2 s, 7.8 s and 7.9 s, 6.7 s and 6.9 s (first datagram and recovery), other answered 17.1 s after it was created again, the drain lost none of 293 calls.

**R55** changed the test, and only it, in 9b7b742: after the slice deletion it waits until 3 calls in a row reach remote B, at most 5 s after the deletion, logs that settle time, and then makes the 20 calls as before.
The product bound (the slice gone within 15 s of the pause) and every status check are unchanged.
No bound covered the CNI's propagation before; the settle time is now measured per CNI, and a settle wait over 5 s fails the test.
On a failure the diagnostics print the caller node's backends for acme: `cilium-dbg service list` from the Cilium agent on worker-2, or the `iptables-save -t nat` rules for acme on kindnet.
That resolves carry-over item 37.

### Cilium on the production datapath

This is the Cilium result that counts: the install script's datapath check passed on every gateway node before the tests (see [The checked Cilium datapath](#the-checked-cilium-datapath)).

Date: 2026-12-14, on 9b7b742.
Cilium v1.20.2 with the Helm values of `e2e/setup/install-cilium.sh`: kube-proxy replacement, native routing with BPF host routing, BPF masquerading, TCX attach mode, NodePort SNAT mode, full socket LB, and Cilium's WireGuard encryption with node encryption; no kube-proxy DaemonSet.
Worker-1 is `cloud-dialin-cilium-worker` (10.200.1.6); remote A (10.200.1.7) dials it, remote B (10.200.1.8) dials worker-3 at 10.200.1.4, remote C (10.200.1.9) dials worker-4 at 10.200.1.3.
Result: pass, exit code 0, 1,008.5 s for all nine tests.

| Test | Result | Time | Numbers |
|---|---|---|---|
| `TestChangingOneSiteKeepsAnother` | pass | 45.5 s | remote C still held after the port add; other answered on http 0.1 s after the port add reached every pod; other answered 17.1 s after it was created again; 193 calls to acme and 102 echoes, 0 failed; released totals of A and B 0 and 0 |
| `TestCallersOutsideAllowedFromAreRefused` | pass | 48.4 s | as bounded; the outsider reaches the pod's `:9090` but not acme |
| `TestSiteStatusShowsTheTunnels` | pass | 34.7 s | as bounded |
| `TestServiceReachesSite` | pass | 38.6 s | 20 calls: 10 to remote A, 10 to remote B; `:81` answered `remote-a`; both metrics 1 |
| `TestIsolation` | pass | 42.3 s | the four negatives fail; the call afterwards reached remote B |
| `TestDrainKeepsCallsWorking` | pass | 63.7 s | slice gone 0.12 s after the delete call; new pod ready 12.6 s after it; 265 calls, 0 failed |
| `TestNodeOutageStopsCalls` | pass | 61.2 s | slice gone 9.8 s after the pause; the caller's data plane settled 0.2 s after the deletion, 3 calls in a row to remote B with none missed before; the 20 calls reached remote B by 11.9 s; the five outage statuses 9.8 s after the pause; unpaused at 25.1 s; slice back and ready 1.0 s after the unpause; remote A `Connected` 0.8 s after it; released total for A 0 |
| `TestRestartRecovery` | pass | 324.1 s | see [the restart table](#restart-recovery-against-milestone-1) |
| `TestRestartWithoutTakeover` | pass | 349.9 s | see below |

In this run the first settle call already reached remote B: the lag that failed the first run did not show, or lasted less than one call.

### Comparison

| Test | Bound | kindnet | Cilium |
|---|---|---|---|
| `TestChangingOneSiteKeepsAnother`: failed calls to acme and echoes | 0 | 0 of 189 and 0 of 99 | 0 of 193 and 0 of 102 |
| `TestChangingOneSiteKeepsAnother`: other answers after the port add | 10 s | 0.1 s | 0.1 s |
| `TestChangingOneSiteKeepsAnother`: other answers after it is created again | 150 s | 16.4 s | 17.1 s |
| `TestServiceReachesSite` | both remotes answer | 10 / 10 of 20 | 10 / 10 of 20 |
| `TestIsolation` | four negatives fail | pass | pass |
| `TestDrainKeepsCallsWorking`: slice gone after the delete | 2 s | 0.12 s | 0.12 s |
| `TestDrainKeepsCallsWorking`: failed calls | 0 | 0 of 274 | 0 of 265 |
| `TestNodeOutageStopsCalls`: slice gone after the pause | 15 s | 9.0 s; 9.0 s on 9b7b742 | 9.8 s (10.0 s in the first run) |
| `TestNodeOutageStopsCalls`: the caller's data plane settled after the deletion | 5 s | 0.2 s (9b7b742) | 0.2 s |
| `TestNodeOutageStopsCalls`: outage status after the pause | 30 s | 10.8 s; 10.3 s on 9b7b742 | 9.8 s |
| `TestNodeOutageStopsCalls`: slice back and ready after the unpause | 60 s | 1.0 s | 1.0 s |
| `TestRestartRecovery`: first datagram after the takeover's start | 16 s | 7.5 s to 8.2 s | 6.5 s to 8.9 s |
| `TestRestartRecovery`: tunnel back after the takeover's start | 18 s | 7.6 s to 8.3 s | 6.6 s to 9.0 s |
| `TestRestartWithoutTakeover`: no recovery in the window | 30 s | held | held |

The kindnet column is the run on 12ae5a1, with the outage test also from the data-plane run on 9b7b742.

## Restart recovery against milestone 1

The restart tests are milestone 1's, with their bounds unchanged (first datagram within 16 s, tunnel back within 18 s, the control window of 30 s).
What changed around them since plan 2: the pod takes its sites from the API, waits for its node's address in the gateway's status, and is ready only after the takeover and its first slice sync; a third remote and a second site run beside them.
"Source" and "recovered" are the new pod's own numbers from the takeover's start; "after delete" is the test's, from the delete call to the status read that saw the takeover done; "old pod gone" is from the delete call until the pod object was gone.

| Run | Restart | Handshake age at delete | Source | Recovered | After delete | Old pod gone |
|---|---|---|---|---|---|---|
| Milestone 1, kindnet (f7fb872) | 1 | – | 8.7 s | 8.8 s | 10.3 s | 0.8 s |
| | 2 | – | 9.2 s | 9.3 s | 11.0 s | 1.0 s |
| | 3 | – | 8.4 s | 8.5 s | 10.0 s | 1.0 s |
| Plan 2, kindnet (3bab602) | 1 | 4.3 s | 7.7 s | 7.8 s | 14.0 s | 6.0 s |
| | 2 | 3.2 s | 8.2 s | 8.3 s | 14.3 s | 5.8 s |
| | 3 | 0.2 s | 8.3 s | 8.4 s | 15.0 s | 6.0 s |
| Plan 3, kindnet (12ae5a1) | 1 | 3.8 s | 8.2 s | 8.3 s | 15.1 s | 5.5 s |
| | 2 | 3.4 s | 7.7 s | 7.8 s | 14.6 s | 6.5 s |
| | 3 | 0.7 s | 7.5 s | 7.6 s | 14.3 s | 5.8 s |
| Milestone 1, Cilium production datapath (f984d5c) | 1 | 5.1 s | 8.5 s | 8.6 s | 10.3 s | 0.8 s |
| | 2 | 5.9 s | 8.6 s | 8.7 s | 10.0 s | 1.0 s |
| | 3 | 0.4 s | 8.8 s | 8.9 s | 10.0 s | 1.0 s |
| Plan 2, Cilium production datapath (3bab602) | 1 | 2.3 s | 7.9 s | 8.0 s | 14.3 s | 5.8 s |
| | 2 | 4.4 s | 8.1 s | 8.2 s | 15.0 s | 6.0 s |
| | 3 | 0.9 s | 9.0 s | 9.1 s | 15.0 s | 6.0 s |
| Plan 3, Cilium production datapath, first run (12ae5a1) | 1 | 3.9 s | 9.1 s | 9.2 s | 15.3 s | 5.8 s |
| | 2 | 3.5 s | 7.8 s | 7.9 s | 14.3 s | 6.3 s |
| | 3 | 0.5 s | 6.7 s | 6.9 s | 13.1 s | 6.0 s |
| Plan 3, Cilium production datapath (9b7b742) | 1 | 4.0 s | 8.7 s | 8.8 s | 15.3 s | 5.8 s |
| | 2 | 2.3 s | 8.9 s | 9.0 s | 15.6 s | 5.5 s |
| | 3 | 0.5 s | 6.5 s | 6.6 s | 13.6 s | 6.0 s |

| Run | `watchStable` (240 s) | Control: back after rollout | Control: window | Control: back after delete |
|---|---|---|---|---|
| Plan 2, kindnet | ProbeOK held; 1 rekey, 121.2 s after the takeover's handshake | 114 s | no handshake, no ProbeOK (30 reads) | 116 s |
| Plan 3, kindnet (12ae5a1) | ProbeOK held; 1 rekey, 121.7 s after the takeover's handshake | 101 s | no handshake, no ProbeOK (31 reads; listed 1, recovered 0) | 117 s |
| Plan 2, Cilium production datapath | ProbeOK held; 1 rekey, 121.0 s after the takeover's handshake | 117 s | no handshake, no ProbeOK (31 reads) | 115 s |
| Plan 3, Cilium, first run (12ae5a1) | ProbeOK held; 1 rekey, 123.8 s after the takeover's handshake | 117 s | no handshake, no ProbeOK (30 reads; listed 1, recovered 0) | 118 s |
| Plan 3, Cilium production datapath (9b7b742) | ProbeOK held; 1 rekey, 120.2 s after the takeover's handshake | 115 s | no handshake, no ProbeOK (31 reads; listed 1, recovered 0) | 117 s |

The control case's times are seconds after the new container started; milestone 1's rows are in [milestone 2's record](2026-12-m2-data-plane.md#restart-recovery-against-milestone-1).

What the comparison shows:

- Source and recovered stay in milestone 1's and plan 2's range: 6.5 s to 9.2 s after the takeover's start, and the tunnel back about 0.1 s after the first datagram, without a crossing.
- "Old pod gone" and "after delete" stay at plan 2's values: the drain's 5 s keep the old pod for about 6 s.
- `watchStable` held ProbeOK for 240 s through the gateway's own rekey.
- The control case still shows no recovery without the takeover in its 30 s window.

## The checked Cilium datapath

`make e2e-cluster CNI=cilium` installs Cilium v1.20.2 with `e2e/setup/install-cilium.sh` and checks `cilium-dbg status --verbose` on every gateway node.
It reported, in both Cilium runs:

```text
install-cilium.sh: datapath verified on cloud-dialin-cilium-worker cloud-dialin-cilium-worker2 cloud-dialin-cilium-worker3 cloud-dialin-cilium-worker4: kube-proxy replacement, native routing, BPF host routing, BPF masquerading, TCX, WireGuard with node encryption, NodePort SNAT, full socket LB
```

The status lines, read once more from the agents in the first run, matched plan 2's: on every gateway node KubeProxyReplacement True, routing native with BPF host routing, TCX, BPF masquerading, socket LB coverage full, NodePort SNAT, WireGuard with `NodeEncryption: Enabled`; on the control-plane node `NodeEncryption: OptedOut`, Cilium's default.
`cilium-config` had `enable-wireguard` true, `encrypt-node` true and a keepalive of 0 s; there was no kube-proxy DaemonSet.
R55's dump of the caller node's backends runs only when the settle wait or a call fails, so no run printed it: the filter that cuts acme's entries out of `cilium-dbg service list` (`serviceEntries`) and the `iptables-save` filter on kindnet are untested against real output (carry-over item 48).

## Live site changes and re-added peers

`TestChangingOneSiteKeepsAnother` changes the site other at run time while acme serves (C26).
In every run, no call to acme and no echo over the held connection failed, and no pod let go of acme's peers.
After the port add, the pod that held remote C still held it with the same handshake or a later one, and other answered on its first port 0.1 s after the add reached every pod; before R54's fix the port add had dropped remote C's session (Task 19's red run).

A re-added peer is the exception the test's bound allows for (R52).
Deleting other and creating it again removes peer C from every device and adds it back without a session.
wireguard-go's keepalives do not arm the remote's new-handshake timer, so a stock remote starts a new handshake only at its rekey, about 120 s to 135 s after its last one, unless it had unanswered data, which arms its 15 s timer:

| Run | Other answered after it was created again |
|---|---|
| Task 19, kindnet, run 1 (51e1b2a, before R54's fix) | 117.4 s |
| Task 19, kindnet, focused run (before R54's fix) | 115.5 s |
| Task 19, kindnet, run 2 (12ae5a1) | 16.4 s |
| Task 20, Cilium, run 1 (12ae5a1) | 17.1 s |
| Task 20, Cilium, run 2 (9b7b742) | 17.1 s |

The short times most likely come from a call to other just before the delete, whose unanswered segment arms remote C's 15 s timer; that is not verified.
The worst case stays the rekey; see [Open points](#open-points-for-the-project-owner).

## The controller in the e2e

- **Memory:** the manager container used 20.5 MB (`crictl stats`, Task 18) against its limit of 128Mi, and never restarted in any run.
- **Outage status:** the controller wrote all five outage statuses 10.3 s to 11.5 s after the pause on kindnet (11.0 s in Task 19's first run) and 9.8 s on Cilium, close to the slice deletion and inside the test's 30 s.
- **Node-outage slice deletion:** 9.0 s to 11.5 s after the pause on kindnet in plan 3 (11.0 s to 11.3 s in Task 18's runs), 9.8 s and 10.0 s on Cilium, against 8.3 s to 8.5 s on kindnet and 10.5 s on Cilium in plan 2.
  The bound is 15 s.
  The time is the Lease duration of 10 s, counted from the observer's last seen `renewTime` change, plus the observers' read intervals; the extra second or two against plan 2 was not traced further.

## Slow tests

`make test-slow` runs the unit tests that wait for WireGuard's own timers (C16), with the envtest assets since R56: `go test -tags slow ./internal/... -run '^(TestSilentRemote|TestRekeyAfterTakeover)' -count=1 -timeout 10m`.

Date: 2026-12-14.
On 9b7b742, `make test-slow` exited 2: the slow tests in `internal/hold` passed (150.1 s), but `internal/controller`, `internal/source` and `internal/webhook` failed in their `TestMain`, which starts envtest even when no test of the package matches, and the target did not set `KUBEBUILDER_ASSETS`.
R56 gave the target the envtest assets (cc6d0c9).
On cc6d0c9, `make test-slow` passed: exit code 0, every package ok, `internal/hold` in 150.2 s.
The test times below come from the same command with the assets and `-v`, run on 9b7b742 as a diagnostic before the fix; the tests are the same in both commits.

| Test | What it shows | Plan 2 (3bab602) | Plan 3 (9b7b742, with the assets) |
|---|---|---|---|
| `TestSilentRemoteGetsNoInitiation` | a remote that stops answering gets no handshake initiation from the gated device | pass, 42.0 s; 5 initiations blocked in 40 s | pass, 42.0 s; 5 initiations blocked in 40 s |
| `TestSilentRemoteGetsInitiationsWithoutGate` | the control: without the gate the device's own initiation does leave | pass, 16.2 s | pass, 16.1 s |
| `TestRekeyAfterTakeoverPassesTheGate` | after a restart takeover the gateway's rekey at 120 s passes the gate and the tunnel stays up | pass, 150.2 s; recovered 15.1 s after the start, first datagram after 15.0 s; handshake 15.0 s old at the end, 0 blocked | pass, 150.2 s; recovered 15.1 s after the start, first datagram after 14.9 s; handshake 15.0 s old at the end, 0 blocked |

## Capacity check

`make test-capacity` runs two tests: plan 2's `TestCapacity`, now with the series count of C24, and plan 3's `TestSliceCallsAtTheTarget`, which writes and deletes the slices of 500 sites against an envtest API server with the pod's client limits (C20, C21).
Machine: as in plan 2 (one laptop, Intel Core i7-11370H, 8 threads, 64 GB; Go 1.27.4).

Date: 2026-12-14, on 9b7b742, right after the kindnet run, with no kind cluster up.
Result: pass, exit code 0, 35.2 s for both tests.

| Step | Threshold | Plan 2 (3bab602) | Plan 3 (9b7b742) |
|---|---|---|---|
| open the device and add 1,500 peers | under 10 s | 176 ms | 185 ms |
| open 1,500 listeners | succeeds | 48 ms | 53 ms |
| all 50 remotes held and all their 150 entries passing | within 60 s | 2.0 s | 2.1 s |
| `tracker.Poll` over 1,500 peers, median of 20 | under 100 ms | 2.48 ms (2.23 to 4.12) | 2.08 ms (1.87 to 3.69) |
| one `prober.Tick` over the 150 held entries | under 2 s | 6.4 ms | 11.0 ms, all 150 passing |
| 1,000 echo connections at once, 20 per active site | all within 15 s | 1,000, slowest 113 ms | 1,000, slowest 112 ms |
| each sends and reads 64 KiB blocks for 10 s | no failure; at least 125,000,000 bytes (100 Mbit/s) | 0 failed; 735.5 Mbit/s | 0 failed; 922,814,436 bytes, 738.3 Mbit/s |
| bytes per connection in those 10 s | logged | 506,260 to 1,900,544 | 551,088 to 1,638,400 |
| datagrams lost to a full harness inbox | logged | 0 | 0 |
| `json.Marshal` of an address state with 1,500 peers and IPv6 endpoints | under 512 KiB | 262,529 bytes | 282,029 bytes |
| `Writer.Sync` for 500 sites, then once more (fake client) | the second makes no API call | 500 creates, then 0 calls | 500 creates in 7.3 ms, then 0 calls |
| series per scrape with peer detail, measured | logged | – | 12,351 (50 held peers, 1,500 peers with series, 150 probe entries, 1,500 ports) |
| series per unit | at most 8 per held peer, 5 per entry, 8 per port | – | at most 5, 2 and 4 |
| series with peer detail, extrapolated to 1,500 held peers and 4,500 entries | at most 46,500 | – | 22,501 |
| series without peer detail, measured | at most 12,100 | – | 6,001 |
| whole `TestCapacity` | | 12.7 s | 12.8 s |

`TestSliceCallsAtTheTarget`, against envtest's API server with the pod's client limits (a burst of 100 calls, then 50 per second):

| Step | Threshold | Plan 3 (9b7b742) |
|---|---|---|
| the first `Writer.Sync` of 500 sites | within 15 s | 8.04 s |
| `Writer.DeleteAll` of 500 slices (the drain) | within 3 s | 0.26 s |
| `epslices.DeletePod` of another pod's 500 slices (a dead member) | within 3 s | 0.30 s |
| whole test | | 22.3 s |

The address state grew by 19,500 bytes against plan 2, from the new `site`, `held` and `ports` fields (C27); it stays at about half the limit.
The series figures replace plan 2's estimate of 24,000 to 46,500 per pod (its decision 6): with peer detail a pod at the target exports about 22,500 series, without it about 6,000 (C24).
The slice figures replace plan 2's derived limits (its decision 3): the drain deletes 500 slices in 0.26 s instead of about 250 in 3 s, a dead member's 500 slices go in 0.30 s instead of 8 s, and the first sync of 500 sites still takes about 8 s, as the client limit predicts; readiness waits for it (C21).

## Rulings

Decisions made while plan 3 was built, with their reasons.
Rulings that changed a call or a bound come first; the others follow in one table.

### Rulings that changed a call

| Ruling | Task | Change | Reason |
|---|---|---|---|
| R12 | 2 | Plan 2's item 22 is narrowed, not closed: `DeleteCollection` deletes by name without a UID check, so a new pod's slice of the same name can be lost in a window of about 250 ms; it returns at the pod's next full read, at most 5 minutes later. | Closing it needs the pod in the slice name or the owner reading its slices often; the rest is rare and bounded. Accepted as a known rest. |
| R13 | 2 | A failed dead-member delete is retried at the next pass (about 2 s), besides the 60 s repeat. | Stale slices route callers to a dead pod. |
| R14 | 2 | The slice and Lease identity is the pod's name plus a random suffix per process start (C20). | A container restart keeps the pod name, so a delete by pod name could hit the restarted process's fresh slices. |
| R16 | 2 | The address-state saves start at the takeover's end, not at the slice-gated readiness (C21). | The rule "saves nothing before it was ready" was written when ready meant takeover done; its purpose is not to overwrite the predecessor's state before the takeover read it. |
| R17 | 4 | The capacity check extrapolates the series from per-unit counts to the target. | The harness holds 50 remotes, not 1,500, so the measured total understates the target. |
| R19, R20, R23 | 6, 7 | Apply's order: proxy, tracker without moved and new peers, prober, device removes, device adds, tracker, prober; a moved peer is released before the device removes it. | The tracker identifies a peer by key and address and cannot see a site move; the device needs the remove between two listings of one key. |
| R21, R22 | 6 | A gateway port that a removed or moved port frees is closed before its new owner opens it; open-first stays for ports the old configuration did not use. | C31 gives a freed port to the next one at once, so open-first would fail every such Apply. |
| R24 | 7 | Deviates from C26: a key that moves to another site with the same tunnel address keeps its device peer and session; only the old site's connections end. | Removing the device peer would drop a working session for nothing; only an address change needs it. |
| R25 | 7 | Apply wakes the prober, so new entries are probed at once. | An added port should pass before the next slice sync. |
| R26 | 7, 16 | After a failed proxy change, the served state follows what the proxy serves; the pod retries a failed Apply every 5 s. | No slice may list a closed port, and a failure must not wait for the next change. |
| R27 | 7 | Two review minors became Important. | A drain meeting an Apply could wait 2 s, past the 3 s slice bound; a change made every pod write a site's slice not ready for untouched ports. |
| R28 | 8 | The node-keyed state's name is cut and hashed over 253 characters. | ConfigMap names are limited. |
| R29 | 9 | A gateway name is a DNS-1035 label of at most 53 characters. | `<gateway>-wireguard` and the other derived names must stay valid. |
| R30 | 9 | Every duration is positive. | A zero or negative interval reaches the pod as a flag and makes `time.NewTicker` panic. |
| R32 | 11 | Secrets are not watched; a deleted generated `<gateway>-key` is regenerated with a new key. | A cached Secret informer needs cluster-wide Secret list and watch. The cost, a new key for every remote, is an open point. |
| R33, R34 | 12 | A site that loses its acceptance keeps its allocation and Service; a changed `spec.service.name` deletes the old Service only if this site owns it. | Callers keep their port across a transient rejection; a foreign Service is never deleted. |
| R35, R44 | 12, 16 | A site name is a DNS-1123 label of at most 63 characters, also when `spec.service.name` is set. | The name is a label value on the site's Service and slices; a dotted name was accepted by the controller and skipped by every pod. |
| R37 | 14 | The controller sweeps every 60 s the slices whose node label names no gateway node. | A pod that died before its Lease existed leaves slices no one else deletes. |
| R38 | 14 | `member.Observer.Observe(now, leases)` takes the time from its caller; per-gateway workers start and stop from a 1 s poll. | The caller reads the clock before the list, as plan 2's item 18 wanted. Deviates from the brief's signatures. |
| R39, R40 | 15 | Site and gateway conditions as the spec's Diagnosis; `MemberDown` whenever a gateway node's member is not alive, also when none is. | R39's "only while some member is alive" contradicted the plan's test and C33. |
| R41, R42 | 15 | Until the controller's first pass over a gateway's Leases, both reconcilers take each node's liveness from the gateway's stored status ("carried liveness"). | A controller start must not write status or Events from liveness it has not judged; the stored values give no write. |
| R45 | 16 | Deviates from C30's wording: the pod drains on an address change only with `--state-key=address`. | The address names the state store only then; with a LoadBalancer an address change would drain every pod at once for nothing. |
| R46 | 16 | A private key with surrounding whitespace is accepted. | `wg genkey` prints a newline and `kubectl --from-file` keeps it. |
| R47 | 16 | The pod skips Apply when the translation equals the last applied one. | Every status write would make every pod run a no-op Apply. |
| R51 | 18 | The e2e gateway probes every 3 s. | `watchStable` needs an interval under 5 s, and the webhook requires the 2 s timeout to stay below the interval. |
| R52 | 19 | "Other answers after it is created again" waits up to 150 s, not 30 s. | A re-added peer recovers at the remote's rekey; an open point decides whether that changes. |
| R53 | 19 | The e2e controller runs on the control-plane node. | The outage test pauses worker-1; in Task 18's first run the controller sat there. |
| R54 | 19 | `Translate` serves a site with its allocated ports and leaves out only the others; the site goes only when none is allocated. | A port added to a site left the whole site out until the controller allocated it, which dropped remote C's session. |
| R55 | 20 | `TestNodeOutageStopsCalls` waits for the caller's data plane (3 calls in a row within 5 s) before its 20 calls. | Cilium's LB map lags the API; no bound covered it, and the wait is measured. |
| R56 | 20 | `make test-slow` sets `KUBEBUILDER_ASSETS` and depends on `setup-envtest`, as `make test` does (cc6d0c9). | The target runs `./internal/...`, and plan 3's envtest packages start envtest in `TestMain` even when no test matches; without the assets they failed and the target exited 2. |

### Other rulings

| Ruling | Task | Decision |
|---|---|---|
| R1, R2 | 2, 5 | The tasks that change a behaviour update the earlier tests that pinned the old one. |
| R3 | 14 | The controller builds a clientset from the manager's config for `epslices.DeletePod`. |
| R4 | 2 | The slice capacity test starts its own envtest without CRDs. |
| R5 | 10 | The webhook moves to `internal/webhook`; testify replaces the scaffold's Ginkgo. |
| R6 | 11 | `MemberView` lives in `internal/controller/gateway.go`. |
| R7 | 11, 16 | The key Secret's data key is `privateKey`. |
| R8, R43 | 16 | The binary's start tests run against envtest, impersonating the gateway's ServiceAccount with the rendered Role, so an RBAC gap fails a unit test. |
| R9, R11 | 1 | A log-line flake and the half-close gap are fixed with test helpers. |
| R10 | 1 | Probe transitions log Info when a port passes and Warn when it stops. |
| R15 | 2 | One test-support package, `internal/k8stest`, for the `DeleteCollection` reactor. |
| R18 | 6 | A removal is pinned by the release callback and its log line, because the tracker forgets the peer. |
| R31 | 11 | A plan test's invalid input after R30 is a schema-valid one the webhook refuses. |
| R36 | 13 | The callers' policy lists accepted sites only and never adopts a foreign `<gateway>-callers`. |
| R48 | 16 | Two review minors are folded into a fix round. |
| R49 | 17 | `config/manager` names the gateway image `:dev`; the Helm chart of plan 4 sets the release value. |
| R50 | 18 | The cert-manager install script follows `install-cilium.sh`'s style. |

## Accepted limits

- **R12's rest:** a new pod's slice of the same name can be lost in a window of about 250 ms; it returns within 5 minutes, and no metric shows it.
- **A re-added peer** recovers only at the remote's rekey, up to about 135 s (R52).
- **A node that joins** while the controller has not completed its first pass counts as down until that pass (R42).
- **A LoadBalancer pod** keeps running across a load balancer address change (R45).
- **A deleted generated key** is regenerated with a new key (R32).
- **A peer that an Apply adds during a takeover** is not taken over, even when the loaded address state lists it; it comes back on the remote's own timers (Task 7 review). That needs a site created, or a peer added, within a restarted pod's takeover window, which is rare.
- **A listed peer that an Apply moves** stays in the saved address state until its takeover window ends (Task 7 review).
- **Limits of these results:** one host; kind with three remotes, each dialing one gateway node; two sites with one to two peers in the e2e; the slice calls measured against an envtest API server, not a loaded cluster.

## The plan's text and the code

The plan quotes, at line 1342, an old doc comment of `Translate`: "returns the sites of gw that are Accepted and have every port allocated".
The code follows R54: a site is served with its allocated ports, and left out only when none is allocated.
The plan stays as it is, because a plan is a record of what was planned; this record and the code's doc comment state the rule.

## Open points for the project owner

1. **Re-added peers.**
   A peer that a pod removes from its device and adds again (its site deleted and created again, or its tunnel address changed) recovers at the remote's rekey, about 120 s to 135 s, or after 16.4 s when the remote had unanswered data.
   Should a pod give peers it held within the session lifetime a takeover-style initiation?
   That cuts the time to seconds and widens the exceptions to "never start a handshake".
   `TestChangingOneSiteKeepsAnother`'s 150 s bound follows the decision.
2. **R12's narrowed item 22.**
   The window of about 250 ms in which a dead member's cleanup can delete a new pod's slice stays a known rest unless the pod goes into the slice name or the owner reads its slices often.
3. **Generated keys (R32).**
   The documentation will say to back up `<gateway>-key` or to use `privateKeySecretRef`; should the controller also refuse to regenerate a deleted key?
4. **Name limits.**
   Gateway names at most 53 characters (R29); site names DNS-1123 labels of at most 63 characters, DNS-1035 when `spec.service.name` is empty (R35, R44).
5. **The mutable tunnel address** ("decide before merge", Task 16): the pods check sites against `spec.tunnelAddress`, not against the tunnel they run with, so changing the field makes pods skip sites until they roll.
   Decided in the fix wave (0d385bc): `tunnelAddress` and `service.type` are immutable; changing either means deleting the gateway and creating it again.
6. **Deviations from the plan's calls:** R24 (a key moved to another site with the same address keeps its session), C29 and C30 as refined by R45 (settings as flags, the key read once, the endpoint from the gateway's status, and an address change drains only with `--state-key=address`), and R38 (the observer takes the time from its caller).

Each has an entry in the [carry-over](../plans/p3-carryover-for-plan-4.md).

## The final review's fix wave

The final whole-branch review flagged five findings and five minor ones; the fix wave fixed them, one commit each, every behavioural fix shown failing first (`final-fix-report.md`):

| Commit | Finding | What changed |
|---|---|---|
| 0d385bc | F1, item 3 | `tunnelAddress` and `service.type` are immutable (CEL transition rules on `spec`, an unset type counting as `NodePort`; the webhook refuses the same) |
| d724310 | F5, item 2 | `probe.interval` and `memberLease.renewInterval` at least 1 s in the CRD, `internal/validate` and the pod's Lease flag check |
| 71977f6 | F4 | the webhooks skip an update of an object being deleted, and their configurations carry a `matchCondition` for it |
| 3da2ba1 | F3, item 1 | one per-peer probe series per label set during an `Extend`, so `/metrics` no longer answers HTTP 500 |
| b409d8c | F2, item 41 | after the controller's start, a lapse or a duration change, a member the status carries as not ready counts as alive only once its Lease changed |
| 88bf688 | M1 | the pods take the Service name from `status.serviceName` |
| da22f32, edac3b0 | M2, M3 | the controller's ready check waits for its webhook server; production logs |
| 1be8964 | M4 | the doc of an endpoint's `ready` names the member Lease |
| 6b17bc7, cdb5ca0 | M5 | a change that repeats the configuration that just failed waits for the 5 s retry |

All nine e2e tests on kindnet, on cdb5ca0, on a fresh cluster (log `final-fix-e2e-kindnet.log`).
Date: 2026-12-17.
Result: pass, exit code 0, 1,009.2 s.

| Test | Result | Time | Numbers |
|---|---|---|---|
| `TestChangingOneSiteKeepsAnother` | pass | 43.9 s | remote C still held after the port add; other answered on http 0.1 s after the port add reached every pod; other answered 15.3 s after it was created again; 179 calls to acme and 94 echoes, 0 failed; released totals of A and B 0 and 0 |
| `TestCallersOutsideAllowedFromAreRefused` | pass | 42.5 s | as bounded |
| `TestSiteStatusShowsTheTunnels` | pass | 39.0 s | as bounded |
| `TestServiceReachesSite` | pass | 35.7 s | 20 calls: 11 to remote A, 9 to remote B; `:81` answered `remote-b`; both metrics 1 |
| `TestIsolation` | pass | 44.3 s | the four negatives fail; the call afterwards reached remote A |
| `TestDrainKeepsCallsWorking` | pass | 66.7 s | slice gone 0.11 s after the delete call; new pod ready 17.1 s after it; 302 calls, 0 failed |
| `TestNodeOutageStopsCalls` | pass | 62.3 s | slice gone 9.3 s after the pause; the caller's data plane settled 0.2 s after the deletion; the 20 calls reached remote B by 10.9 s; the five outage statuses 10.3 s after the pause; unpaused at 25.1 s; slice back and ready 1.0 s after the unpause; remote A `Connected` 1.3 s after it; released total for A 0 |
| `TestRestartRecovery` | pass | 326.2 s | restarts: handshake age 3.9 s, 2.6 s, 0.8 s; source 9.1 s, 7.6 s, 9.1 s; recovered 9.2 s, 7.7 s, 9.2 s; after delete 15.3 s, 14.3 s, 15.3 s; old pod gone 5.8 s, 5.8 s, 6.3 s; `watchStable` held ProbeOK through 1 rekey, 120.8 s after the takeover's handshake |
| `TestRestartWithoutTakeover` | pass | 348.6 s | back after the rollout 115 s; no handshake and no ProbeOK for 30 s (31 reads; listed 1, recovered 0); back after the delete 114 s |

Milestone 1's bounds are unchanged and hold: first datagram 7.6 s to 9.1 s after the takeover's start (bound 16 s), tunnel back 7.7 s to 9.2 s (bound 18 s).

`make test-capacity` on cdb5ca0, with no kind cluster up (log `final-fix-capacity.log`): pass, exit code 0, 34.6 s.
Every threshold holds, with the figures of 9b7b742's run within run-to-run spread: 1,500 peers added in 203 ms; all 50 remotes held and 150 entries passing in 2.1 s; `tracker.Poll` median 2.55 ms; one `prober.Tick` 11.6 ms; 1,000 connections, slowest 117 ms, 0 failed, 682.5 Mbit/s; address state 282,029 bytes; series with peer detail measured 12,351 (at most 5 per held peer, 2 per entry, 4 per port), extrapolated 22,501 (limit 46,500), without peer detail 6,001 (limit 12,100); the first slice sync of 500 sites 8.04 s, the drain 0.28 s, a dead member's 500 slices 0.30 s.

## Outcome

Plan 3's gate holds.
The nine e2e tests pass with kube-proxy (kindnet, on 12ae5a1, and the data-plane tests again on 9b7b742) and with Cilium's production datapath (on 9b7b742), and milestone 1's restart tests still pass with their bounds unchanged.
In the nine restarts of the three plan 3 runs in the restart table, the remote's first datagram reached the new pod 6.5 s to 9.1 s after the takeover's start (bound 16 s), and the tunnel was back 6.6 s to 9.2 s after it (bound 18 s), without a crossing; the control case showed no recovery in its 30 s window.
The drain lost no call, and the pod's slice was gone 0.11 s to 0.12 s after the delete call (bound 2 s).
After a node outage the slice was gone 9.0 s to 9.8 s after the pause in the runs on 9b7b742 (bound 15 s), the caller's data plane settled 0.2 s later on both CNIs (bound 5 s), the controller reported the outage in the site's and the gateway's status within 10.3 s of the pause, and the slice and remote A were back within 1.3 s of the unpause.
Through the controller, sites change at run time without disturbing other sites: no call or echo to acme failed while other got a port, a new limit, a re-added peer and a re-creation; a port add kept other's tunnel (R54); the callers' NetworkPolicy refused callers outside `allowedFrom`.
`make lint lint-e2e test` and `make test-capacity` passed on 9b7b742, `make test-slow` on cc6d0c9.
The capacity check met every threshold, and its new figures replace two of plan 2's estimates: a pod at the target exports about 22,500 series with peer detail and about 6,000 without, and it deletes 500 slices in 0.26 s to 0.30 s and writes them in about 8 s.

Cilium's first run failed in `TestNodeOutageStopsCalls`, at the lag between the API and the caller node's data plane that plan 2's carry-over item 37 had named; no product bound failed.
R55 made the test wait for that lag, bounded and measured; that resolves item 37.
`make test-slow` failed for a missing environment variable in its target; R56 fixed the target.
Product code is unchanged since 12ae5a1; the two commits after it, 9b7b742 and cc6d0c9, change a test and the Makefile.

The final review's fix wave closed the three findings flagged for the merge (items 1 to 3 of the carry-over), the dead member shown alive after the controller's start, the webhooks blocking deletion, and five minor findings; all nine e2e tests, the capacity check and the gates passed again on its head, cdb5ca0.
Not closed by this record: the open points above (point 5 is decided) and the deferred review findings.
Limits of these results: one host; kind with three remotes, each dialing one gateway node; two sites with one or two peers in the e2e; the slice calls measured against an envtest API server.
The full list of what plan 4 inherits is [p3-carryover-for-plan-4.md](../plans/p3-carryover-for-plan-4.md).
