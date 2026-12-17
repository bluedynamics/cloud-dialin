# Plan 2: data plane, implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A gateway pod serves sites end to end: it holds and lets go of peers, sends only to peers that send transport data, proxies and probes every port, writes its EndpointSlices and its member Lease, drains on shutdown and exports metrics. Sites still come from a static file.

**Architecture:** Milestone 1 built the device, the restart takeover and the address state. This plan adds one package per concern around them and wires them in `internal/gateway`:

- `internal/sites`: the static site configuration (sites, ports, peers);
- `internal/hold`: which peers the pod holds, whether it may send to them, and whether the device may start a handshake;
- `internal/probe`: TCP probes per port and peer;
- `internal/proxy`: listeners per port, peer selection, splicing;
- `internal/member`: the member Lease and the judgement which members are dead;
- `internal/epslices`: the pod's EndpointSlices and the cleanup of dead members' slices;
- `internal/metrics`: the `dialin_` metrics as one collector over the other packages' snapshots.

```mermaid
flowchart LR
    remote[Remote site] -- WireGuard UDP --> dev[wgdev device and netstack]
    dev -- counters every second --> hold[hold tracker]
    hold -- may send --> probe[prober]
    hold -- may send --> proxy[proxy]
    hold -- may initiate --> dev
    probe -- TCP probes --> dev
    caller[Caller pod] -- TCP to podIP and gatewayPort --> proxy
    proxy -- TCP through the tunnel --> dev
    hold -- held peers --> slices[EndpointSlice writer]
    probe -- site ready --> slices
    member[member Lease] -- dead members --> slices
    slices --> api[(Kubernetes API)]
    member --> api
```

Unit tests run real wireguard-go devices over an in-memory network with several remotes (`wgtest.Network`, Task 3). The kind harness of milestone 1 stays the integration test bed.

**Tech Stack:** Go 1.27, `golang.zx2c4.com/wireguard` at the pinned version, the project's netstack copy on gVisor, client-go v0.37.4 with the typed clientset and its fake, `github.com/prometheus/client_golang` v1.24.0, testify, kind v0.32 with `kindest/node:v1.36.1`, Cilium 1.20.2 via Helm.

**Spec:** [../specs/2026-12-09-cloud-dialin-design.md](../specs/2026-12-09-cloud-dialin-design.md). Read these sections before starting:
- "Gateway data plane", all of it;
- "Services", "Rollouts and outages", "Zones", "Capacity target";
- "Monitoring", the rows with source "pod";
- "Testing", the unit and E2E layers;
- "Risks to verify early", items 4 and 6.

**Preconditions:** stop if one is missing.
1. Milestone 1 (branch `feat/m1-restart-recovery`) is merged into `main`, with its final fix wave.
2. Its Cilium re-run with the production datapath (plan 1, Task 12a) passed and is recorded in the [milestone 1 results](../milestones/2026-12-m1-restart-recovery.md).

File references below name symbols, not lines: the plan was written against the milestone 1 branch at `aba8517`. Work in a worktree created at execution time, on branch `feat/p2-data-plane`.

**Place in the sequence:** plan 2 of 4. Plan 1 proved restart recovery. Plan 3 brings the CRDs, the controller and the CRD watch in the gateway; plan 4 brings the chart, CI, the Chainsaw suite and the Sphinx docs. The gate of this plan is Task 17: the data-plane e2e tests pass with kube-proxy and with Cilium's production datapath, and milestone 1's restart tests still pass with their bounds unchanged.

## wireguard-go behaviour this plan relies on

All paths are under `device/` of `golang.zx2c4.com/wireguard@v0.0.0-20261024220952-b3bc704ef0ee`. Tasks cite these facts by number.

- **W1** `rx_bytes` counts handshake messages as well as transport data: an initiation adds 148 (`receive.go:377`), a response 92 (`receive.go:404`), a transport datagram its plaintext length plus 32, so a keepalive adds 32 (`receive.go:463`, `:513`). Sizes and types: `noise-protocol.go:57-69`. Plaintext is padded to a multiple of 16 or cut at the MTU (`send.go:422-427`, `constants.go:26`).
- **W2** A peer's endpoint changes only on an authenticated packet (`receive.go:374`, `:401`, `:459`, `:515`; `peer.go:279-287`).
- **W3** `last_handshake_time` is set in `timersHandshakeComplete` (`timers.go:177-184`): after a consumed response (`receive.go:421`), and when the first transport packet arrives under a new keypair (`receive.go:458-462`, `noise-protocol.go:710-727`).
- **W4** Keepalives never reach the TUN (`receive.go:465-468`), so the TUN cannot tell whether a peer sends transport data.
- **W5** The device starts a handshake by itself 15 s after a data packet went out and no authenticated packet came back. `timersDataSent` arms the timer (`timers.go:138-142`; 10 s + 5 s + up to 334 ms, `constants.go:19-23`), any authenticated receive deletes it (`timers.go:163-167`), `expiredNewHandshake` sends the initiation (`timers.go:119-124`). The initiation is repeated every 5 s, up to 18 times (`timers.go:79-107`, `constants.go:19-20`). Only non-keepalive sends arm the timer (`send.go:507-522`).
- **W6** A send without a usable keypair starts a handshake (`send.go:343-346`). The initiator of a session rekeys when it sends after 120 s (`send.go:195-204`) and when it receives after 165 s (`receive.go:56-65`); the responder does neither.
- **W7** A handshake initiation leaves the device alone, as one datagram of 148 bytes whose first byte is 1 (`send.go:126-133`; `noise-protocol.go:57`, `:64`).
- **W8** The device answers an initiation with a response on its own (`receive.go:374-379`). After it sent a response or an initiation it holds its own next initiation back for 5 s (`send.go:104-116`, `:142-145`).
- **W9** `remove=true` followed by `public_key=` for the same key in one `IpcSet` removes the peer and creates it afresh (`uapi.go:317-327`, `:274-300`). Removal stops the peer's timers and zeroes its keys (`peer.go:259-277`).
- **W10** A receive routine ends on `net.ErrClosed`, on a non-temporary `net.Error`, or on the 11th error in a row, and logs that only at Verbosef (`receive.go:109-125`).
- **W11** `IpcGetOperation` reports per peer the endpoint, the last handshake time and the tx and rx byte counts (`uapi.go:51-136`). Nothing else of a peer's state is exported.
- **W12** A decrypted packet whose source address is not in the sending peer's allowed IPs is dropped before the TUN (`receive.go:483-486` for IPv4; the write to the TUN follows at `receive.go:524`).

Measured on 2026-12-10 with the pinned version and a spying `conn.Bind` (scratch test, not in the repository):
- after one unanswered send at 1.6 s the device sent initiations at 16.8, 22.1, 27.2, 32.5 and 37.5 s (W5);
- after the reset of W9 the peer had no endpoint, handshake time zero and `rx_bytes` 0, and the device sent no initiation in the next 12 s although the test kept dialing;
- `rx_bytes` was 180 once the session was up (148 + 32), grew by 32 per keepalive, and under one-way loss by 148 about every 5 s while the handshake time and the endpoint stayed unchanged (W1).

Tasks 6 and 7 turn these measurements into tests.

## Calls made while planning (please check)

The spec leaves these open. Each was decided here without asking; the task in brackets implements it.

- **C1 Static configuration.** Sites, ports and peers come from one JSON file (`--config-file`), with the gateway ports already allocated. It is read once at start. Plan 3 replaces it with the CRD watch and adds changes at run time. [Task 5]
- **C2 How transport data is detected.** From the device's authenticated counters, read every second: an `rx_bytes` increase that is not a multiple of 148 means transport data arrived (W1). A handshake response (92 bytes) counts too: it only answers this pod's own initiation and proves the path in both directions. [Task 6]
- **C3 The send guard also needs a live session.** The pod may send only while the last handshake is under 180 s old. Otherwise a probe sent just after the session expired would start a handshake (W6). [Task 6]
- **C4 Initiation gate.** The spec's guard does not stop wireguard-go's own handshake 15 s after an unanswered send (W5), which runs while the pod still holds the peer. The bind therefore lets a handshake initiation leave only towards an endpoint the takeover expects, or towards a peer whose transport data was seen within the last 12 s. New metric `dialin_gateway_blocked_initiations_total`. Confirmed in review on 2026-12-10: the gate stays. [Task 7]
- **C5 Idle time is measured on the tracker's own clock.** That clock advances by at most 3 s per poll, so a paused process or a clock jump does not make the pod let go of every peer at once. [Task 6]
- **C6 The netstack accepts TCP and ICMP from the tunnel; UDP is dropped.** The gateway address answers a ping, so a site admin can check the tunnel. ICMP errors the remote host sends from its tunnel address reach TCP: a dial to a host that is down fails at once with `ErrHostUnreachable` instead of at the 5 s dial timeout (gVisor `transport/tcp/endpoint.go:2881-2937`, `:2961-2962`), and "fragmentation needed" lowers the send MTU (`:2959`). gVisor only counts redirects (`network/ipv4/icmp.go:508-509`). ICMP from other hosts of the site never arrives, because a peer may send only from its own address (W12). Nothing listens and nothing is forwarded, so the spec's isolation is unchanged. Confirmed in review on 2026-12-10, replacing the first draft's TCP only. [Task 4]
- **C7 One probe state for health and for peer selection.** A port passes on a peer after one successful probe and stops passing after `failureThreshold` failures in a row. The proxy uses the same state. A newly held peer is probed at once, not at the next interval. [Task 8]
- **C8 Proxy shape.** The listeners are always open on `podIP:gatewayPort`. A connection without a usable peer is closed at once. Dial timeout 5 s, 2,000 connections per pod over all sites, no idle timeout. Connections to a peer the pod lets go of are closed at once. Confirmed in review on 2026-12-10: no per-site limit for now; `dialin_proxy_active_connections{site,port}` (Task 12) shows a site that uses up a pod, and a per-site limit follows only if that data asks for it. [Task 9]
- **C9 Probe duration is a gauge** with the duration of the last successful probe, not a histogram. [Task 12]
- **C10 Metrics get their own port** `:9090`; status and health stay on `:8080`. The NetworkPolicy of plan 3 can then open the metrics port alone. [Task 13]
- **C11 A member is dead when its Lease's `renewTime` has not changed for `memberLease.duration` on the observer's clock.** Lease timestamps of other nodes are never compared with the local clock. A pod acts only on Leases that exist. [Task 10]
- **C12 EndpointSlice names and zone.** A slice is named `<serviceName>.<node>`. The zone comes from the Node label named by `--zone-label`. The owner reference to the `DialinSite` waits for plan 3, because no such object exists yet. [Task 11]
- **C13 "Recovered" in the takeover means a completed handshake** after the pod's start, not a successful TCP probe. A site whose service is down no longer delays readiness. [Task 13]
- **C14 Address-state write rate.** A change of the peer set or of an endpoint is saved at the next 5 s check. A change of handshake times only is saved at most every 30 s. One last save happens at shutdown. [Tasks 1 and 14]
- **C15 Drain.** `--drain-delay 5s` with the listeners still open, then up to `--drain-timeout 20s` for running connections; `terminationGracePeriodSeconds: 30`. [Task 14]
- **C16 Slow unit tests** (a 40 s silent-remote test and a 135 s rekey test) run under the build tag `slow` in `make test-slow`, not in `make test`. [Task 7]
- **C17 Capacity check.** 500 sites, 1,500 peers and 1,500 ports configured, 50 remotes active, 1,000 concurrent connections, at least 100 Mbit/s in total; thresholds in Task 15. It runs under the build tag `capacity` in `make test-capacity`. Confirmed in review on 2026-12-10. [Task 15]
- **C18 e2e layout.** The new tests stay in package `e2e/restart` under the build tag `restart`. A node outage is simulated with `docker pause` on the kind node. [Task 16]

## Carry-over from milestone 1

Every finding of [m1-carryover-for-plan-2.md](m1-carryover-for-plan-2.md) has a task here or a reason to wait.

| Finding | Where |
|---|---|
| 1 readiness waits the full 30 s | Task 1 |
| 2 `SetEndpoint` can overwrite a newer endpoint | Task 1 |
| 3 `until` not clamped | Task 1 |
| 4 `/healthz` does not cover the device; no log-level flag | Task 2 |
| 5 `StopWatching` on early returns | Task 1 |
| 6 `ReadHeaderTimeout`, dropped `shutErr` | Task 2 |
| 7 `Key.String()` prints private keys | Task 2 |
| 8 test-only surface; ping answered (kept on purpose, C6) | Task 4 |
| 9 tight test margins, cancel during the settle | Task 1 |
| 10 explanation page in the present tense | waits for plan 4: the Sphinx docs are reviewed there against the finished code |
| 11 state write rate | Task 1 |
| 12 no test with a re-initiating remote | Task 1 |
| 13 e2e items (control window lookup, guard checks the key, `watchStable` message, `waitNewRunningPod` errors) | Task 16 |
| 13 error log path, nil `Store`, long test file, `ErrUntilPassed` doc | Task 1 |
| 13 duplicate peers validated at the `Options` boundary | Tasks 5 and 13 |
| 13 watcher allocation test, wgtest keepalive, fixed 2 s sleep | Task 3 |
| 13 golangci-lint rebuilt on every `make lint` | Task 2 |
| Note: "recovered" versus "held" | Task 13 (C13) |
| Note: peer state keyed by index | Task 13 |
| Note: `rx_bytes` counts handshakes | Task 6 (C2) |
| Note: informer sync before the watch list | waits for plan 3: there is no informer before the CRD watch |
| Note: duplicate tunnel addresses | Task 5 for the static file; the webhook of plan 3 for dynamic peers |
| Note: narrow the Role | waits for plan 3: the controller creates the Role and knows the ConfigMap names |
| Note: `/status` without authentication | waits for plan 3: its NetworkPolicy limits the port; C10 already separates metrics |

Spec items of the data plane that wait, with the reason:

- **Owner references on slices, release reason `removed`, peers of sites that are not `Accepted`:** plan 3, they need the `DialinSite` object and changes at run time.
- **Probe results in the address state:** plan 3, the controller is their only reader and fixes the format.
- **State keyed by node for `service.type: LoadBalancer`, waiting for the node's public address, `DuplicateAddress`:** plan 3, the controller decides them per gateway and passes the result to the pod.
- **Kubernetes Events:** plan 3, an Event needs the `DialinSite` or `DialinGateway` as its object.
- **Deleting expired member Leases:** plan 3, the controller owns them.

## Global Constraints

- **Module and versions:** as in plan 1. Module `github.com/bluedynamics/cloud-dialin`, `go 1.27.0`, controller-runtime v0.25.3, `k8s.io/*` v0.37.4, golangci-lint v2.16.0. The only new direct dependency is `github.com/prometheus/client_golang` v1.24.0, which `go.mod` already lists as indirect.
- **WireGuard:** `golang.zx2c4.com/wireguard` stays at `v0.0.0-20261024220952-b3bc704ef0ee`. Never import `golang.zx2c4.com/wireguard/tun/netstack`; use `internal/netstack`.
- **Unit tests:** `testing` with testify `require` and `assert`; no root, no kernel module, no cluster. `make test` runs with `-race`. A wait for a tunnel is at least `wgtest.SessionTimeout` (10 s). A test waits for `wgtest.WaitForSession` before it dials from the gateway side. No fixed sleep stands in for a condition; use `require.Eventually` or `require.Never`.
- **Gates before every commit:** `make lint lint-e2e test`.
- **Gateway pod:** non-root, read-only root filesystem, `allowPrivilegeEscalation: false`, all capabilities dropped, `RuntimeDefault` seccomp, no `hostNetwork`. Image `ghcr.io/bluedynamics/cloud-dialin-gateway:dev` from `gcr.io/distroless/static:nonroot`.
- **UDP Service:** WireGuard port in the pod 51820, NodePort 31820, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`.
- **Addresses in tests and examples:** tunnel `10.33.0.1/24`; peers `10.33.0.5` and `10.33.0.6`; site `acme` with port `http` (Service port 80, gateway port 20001, target port 8080) and port `alt` (81, 20002, 8081).
- **Timers:**
  - remote keepalive 15 s; `peerIdleTimeout` 45 s; hold poll every 1 s; initiation window 12 s;
  - a session counts as alive for 180 s after its last handshake;
  - probe interval 5 s, probe timeout 2 s, failure threshold 2;
  - takeover: readiness deadline 30 s, settle 100 ms, attempts every 500 ms with a 1 s timeout;
  - member Lease: duration 10 s, renewal every 2 s;
  - address state: check every 5 s, handshake-only changes saved at most every 30 s;
  - EndpointSlices: sync every 1 s, full resync every 5 min;
  - proxy: dial timeout 5 s, 2,000 connections;
  - drain: delay 5 s, timeout 20 s, `terminationGracePeriodSeconds: 30`.
- **Never start a handshake:** a pod sends a handshake initiation only in the restart takeover or to a peer that sends it transport data. No peer gets an endpoint from configuration; only the takeover sets one.
- **Labels:** slices carry `kubernetes.io/service-name: <serviceName>`, `endpointslice.kubernetes.io/managed-by: dialin.bluedynamics.eu`, `dialin.bluedynamics.eu/gateway: <gateway>` and `dialin.bluedynamics.eu/site: <site>`. Leases carry the gateway label and `app.kubernetes.io/managed-by: cloud-dialin`.
- **Logs:** structured JSON through `slog`. Keys: `site`, `port`, `peer` (public key), `address` (tunnel address), `node`, `reason`, `error`. A private key never reaches a log.
- **kind:** only one cluster exists at a time (this host has `fs.inotify.max_user_instances=256`).
- **Cilium variant:** the production datapath that `e2e/setup/install-cilium.sh` sets and checks: kube-proxy replacement, native routing, BPF host routing, BPF masquerading, WireGuard node encryption. A run whose check did not pass does not count.
- **e2e bounds:** milestone 1's bounds (first datagram within 16 s, recovery within 18 s) and its control case are never loosened.
- **Docs:** nothing under `docs/sources/` changes; that is plan 4. The spec changes only in Task 17. Records go to `docs/superpowers/`. Diagrams are Mermaid.
- **Language and commits:**
  - code, comments and logs in English;
  - structural and behavioural changes go into separate commits, structural first;
  - commits: `type: subject`, a short body, and an `Assisted-by:` trailer naming the model(s); no `Co-Authored-By`;
  - the commit commands below show only the subject line; every commit adds the body and the trailer.

## Review Focus

1. **A crashed pod leaves its EndpointSlices behind.** The next pod on that node must remove or take over them at start; otherwise callers are sent to a pod for sites it does not hold (tests in Tasks 11 and 13).
2. **The API server is unreachable for longer than the Lease duration.** If only one pod is cut off, the others delete its slices, and it must write them again when the API returns. If every pod is cut off, no pod may delete another pod's slices afterwards (tests in Tasks 10 and 13).
3. **The process is paused or the clock jumps for longer than `peerIdleTimeout`** (CPU starvation, a frozen node, a migrated VM). The pod must not let go of every peer in its first poll afterwards (tests in Tasks 6 and 16).
4. **A peer is let go while callers have open connections through it.** Those connections must end at once, and nothing more may be sent to the peer (tests in Tasks 9 and 13).
5. **One port of a site is down on every peer while its other ports answer.** Only that site's slice turns not ready. Its peers stay held, and other sites and the pod's readiness are unaffected (tests in Tasks 8 and 13).

---

### Task 1: Carry-over in the takeover and the gateway

Findings 1, 2, 3, 5, 9, 11, 12 and the unit-test items of 13.

**Files:**
- Create: `internal/gateway/helpers_test.go`
- Create: `internal/takeover/export_test.go`
- Modify: `internal/takeover/takeover.go`, `internal/takeover/takeover_test.go`, `internal/takeover/takeover_wg_test.go`
- Modify: `internal/wgdev/device.go`, `internal/wgdev/device_test.go`
- Modify: `internal/gateway/gateway.go` (`New`, `Run`, `listPeers`, `takeOver`), `internal/gateway/loops.go` (`followTakeover`, `saveState`), `internal/gateway/status.go`, `internal/gateway/export_test.go`, `internal/gateway/gateway_test.go`, `cmd/gateway/main.go`

**Interfaces:**
- Consumes: milestone 1's `takeover`, `wgdev`, `gateway` and `wgtest` packages.
- Produces:

```go
// wgdev
func (d *Device) Endpoint(pub Key) (string, error) // "" when the device holds none; error when pub is not configured

// takeover
type Device interface {
	WaitForSource(ctx context.Context, endpoint string) error
	SetEndpoint(pub wgdev.Key, endpoint string) error
	Endpoint(pub wgdev.Key) (string, error)
}

// gateway
func New(opts Options) (*Gateway, error) // error when Options.Store is nil
func saveDue(saved, current addrstate.State, lastSave, now time.Time) bool
```

Behavior:
- **Takeover:** after the settle step the takeover asks `Endpoint`. If the device already holds one, it does not call `SetEndpoint` and goes on to probe. If the query fails, it calls `SetEndpoint` as before. This refines ruling R21 and matches W2: an endpoint the device holds came from an authenticated packet.
- **Settle time in tests:** the takeover reads its settle time from an unexported variable that `export_test.go` can set; `SettleTime` (100 ms) stays the default. The two settle tests below use 500 ms, so their margins are 150 ms and more instead of 10 ms.
- **Readiness:** the gateway is ready when every listed peer is recovered, when the 30 s deadline passes, or when the takeover is done, whichever comes first. The log reason for the third case is `takeover ended`.
- **Window:** `until = min(LastHandshake + 180 s, now + 180 s)`.
- **`StopWatching`:** also called on `Run`'s two early returns (takeover off, no listed peers). No test: the effect is one map lookup per datagram.
- **`saveDue`:** true when the peer sets or an endpoint differ; true when only handshake times differ and `now − lastSave ≥ 30 s`; false otherwise. `saveState` uses it instead of `equalState` (C14).

- [ ] **Step 1: Move the test doubles (structural)**

Move the fake store, the fake device helpers and the log capture of `internal/gateway/gateway_test.go` into `helpers_test.go`, unchanged.
Run: `go test ./internal/gateway/ -race -count=1`
Expected: PASS, the same tests as before.

```bash
git add internal/gateway && git commit -m "refactor: move the gateway test doubles into a helpers file"
```

- [ ] **Step 2: Write the failing takeover tests**

```go
func TestKeepsNewerEndpoint(t *testing.T)
// The fake's Endpoint returns "198.51.100.9:7000". Source "203.0.113.7:4000" is released.
// SetEndpoint is never called; the probe is called; Recovered is true.
func TestEndpointQueryErrorFallsBack(t *testing.T)
// The fake's Endpoint returns an error: SetEndpoint is called once with "203.0.113.7:4000".
func TestUntilEndsSettle(t *testing.T) // replaces the test of the same name; settle time 500 ms
// Until = the source's release + 250 ms. Done closes between 250 ms and 400 ms after the
// release, so the wait ended at Until and not at the settle time's end. SetEndpoint and
// the probe are never called; errors.Is(Err, ErrUntilPassed).
func TestCancelEndsSettle(t *testing.T) // settle time 500 ms
// The context is cancelled 100 ms after the release. Done closes within 150 ms of the
// cancel; errors.Is(Err, context.Canceled); SetEndpoint is never called.
func TestRestartWithReinitiatingRemote(t *testing.T) // takeover_wg_test.go
// G1 and remote R have a session. Close G1 and R. Start G2 with G1's key and a takeover
// listing R's endpoint, then a new remote with R's key at R's address: its first packet
// is a handshake initiation. Within 3 s the result is Recovered, and a dial through G2
// to 10.33.0.5:8080 succeeds.
```

- [ ] **Step 3: Write the failing gateway tests**

```go
func TestReadyWhenTakeoverEndsEarly(t *testing.T)
// One listed peer with LastHandshake = now − 179 s, a silent remote, deadline 30 s.
// /readyz answers 200 within 1.5 s; the log record "gateway ready" carries the reason
// "takeover ended".
func TestFutureHandshakeIsClamped(t *testing.T)
// A stored LastHandshake of now + 1 h gives a window that ends at most 180 s from now
// (read through export_test.go).
func TestNewRejectsNilStore(t *testing.T)
// New(Options{}) returns an error that names the store.
func TestSaveDue(t *testing.T)
// Table: equal states → false; another peer set → true; another endpoint → true;
// only handshake times differ and lastSave 29 s ago → false; 30 s ago → true.
func TestUnrecoveredPeerIsLogged(t *testing.T)
// A listed peer whose window passes: one log record carries the attribute peer with its
// public key and an error attribute that contains "takeover window passed".
```

- [ ] **Step 4: Run them to verify they fail**

Run: `go test ./internal/takeover/ ./internal/gateway/ ./internal/wgdev/ -count=1`
Expected: FAIL to compile: `Endpoint` missing in the fake, `saveDue` undefined, `New` returns one value.

- [ ] **Step 5: Implement**

Also correct `ErrUntilPassed`'s doc comment ("wrapped", not "joined") and adapt `cmd/gateway/main.go` to `New`'s error.

- [ ] **Step 6: Run them to verify they pass**

Run: `go test ./internal/takeover/ ./internal/gateway/ ./internal/wgdev/ -race -count=5`
Expected: PASS on all five runs.

- [ ] **Step 7: Commit**

Two commits, each with its own files:

```bash
git commit -m "fix: keep a newer endpoint in the restart takeover"   # internal/takeover, internal/wgdev
git commit -m "fix: report ready when the takeover has ended"        # internal/gateway, cmd/gateway
```

The second commit also carries the clamp, the nil-store error and `saveDue`; name them in its body.

### Task 2: Private key type, device health, log level

Findings 4, 6, 7 and the lint rebuild of 13.

**Files:**
- Create: `internal/wgdev/bind.go`
- Modify: `internal/wgdev/key.go`, `internal/wgdev/key_test.go`, `internal/wgdev/device.go`, `internal/wgdev/watch.go`, `internal/wgdev/watch_internal_test.go`
- Modify: `internal/wgtest/remote.go`, `internal/gateway/status.go`, `internal/gateway/gateway_test.go`
- Modify: `cmd/gateway/main.go`, `cmd/gateway/config.go`, `e2e/restart/fixtures.go`, `Makefile`
- Test: `cmd/gateway/config_test.go`

**Interfaces:**
- Produces:

```go
// wgdev
type PrivateKey [32]byte
func ParsePrivateKey(b64 string) (PrivateKey, error) // base64, as `wg genkey` prints it
func GeneratePrivateKey() (PrivateKey, error)
func (k PrivateKey) PublicKey() Key
func (k PrivateKey) Base64() string // the only way to the key text, with Hex
func (k PrivateKey) Hex() string
func (k PrivateKey) Format(f fmt.State, verb rune) // every verb prints wgdev.PrivateKey(redacted)
func (k PrivateKey) LogValue() slog.Value
func (k PrivateKey) MarshalText() ([]byte, error) // the same redaction
func (d *Device) Healthy() bool
```

`Key` stays the public key type. `GenerateKey` and `Key.PublicKey` are removed. `Config.PrivateKey` and `wgtest.RemoteConfig.Key` become `PrivateKey`.

Behavior:
- **Bind wrapper:** every device wraps its bind, not only one with `WatchEndpoints`. The wrapper type moves to `bind.go`; `watch.go` keeps the watcher. This is a structural commit.
- **`Healthy`:** the wrapper watches the errors its receive functions return and applies the device's own rule (W10). `Healthy` turns false, for good, once a receive function returned `net.ErrClosed`, a non-temporary `net.Error` or its 11th error in a row before `Close` was called. The device logs that once at error level.
- **`/healthz`:** 200 only while the gateway runs and `Healthy()` is true.
- **`--log-level`:** `debug`, `info`, `warn` or `error`; default `info`. Anything else ends the process with an error at start. At `debug` the device's Verbosef lines appear.
- **HTTP server:** `ReadHeaderTimeout` gets its own constant of 5 s. An error from `srv.Shutdown` is logged as a warning.
- **Makefile:** `$(GOLANGCI_LINT)` takes `$(LOCALBIN)` as an order-only prerequisite (`| $(LOCALBIN)`). The directory's change time otherwise rebuilds the custom binary on every `make lint`.

- [ ] **Step 1: Wrap the bind in every device (structural)**

Run: `go test ./internal/wgdev/ ./internal/takeover/ ./internal/gateway/ -race -count=1`
Expected: PASS.

```bash
git add internal/wgdev && git commit -m "refactor: wrap the bind in every device"
```

- [ ] **Step 2: Write the failing tests**

```go
func TestPrivateKeyNeverPrints(t *testing.T)
// For the verbs %v %+v %#v %s %q %x %X %d, applied to the key, to a pointer to it and to
// struct{ Key wgdev.PrivateKey }: the output contains neither k.Base64() nor k.Hex() in
// either case. fmt.Sprint(k) == "wgdev.PrivateKey(redacted)". The same holds for
// json.Marshal of the struct and for a slog JSON handler given slog.Any("key", k).
func TestPrivateKeyRoundTrip(t *testing.T)
// ParsePrivateKey(k.Base64()) == k; PublicKey() matches the vector key_test.go already uses.
func TestReceiveErrorsEndHealth(t *testing.T) // watch_internal_test.go, the wrapped function called directly
// 10 temporary errors, one success, 10 temporary errors: healthy. An 11th in a row:
// not healthy. One non-temporary net.Error: not healthy. net.ErrClosed before Close:
// not healthy. net.ErrClosed after Close: Healthy was not turned false by it.
func TestHealthzFollowsTheDevice(t *testing.T) // gateway
// A gateway whose bind returns a non-temporary error: /healthz answers 503 within 2 s.
func TestParseLogLevel(t *testing.T) // cmd/gateway
// "debug", "info", "warn", "error" give the slog levels; "trace" and "" give an error.
```

- [ ] **Step 3: Run them to verify they fail**

Run: `go test ./internal/wgdev/ ./internal/gateway/ ./cmd/gateway/ -count=1`
Expected: FAIL, `PrivateKey` and `Healthy` undefined.

- [ ] **Step 4: Implement**

The comment on `PrivateKey` says that the redaction works through methods, so a key in an unexported struct field of another package still prints as bytes; keep private keys in exported fields or behind accessors.

- [ ] **Step 5: Run them to verify they pass**

Run: `go test ./internal/... ./cmd/... -race -count=1 && make lint-e2e`
Expected: PASS; the e2e package compiles with the new key type.

- [ ] **Step 6: Verify the Makefile change**

Run: `make lint && stat -c %Y bin/golangci-lint && make lint && stat -c %Y bin/golangci-lint`
Expected: both `stat` lines print the same time; the second run did not build golangci-lint again.

- [ ] **Step 7: Commit**

Three commits, each with its own files:

```bash
git commit -m "feat: add a private key type that never prints"                # key.go and every user of the key
git commit -m "feat: fail the liveness check when the device stops receiving" # bind.go, device.go, status.go
git commit -m "feat: add a log-level flag to the gateway"                     # cmd/gateway, Makefile
```

### Task 3: A test network with several remotes

The channel binds of milestone 1 connect exactly two devices. Holding, the proxy and the capacity check need one gateway and many remotes, loss in one direction, and a count of what was sent.

**Files:**
- Create: `internal/wgtest/network.go`, `internal/wgtest/network_test.go`, `internal/wgtest/raw.go`
- Modify: `internal/wgtest/remote.go`, `internal/wgdev/watch_test.go`, `internal/wgdev/watch_internal_test.go`

**Interfaces:**
- Consumes: `conn.Bind` of wireguard-go; `tuntest.NewChannelTUN` and `tuntest.Ping` of `golang.zx2c4.com/wireguard/tun/tuntest`.
- Produces:

```go
// An in-memory UDP network. Datagrams to an address without an open bind are lost.
type Network struct{ /* unexported */ }
func NewNetwork() *Network
func (n *Network) Bind(addr netip.AddrPort) conn.Bind   // a host's socket; a later Bind for addr replaces a closed one
func (n *Network) Drop(from, to netip.AddrPort, on bool) // lose datagrams in one direction
func (n *Network) Move(from, to netip.AddrPort)         // the host at from now sends from, and receives at, to
func (n *Network) Sent(from, to netip.AddrPort) Counts  // datagrams sent, lost ones included

type Counts struct{ Initiation, Response, Cookie, Transport int } // by the first byte: 1, 2, 3, 4

// additions to Remote
func (r *Remote) ServeEcho(t testing.TB, port uint16)             // echoes until the caller closes
func (r *Remote) ServeText(t testing.TB, port uint16, text string) // writes text, then closes

// A remote with a raw TUN, for packets the netstack would never send.
type RawRemote struct{ /* unexported */ }
func NewRawRemote(t testing.TB, bind conn.Bind, cfg RemoteConfig) *RawRemote
func (r *RawRemote) Send(packet []byte)                            // one IP packet into the tunnel
func (r *RawRemote) Receive(d time.Duration) ([]byte, bool)        // the next IP packet out of the tunnel
func SYN(src, dst netip.AddrPort) []byte                           // a TCP SYN as an IPv4 packet
func UDP(src, dst netip.AddrPort, payload []byte) []byte
func Unreachable(quoted []byte) []byte // ICMP host unreachable from quoted's destination, quoting quoted
```

The network's endpoints print as `ip:port` in `DstToString`, so `WatchEndpoints` and the address state work as with real sockets. `BatchSize` is 1.

Also in this task:
- `RemoteConfig.Keepalive` below one second fails the test with a message instead of silently becoming 0.
- A test guards the watcher's fast path: `testing.AllocsPerRun` over `observe` with standard endpoints reports 0.
- The unlisted-source test in `watch_test.go` replaces its fixed 2 s sleep with `require.Never` over 2 s.

- [ ] **Step 1: Write the failing tests**

```go
func TestNetworkCarriesATunnel(t *testing.T)
// Gateway device on Bind(192.0.2.1:51820), remotes on 198.51.100.5:4000 and
// 198.51.100.6:4000, each with ServeEcho(8080). WaitForSession for both; an echo of
// "ping" through the gateway to 10.33.0.5:8080 and to 10.33.0.6:8080 succeeds.
// The gateway's Peers() report the endpoints "198.51.100.5:4000" and "198.51.100.6:4000".
func TestDropIsOneWay(t *testing.T)
// After Drop(gateway, remote, true) the remote's keepalives (1 s) still raise the
// gateway's rx_bytes, and the gateway's dials fail. Drop(…, false) heals it.
func TestSentCountsByType(t *testing.T)
// After a fresh session: Sent(remote, gateway).Initiation == 1,
// Sent(gateway, remote).Response == 1, Sent(remote, gateway).Transport >= 1.
func TestMoveChangesTheSource(t *testing.T)
// After Move(198.51.100.5:4000, 198.51.100.9:4000) and the remote's next keepalive the
// gateway reports the endpoint "198.51.100.9:4000".
func TestRawRemoteSeesAnswers(t *testing.T)
// A RawRemote sends SYN(10.33.0.5:40000, 10.33.0.1:9): Receive returns a TCP packet
// with the RST flag within 2 s.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/wgtest/ -count=1`
Expected: FAIL, `NewNetwork` undefined.

- [ ] **Step 3: Implement**

`SYN` and `UDP` build their packets with gVisor's `header` package, which the module already uses.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/wgtest/ ./internal/wgdev/ -race -count=3`
Expected: PASS on all three runs.

- [ ] **Step 5: Commit**

```bash
git add internal/wgtest internal/wgdev && git commit -m "test: add an in-memory network for several remotes"
```

### Task 4: Isolation in the netstack

Finding 8, and the spec's three isolation proofs.

**Files:**
- Modify: `internal/netstack/tun.go`, `internal/netstack/tun_test.go`
- Modify: `internal/wgdev/device.go` (`DialContext`), `.golangci.yml`
- Test: `internal/wgdev/isolation_test.go`

**Interfaces:**
- Consumes: `wgtest.Network`, `wgtest.RawRemote`, `wgtest.SYN`, `wgtest.UDP`, `wgtest.Unreachable`, `tuntest.Ping` (Task 3).
- Produces:

```go
// netstack
var ErrRefused = errors.New("connection refused")
func (net *Net) DialContextTCPAddrPort(ctx context.Context, addr netip.AddrPort) (*gonet.TCPConn, error)
// wraps ErrRefused when the peer answered with a reset; returns the context's error on a timeout
```

`(*wgdev.Device).DialContext` passes both errors through unchanged.

Behavior:
- **TCP and ICMP (C6):** `netTun.Write` hands a packet to the stack only when it is IPv4 with protocol 6 or 1, or IPv6 with next header 6 or 58. Everything else is dropped and counted as written. gVisor answers an ICMP echo in its network layer whatever transports are registered (`pkg/tcpip/network/ipv4/icmp.go:345` of the pinned gVisor), and hands ICMP errors to the TCP endpoint they quote.
- **Transports:** the stack registers TCP alone; the UDP and ICMP transports go. The ICMP transport serves only ping sockets, which the gateway does not use; echo replies and the hand-over of ICMP errors happen in the network layer.
- **Typed dial error:** gVisor's `gonet` turns every dial error into a string (`pkg/tcpip/adapters/gonet/gonet.go:532`). The dial is therefore done here with the endpoint API, following `gonet.DialTCPWithBind` (`gonet.go:487-540`), and `*tcpip.ErrConnectionRefused` is mapped to `ErrRefused`.
- **Lint:** two rules. `internal/wgtest` may be imported from `_test.go` files only (`depguard`). `ListenTCPAddrPort` may be called only inside `internal/netstack` and `internal/wgtest` (`forbidigo` with type analysis, or the narrowest rule that passes the check in Step 5).

- [ ] **Step 1: Write the failing tests**

All use a gateway device on a `wgtest.Network` with the peers 10.33.0.5 and 10.33.0.6 as raw remotes A and B, sessions confirmed first.

```go
func TestPeerToPeerIsDropped(t *testing.T)
// A sends SYN(10.33.0.5:40000, 10.33.0.6:8080) and tuntest.Ping(10.33.0.6, 10.33.0.5).
// B receives nothing for 2 s; A receives nothing for 2 s.
func TestPeerToGatewayIsRefused(t *testing.T)
// A sends SYN(10.33.0.5:40000, 10.33.0.1:20001): A receives a TCP reset within 2 s.
func TestGatewayAnswersPingAndDropsUDP(t *testing.T)
// A sends tuntest.Ping(10.33.0.1, 10.33.0.5): A receives an ICMP echo reply from 10.33.0.1
// within 2 s. A sends UDP(10.33.0.5:40000, 10.33.0.1:53, "x"): A receives nothing for 2 s.
func TestUnreachableEndsTheDial(t *testing.T)
// The gateway dials 10.33.0.5:8080 with a 5 s context. A receives the SYN and sends
// Unreachable(syn): the dial returns within 1 s with an error that is not
// context.DeadlineExceeded.
func TestNothingBehindTheGatewayIsReachable(t *testing.T)
// The test listens on 127.0.0.1:0 in the test process. A sends a SYN to that address and
// port: the listener accepts nothing for 2 s; A receives nothing.
func TestSpoofedSourceIsDropped(t *testing.T)
// A sends SYN(10.33.0.6:40000, 10.33.0.1:20001), with B's address as its source:
// neither A nor B receives anything for 2 s (W12).
func TestDialErrorsAreTyped(t *testing.T) // device_test.go, a normal Remote
// A dial to a closed port of the remote: errors.Is(err, netstack.ErrRefused).
// A dial to 10.33.0.77:8080 with a 500 ms context: errors.Is(err, context.DeadlineExceeded).
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/wgdev/ -run 'Isolation|PeerTo|Gateway|Unreachable|Nothing|Spoofed|DialErrors' -count=1`
Expected: FAIL: the UDP datagram is answered with port unreachable, and the dial error is not `ErrRefused`.

- [ ] **Step 3: Implement the filter, the transports and the dial**

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/netstack/ ./internal/wgdev/ ./internal/wgtest/ ./internal/takeover/ ./internal/gateway/ -race -count=1`
Expected: PASS.

- [ ] **Step 5: Add the lint rules and prove them**

Add a scratch file `internal/gateway/scratch.go` that imports `internal/wgtest` and calls `ListenTCPAddrPort`.
Run: `make lint`
Expected: FAIL with both rules named. Delete the scratch file; `make lint lint-e2e` passes.

- [ ] **Step 6: Commit**

```bash
git add internal/netstack internal/wgdev && git commit -m "feat: accept only TCP and ICMP from the tunnel and type the dial errors"
git add .golangci.yml && git commit -m "chore: keep test helpers out of production code by lint"
```

### Task 5: Site configuration from a static file

C1. The file stands in for the `DialinSite` objects until plan 3.

**Files:**
- Create: `internal/sites/sites.go`
- Test: `internal/sites/sites_test.go`

**Interfaces:**
- Consumes: `wgdev.Key`, `wgdev.ParseKey`.
- Produces:

```go
type Peer struct {
	PublicKey wgdev.Key
	Address   netip.Addr // the peer's tunnel address
}
func (p Peer) AllowedIPs() netip.Prefix // Address as a /32

type Port struct {
	Name        string // as in the site Service
	GatewayPort uint16 // the listener in the pod
	TargetPort  uint16 // the port at the remote peers
}
type Site struct {
	Name        string
	ServiceName string // the site's name when the file leaves it out
	Ports       []Port
	Peers       []Peer
}
type Config struct{ Sites []Site }
type SitePeer struct {
	Site string
	Peer
}

func Parse(data []byte) (Config, error)             // unknown fields are an error
func (c Config) Validate(tunnel netip.Prefix) error // tunnel is the gateway's address with its subnet
func (c Config) Peers() []SitePeer                  // every peer with its site, in file order
```

The file:

```json
{"sites": [{
  "name": "acme",
  "serviceName": "acme",
  "ports": [
    {"name": "http", "gatewayPort": 20001, "targetPort": 8080},
    {"name": "alt", "gatewayPort": 20002, "targetPort": 8081}],
  "peers": [
    {"publicKey": "<base64>", "address": "10.33.0.5"},
    {"publicKey": "<base64>", "address": "10.33.0.6"}]
}]}
```

`Validate` returns the first violation and names the site and the field:
- site names and service names are DNS labels, port names are IANA service names (the rules of a Service port name), each unique where it applies: site names and service names over the file, port names within a site;
- every site has at least one port and one peer;
- gateway ports and target ports are not 0; a gateway port is used once over the whole file;
- a public key and an address are each used once over the whole file;
- an address is IPv4, inside the tunnel subnet, not the gateway's own address, not the subnet's network or broadcast address, and has no zone.

An empty file content `{"sites": []}` is valid: a gateway may run without sites.

- [ ] **Step 1: Write the failing tests**

```go
func TestParseExample(t *testing.T)
// The file above parses to exactly that Config; Validate(10.33.0.1/24) returns nil.
func TestServiceNameDefaultsToSiteName(t *testing.T)
func TestParseRejectsUnknownFields(t *testing.T) // "gatewayport" misspelled → error
func TestValidate(t *testing.T)
// One case per rule above, each with the substring the error must contain, among them:
// two sites sharing gateway port 20001; one key in two sites; one address in two sites;
// address 10.34.0.5; address 10.33.0.1; address 10.33.0.255; address fd00::5;
// site name "Acme"; a site without peers; {"sites": []} → nil.
func TestPeers(t *testing.T)
// Two sites with two and one peers: three entries in file order with their site names.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/sites/ -count=1`
Expected: FAIL, package has no Go files.

- [ ] **Step 3: Implement `sites.go`**

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/sites/ -race -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sites && git commit -m "feat: add the static site configuration"
```

### Task 6: Holding, letting go and the send guard

The spec's "Holding a peer" and "Sending only to peers that send transport data". Calls C2, C3 and C5.

**Files:**
- Create: `internal/hold/tracker.go`
- Modify: `internal/wgdev/device.go`, `internal/wgdev/ipc.go`, `internal/wgdev/device_test.go`
- Test: `internal/hold/tracker_test.go` (fake device, fake clock), `internal/hold/tracker_wg_test.go` (real WireGuard)

**Interfaces:**
- Consumes: `wgdev.PeerStats`, `wgdev.Key`; `wgtest.Network` (Task 3).
- Produces:

```go
// wgdev
func (d *Device) ResetPeer(pub Key, allowed netip.Prefix) error // one IpcSet: remove, then add unchanged (W9)

// hold
const (
	ReasonIdle     = "idle"
	ReasonRemoved  = "removed" // used from plan 3 on
	ReasonShutdown = "shutdown"
)
type Device interface {
	Peers() ([]wgdev.PeerStats, error)
	ResetPeer(pub wgdev.Key, allowed netip.Prefix) error
}
type Peer struct {
	PublicKey wgdev.Key
	Allowed   netip.Prefix
}
type Options struct {
	IdleTimeout      time.Duration // 45 s when zero
	PollInterval     time.Duration // 1 s when zero
	InitiationWindow time.Duration // 12 s when zero; used by Task 7
	Now              func() time.Time // time.Now when nil
	OnRelease        func(pub wgdev.Key, reason string) // called after the reset, outside the tracker's lock
	Logger           *slog.Logger
}
type State struct {
	PublicKey        wgdev.Key
	Held, CanSend    bool
	Endpoint         string
	LastHandshake    time.Time
	LastReceive      time.Time // the last poll that saw an authenticated packet
	LastTransport    time.Time // the last poll that saw transport data
	RxBytes, TxBytes uint64    // summed over resets
	EndpointChanges  uint64
	Released         map[string]uint64 // by reason
}
type Tracker struct{ /* unexported */ }
func New(peers []Peer, opts Options) *Tracker
func (t *Tracker) Poll(dev Device) error
func (t *Tracker) Run(ctx context.Context, dev Device) // Poll every PollInterval until ctx ends
func (t *Tracker) Held(pub wgdev.Key) bool
func (t *Tracker) CanSend(pub wgdev.Key) bool
func (t *Tracker) Snapshot() []State // in the order of New's peers
func (t *Tracker) ResetIfNotHeld(dev Device, pub wgdev.Key) (bool, error)
```

One `Poll` reads the device once and, per peer, takes the growth of `rx_bytes` since the last poll:
- **Authenticated packet:** the growth is above 0. The peer becomes or stays held; `LastReceive` is set.
- **Transport data (C2):** the growth is not a multiple of 148. `LastTransport` is set. By W1 only handshake initiations add multiples of 148 and nothing else. A burst of transport data whose sizes happen to add up to a multiple of 148 is missed for that one poll, which no window here notices.
- **Held:** an authenticated packet arrived within `IdleTimeout`.
- **Let go:** a held peer whose idle time passed `IdleTimeout` is reset with `ResetPeer`; then its `Released[ReasonIdle]` is counted and `OnRelease` is called. The tracker's baseline for the peer's counters goes back to 0. A reset that fails leaves the peer held and is tried again at the next poll.
- **CanSend (C3):** held, transport data within `IdleTimeout`, and a last handshake under 180 s old.
- **Counters:** `RxBytes` and `TxBytes` add up the growth, so they never fall when a peer is reset. A device counter below the baseline counts as a reset from outside.
- **Endpoint changes:** counted when the device reports an endpoint that is not empty and differs from the last one this tracker saw for the peer. The first endpoint does not count.
- **The tracker's clock (C5):** idle times are measured on a clock that advances by `min(time since the last poll, 3 × PollInterval)` per poll. A pause of two minutes therefore ages every peer by 3 s. `LastReceive` and `LastTransport` in `State` are wall-clock times for display.
- **Failed read:** when `dev.Peers()` fails, `CanSend` is false for every peer until the next good poll. `Held` does not change and nothing is reset.

`ResetIfNotHeld` resets a peer that is not held and returns whether it did. The gateway uses it for a listed peer whose takeover ended without a handshake, so the endpoint the takeover set is gone (Task 13).

- [ ] **Step 1: Write the failing test for `ResetPeer`**

```go
func TestResetPeerDropsSessionAndEndpoint(t *testing.T) // wgdev, on a wgtest.Network
// After a confirmed session: ResetPeer(remote, 10.33.0.5/32). Peers() then reports the
// peer with endpoint "", a zero handshake time and rx_bytes 0. A dial to 10.33.0.5:8080
// fails, and Sent(gateway, remote).Initiation does not grow in the next 7 s while the
// test dials every 200 ms. A new remote with the same key then gets a session within
// wgtest.SessionTimeout.
```

- [ ] **Step 2: Write the failing tracker tests with a fake device and a fake clock**

Each test advances the clock by 1 s per `Poll` unless it says otherwise. A "fresh" peer has `LastHandshake` at the fake now.

```go
func TestHeldOnFirstAuthenticatedPacket(t *testing.T)
// rx 0: not held. rx 148: Held, not CanSend. rx 180: Held and CanSend.
func TestLetGoAfterIdle(t *testing.T)
// rx stays at 180. Polls 1 to 45 after the last growth: Held. Poll 46: ResetPeer called
// once with 10.33.0.5/32, OnRelease(pub, "idle") called once, Held false,
// Snapshot()[0].Released["idle"] == 1.
func TestInitiationsHoldButDoNotAllowSending(t *testing.T)
// rx 180, then +148 every 5 polls for 100 polls: Held on every poll; CanSend true up to
// poll 45 and false from poll 46; ResetPeer never called.
func TestKeepalivesAllowSending(t *testing.T)
// rx +32 every 15 polls for 120 polls, handshake time renewed every 100 polls:
// CanSend true on every poll.
func TestResponseCountsAsTransport(t *testing.T) // rx grows by 92: CanSend true
func TestOldHandshakeBlocksSending(t *testing.T)
// Transport data 10 s ago, LastHandshake 181 s ago: Held, not CanSend.
func TestPauseDoesNotLetGo(t *testing.T) // Review Focus 3
// Three held peers, last growth at poll 10. The clock jumps by 120 s before poll 11.
// Poll 11: ResetPeer not called, all three Held. With no further growth the resets come
// at poll 54 (1 s per poll before and after, 3 s for the jump), not before.
func TestFailedReadBlocksSending(t *testing.T)
// Peers() fails once: CanSend false for all, Held unchanged, no reset. The next good
// poll restores CanSend.
func TestFailedResetIsRetried(t *testing.T)
// ResetPeer fails at poll 46 and succeeds at poll 47: Held until poll 47; OnRelease
// called once; Released["idle"] == 1.
func TestCountersSurviveReset(t *testing.T)
// rx 500, let go, rx 200 after the reset: Snapshot()[0].RxBytes == 700.
func TestEndpointChanges(t *testing.T)
// Endpoints "", A, A, B, (reset) "", B, C: EndpointChanges ends at 2.
func TestResetIfNotHeld(t *testing.T)
// Not held: ResetPeer called, returns true. Held: not called, returns false.
```

- [ ] **Step 3: Write the failing tracker tests with real WireGuard**

On a `wgtest.Network`, with `PollInterval` 100 ms and `Run` started.

```go
func TestLetGoStopsEverySend(t *testing.T) // IdleTimeout 3 s
// A session with remote keepalive 1 s. Drop both directions. The test dials through the
// device every 200 ms from then on. Within 5 s OnRelease(remote, "idle") is called.
// From that moment on, for 7 s: Sent(gateway, remote) does not change in any field.
func TestOneWayLossHoldsWithoutSending(t *testing.T) // IdleTimeout 8 s
// Drop(gateway, remote) is on before the remote starts, so the remote only ever sends
// initiations (about every 5 s) and never gets an answer. For 12 s after the first one:
// Held is true, CanSend is false, the device's handshake time for the peer stays zero.
```

- [ ] **Step 4: Run them to verify they fail**

Run: `go test ./internal/hold/ ./internal/wgdev/ -count=1`
Expected: FAIL, `ResetPeer` and package `hold` undefined.

- [ ] **Step 5: Implement `ResetPeer` and `tracker.go`**

- [ ] **Step 6: Run them to verify they pass**

Run: `go test ./internal/hold/ ./internal/wgdev/ -race -count=3`
Expected: PASS on all three runs.

- [ ] **Step 7: Commit**

```bash
git add internal/wgdev && git commit -m "feat: reset a peer in the device"
git add internal/hold && git commit -m "feat: hold peers, let go of idle ones and guard sending"
```

### Task 7: The initiation gate

C4. The send guard of Task 6 stops new probes and new connections. It cannot stop the device: 15 s after a probe or a proxied packet went unanswered, wireguard-go starts a handshake by itself (W5), while the pod still holds the peer for up to 45 s. A remote that moved to another server by restarting its interface with a fixed listen port would answer that handshake and be pulled back, and both pods would then keep each other's hold alive. The gate was confirmed in review on 2026-12-10.

**Files:**
- Create: `internal/hold/gate.go`
- Modify: `internal/wgdev/bind.go`, `internal/wgdev/device.go`, `Makefile`
- Test: `internal/hold/gate_test.go`, `internal/wgdev/bind_internal_test.go`, `internal/hold/gate_slow_test.go` (build tag `slow`)

**Interfaces:**
- Consumes: the bind wrapper of Task 2; `hold.Tracker` and `Options.InitiationWindow` (Task 6); `wgtest.Network`.
- Produces:

```go
// wgdev
type Config struct {
	// … as before …
	MayInitiate func(dst netip.AddrPort) bool // nil lets every initiation pass
}
func (d *Device) BlockedInitiations() uint64

// hold
func (t *Tracker) ExpectTakeover(pub wgdev.Key, endpoint netip.AddrPort, until time.Time)
func (t *Tracker) MayInitiate(dst netip.AddrPort) bool
```

Behavior:
- **In the bind:** before `Send`, every buffer that is 148 bytes long and starts with the bytes 1, 0, 0, 0 is a handshake initiation (W7). If `MayInitiate` returns false for the destination, the buffer is left out and counted; `Send` reports success. A destination that does not parse counts as not allowed. Responses, cookies and transport data always pass.
- **`MayInitiate(dst)`** is true in two cases:
  - `dst` is the endpoint the device last reported for a peer whose transport data was seen within `InitiationWindow` on the tracker's clock;
  - `dst` is an endpoint given to `ExpectTakeover` whose `until` is ahead and whose peer has shown no transport data since.
- **Why 12 s:** the device's own handshake comes at least 15 s after the last authenticated packet (W5). The tracker sees a packet at most one poll late and judges at polls, so an initiation can pass until `InitiationWindow + 2 × PollInterval` = 14 s after the last packet. That handshake is therefore always blocked, while a rekey of a working session passes: probes bring transport data every 5 s. `gateway.New` rejects options whose sum is 15 s or more (Task 13).
- **A blocked initiation is not an error.** The device retries after 5 s (W5); for a working session whose remote was quiet for a moment the retry passes.
- **What the gate does not close:** a rekey that falls into the 12 s after a remote moved away still leaves, and so does a handshake right after a process pause, because the tracker's clock then runs behind (C5). Both go into the results as a known rest (Task 17).

- [ ] **Step 1: Write the failing tests**

```go
func TestGateDropsOnlyInitiations(t *testing.T) // wgdev, the wrapper over a recording bind
// MayInitiate returns false. A 148-byte buffer starting 1,0,0,0 is not forwarded and
// BlockedInitiations() == 1. Forwarded unchanged: a 92-byte buffer starting 2,0,0,0;
// a 148-byte buffer starting 4,0,0,0; a 32-byte keepalive. With MayInitiate nil the
// initiation is forwarded.
func TestMayInitiate(t *testing.T) // hold, fake device and clock
// Peer P with endpoint E and transport data at poll 1: MayInitiate(E) is true up to
// poll 13 and false from poll 14. An unknown destination: false.
// ExpectTakeover(Q, F, now+60s): MayInitiate(F) is true; after Q showed transport data
// from endpoint G it is true for G and false for F; for a third peer R with
// ExpectTakeover(R, H, now+2s) it is false from 2 s on.
```

- [ ] **Step 2: Write the failing slow tests**

Default timings (45 s, 1 s, 12 s), `//go:build slow`.

```go
func TestSilentRemoteGetsNoInitiation(t *testing.T)
// A session, then Drop both directions and one dial (an unanswered data packet).
// For the next 40 s: Sent(gateway, remote).Initiation stays 0, and after 20 s
// BlockedInitiations() >= 1.
func TestSilentRemoteGetsInitiationsWithoutGate(t *testing.T)
// The same with MayInitiate nil: Sent(gateway, remote).Initiation >= 1 within 20 s.
// This proves the test above can fail.
func TestRekeyAfterTakeoverPassesTheGate(t *testing.T)
// G1 and remote R (keepalive 15 s) have a session. Close G1; G2 starts with the same
// key, the gate, ExpectTakeover and a takeover for R. After the recovery the test dials
// 10.33.0.5:8080 every 5 s for 135 s: every dial succeeds, and at the end the device's
// handshake time for R is under 60 s old (the gateway's own rekey at 120 s, W6).
```

- [ ] **Step 3: Run them to verify they fail**

Run: `go test ./internal/hold/ ./internal/wgdev/ -count=1`
Expected: FAIL, `MayInitiate` undefined.

- [ ] **Step 4: Implement, and add the make target**

`make test-slow` runs `go test -tags slow ./internal/... -run 'Silent|RekeyAfterTakeover' -count=1 -timeout 10m` (C16).

- [ ] **Step 5: Run them to verify they pass**

Run: `go test ./internal/hold/ ./internal/wgdev/ -race -count=3 && make test-slow`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/wgdev internal/hold Makefile && git commit -m "feat: gate handshake initiations at the bind"
```

### Task 8: Probes per port

The spec's "Health". Call C7.

**Files:**
- Create: `internal/probe/prober.go`
- Test: `internal/probe/prober_test.go` (fakes), `internal/probe/prober_wg_test.go` (real WireGuard)

**Interfaces:**
- Consumes: `sites.Config` (Task 5); `netstack.ErrRefused` (Task 4); `(*hold.Tracker).Held` and `CanSend` (Task 6).
- Produces:

```go
const (
	ReasonTimeout   = "timeout"
	ReasonRefused   = "refused"
	ReasonNoSession = "no-session"
)
type Dialer interface {
	DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
}
type Holder interface {
	Held(pub wgdev.Key) bool
	CanSend(pub wgdev.Key) bool
}
type Options struct {
	Interval         time.Duration // 5 s when zero
	Timeout          time.Duration // 2 s when zero
	FailureThreshold int           // 2 when zero
	Now              func() time.Time
	Logger           *slog.Logger
}
type Result struct {
	Site, Port string
	Peer       wgdev.Key
	Address    netip.Addr
	Probed     bool          // false while the peer is not held
	Passing    bool
	LastReason string        // "" after a success
	LastAt     time.Time
	Duration   time.Duration // of the last successful probe
	Failures   map[string]uint64 // by reason, never reset
}
type Prober struct{ /* unexported */ }
func New(cfg sites.Config, dialer Dialer, holder Holder, opts Options) *Prober
func (p *Prober) Run(ctx context.Context) // looks for due probes every second
func (p *Prober) Tick(ctx context.Context) // runs the due probes and waits for them
func (p *Prober) Passing(pub wgdev.Key, port string) bool
func (p *Prober) Reachable(site, port string) bool // some held peer of the site passes on the port
func (p *Prober) SiteReady(site string) bool       // every port of the site is reachable
func (p *Prober) Snapshot() []Result               // one entry per site, port and peer, in file order
```

One entry exists per site, port and peer. An entry is due when its peer is held and it has no result yet or its last probe started `Interval` ago. A due entry:
- **peer may be sent to:** dials `Address:TargetPort` with `Timeout` and closes the connection at once. Success sets `Passing`. An error that wraps `netstack.ErrRefused` counts as `refused`, every other error as `timeout`.
- **peer held but `CanSend` false:** no dial; a failure with reason `no-session`.
- **`Passing`** turns true on one success and false after `FailureThreshold` failures in a row.

An entry whose peer is not held has `Probed` false and `Passing` false; its failure counts stay. `Run` never starts a second probe for an entry whose probe still runs.

- [ ] **Step 1: Write the failing tests with fakes**

```go
func TestHeldPeerProbedAtOnce(t *testing.T)
// The peer becomes held between two ticks: the next Tick dials 10.33.0.5:8080 although
// the interval has not passed. A tick 1 s later does not dial again; one 5 s later does.
func TestPassingAndThreshold(t *testing.T)
// Results fail, fail: Passing false. ok: true. fail: still true. fail: false.
func TestNoSession(t *testing.T)
// Held, CanSend false: the dialer is never called; Failures["no-session"] grows by one
// per due tick; LastReason is "no-session".
func TestNotHeldIsNotProbed(t *testing.T)
// Not held: the dialer is never called; Probed false; no failure counted. A passing
// entry whose peer is let go has Passing false at the next Tick.
func TestReasons(t *testing.T)
// fmt.Errorf("dial: %w", netstack.ErrRefused) → "refused"; context.DeadlineExceeded →
// "timeout"; errors.New("x") → "timeout".
func TestTimeoutBoundsTheDial(t *testing.T)
// Timeout 100 ms, a dialer that blocks until its context ends: Tick returns within
// 300 ms with reason "timeout".
func TestReachableAndSiteReady(t *testing.T) // Review Focus 5
// Site acme with ports http and alt and peers A and B; site other with one port and
// peer C. http passes on A only, alt on B only: Reachable both, SiteReady("acme").
// alt then fails twice on A and B: Reachable("acme","alt") false, SiteReady("acme")
// false, Reachable("acme","http") true, SiteReady("other") true.
```

- [ ] **Step 2: Write the failing test with real WireGuard**

```go
func TestNoSessionSendsNothing(t *testing.T)
// The one-way-loss setup of Task 6 (IdleTimeout 8 s), with a tracker and a prober
// (Interval 1 s) running for 12 s: Sent(gateway, remote).Initiation == 0 and
// .Transport == 0; the entry's Failures["no-session"] >= 5.
```

- [ ] **Step 3: Run them to verify they fail**

Run: `go test ./internal/probe/ -count=1`
Expected: FAIL, package has no Go files.

- [ ] **Step 4: Implement `prober.go`**

- [ ] **Step 5: Run them to verify they pass**

Run: `go test ./internal/probe/ -race -count=3`
Expected: PASS on all three runs.

- [ ] **Step 6: Commit**

```bash
git add internal/probe && git commit -m "feat: probe every port of every held peer"
```

### Task 9: Proxy

The spec's "Proxy". Call C8.

**Files:**
- Create: `internal/proxy/proxy.go`
- Test: `internal/proxy/proxy_test.go` (a fake dialer onto local TCP servers), `internal/proxy/proxy_wg_test.go` (real WireGuard)

**Interfaces:**
- Consumes: `sites.Config` (Task 5); `wgtest.Network`, `(*wgtest.Remote).ServeEcho` (Task 3).
- Produces:

```go
const (
	ResultOK        = "ok"
	ResultDialError = "dial-error"
	ResultNoPeer    = "no-peer"
	ResultLimit     = "limit"
)
type Dialer interface {
	DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
}
type Selector interface {
	Usable(pub wgdev.Key, port string) bool
}
type Options struct {
	ListenAddr     netip.Addr    // the pod IP
	DialTimeout    time.Duration // 5 s when zero
	MaxConnections int           // 2000 when zero
	Logger         *slog.Logger
}
type Stats struct {
	Site, Port                 string
	Connections                map[string]uint64 // by result
	Active                     int
	BytesToSite, BytesFromSite uint64
}
type Proxy struct{ /* unexported */ }
func New(cfg sites.Config, dialer Dialer, sel Selector, opts Options) *Proxy
func (p *Proxy) Start() error                      // opens every listener, or none
func (p *Proxy) Addr(site, port string) net.Addr   // the listener's address
func (p *Proxy) Abort(pub wgdev.Key)               // closes every connection that runs through the peer
func (p *Proxy) Shutdown(ctx context.Context) error
func (p *Proxy) Snapshot() []Stats                 // one entry per site and port, in file order
```

Behavior:
- **Listeners:** one per site and port on `ListenAddr:GatewayPort`. A gateway port of 0 lets the kernel choose; only tests use that, and `Addr` tells them the port.
- **On accept:** the proxy takes the site's peers in a round-robin order and picks the first for which `Usable` is true. It dials `Address:TargetPort` with `DialTimeout`. On a dial error it tries the next usable peer once, then closes the connection (`dial-error`). Without a usable peer it closes at once and never dials (`no-peer`). Above `MaxConnections` open connections it closes at once (`limit`). A connection that was spliced counts as `ok` when it ends.
- **Splice:** both directions are copied; when one side ends its sending, the other side's write half is closed and the rest still flows. Bytes are counted per direction.
- **`Abort`:** used when the pod lets go of a peer (Review Focus 4). The caller's side is closed at once; nothing more is written towards the peer.
- **`Shutdown`:** closes the listeners, waits until no connection is open or `ctx` ends, then closes the rest and returns `ctx`'s error in that case.

- [ ] **Step 1: Write the failing tests**

```go
func TestSplicesBothDirections(t *testing.T)
// An echo of 64 KiB: every byte returns; Connections["ok"] == 1 after the close;
// BytesToSite == BytesFromSite == 65536; Active is 1 during and 0 after.
func TestRoundRobinOverUsablePeers(t *testing.T)
// Peers A and B usable: 10 connections go 5 and 5. With B not usable: all 10 to A.
func TestRetriesTheNextPeerOnce(t *testing.T)
// Peers A, B, C usable. A's dial fails: B serves, result "ok". A's and B's dials fail:
// the connection is closed, "dial-error" == 1, and the dialer was called exactly twice.
func TestNoUsablePeerClosesAtOnce(t *testing.T)
// No peer usable: the caller reads EOF or a reset within 200 ms; "no-peer" == 1;
// the dialer is never called.
func TestLimit(t *testing.T)
// MaxConnections 2: the third connection is closed within 200 ms, "limit" == 1.
// After one of the two ends, a new connection is served.
func TestHalfClose(t *testing.T)
// The caller sends "ping" and closes its write half; the site then sends 1 MiB:
// the caller reads all of it.
func TestAbortClosesThePeersConnections(t *testing.T) // Review Focus 4
// Two connections through A and one through B, all idle. Abort(A): both of A's return
// an error or EOF on read within 200 ms, and the fake's connections to A are closed.
// B's connection still echoes.
func TestShutdownWaitsThenCloses(t *testing.T)
// One open connection. Shutdown with a 300 ms context: a new connect to the listener is
// refused at once; Shutdown returns context.DeadlineExceeded after about 300 ms and the
// open connection is closed. With no open connection Shutdown returns nil at once.
func TestStartOpensAllOrNothing(t *testing.T)
// The second port's address is already in use: Start returns an error that names the
// site and the port, and the first port's listener is closed again.
func TestProxyThroughTheTunnel(t *testing.T) // proxy_wg_test.go
// A gateway device, a remote with ServeEcho(8080), Usable always true: an echo of
// 1 MiB through the proxy's listener returns every byte.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/proxy/ -count=1`
Expected: FAIL, package has no Go files.

- [ ] **Step 3: Implement `proxy.go`**

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/proxy/ -race -count=3`
Expected: PASS on all three runs.

- [ ] **Step 5: Commit**

```bash
git add internal/proxy && git commit -m "feat: proxy site ports to the held peers"
```

### Task 10: Member Leases

The spec's "Member Leases and cleanup", the Lease half. Call C11.

**Files:**
- Create: `internal/member/member.go`
- Test: `internal/member/member_test.go` (client-go's fake clientset, a fake clock)

**Interfaces:**
- Consumes: `k8s.io/client-go/kubernetes`, `k8s.io/api/coordination/v1`.
- Produces:

```go
const AnnotationNode = "dialin.bluedynamics.eu/node"
func LeaseName(gateway, node string) string // "<gateway>-member-<node>"; above 253 characters cut and given a hash suffix

type Options struct {
	Client    kubernetes.Interface
	Namespace string
	Gateway   string
	Node      string
	Identity  string        // the pod's name
	Duration  time.Duration // 10 s when zero
	Now       func() time.Time
	Logger    *slog.Logger
}
type Membership struct{ /* unexported */ }
func New(opts Options) *Membership
func (m *Membership) Step(ctx context.Context) (recovered bool, err error)
func (m *Membership) Dead() []string // the nodes of the members judged dead, sorted
```

One `Step` renews the pod's own Lease and then reads the gateway's Leases once. The gateway calls it every `memberLease.renewInterval` (Task 13).

- **Own Lease:** created when missing, otherwise updated: `holderIdentity` the pod's name, `leaseDurationSeconds`, `renewTime` now, the labels of Global Constraints, the node name in `AnnotationNode`. A Lease left by the previous pod on this node is taken over.
- **`recovered`:** true when this step's renewal succeeded and the last successful one was at least half the duration ago. The first renewal of a process does not count. The gateway then rewrites its slices, because other pods may have deleted them (Review Focus 2).
- **Dead (C11):** for every other Lease of the gateway the membership remembers when it first saw the current `renewTime`, on its own clock. A member is dead once that is at least the Lease's `leaseDurationSeconds` ago. A changed `renewTime` or `holderIdentity` starts the count again. The timestamps inside a Lease are only compared with each other, never with the local clock.
- **Gap:** when the last successful read is more than half the duration ago, every count starts again at now. After an API outage for every pod, no pod therefore judges another one dead for a renewal it could not have seen.
- A Lease that is gone is forgotten. The pod's own node is never in `Dead`.

- [ ] **Step 1: Write the failing tests**

```go
func TestLeaseCreatedAndRenewed(t *testing.T)
// Step with gateway "main", node "worker-1", identity "main-gateway-x7k2p": the Lease
// "main-member-worker-1" exists with holderIdentity "main-gateway-x7k2p",
// leaseDurationSeconds 10, the label dialin.bluedynamics.eu/gateway=main and the
// annotation dialin.bluedynamics.eu/node=worker-1. A Step 2 s later moves renewTime by 2 s.
func TestTakesOverThePredecessorsLease(t *testing.T)
// The Lease exists with another holderIdentity: Step sets this pod's.
func TestDeadAfterTheDurationWithoutChange(t *testing.T)
// Another member's Lease never changes. Steps every 2 s: Dead() is empty up to 8 s
// after the first sighting and ["worker-2"] from 10 s on. When its renewTime changes,
// Dead() is empty again.
func TestJudgesByItsOwnClock(t *testing.T)
// A Lease whose renewTime lies 1 h in the past but changes at every Step is never dead.
// A Lease whose renewTime lies 1 h ahead and never changes is dead after 10 s.
func TestGapStartsTheCountAgain(t *testing.T) // Review Focus 2
// Another member's Lease does not change. The list fails for 30 s of clock time. At the
// first good Step, and for the next 8 s, Dead() is empty; from 10 s after it on, it is not.
func TestRecoveredAfterALapse(t *testing.T) // Review Focus 2
// The Lease update fails for 6 s, then succeeds: that Step returns recovered true, the
// next one false. A failure of 2 s gives false. The first Step of a new Membership
// gives false.
func TestOtherGatewaysAreIgnored(t *testing.T)
// A Lease with the label of gateway "other" that never changes is never in Dead().
func TestLeaseNameLength(t *testing.T)
// A 250-character node name gives a name of at most 253 characters; two node names
// that differ only in their last character give different names.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/member/ -count=1`
Expected: FAIL, package has no Go files.

- [ ] **Step 3: Implement `member.go`**

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/member/ -race -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/member && git commit -m "feat: add member Leases and the judgement of dead members"
```

### Task 11: EndpointSlices

The spec's "EndpointSlices" and the slice half of "Member Leases and cleanup". Call C12.

**Files:**
- Create: `internal/epslices/slices.go`
- Test: `internal/epslices/slices_test.go` (client-go's fake clientset)

**Interfaces:**
- Consumes: `sites.Port` (Task 5); `k8s.io/api/discovery/v1`.
- Produces:

```go
const (
	LabelGateway = "dialin.bluedynamics.eu/gateway"
	LabelSite    = "dialin.bluedynamics.eu/site"
	ManagedBy    = "dialin.bluedynamics.eu"
)
type Desired struct {
	Site, ServiceName string
	Ports             []sites.Port
	Ready             bool
}
type Options struct {
	Client    kubernetes.Interface
	Namespace string
	Gateway   string
	Node      string
	Zone      string // "" when the node has no zone label
	PodIP     netip.Addr
	Logger    *slog.Logger
}
func Name(serviceName, node string) string // "<serviceName>.<node>"; above 253 characters cut and given a hash suffix
func Build(d Desired, o Options) *discoveryv1.EndpointSlice

type Writer struct{ /* unexported */ }
func NewWriter(o Options) *Writer
func (w *Writer) Sync(ctx context.Context, desired []Desired) error
func (w *Writer) Resync()                           // the next Sync reads the API first
func (w *Writer) DeleteAll(ctx context.Context) error // every slice of this node; for the drain

func DeleteNode(ctx context.Context, o Options, node string) (int, error) // a dead member's slices
func NodeZone(ctx context.Context, client kubernetes.Interface, node, label string) (string, error)
```

- **A slice:** address type IPv4; the four labels of Global Constraints; one endpoint with the pod IP, `nodeName`, `zone` when known, and the conditions `ready` and `serving` both equal to `Desired.Ready`, `terminating` false; one port per site port with its name, its gateway port and protocol TCP. The name uses a dot because service names cannot contain one, so two pairs of service and node never share a name.
- **`Sync`:** makes the API match `desired` for this node: create, update on any difference, delete what is no longer desired. It remembers what it wrote and makes no API call for a slice that did not change. An update that finds the slice gone creates it.
- **Reading first:** the first `Sync` and every `Sync` after `Resync` list the gateway's slices and take over those whose endpoint names this node. A slice a crashed predecessor left is updated or deleted that way (Review Focus 1). `Resync` may be called from another goroutine than `Sync`.
- **`DeleteNode`:** lists the gateway's slices and deletes those whose endpoint names `node`. A slice that is already gone is not an error.
- **`NodeZone`:** the value of the label on the Node; `""` without an error when the label is missing.

- [ ] **Step 1: Write the failing tests**

```go
func TestBuild(t *testing.T)
// Desired{acme, acme, [http 20001→8080, alt 20002→8081], Ready: true} with gateway
// "main", node "worker-1", zone "zone-a", pod IP 10.244.1.7 gives: name "acme.worker-1";
// labels kubernetes.io/service-name=acme,
// endpointslice.kubernetes.io/managed-by=dialin.bluedynamics.eu,
// dialin.bluedynamics.eu/gateway=main, dialin.bluedynamics.eu/site=acme; addressType
// IPv4; one endpoint: addresses [10.244.1.7], nodeName worker-1, zone zone-a, ready
// true, serving true, terminating false; ports [{http 20001 TCP} {alt 20002 TCP}].
// Ready false gives ready false and serving false. An empty zone gives a nil zone.
func TestName(t *testing.T)
// Name("acme-x", "y") != Name("acme", "x-y"). A 63-character service name with a
// 253-character node name gives at most 253 characters, the same on every call, and
// two such node names that differ in their last character give different names.
func TestSyncCreatesUpdatesDeletes(t *testing.T)
// Sync([acme ready]) creates. Sync([acme not ready]) updates. The same Sync again makes
// no API call (counted on the fake). Sync([]) deletes.
func TestFirstSyncTakesOverStaleSlices(t *testing.T) // Review Focus 1
// Before the first Sync the API holds: for gateway "main", "ghost.worker-1" and
// "acme.worker-1" with nodeName worker-1 and pod IP 10.244.1.99, and "acme.worker-2"
// with nodeName worker-2; for gateway "other", "x.worker-1" with nodeName worker-1; and
// one slice with nodeName worker-1 but without the managed-by label. Sync([acme])
// deletes "ghost.worker-1", updates "acme.worker-1" to 10.244.1.7 and touches nothing else.
func TestResyncRestoresADeletedSlice(t *testing.T)
// After Sync([acme]) the test deletes the slice. Sync([acme]) makes no call.
// After Resync(), Sync([acme]) creates it again.
func TestUpdateOfAGoneSliceCreatesIt(t *testing.T)
// The slice is deleted behind the writer; Sync([acme not ready]) ends with the slice
// present and not ready.
func TestDeleteNode(t *testing.T)
// With slices of worker-1 and worker-2 for gateway "main" and one of worker-2 for
// gateway "other": DeleteNode(…, "worker-2") returns 1 and deletes only main's.
func TestDeleteAll(t *testing.T) // after Sync of two sites both slices are gone
func TestNodeZone(t *testing.T)
// A node with topology.kubernetes.io/zone=zone-a → "zone-a". Without the label → "",
// nil. A missing node → an error.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/epslices/ -count=1`
Expected: FAIL, package has no Go files.

- [ ] **Step 3: Implement `slices.go`**

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/epslices/ -race -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/epslices && git commit -m "feat: write the pod's EndpointSlices and clean up dead members"
```

### Task 12: Metrics

The pod rows of the spec's "Monitoring" table. Call C9.

**Files:**
- Create: `internal/metrics/collector.go`
- Test: `internal/metrics/collector_test.go`
- Modify: `go.mod` (`github.com/prometheus/client_golang` becomes a direct dependency)

**Interfaces:**
- Consumes: `hold.State` (Task 6), `probe.Result` (Task 8), `proxy.Stats` (Task 9), `sites.Config` (Task 5).
- Produces:

```go
type Sources struct {
	Gateway, Node      string
	Config             sites.Config
	Hold               func() []hold.State
	Probes             func() []probe.Result
	Proxy              func() []proxy.Stats
	Takeover           func() (seconds float64, done bool)
	BlockedInitiations func() uint64 // nil without Task 7
}
func NewCollector(s Sources) prometheus.Collector
func Names() []string // every metric name the collector can emit, sorted
```

The collector keeps no state: every scrape builds the series from the snapshots. Every series carries `gateway` and `node`; `peer` is the peer's tunnel address.

| Metric | Type | Further labels | Value |
|---|---|---|---|
| `dialin_port_reachable` | gauge | `site`, `port` | 1 when some held peer passes on the port |
| `dialin_port_probe_success` | gauge | `site`, `port`, `peer` | 1 or 0; only while the peer is probed |
| `dialin_port_probe_failures_total` | counter | `site`, `port`, `peer`, `reason` | `Failures[reason]`; only reasons that occurred |
| `dialin_port_probe_duration_seconds` | gauge | `site`, `port`, `peer` | the last successful probe; only after one |
| `dialin_peer_connected` | gauge | `site`, `peer` | 1 when held |
| `dialin_peer_handshake_age_seconds` | gauge | `site`, `peer` | only with a handshake time |
| `dialin_peer_transfer_bytes_total` | counter | `site`, `peer`, `direction` (`rx`, `tx`) | `RxBytes`, `TxBytes` |
| `dialin_peer_endpoint_changes_total` | counter | `site`, `peer` | `EndpointChanges` |
| `dialin_peer_released_total` | counter | `site`, `peer`, `reason` | `Released[reason]`; only reasons that occurred |
| `dialin_proxy_connections_total` | counter | `site`, `port`, `result` | `Connections[result]`; only results that occurred |
| `dialin_proxy_active_connections` | gauge | `site`, `port` | `Active` |
| `dialin_proxy_bytes_total` | counter | `site`, `port`, `direction` (`to-site`, `from-site`) | the byte counts |
| `dialin_gateway_takeover_seconds` | gauge | | start until ready; only once the pod was ready |
| `dialin_gateway_peers` | gauge | | configured peers |
| `dialin_gateway_blocked_initiations_total` | counter | | Task 7's count |

- [ ] **Step 1: Write the failing tests**

```go
func TestNames(t *testing.T)
// Names() equals the fifteen names of the table, sorted. Plan 4's check that dashboards
// and rules use only exported metrics reads this list.
func TestCollect(t *testing.T)
// Gateway "main", node "worker-1", site acme (http, alt) with peers 10.33.0.5 (held,
// handshake 20 s ago, RxBytes 500, TxBytes 300, one endpoint change, Released idle 1)
// and 10.33.0.6 (not held). http passes on .5 after 0.012 s; alt failed twice with
// "refused". Proxy http: ok 3, dial-error 1, active 2, 1000 bytes to the site, 2000 from
// it. Takeover 8.4 s, done. Blocked initiations 2.
// testutil.CollectAndCompare against the full expected text, which contains among others:
//   dialin_port_reachable{gateway="main",node="worker-1",port="alt",site="acme"} 0
//   dialin_port_probe_failures_total{gateway="main",node="worker-1",peer="10.33.0.5",port="alt",reason="refused",site="acme"} 2
//   dialin_peer_connected{gateway="main",node="worker-1",peer="10.33.0.6",site="acme"} 0
//   dialin_peer_transfer_bytes_total{direction="rx",gateway="main",node="worker-1",peer="10.33.0.5",site="acme"} 500
//   dialin_gateway_takeover_seconds{gateway="main",node="worker-1"} 8.4
// and no dialin_port_probe_success series for 10.33.0.6.
func TestLint(t *testing.T) // testutil.CollectAndLint reports no problem
func TestCollectWithoutGate(t *testing.T)
// BlockedInitiations nil: no dialin_gateway_blocked_initiations_total series, no panic.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/metrics/ -count=1`
Expected: FAIL, package has no Go files.

- [ ] **Step 3: Implement `collector.go`**

- [ ] **Step 4: Run them to verify they pass**

Run: `go mod tidy && go test ./internal/metrics/ -race -count=1`
Expected: PASS; `go.mod` lists `github.com/prometheus/client_golang v1.24.0` as direct.

- [ ] **Step 5: Commit**

```bash
git add internal/metrics go.mod go.sum && git commit -m "feat: export the gateway metrics"
```

### Task 13: Gateway orchestration, readiness and status

The packages of Tasks 5 to 12 become one gateway. Calls C10 and C13.

**Files:**
- Create: `internal/gateway/serve.go` (the member loop and the slice loop), `internal/gateway/serve_test.go`
- Modify: `internal/gateway/gateway.go`, `internal/gateway/loops.go`, `internal/gateway/status.go`, `internal/gateway/gateway_test.go`, `internal/gateway/helpers_test.go`, `internal/gateway/export_test.go`
- Delete: `internal/gateway/peers.go`, `internal/gateway/peers_test.go`
- Modify: `cmd/gateway/main.go`, `cmd/gateway/config.go`, `cmd/gateway/config_test.go`
- Modify: `e2e/restart/fixtures.go` (only what the new flags and permissions need; its tests run in Task 16)

**Interfaces:**
- Consumes: everything Tasks 1 to 12 produce.
- Produces:

```go
type Options struct {
	Device wgdev.Config
	Sites  sites.Config // replaces Peers
	Store  addrstate.Store
	Client kubernetes.Interface

	Gateway, Namespace, Node, Pod string
	PodIP                         netip.Addr
	Zone                          string

	Takeover              bool
	TakeoverDeadline      time.Duration // 30 s when zero
	PeerIdleTimeout       time.Duration // 45 s
	HoldPollInterval      time.Duration // 1 s
	InitiationWindow      time.Duration // 12 s
	ProbeInterval         time.Duration // 5 s
	ProbeTimeout          time.Duration // 2 s
	ProbeFailureThreshold int           // 2
	LeaseDuration         time.Duration // 10 s
	LeaseRenewInterval    time.Duration // 2 s
	ProxyDialTimeout      time.Duration // 5 s
	MaxConnections        int           // 2000
	StateInterval         time.Duration // 5 s
	LoadTimeout           time.Duration // 10 s
	LoadAttemptTimeout    time.Duration // 3 s
	Logger                *slog.Logger
}
func New(opts Options) (*Gateway, error)
// also fails on Sites.Validate(Device.Address), a nil Client, an invalid PodIP, and when
// InitiationWindow + 2 × HoldPollInterval is 15 s or more (Task 7)
func (g *Gateway) Collector() prometheus.Collector
func (g *Gateway) ProxyAddr(site, port string) net.Addr // nil before the listeners are open

type PeerStatus struct { // JSON names in lower camel case, as before
	Site          string
	PublicKey     string
	Address       string
	Endpoint      string
	LastHandshake time.Time
	Held, CanSend bool
	Ports         []PortStatus
	ProbeOK       bool      // every port passes; kept for milestone 1's e2e tests
	ProbeAt       time.Time // the latest probe of any port
}
type PortStatus struct {
	Name   string
	OK     bool
	Reason string // the last failure reason, "" when OK
}
```

`Run` in order:
1. Load the address state and list its peers, as in milestone 1. Listed peers are now keyed by public key, not by index.
2. Create the tracker over `Sites.Peers()`, with `OnRelease` calling `proxy.Abort`.
3. Open the device with `MayInitiate: tracker.MayInitiate` and the listed endpoints to watch; add every peer with its `/32`.
4. Call `tracker.ExpectTakeover` for every listed peer.
5. Start the tracker's `Run`, the member loop, the proxy listeners, the prober and the slice loop. They start before readiness, so a recovered site serves at once.
6. Start the takeover and wait for readiness, as after Task 1.
7. After readiness, start the address-state loop.

Details:
- **Proxy selection:** `Usable(pub, port)` is `tracker.CanSend(pub) && prober.Passing(pub, port)`.
- **Member loop:** every `LeaseRenewInterval` one `membership.Step`. If it returns `recovered`, call `writer.Resync()`. Then, in the same pass and from that reading, call `epslices.DeleteNode` for every member that turned dead in this step, and for every dead member once more every 60 s. A failed step deletes nothing.
- **Slice loop:** every second, `writer.Sync` with one `Desired` per site of which the pod holds at least one peer; `Ready` is `prober.SiteReady(site)`. Every 5 minutes it calls `writer.Resync()` first, so a slice deleted behind the pod returns.
- **Takeover probe (C13):** the takeover's `ProbeFunc` dials the peer's address on the first target port of its site, and returns nil as soon as the dial succeeds or the device reports a handshake with the peer that is newer than the pod's start; it checks the latter every 50 ms while the dial runs. A refused dial after a handshake is therefore a recovery.
- **After the takeover:** for every listed peer that ended without recovery, call `tracker.ResetIfNotHeld`, so the endpoint the takeover set is gone and the device cannot go on initiating.
- **Address state:** a peer is written while it is held and its last handshake is under 180 s old; a listed peer stays until its window closes, as in milestone 1.
- **Milestone 1's probe loop goes;** the prober replaces it.

The binary:
- **Flags:** `--config-file` replaces `--peers-file`. New: `--pod-name`, `--pod-ip`, `--zone-label` (default `topology.kubernetes.io/zone`), `--metrics-address` (default `:9090`), `--peer-idle-timeout` (45s), `--probe-failure-threshold` (2), `--lease-duration` (10s), `--lease-renew-interval` (2s), `--proxy-dial-timeout` (5s), `--max-connections` (2000).
- **Checks at start:** no gateway port equals the status port or the metrics port.
- **Client:** `QPS` 50 and `Burst` 100. With client-go's default of 5 requests per second, the slices of 500 sites would take 100 s to write.
- **Zone:** read once with `epslices.NodeZone`, up to three attempts of `apiTimeout`. On an error or a missing label the gateway logs a warning and starts without a zone.
- **Metrics (C10):** a second HTTP server on `--metrics-address` serves `/metrics` from its own registry: the gateway's collector and the Go and process collectors.

The e2e fixtures get: the config file in the ConfigMap instead of the peers file; the environment variables `POD_NAME` and `POD_IP` from the downward API and the new flags; Role rules for `leases` (get, list, create, update) and `endpointslices` (get, list, create, update, delete); a ClusterRole and binding for `nodes` (get).

- [ ] **Step 1: Write the failing tests**

All run a gateway in the test process, with the fake clientset, a `wgtest.Network` and short timings: `HoldPollInterval` 100 ms, `ProbeInterval` 500 ms, `ProbeTimeout` 300 ms, `LeaseRenewInterval` 200 ms, and unless noted `PeerIdleTimeout` 3 s, `InitiationWindow` 1 s and `LeaseDuration` 2 s. Remotes use keepalive 1 s.

```go
func TestServesASiteEndToEnd(t *testing.T)
// Site acme (http → 8080), one remote with ServeEcho(8080). Within 15 s: the slice
// "acme.worker-1" exists with ready true; an echo through ProxyAddr("acme", "http")
// works; Status() lists the peer with Site "acme", Held, CanSend and port http OK; the
// Lease "main-member-worker-1" exists; the collector reports
// dialin_port_reachable{…,site="acme",port="http"} 1.
func TestSliceFollowsTheHold(t *testing.T)
// After Drop in both directions the slice is deleted within 6 s.
func TestStaleSlicesAreRemovedAtStart(t *testing.T) // Review Focus 1
// Before Run the API holds "ghost.worker-1" and "acme.worker-1" for this gateway and
// node with another pod IP. No remote connects. Within 3 s both are gone.
func TestSlicesReturnAfterALeaseLapse(t *testing.T) // Review Focus 2
// A served site. A reactor fails every Lease update for 1.5 s (more than half of the
// 2 s duration); meanwhile the test deletes the slice. Within 3 s after the reactor
// heals the slice is back.
func TestDeadMembersSlicesAreDeleted(t *testing.T)
// The API holds a Lease for node "gone" that never changes with a slice "acme.gone",
// and a Lease for node "alive" that the test renews every 200 ms with a slice
// "acme.alive". Within 6 s "acme.gone" is deleted; "acme.alive" is still there after 8 s.
func TestAPIOutageDeletesNoOthersSlices(t *testing.T) // Review Focus 2
// Leases and slices for the nodes "a" and "b", renewed by the test every 200 ms. A
// reactor fails every Lease read and write for 6 s; the test stops renewing for that
// time and resumes when the reactor heals. After 5 more seconds both slices still exist.
func TestReleaseEndsOpenConnections(t *testing.T) // Review Focus 4
// A caller holds an open echo connection through the proxy. Drop in both directions.
// Within 6 s the caller's read returns an error or EOF. From then on, for 7 s,
// Sent(gateway, remote) does not change although the test opens a new connection to the
// proxy every 200 ms; each of those is closed at once.
func TestNoSessionMeansNoProxying(t *testing.T) // PeerIdleTimeout 8 s
// The one-way-loss setup of Task 6: the remote only ever sends initiations. For 12 s the
// test opens a connection to the proxy every 200 ms: each is closed at once, and
// Sent(gateway, remote) shows Initiation == 0 and Transport == 0 at the end.
func TestOnePortDownTurnsOnlyThatSiteNotReady(t *testing.T) // Review Focus 5
// Sites acme (http → 8080, alt → 8081) and other (http → 8080), one remote each; acme's
// remote serves 8080 only. Within 15 s: the slice of acme has ready false, the slice of
// other ready true, /readyz answers 200, both peers are Held, and acme's port alt
// reports the reason "refused".
func TestRecoveredMeansHeld(t *testing.T) // C13
// A restart with one listed peer whose remote serves no port: the gateway is ready
// within 3 s after the remote's first datagram, with every listed peer recovered.
func TestUnrecoveredListedPeerIsReset(t *testing.T)
// The listed endpoint belongs to a remote with another key, so its datagrams arrive but
// no handshake completes; the window ends 3 s after the start. After the takeover is
// done the device reports no endpoint for the peer, and Sent(gateway, endpoint).Initiation
// does not grow for 7 s.
```

Milestone 1's gateway tests move to `Options.Sites`; their assertions stay.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/gateway/ -count=1`
Expected: FAIL to compile: `Options.Sites` and `ProxyAddr` undefined.

- [ ] **Step 3: Implement the gateway**

- [ ] **Step 4: Implement the binary and adapt the fixtures**

```go
func TestGatewayPortsMustNotHitOwnPorts(t *testing.T) // cmd/gateway/config_test.go
// A config with gateway port 8080 and --status-address :8080, or 9090 and
// --metrics-address :9090, fails at start with an error that names the port.
```

- [ ] **Step 5: Run them to verify they pass**

Run: `go test ./internal/... ./cmd/... -race -count=1 && make lint lint-e2e`
Expected: PASS. Then `go test ./internal/gateway/ -race -count=5`: PASS on all five runs.

- [ ] **Step 6: Commit**

```bash
git add internal/gateway && git commit -m "feat: serve sites from the gateway"
git add cmd/gateway e2e/restart && git commit -m "feat: configure the gateway from a site file and serve metrics"
```

### Task 14: Drain on shutdown

The spec's "Rollouts and outages", the SIGTERM sequence. Call C15, and the last save of C14.

**Files:**
- Create: `internal/gateway/drain.go`, `internal/gateway/drain_test.go`
- Modify: `internal/gateway/gateway.go` (`Run`), `internal/hold/tracker.go`, `internal/hold/tracker_test.go`, `cmd/gateway/main.go`, `cmd/gateway/config.go`, `e2e/restart/fixtures.go`

**Interfaces:**
- Consumes: `(*epslices.Writer).DeleteAll` (Task 11), `(*proxy.Proxy).Shutdown` (Task 9).
- Produces:

```go
// gateway.Options
DrainDelay   time.Duration // 5 s when zero
DrainTimeout time.Duration // 20 s when zero

// hold
func (t *Tracker) ReleaseAll(reason string) // counts one release per held peer and logs it; resets nothing
```

When `Run`'s context ends, in this order:
1. `/readyz` answers 503; milestone 1 never unset readiness, so the gateway gets a draining state. The slice loop stops and `writer.DeleteAll` runs, with a 3 s limit of its own.
2. The gateway waits `DrainDelay`. Listeners, proxy, probes and the tunnels keep working, because the cluster's data plane needs a moment to drop the pod.
3. `proxy.Shutdown` with `DrainTimeout`: no new connections; running ones finish or are closed at the timeout.
4. `tracker.ReleaseAll(hold.ReasonShutdown)`, then one last address-state save, so the next pod on this address finds the newest endpoints. The save is skipped while milestone 1's hold after a failed load applies.
5. The loops stop and the device closes. The member Lease was renewed until here.

The steps use contexts that do not end with `Run`'s context. `Run` returns nil after a clean drain.

The binary gets `--drain-delay` (5s) and `--drain-timeout` (20s). It stops its HTTP servers only after `Run` returned, so `/healthz` and `/metrics` answer during the drain. The fixtures set `terminationGracePeriodSeconds: 30`.

- [ ] **Step 1: Write the failing tests**

With `DrainDelay` 500 ms and `DrainTimeout` 2 s, a served site and one open echo connection.

```go
func TestDrainOrder(t *testing.T)
// Cancel Run's context. Within 300 ms the slice is gone and /readyz answers 503.
// 400 ms after the cancel a new connection through the proxy still echoes. From 700 ms
// on a new connection is refused, and the open one still echoes. The test closes it;
// Run returns nil within 1 s after that.
func TestDrainTimeoutClosesConnections(t *testing.T)
// The connection stays open: Run returns between 2.4 s and 3.5 s after the cancel, and
// the caller's read then returns an error or EOF.
func TestLastSaveAtShutdown(t *testing.T)
// After Run returned, the store's last saved state lists the held peer with its endpoint.
func TestReleaseAllCountsHeldPeers(t *testing.T) // hold
// Two held peers and one that is not: Released["shutdown"] is 1, 1 and 0; ResetPeer is
// never called.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/gateway/ ./internal/hold/ -run 'Drain|LastSave|ReleaseAll' -count=1`
Expected: FAIL, `DrainDelay` and `ReleaseAll` undefined.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/... ./cmd/... -race -count=1 && make lint lint-e2e`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/hold internal/gateway cmd/gateway e2e/restart && git commit -m "feat: drain the gateway on shutdown"
```

### Task 15: Capacity check

The spec's "Capacity target" and risk 4. Call C17. The check is the spec's pass/fail benchmark in the unit-test harness; it is too heavy for `make test`.

**Files:**
- Create: `internal/capacity/doc.go` (the package clause and one comment, so the package exists without the build tag), `internal/capacity/capacity_test.go` (`//go:build capacity`)
- Modify: `Makefile` (`test-capacity`: `go test -tags capacity ./internal/capacity/ -run TestCapacity -count=1 -timeout 15m -v`, without `-race`)

**Interfaces:**
- Consumes: `wgdev`, `hold`, `probe`, `proxy`, `epslices`, `addrstate`, `sites`; `wgtest.Network` and `ServeEcho`.
- Produces: `make test-capacity`, and the numbers Task 17 records.

`TestCapacity` builds one pod's data plane from the packages, not through `gateway.Run`, so it can time single steps:
- 500 sites with 3 peers and 3 ports each: 1,500 peers and 1,500 ports. The proxy listens on `127.0.0.1` with gateway port 0.
- 50 remotes, the first peer of the first 50 sites, each with `ServeEcho` on its three target ports, keepalive 15 s.

It fails unless every line holds, and logs each measured value with `t.Logf`:

| Step | Threshold |
|---|---|
| open the device and add 1,500 peers | under 10 s |
| open 1,500 listeners | succeeds |
| all 50 remotes held and all their 150 entries passing | within 60 s |
| `tracker.Poll` over 1,500 peers, the median of 20 | under 100 ms |
| one `prober.Tick` over the 150 held entries | under 2 s |
| 1,000 echo connections at once, 20 per active site | all established within 15 s |
| each sends and reads 64 KiB blocks for 10 s | no connection fails; the callers read at least 125 MB in total (100 Mbit/s) |
| `json.Marshal` of an address state with 1,500 peers and IPv6 endpoints | under 512 KiB |
| `Writer.Sync` for 500 sites against the fake clientset, then once more | the second makes no API call |

The test skips with a message when the soft limit for open files is below 8,192: it holds about 3,500 sockets.

- [ ] **Step 1: Write the test**

- [ ] **Step 2: Run it**

Run: `make test-capacity`
Expected: PASS. Keep the output for Task 17.

If a threshold fails, do not lower it. Record the number, find the cause with `go test -cpuprofile`, and report to the maintainer when the cause is wireguard-go or gVisor itself: that is risk 4 of the spec.

- [ ] **Step 3: Commit**

```bash
git add internal/capacity Makefile && git commit -m "test: add the capacity check"
```

### Task 16: Data-plane tests in kind

Call C18, the e2e items of finding 13, and Review Focus 3 on a real node.

**Files:**
- Create: `e2e/restart/dataplane_test.go`, `e2e/restart/calls.go` (both `//go:build restart`)
- Modify: `e2e/remote/entrypoint.sh`, `e2e/restart/fixtures.go`, `e2e/restart/restart_test.go`, `e2e/restart/diagnostics.go`, `Makefile`

**Interfaces:**
- Consumes: the gateway image of Tasks 13 and 14; the harness of milestone 1.
- Produces: `make test-dataplane`, `make test-e2e`; `make test-restart` keeps its name.

The remote image gets three optional variables:
- `SITE_BODY` (default `remote site`): the text its HTTP servers answer;
- a second HTTP server on port 8081, always on;
- `ALLOWED_IPS` (default the gateway's tunnel address as `/32`): the allowed IPs of the gateway peer, with a route through `wg0` for each. The isolation test sets `10.33.0.0/24,10.96.0.0/12`, so the remote really sends such packets into the tunnel.

The fixtures become:
- **Config:** site `acme` with the ports `http` (20001 → 8080) and `alt` (20002 → 8081) and the peers A (`10.33.0.5`) and B (`10.33.0.6`).
- **Site Service:** `acme`, ClusterIP, no selector, ports `http` 80 and `alt` 81.
- **Remotes:** A is milestone 1's container `dialin-remote` and dials worker 1 (zone-a), with `SITE_BODY=remote-a` and the `ALLOWED_IPS` above. B is `dialin-remote-b`, dials worker 3 (zone-b), with `SITE_BODY=remote-b`.
- **Caller:** a pod `caller` from the remote image with `command: ["sleep", "infinity"]`, on worker 2. The make targets load the remote image into the cluster.

`calls.go` gives the tests two helpers that run in the caller through `kubectl exec`, as `logCiliumConntrack` does for the agent:
- `call(ctx, url) (body string, err error)`: `wget -q -T 2 -O - <url>`;
- `startCalls(url) (stop func() (ok, failed int, bodies map[string]int))`: a shell loop with one call every 100 ms that appends `ok <body>` or `fail` to a file.

The e2e items of finding 13 are fixed here:
- the control window check looks the peer up by public key, as the main test does, whatever `len(st.Peers)` is;
- the takeover guard checks that the listed public key is the remote's, not only the count;
- `watchStable` reports a status read error as such, not as a failed probe round;
- `waitNewRunningPod` keeps the last `List` error and prints it in its timeout message.

Make targets, each depending on `lint-e2e docker-build-gateway e2e-remote-image` and loading both images:
- `test-restart`: `-run 'TestRestart'`, as before;
- `test-dataplane`: `-run 'TestService|TestIsolation|TestDrain|TestNodeOutage'`, timeout 30 min;
- `test-e2e`: both.

- [ ] **Step 1: Write the tests**

```go
func TestServiceReachesSite(t *testing.T)
// Within 60 s the slices "acme.<worker 1>" and "acme.<worker 3>" exist with ready true,
// zones zone-a and zone-b, and ports http 20001 and alt 20002. 20 calls to http://acme/
// all succeed and return both "remote-a" and "remote-b". A call to http://acme:81/
// succeeds. The metrics of the pod on worker 1 (port 9090) contain
// dialin_port_reachable{…,port="http",site="acme"} 1 and
// dialin_peer_connected{…,peer="10.33.0.5",site="acme"} 1.
func TestIsolation(t *testing.T)
// From remote A's namespace "site": ping -c 2 -W 1 10.33.0.1 succeeds, ping -c 2 -W 1
// 10.33.0.6 fails; nc -z -w 2 to
// 10.33.0.1:20001, to 10.33.0.6:8080 and to 10.96.0.1:443 each fail. Afterwards a call
// to http://acme/ still succeeds.
func TestDrainKeepsCallsWorking(t *testing.T)
// startCalls("http://acme/"). After 5 s delete the gateway pod on worker 1 and wait for
// the new pod to be Ready. Stop the calls 10 s later: failed == 0, and bodies contains
// "remote-b". The slice of worker 1 was deleted within 2 s of the delete call.
func TestNodeOutageStopsCalls(t *testing.T) // Review Focus 3 on a real node
// docker pause <worker 1>. Within 15 s the slice "acme.<worker 1>" is gone. 20 calls
// after that all succeed with "remote-b". After 25 s of pause: docker unpause. Within
// 60 s the slice is back with ready true, and the pod on worker 1 reports peer A as
// held with dialin_peer_released_total for A unchanged: the pause did not make it let go.
```

`TestNodeOutageStopsCalls` unpauses in a `t.Cleanup` as well, so a failed run leaves no frozen node.

- [ ] **Step 2: Run the suite with kindnet**

Run: `make e2e-cluster CNI=kindnet && make test-e2e CNI=kindnet`
Expected: PASS. `TestRestartRecovery` and `TestRestartWithoutTakeover` pass with their bounds of 16 s and 18 s and the control case unchanged, now with the gate, the prober and the slices running.

If a restart test fails only since this plan, the cause is in Tasks 6 to 14; fix it there. Do not change a bound.

- [ ] **Step 3: Commit**

```bash
git add e2e Makefile && git commit -m "test: add data-plane e2e tests in kind"
```

### Task 17: Cilium run, results, spec, gate

**Files:**
- Create: `docs/superpowers/milestones/2026-12-m2-data-plane.md`, `docs/superpowers/plans/p2-carryover-for-plan-3.md`
- Modify: `docs/superpowers/specs/2026-12-09-cloud-dialin-design.md`

- [ ] **Step 1: Run the suite with Cilium's production datapath**

Run: `make e2e-cluster-delete CNI=kindnet && make e2e-cluster CNI=cilium && make test-e2e CNI=cilium`
Expected: `install-cilium.sh` reports its datapath check as passed (kube-proxy replacement, native routing, BPF host routing, BPF masquerading, WireGuard), and every test passes. A run without that check does not count.

If a test fails with Cilium only, stop and report to the maintainer with the diagnostics the harness printed. Do not adapt the test.

- [ ] **Step 2: Run the slow tests and the capacity check once more on the final commit**

Run: `make test-slow test-capacity`
Expected: PASS.

- [ ] **Step 3: Write the results**

`2026-12-m2-data-plane.md`, in the form of the milestone 1 results:
- per CNI and test: passed or failed, and the measured times (slices ready, slice gone after the pause, slice back, failed calls during the drain);
- the `cilium-dbg status` lines the install script checked;
- the restart tests' numbers next to milestone 1's;
- the capacity numbers of Task 15 and the machine they ran on;
- the slow tests' result;
- what the initiation gate does not close (Task 7);
- every deviation from this plan, with its reason.

- [ ] **Step 4: Update the spec**

Only where this plan decided something the spec left open or says differently:
- "Sending only to peers that send transport data": how transport data is told from handshake messages (C2), the 180 s condition (C3), and a paragraph on the initiation gate (C4) with its known rest;
- "Holding a peer": idle time on the pod's own clock (C5);
- "Isolation": TCP and ICMP enter the netstack, UDP does not; the gateway address answers a ping, and ICMP errors from the remote end a dial at once (C6);
- "Health" and "Proxy": one probe state for both (C7); the proxy's limits (C8);
- "Member Leases and cleanup": the dead judgement on the observer's clock (C11); a pod takes over stale slices at start and rewrites its own after a lapse;
- "Address state": the write rate and the last save at shutdown (C14);
- "Rollouts and outages": the drain times (C15);
- "Monitoring": the new metric, the gauge for the probe duration (C9), `node` on `dialin_gateway_peers`, the metrics port (C10);
- "Calls made by Claude (please check)": one line per call C1 to C18 that stands;
- "Left to the builder": remove what is now decided;
- "Risks to verify early": the outcome of risk 4 from the capacity numbers; under risk 6 a note on what the gate changes for a remote that moves by restarting its interface.

- [ ] **Step 5: Write the carry-over for plan 3**

`p2-carryover-for-plan-3.md` lists the items of "Carry-over from milestone 1" that wait for plan 3, the spec items listed below that table, and every review finding of this plan that was deferred, each with file and symbol.

- [ ] **Step 6: Commit, clean up, report**

```bash
git add docs/superpowers && git commit -m "docs: record the data-plane results and update the spec"
make e2e-cluster-delete CNI=cilium
```

Report to the maintainer: the result per CNI, the capacity numbers, the known rest of the gate, and the open decisions listed in the results. Plan 3 is written after this gate.
