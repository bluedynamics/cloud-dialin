# Plan 3: API and controller, implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `DialinGateway` and `DialinSite` objects drive the operator. A controller creates each gateway's objects, accepts sites, allocates their ports, owns the callers' NetworkPolicy and writes all status. Gateway pods follow site changes at run time without interrupting other sites. First, the data plane gets the EndpointSlice and containment work that plan 2 left.

**Architecture:** Plan 2 built the data plane around a static site file. This plan replaces the file with the API and adds the controller:

- `api/v1alpha1`: the two kinds, their schema and CEL rules;
- `internal/validate`: the rules shared by the webhooks, the controller and the gateway pod;
- `internal/webhook`: the validating webhooks;
- `internal/ports`: the port allocator;
- `internal/render`: the objects the controller creates, as pure functions;
- `internal/status`: site and gateway status from address state, member liveness and nodes, as pure functions;
- `internal/controller`: the reconcilers, the member observer and the controller's metrics;
- `internal/source`: the gateway pod's view of the API, the accepted sites as a `sites.Config` and its own node's endpoint.

The data-plane packages (`hold`, `probe`, `proxy`, `metrics`, `epslices`, `member`, `addrstate`, `gateway`) learn to change their configuration at run time.

```mermaid
flowchart LR
    user[User] -- DialinGateway and DialinSite --> api[(Kubernetes API)]
    hook[validating webhooks] -- admit or reject --> api
    ctrl[controller] -- DaemonSet, Services, key Secret, Role, NetworkPolicy, all status --> api
    api -- accepted sites, own endpoint --> pod[gateway pod]
    pod -- EndpointSlices, member Lease, address state --> api
    api -- address state, Leases, slices, Nodes --> ctrl
```

The controller runs as one leader-elected manager with two reconcilers keyed by gateway: one for the gateway's own objects and status, one for all sites of the gateway. A member observer judges member Leases on the controller's clock, as the pods do.

**Tech Stack:** Go 1.27, controller-runtime v0.25.3 (manager, cache, typed webhooks, envtest), kubebuilder CLI v4.16 for scaffolding, controller-gen v0.23.0, client-go v0.37.4, `github.com/prometheus/client_golang` v1.24.0, testify, kind v0.32 with `kindest/node:v1.36.1`, Cilium 1.20.2 via Helm, cert-manager v1.21.1 (e2e only).

**Spec:** [../specs/2026-12-09-cloud-dialin-design.md](../specs/2026-12-09-cloud-dialin-design.md). Read these sections before starting:
- "Design": "Overview", "API", "Ports", "Allowed callers", "Services", "Zones", "Keys", "Security";
- "Gateway data plane": "EndpointSlices", "Member Leases and cleanup", "Address state", the first paragraph of "Restart takeover", "Proxy";
- "Monitoring": the rows with source "controller", and "Diagnosis";
- "Testing": the envtest and E2E layers;
- "Calls made by Claude", the list of plan 2's calls.

Also read [p2-carryover-for-plan-3.md](p2-carryover-for-plan-3.md) and the section "Decisions on these results" of the [plan 2 results](../milestones/2026-12-m2-data-plane.md).

**Preconditions:** stop if one is missing.
1. Plan 2 (branch `feat/p2-data-plane`) is merged into `main`, at `af78bb3` or later.
2. The plan 2 results record the project owner's decisions (section "Decisions on these results").

File references name symbols, not lines: the plan was written against `main` at `af78bb3`. Work in a worktree created at execution time, on branch `feat/p3-api-controller`.

**Place in the sequence:** plan 3 of 4. Plan 4 brings the Helm chart, CI, the Chainsaw suite (zone outage, stickiness scenarios), the Sphinx docs and the UDP receive buffer note. The gate of this plan is Task 20: the e2e tests run against the controller and the CRDs, the new e2e tests pass, all with kube-proxy and with Cilium's production datapath, and milestone 1's restart bounds are unchanged.

## Kubernetes behaviour this plan relies on

Tasks cite these facts by number.

- **K1** RBAC `resourceNames` cannot restrict `create` or `deletecollection`. `list` and `watch` with `resourceNames` are allowed only with a `metadata.name` field selector. An empty `resourceNames` list means every name. ([RBAC](https://kubernetes.io/docs/reference/access-authn-authz/rbac/#referring-to-resources))
- **K2** Escalation prevention: a client may create or update a Role only if it holds every permission the Role grants, in that namespace, or has the `escalate` verb. ([RBAC](https://kubernetes.io/docs/reference/access-authn-authz/rbac/#privilege-escalation-prevention-and-bootstrapping))
- **K3** A namespaced object may only have owners in its own namespace. An owner reference with `blockOwnerDeletion: true` needs update permission on the owner's `finalizers` where `OwnerReferencesPermissionEnforcement` is on, so the pods set owner references without it.
- **K4** "When a pod is isolated for ingress, the only allowed connections into the pod are those from the pod's node and those allowed by the ingress list of some NetworkPolicy." Kubelet probes and anything run on the pod's own node pass without a rule. ([NetworkPolicy](https://kubernetes.io/docs/concepts/services-networking/network-policies/))
- **K5** kind v0.24 and later enforce NetworkPolicies through kube-network-policies, bundled with kindnet. Policies apply to new connections.
- **K6** A label value has at most 63 characters and starts and ends with `[A-Za-z0-9]`.
- **K7** A Service without a selector gets endpoints only from EndpointSlices labelled `kubernetes.io/service-name`. kube-proxy and Cilium match their ports to the Service's ports by name.
- **K8** `DeleteCollection` with a label selector deletes every match in one API call. client-go's fake clientset does not implement it: its `ObjectReaction` (`k8s.io/client-go/testing/fixture.go`) has no case for `DeleteCollectionAction`, so unit tests need a reactor that lists the matches from the tracker and deletes them.
- **K9** CEL in CRD validation has `isIP`, `ip()`, `isCIDR` and `cidr()` (Kubernetes 1.31 and later). A rule over a list needs `maxItems`, and one over a string needs `maxLength`, for the cost estimate.

## Calls made while planning (please check)

The spec, plan 2's results and the carry-over leave these open. Each was decided here without asking; the task in brackets implements it. They continue plan 2's numbering.

- **C19 Order.** Plan 3 opens with the data-plane items of plan 2's results (Tasks 1 to 8), then builds the API and the controller (Tasks 9 to 17), then moves the e2e tests onto them (Tasks 18 to 20).
- **C20 Slices name their pod.** Every slice carries the labels `dialin.bluedynamics.eu/node` and `dialin.bluedynamics.eu/pod`, hashed when longer than a label value may be (K6). A dead member's slices are deleted with one `DeleteCollection` that selects the gateway and the dead Lease's holder pod. A restarted pod has a new name, so its fresh slices are never hit (carry-over item 22). The drain deletes the pod's slices with one call. A starting pod deletes all slices of its node with one call before it writes its own, which removes a crashed predecessor's. The dead-member deletes run on their own goroutine, not on the loop that renews the pod's Lease. The gateway's Role gets the verb `deletecollection`. [Task 2]
- **C21 Readiness waits for the first slice sync.** A pod reports ready only after the takeover and one complete slice sync, so a rollout moves to the next server only when this one is back in its sites' Services. At the client's 50 requests per second, 500 slices take about 10 s; the limits stay. [Task 2]
- **C22 Per-site connection limit.** `DialinSite.spec.maxConnections`, default 200, minimum 1. The pod-wide limit of 2,000 stays. A connection over either limit is closed at once and counted with the result `limit`; the log says which limit it hit. The project owner decided this on 2026-12-11. [Task 3]
- **C23 IP fragments from the tunnel are dropped,** TCP fragments too. TCP on both ends sizes its segments by the tunnel MTU and sets "don't fragment", so a fragment comes only from a broken or hostile remote. One remote can then no longer fill gVisor's reassembly memory, which all peers share (carry-over item 28). [Task 3]
- **C24 Per-peer metric detail can be switched off** per gateway: `spec.metrics.peerDetail`, default true, rendered as `--metrics-peer-detail`. Switched off, the pod exports no series with a `peer` label; the controller's site and peer metrics stay. The capacity check counts the series both ways. [Task 4]
- **C25 Prober scheduling.** `Tick` no longer waits for running probes; each entry has a running flag. Entries are indexed by site. A newly held peer is still probed at once (C7). After that first probe, an entry's next probe comes after a fraction of the interval derived from a hash of the entry, then every interval, so the probes of peers held in the same tick spread out. [Task 5]
- **C26 Configuration at run time.** `Gateway.Apply(sites.Config)` changes what the pod serves while it runs. A peer whose key moves to another site, or whose address changes, is removed and added again, which drops its session. A port whose gateway port changes is closed and opened again. A removed peer is released with reason `removed` before the device removes it. [Tasks 5 to 7]
- **C27 Address state for the controller.** Each peer in the state gets `site`, `held` and `ports` (port name to "passing through this pod"). A change of `held` or of a port result is saved at the next 5 s check. A state keyed by node, for `service.type: LoadBalancer`, is named `<gateway>-node-<node>`. [Task 8]
- **C28 Validation in layers.** The rules live once, in `internal/validate`. The CRD schema and CEL reject format errors (K9). The webhook rejects the cross-object rules. The controller re-checks all of them and sets `Accepted=False`. The gateway pod skips a site that fails them or conflicts with an older one. For the CEL cost estimate a site has at most 16 peers, 32 ports and 32 `allowedFrom` entries. [Tasks 9, 10, 12, 16]
- **C29 Gateway settings are flags.** The controller renders the gateway's settings as flags into the DaemonSet, and the key's public key as a pod-template annotation. Changing either rolls the DaemonSet one server at a time. Only sites change at run time. The pod reads its key Secret once at start. This deviates from the spec's "the pod watches its `DialinGateway` … and its key Secret"; the spec is updated in Task 20. [Tasks 11, 16]
- **C30 The pod's own endpoint comes from the gateway's status.** The controller writes `status.endpoints` from the Nodes: address, zone, and a new `duplicateAddress` flag. The pod reads its node's entry and does not read Nodes, so it needs no cluster-scoped permission. At start it waits until its node's entry exists, and with `service.type: NodePort` until that entry has an address. A pod whose status entry exists starts without the controller. A running pod watches its entry. When the entry's address, zone or `duplicateAddress` changes, the pod drains and exits, and its next start uses the new values. A start after an address change finds no address state under the new name and so has no takeover; address changes are rare. This deviates from the spec's "read Nodes … for its own topology". [Tasks 11, 16]
- **C31 Port allocation.** One reconcile handles all sites of a gateway and keeps the gateway's allocation in memory, seeded from the sites' status and, where that lacks a port, from the site's EndpointSlices. Each (site, port name) without an allocation gets the lowest free port of the range, in the order site creation time, site name, port order. An allocation stays while its port exists, also after a range change. When the range is exhausted, the site gets `Accepted=False` with reason `PortRangeExhausted`. The range must not contain 8080 or 9090, the pod's own ports. [Tasks 10, 12]
- **C32 Names.** The DaemonSet, ServiceAccount, Role and RoleBinding are named `<gateway>-gateway`. The UDP Service, the NetworkPolicy and the generated key Secret keep the spec's names: `<gateway>-wireguard`, `<gateway>-callers` and `<gateway>-key`. [Task 11]
- **C33 Conditions.** A gateway is `Ready` when its key is ready and at least one member is alive. Its `Degraded` reasons are `DuplicateAddress`, `ZoneLabelMissing` and the new `MemberDown`. A site's conditions follow the spec's "Diagnosis". `Degraded=True` (`PeerMissing`) means some but not all peers are connected. `ZoneRedundant=False` (`SingleZone`) means the connected peers span fewer than two zones. All reasons are listed in Task 9. [Tasks 9, 15]
- **C34 Cleanup and owners.** The controller deletes a member Lease once it has expired and its node no longer exists or no longer matches the gateway's `nodeSelector`. It deletes an address-state ConfigMap when no gateway node has its address (or its node, when keyed by node) and its recorded node is no longer a gateway node. The pods set owner references (K3): on their Lease and state ConfigMaps to the `DialinGateway`, on slices to the `DialinSite`. Deleting a gateway or a site then removes them. [Tasks 14, 16]
- **C35 Webhook certificates in the e2e cluster** come from cert-manager v1.21.1 through kubebuilder's `config/certmanager` overlay, as in cloud-vinyl. The Helm chart of plan 4 makes the same choice. [Tasks 17, 18]
- **C36 The e2e control case without the takeover** scales the controller to 0 replicas and patches the DaemonSet's `--takeover=false`, then scales the controller back. The API gets no field for it. [Task 18]
- **C37 Events come from the controller only.** The gateway pod has no conditions of its own. [Task 15]
- **C38 The controller's metrics carry `namespace`,** because one controller serves gateways in every namespace and names may repeat. The pod's metrics get the namespace from the scrape target, as before. [Task 15]
- **C39 The e2e harness reads a pod's `/status` and `/metrics` from the pod's own node** (`docker exec <node> curl`). Once the NetworkPolicy is on, the API server's pod proxy, which the harness uses today, is refused; the pod's own node is always admitted (K4). [Task 18]

## Carry-over from plan 2

Every item of [p2-carryover-for-plan-3.md](p2-carryover-for-plan-3.md) has a task here or a reason to wait.

| Item | Where |
|---|---|
| M1: informer sync before the watch list | Task 16 |
| M1: duplicate tunnel addresses for dynamic peers | Tasks 10, 12, 16 |
| M1: narrow the Role to the gateway's ConfigMap names | Task 11 |
| M1: `/status` without authentication | Task 13: the NetworkPolicy opens no rule for 8080 (K4) |
| Spec: owner references on slices, release reason `removed`, sites not `Accepted` | Tasks 5, 7, 16 |
| Spec: probe results in the address state | Task 8 |
| Spec: state keyed by node, waiting for the public address, `DuplicateAddress` | Tasks 8, 11, 16 |
| Spec: Kubernetes Events | Task 15 |
| Spec: deleting expired member Leases | Task 14 |
| Spec: per-site connection limit | Task 3 |
| Spec: the static site file (C1) | Task 16 removes it |
| Open: what the initiation gate does not close | plan 4: the stickiness scenarios measure it |
| Open: round-robin skew | stays parked: sites have one to three peers |
| Open: IPv6 tunnel addresses | moot: the CRD admits IPv4 peer addresses only (Task 9) |
| Open: `transfer_bytes_total{tx}` includes blocked initiations | stays, the help text says so |
| Open: commit trailers of Tasks 2, 5 and 8 | the rewrite for the public push |
| 1 `deviceHealthy` write lock | Task 7 |
| 2, 3, 6 gateway file sizes, test leftovers, placement of `loop` | Task 7 |
| 4 shared device read in the recovery probes | stays: needs the check that `ErrRefused` cannot arise locally |
| 5 commit split in Task 14 | the rewrite for the public push |
| 7 a second signal during the drain | Task 16 |
| 8, 9 gate tests | plan 4: CI runs `make test-slow` |
| 10 endpoint parsing duplicated | stays, cosmetic |
| 11 dial error dropped | Task 5 |
| 12 missing prober tests | Tasks 1 and 5 |
| 13, 14 one slow probe delays all, scans and bursts | Task 5 (C25) |
| 15, 16 missing proxy tests, free-port race | Task 1 |
| 17 a node twice in `Dead()` | Task 2 |
| 18, 19 missing member and slice-writer tests | Task 1 |
| 20 writer polish | Task 2 |
| 21, 22 slice API calls, dead-member delete of fresh slices | Task 2 (C20, C21) |
| 23 metric test and guards | Task 4 |
| 24 metric cardinality | Task 4 (C24) |
| 25, 26, 27 wgdev test output, bind reopen, forbidigo scope | stay open: plan 3 does not change `internal/wgdev` |
| 28 shared reassembly memory | Task 3 (C23) |
| 29, 30 `sites.Parse` polish and tests | moot: Task 16 removes `Parse` |
| 31 gateway ports below 1024 | Task 10: the port range starts at 1024 or above |
| 32 renew interval of 0 s or less | Task 16 |
| 33 the webhook validates the Lease fields like the gateway | Task 10 |
| 34 default logger differs between packages | stays, cosmetic |
| 35 capacity harness polish | Task 4 |
| 36 `make test-slow` also runs a fast test | Task 1 |
| 37 e2e polish | Task 18 |
| 38 long lines in the spec | Task 20 |
| 39 the pod's UDP receive buffer | plan 4: Sphinx documentation |

## Global Constraints

- **Module and versions:** module `github.com/bluedynamics/cloud-dialin`, `go 1.27.0`, controller-runtime v0.25.3, `k8s.io/*` v0.37.4, golangci-lint v2.16.0, controller-gen v0.23.0, kubebuilder layout `go.kubebuilder.io/v4` (see `PROJECT`). New direct dependencies only from the `k8s.io`, `sigs.k8s.io` and `github.com/prometheus` modules `go.mod` already lists.
- **WireGuard:** `golang.zx2c4.com/wireguard` stays at `v0.0.0-20261024220952-b3bc704ef0ee`. Never import `golang.zx2c4.com/wireguard/tun/netstack`; use `internal/netstack`.
- **API:** group `dialin.bluedynamics.eu`, version `v1alpha1`, kinds `DialinGateway` (short name `dgw`) and `DialinSite` (`dsite`), both namespaced, category `dialin`. A site references a gateway in its own namespace.
- **Defaults** (the spec's API section): `zoneLabel: topology.kubernetes.io/zone`; `service.type: NodePort`, `service.nodePort: 31820`; `forwardPortRange` 20000 to 29999; `peerIdleTimeout: 45s`; `probe` 5s, 2s, 2; `memberLease` 10s, 2s; `networkPolicy.enabled: true`; `metrics.peerDetail: true`; site `maxConnections: 200`, port `protocol: TCP`.
- **Unit tests:** `testing` with testify `require` and `assert`; no Ginkgo. `make test` runs with `-race` and with envtest's API server (it already sets `KUBEBUILDER_ASSETS`). A wait for a tunnel is at least `wgtest.SessionTimeout` (10 s). A test waits for `wgtest.WaitForSession` before it dials from the gateway side. No fixed sleep stands in for a condition; use `require.Eventually` or `require.Never`. Tests against envtest start one environment per package in `TestMain` (Task 9's helper).
- **Generated files:** after a change under `api/` or of RBAC or webhook markers, run `make manifests generate` and commit the generated files with the change.
- **Gates before every commit:** `make lint lint-e2e test`.
- **Gateway pod:** non-root, read-only root filesystem, `allowPrivilegeEscalation: false`, all capabilities dropped, `RuntimeDefault` seccomp, no `hostNetwork`. Image `ghcr.io/bluedynamics/cloud-dialin-gateway:dev` from `gcr.io/distroless/static:nonroot`. Ports: 51820/UDP WireGuard, 8080 status and health, 9090 metrics.
- **Controller:** leader election on, ID `dialin.bluedynamics.eu`. Image `ghcr.io/bluedynamics/cloud-dialin-controller:dev`. One replica in the e2e cluster.
- **UDP Service:** WireGuard port in the pod 51820, NodePort 31820 by default, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`.
- **Addresses in tests and examples:** tunnel `10.33.0.1/24`; peers `10.33.0.5`, `10.33.0.6` and `10.33.0.7`; site `acme` with port `http` (Service port 80, target port 8080) and port `alt` (81, 8081); a second site `other`. With the default range the controller allocates `http` 20000 and `alt` 20001 to `acme` when it is the first site.
- **Timers:** as in plan 2 (remote keepalive 15 s; `peerIdleTimeout` 45 s; hold poll 1 s; initiation window 12 s; session 180 s; probe 5 s, 2 s, 2; takeover 30 s; member Lease 10 s, 2 s; address state 5 s, handshake-only 30 s; slices sync 1 s, resync 5 min; proxy dial 5 s, 2,000 connections; drain 5 s, 20 s, grace period 30 s). New: the controller's member observer reads every `memberLease.renewInterval`; it deletes a dead member's slices again every 60 s.
- **Never start a handshake:** a pod sends a handshake initiation only in the restart takeover or to a peer that sends it transport data. No peer gets an endpoint from configuration.
- **Labels:** `dialin.bluedynamics.eu/gateway: <gateway>` on everything of a gateway; `dialin.bluedynamics.eu/site: <site>` on a site's Service and slices; slices also carry `kubernetes.io/service-name`, `endpointslice.kubernetes.io/managed-by: dialin.bluedynamics.eu`, `dialin.bluedynamics.eu/node` and `dialin.bluedynamics.eu/pod` (C20). Objects the controller creates carry `app.kubernetes.io/managed-by: cloud-dialin`; gateway pods also `app.kubernetes.io/name: cloud-dialin-gateway` and `app.kubernetes.io/instance: <gateway>`.
- **Logs:** structured JSON through `slog` in the gateway; the controller uses controller-runtime's logr with the same keys: `site`, `port`, `peer` (public key), `address` (tunnel address), `node`, `reason`, `error`, plus `gateway` and `namespace` in the controller. A private key never reaches a log, an Event or a status.
- **kind:** only one cluster exists at a time (this host has `fs.inotify.max_user_instances=256`).
- **Cilium variant:** the production datapath that `e2e/setup/install-cilium.sh` sets and checks. A run whose check did not pass does not count.
- **e2e bounds:** milestone 1's bounds (first datagram within 16 s, recovery within 18 s) and its control case are never loosened.
- **Docs:** nothing under `docs/sources/` changes; that is plan 4. The spec changes only in Task 20. Records go to `docs/superpowers/`. Diagrams are Mermaid.
- **Language and commits:**
  - code, comments and logs in English;
  - structural and behavioural changes go into separate commits, structural first;
  - commits: `type: subject`, a short body, and an `Assisted-by:` trailer naming the model(s); no `Co-Authored-By`;
  - the commit commands below show only the subject line; every commit adds the body and the trailer.

## Review Focus

1. **Two sites claim the same peer key or tunnel address,** because the webhook was off or both were created at once. The older site stays served, the newer one gets `Accepted=False` naming the older one, and no gateway pod configures the key twice (tests in Tasks 10, 12 and 16).
2. **A site is changed or deleted while callers hold open connections to another site.** Nothing of the other site is interrupted: no connection ends, no handshake restarts, no call fails (tests in Tasks 7 and 19).
3. **The controller is down while gateway pods restart,** for example because it ran in a failed zone. A pod whose node already has an entry in the gateway's status starts, takes its tunnels back and serves without the controller (test in Task 16).
4. **A pod with hundreds of sites drains, dies or starts while the API server answers slowly.** Its slices are gone within the drain's 3 s, a dead member's slices go with one call, and no Lease renewal waits for slice calls (tests in Task 2).
5. **A site's status or the controller's memory is lost,** for example after a status wipe or a leader change. The port allocations come back from the EndpointSlices unchanged, so no caller sees a port move (test in Task 12).

---

### Task 1: Pin the packages plan 3 changes

Carry-over items 12 (in part), 15, 16, 18, 19 and 36. Tests only, before Tasks 2 to 7 change these packages. Where a test shows that the code contradicts the spec, the test asserts the spec, and the fix goes into its own `fix:` commit with that test.

**Files:**
- Modify: `internal/proxy/proxy_test.go`, `internal/member/member_test.go`, `internal/epslices/slices_test.go`, `internal/probe/prober_test.go`, `Makefile`

**Interfaces:**
- Consumes: the packages as they are on `main`.
- Produces: nothing new.

- [ ] **Step 1: Write the tests**

```go
// internal/proxy (item 15)
func TestMaxConnectionsCountsAllSites(t *testing.T)    // MaxConnections 3: two on acme, one on other; a fourth on either is closed at once with result "limit"
func TestRoundRobinIsSharedAcrossPorts(t *testing.T)   // two held peers; connections alternate peers across http and alt alike
func TestSnapshotOrder(t *testing.T)                   // Snapshot lists sites, then ports, in configuration order
func TestShutdownCancelsADialingConnection(t *testing.T) // a dial blocked in the dialer ends when Shutdown's context ends
func TestAbortDuringRetry(t *testing.T)                // the first dial fails, Abort of the second peer arrives before the retry: the caller's connection is closed, nothing dials the aborted peer
func TestHalfCloseIsForwarded(t *testing.T)            // the caller closes its write side: the remote reads EOF and can still answer
// TestStartOpensAllOrNothing (item 16): occupy the second port with a listener the test keeps open, instead of picking a free port and hoping
// internal/member (item 18)
func TestHolderChangeKeepsMemberAlive(t *testing.T)    // same renewTime, new holder: alive
func TestGoneLeaseIsNotDead(t *testing.T)
func TestOwnNodeIsNeverDead(t *testing.T)
func TestCreatedLeaseFields(t *testing.T)              // name, holder, duration, labels, node annotation
func TestLeaseNameCutEndsAlphanumeric(t *testing.T)    // a cut that would end in "." or "-" does not
func TestReadFailureWarnsOnce(t *testing.T)
func TestDeadIsSafeDuringStep(t *testing.T)            // Dead() called in a loop while Step runs, under -race
// replace the ReactionChain[1:] manipulation with a PrependReactor helper
// internal/epslices (item 19)
func TestUpdateConflictRetriesAtNextSync(t *testing.T) // asserts what Writer.write does on Conflict; the next Sync writes the slice
func TestCreateAlreadyExists(t *testing.T)             // an unmanaged slice with the desired name: Sync returns an error naming it, every time
func TestSyncJoinsPartialFailures(t *testing.T)        // two sites fail, one succeeds: the error names both, the third slice exists
func TestUpdateSendsRememberedResourceVersion(t *testing.T)
func TestUpdateStepVerbs(t *testing.T)                 // a changed slice is written with one update, no get
func TestSyncAfterResyncReadsFirst(t *testing.T)
// internal/probe (item 12, the parts Task 5 does not rewrite)
func TestTransitionsAreLogged(t *testing.T)            // Info on pass to fail and on fail to pass, with site, port, peer, reason
func TestDurationOfASuccess(t *testing.T)              // Result.Duration > 0 after a success, kept after a failure
func TestFailureCountsSurviveARelease(t *testing.T)
func TestRunEndsWithItsContext(t *testing.T)
```

`Makefile`, `test-slow` (item 36): `-run '^(TestSilentRemote|TestRekeyAfterTakeover)'`, which no longer matches `TestSilentPeerDoesNotBlockOthers` of `internal/takeover`.

- [ ] **Step 2: Run them**

Run: `go test ./internal/proxy/ ./internal/member/ ./internal/epslices/ ./internal/probe/ -race -count=3`
Expected: PASS, or a FAIL that shows a contradiction with the spec (fix commit, see above).

- [ ] **Step 3: Commit**

```bash
git add internal/proxy internal/member internal/epslices internal/probe Makefile && git commit -m "test: pin the proxy, member, slice and probe behaviour before plan 3"
```

### Task 2: EndpointSlices per pod

C20 and C21; carry-over items 17, 20, 21 and 22.

**Files:**
- Modify: `internal/epslices/slices.go`, `internal/epslices/slices_test.go`, `internal/member/member.go`, `internal/member/member_test.go`, `internal/gateway/serve.go`, `internal/gateway/drain.go`, `internal/gateway/gateway.go`, `internal/gateway/status.go`, `internal/gateway/serve_test.go`, `internal/gateway/drain_test.go`, `internal/gateway/helpers_test.go`, `e2e/restart/fixtures.go` (the Role gets `deletecollection`), `Makefile` (`test-capacity` gets `KUBEBUILDER_ASSETS`)
- Create: `internal/epslices/labels.go`, `internal/epslices/labels_test.go`, `internal/capacity/slices_test.go`

**Interfaces:**
- Consumes: `epslices.Writer`, `member.Membership`, `gateway.Gateway`.
- Produces:

```go
// epslices
const (
	LabelNode = "dialin.bluedynamics.eu/node"
	LabelPod  = "dialin.bluedynamics.eu/pod"
)
// LabelValue returns s when it is a valid label value. Otherwise it returns its first
// 50 characters, cut back to end alphanumeric, then "-" and the first 12 hex digits of
// the SHA-256 of s.
func LabelValue(s string) string
type Options struct { /* as before, plus */ Pod string }
// DeletePod deletes the gateway's slices labelled with pod, in one DeleteCollection.
// It replaces DeleteNode.
func DeletePod(ctx context.Context, o Options, pod string) error
// Writer: the first Sync deletes every slice of the gateway labelled with this node,
// in one DeleteCollection, before it creates any. DeleteAll is one DeleteCollection
// for this pod's slices.

// member
type Member struct{ Node, Holder string }
func (m *Membership) Dead() []Member // one entry per (node, holder), each at most once
```

Build sets both new labels through `LabelValue`. The gateway passes its pod name as `Options.Pod`. Its member loop hands newly dead members, and every 60 s the still-dead ones, to a cleanup goroutine through a buffered channel that never blocks the loop. The cleanup goroutine calls `DeletePod` with the member's holder. Readiness (`Status.Ready`, `/readyz`) requires that the takeover is done and that one `Writer.Sync` after it returned without error (C21). Item 20 in the same change: one accessor for the slice client, and no "deleted endpoint slice" log on NotFound.

Unit tests use a `deleteCollectionReactor` helper (K8) that lists the matches from the fake's tracker and deletes them. It lives in `internal/epslices/slices_test.go`, with a copy in `internal/gateway/helpers_test.go`.

- [ ] **Step 1: Write the failing tests**

```go
func TestLabelValue(t *testing.T) // epslices
// "worker-1" unchanged; a 70-character node name gives 63 characters or fewer, valid, stable,
// different for two names that share their first 60 characters; a name whose 50th character
// is "." does not end in "."
func TestSlicesNameNodeAndPod(t *testing.T)          // Build sets LabelNode and LabelPod
func TestDeletePodSparesOtherPods(t *testing.T)
// slices of pods "gw-old" and "gw-new" on the same node: DeletePod(..., "gw-old") is one
// DeleteCollection call (counted by a reactor) and leaves gw-new's slices
func TestFirstSyncClearsTheNode(t *testing.T)
// slices of this node from pod "gw-old" and of another node: the first Sync deletes the
// first ones in one call, then creates its own; the other node's slice stays
func TestDeleteAllIsOneCall(t *testing.T)
func TestDeadListsEachMemberOnce(t *testing.T)      // member: two Leases naming the same node and holder give one entry (item 17)
func TestDeadMemberDeletesDoNotDelayRenewal(t *testing.T) // gateway
// a reactor delays every DeleteCollection by 3 s; a dead member appears: the own Lease is
// still renewed at least every 400 ms (LeaseRenewInterval 200 ms) during the delete
func TestRestartedPodKeepsItsSlices(t *testing.T)   // gateway, Review Focus 4
// the Lease "main-member-worker-1" was held by "gw-old" and is judged dead by another pod;
// meanwhile this pod ("gw-new") on worker-1 serves acme: its slice "acme.worker-1" exists
// 10 s later, and no write of it was needed after the first
func TestReadyWaitsForTheFirstSliceSync(t *testing.T) // gateway
// a reactor fails every slice create; the takeover is done: /readyz answers 503 for 3 s;
// the reactor heals: /readyz answers 200 within 2 s
```

`internal/capacity/slices_test.go`, build tag `capacity`, against envtest's API server (Review Focus 4):

```go
func TestSliceCallsAtTheTarget(t *testing.T)
// a Writer with the gateway's client limits (QPS 50, burst 100):
// - the first Sync of 500 sites writes 500 slices within 15 s (logged);
// - DeleteAll removes them within 3 s;
// - 500 slices of another pod go with one DeletePod within 3 s.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/epslices/ ./internal/member/ ./internal/gateway/ -count=1`
Expected: FAIL to compile: `LabelValue`, `DeletePod` and `Member` undefined.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test && make test-capacity`
Expected: PASS; the slice check logs its three times.

- [ ] **Step 5: Commit**

```bash
git add internal/epslices internal/member internal/gateway internal/capacity e2e/restart Makefile && git commit -m "feat: delete slices per pod with one call and gate readiness on them"
```

### Task 3: Containment per site and per packet

C22 and C23; carry-over item 28.

**Files:**
- Modify: `internal/sites/sites.go`, `internal/sites/sites_test.go`, `internal/proxy/proxy.go`, `internal/proxy/proxy_test.go`, `internal/netstack/tun.go`, `internal/netstack/tun_test.go`

**Interfaces:**
- Consumes: `proxy.Proxy` (`admit`, `release`), `netstack` `accepted`.
- Produces:

```go
// sites
const DefaultMaxConnections = 200
type Site struct { /* as before, plus */ MaxConnections int } // 0 means DefaultMaxConnections
```

The static file gets the optional field `maxConnections`. The proxy counts active connections per site next to its pod-wide count. A connection over the site's limit or the pod's limit is closed at once with result `limit`, and the Debug log names the limit (`limit=site` or `limit=pod`). `accepted` drops every IPv4 packet with "more fragments" set or a fragment offset other than 0, before it looks at the protocol.

- [ ] **Step 1: Write the failing tests**

```go
func TestSiteLimit(t *testing.T)
// acme MaxConnections 3, other unlimited: three open echo connections to acme; a fourth is
// closed at once and counted "limit"; a connection to other echoes; closing one of acme's
// frees its place: the next one to acme echoes
func TestSiteLimitDefault(t *testing.T)       // MaxConnections 0: 200 open, the 201st is refused
func TestPodLimitStillApplies(t *testing.T)   // pod limit 4, site limits 10: the fifth connection over two sites is refused
func TestWriteDropsFragments(t *testing.T)    // netstack, table: a TCP packet with MF, one with offset 8, one with both; none reaches the stack
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/proxy/ ./internal/netstack/ -run 'Limit|Fragments' -count=1`
Expected: FAIL to compile: `MaxConnections` undefined.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sites internal/proxy && git commit -m "feat: limit connections per site"
git add internal/netstack && git commit -m "fix: drop all IP fragments from the tunnel"
```

### Task 4: Metric series

C24; carry-over items 23, 24 and 35.

**Files:**
- Modify: `internal/metrics/collector.go`, `internal/metrics/collector_test.go`, `internal/gateway/gateway.go`, `cmd/gateway/config.go`, `cmd/gateway/config_test.go`, `internal/capacity/capacity_test.go`, `internal/wgtest/network.go`

**Interfaces:**
- Consumes: `metrics.Sources`.
- Produces:

```go
// metrics
type Sources struct { /* as before, plus */ NoPeerDetail bool }
// gateway
type Options struct { /* as before, plus */ NoPeerMetrics bool }
// cmd/gateway: --metrics-peer-detail (default true); false sets NoPeerMetrics
```

With `NoPeerDetail` the collector skips every metric with a `peer` label: `dialin_port_probe_success`, `dialin_port_probe_failures_total`, `dialin_port_probe_duration_seconds`, `dialin_peer_connected`, `dialin_peer_handshake_age_seconds`, `dialin_peer_transfer_bytes_total`, `dialin_peer_endpoint_changes_total`, `dialin_peer_released_total`. Item 23: `TestNames` asserts the full list of names; the handshake age is clamped at 0; the nil-source guards get tests. Item 35: `NewNetworkWithInbox` treats a size of 0 or less as the default size; a comment states the harness inbox's memory (about 3 MB per socket); the hold step's `Eventually` timeout is at least 1 s.

- [ ] **Step 1: Write the failing tests**

```go
func TestNames(t *testing.T)                   // the full sorted list of names
func TestNoPeerDetail(t *testing.T)            // a served site: no series with a peer label; dialin_port_reachable and dialin_proxy_* remain
func TestHandshakeAgeNeverNegative(t *testing.T) // a handshake time in the future gives 0
func TestNilSources(t *testing.T)              // every Sources func nil: Collect emits only the pod's series and does not panic
func TestPeerDetailFlag(t *testing.T)          // cmd/gateway: --metrics-peer-detail=false sets NoPeerMetrics
```

`internal/capacity/capacity_test.go`: at the end of `TestCapacity`, gather the collector once with peer detail and once without, log both series counts and the estimate of the carry-over (24,000 to 46,500 with detail), and require at most 46,500 with detail and at most 12,100 without.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/metrics/ ./cmd/gateway/ -count=1`
Expected: FAIL to compile: `NoPeerDetail` undefined.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test && make test-capacity`
Expected: PASS; the capacity log shows both series counts.

- [ ] **Step 5: Commit**

```bash
git add internal/metrics internal/gateway cmd/gateway internal/capacity internal/wgtest && git commit -m "feat: count the metric series and let a gateway drop the per-peer ones"
```

### Task 5: Hold tracker and prober take configuration changes

C25 and part of C26; carry-over items 11, 12 (rest), 13 and 14.

**Files:**
- Modify: `internal/hold/tracker.go`, `internal/hold/tracker_test.go`, `internal/probe/prober.go`, `internal/probe/prober_test.go`

**Interfaces:**
- Consumes: `hold.Tracker`, `probe.Prober`.
- Produces:

```go
// hold
// SetPeers makes peers the tracked set. A new peer starts not held. A peer that is no
// longer listed is forgotten; if it was held, SetPeers counts one release with
// ReasonRemoved, logs it and calls OnRelease before it returns. Peers that stay keep
// their state. Poll ignores device peers that are not tracked.
func (t *Tracker) SetPeers(peers []Peer)

// probe
// SetConfig makes cfg the probed configuration. Entries (site, port, peer) that stay
// keep their state, new ones start unprobed, removed ones are dropped.
func (p *Prober) SetConfig(cfg sites.Config)
```

`Tick` starts the probes that are due and returns without waiting for them; an entry with a running probe is not started again. `Reachable` and `SiteReady` use an index by site. After an entry's first probe, its next one is due after `hash(site, port, peer) mod Interval`, then every `Interval` (C25). `Prober.dial` logs the error of a failed probe with the key `error` (item 11).

- [ ] **Step 1: Write the failing tests**

```go
func TestSetPeersAddsAndRemoves(t *testing.T) // hold
// a held peer is removed: Released["removed"] 1, OnRelease called with ReasonRemoved, CanSend
// false and MayInitiate false for its endpoint at once; an added peer turns held after its
// remote's traffic
func TestSetPeersKeepsStayingPeers(t *testing.T) // a held peer that stays keeps Held and LastTransport
func TestSetConfigKeepsStates(t *testing.T)      // probe: a passing entry that stays still passes, unprobed in between
func TestSetConfigDropsRemoved(t *testing.T)     // a removed port: Reachable false, no Snapshot entry, SiteReady of the site as for the remaining ports
func TestSetConfigAddsUnprobed(t *testing.T)
func TestSlowProbeDoesNotHoldOthers(t *testing.T)
// one entry's dial blocks until its 2 s timeout; another site's entry is probed at every
// 500 ms tick meanwhile
func TestLaterProbesSpread(t *testing.T)
// 50 peers held in the same tick: all probed at once; their second probes spread over the
// interval: no 100 ms window holds more than half of them
func TestProbeErrorIsLogged(t *testing.T)        // a failed dial's error appears under the key "error"
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/hold/ ./internal/probe/ -count=1`
Expected: FAIL to compile: `SetPeers` and `SetConfig` undefined.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test && go test ./internal/hold/ ./internal/probe/ -race -count=5`
Expected: PASS on every run.

- [ ] **Step 5: Commit**

```bash
git add internal/probe && git commit -m "fix: keep one slow probe from delaying the others"
git add internal/hold internal/probe && git commit -m "feat: change the tracked peers and probed ports at run time"
```

### Task 6: Proxy and metrics take configuration changes

Part of C26.

**Files:**
- Modify: `internal/proxy/proxy.go`, `internal/proxy/proxy_test.go`, `internal/metrics/collector.go`, `internal/metrics/collector_test.go`

**Interfaces:**
- Consumes: `proxy.Proxy`, `metrics.Sources`.
- Produces:

```go
// proxy
// SetConfig makes cfg the served configuration. It opens the listeners of new ports
// first; if one fails it closes those it opened and returns the error, and the old
// configuration stays. Then it closes the listeners of removed ports and ends their
// connections, and switches the sites' peers and limits. A port whose gateway port
// changed counts as removed and new. Connections of ports that stay are untouched.
func (p *Proxy) SetConfig(cfg sites.Config) error

// metrics
type Sources struct { /* Config sites.Config becomes */ Config func() sites.Config }
```

- [ ] **Step 1: Write the failing tests**

```go
func TestSetConfigOpensAndCloses(t *testing.T)
// acme and third serve, each with an open echo connection; SetConfig adds other and removes
// acme: other's listener echoes; acme's listener refuses and its open connection ends within
// 1 s; third's open connection echoes every 100 ms throughout
func TestSetConfigIsAllOrNothing(t *testing.T)
// the new port is held by a listener of the test: SetConfig fails naming it; the old ports
// still echo and no new listener is open
func TestSetConfigMovesAGatewayPort(t *testing.T) // http 20001 to 20003: 20001 refuses, 20003 echoes, alt's open connection untouched
func TestSetConfigChangesLimits(t *testing.T)     // acme's limit from 3 to 1 with two open: both stay, a new one is refused until one closes
func TestCollectorFollowsConfig(t *testing.T)     // metrics: a port added to the Config func appears in the next Collect
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/proxy/ ./internal/metrics/ -count=1`
Expected: FAIL to compile: `SetConfig` undefined.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/proxy internal/metrics && git commit -m "feat: change the proxied sites at run time"
```

### Task 7: The gateway applies configuration at run time

C26; carry-over items 1, 2, 3 and 6.

**Files:**
- Modify: `internal/gateway/gateway.go`, `internal/gateway/loops.go`, `internal/gateway/drain.go`, `internal/gateway/serve.go`, `internal/gateway/status.go`, `internal/gateway/gateway_test.go`, `internal/gateway/helpers_test.go`, `internal/gateway/serve_test.go`, `internal/takeover/takeover.go` (only what the readiness test needs)
- Create: `internal/gateway/apply.go`, `internal/gateway/apply_test.go`, and files the structural split names

**Interfaces:**
- Consumes: `Tracker.SetPeers`, `Prober.SetConfig`, `Proxy.SetConfig` (Tasks 5, 6), `wgdev.Device.AddPeer` and `RemovePeer`.
- Produces:

```go
var ErrStopped = errors.New("gateway stopped")
// Apply makes cfg the configuration the pod serves. It validates cfg like New and
// returns the error without changing anything. Before Run has built its parts it
// replaces the configuration Run starts with. While Run serves it applies the
// difference: proxy.SetConfig (an error ends Apply, nothing else changed), then
// AddPeer for new peers, Tracker.SetPeers, Prober.SetConfig, RemovePeer for removed
// peers. It remembers what it applied, so a later Apply after an error retries the
// rest. After Run returned it returns ErrStopped. Calls are serialized.
func (g *Gateway) Apply(cfg sites.Config) error
```

A removed site's slice goes at the next slice sync, because the pod no longer holds a peer of it. A listed peer of the takeover that Apply removes no longer counts for readiness. The status, the address state and the metrics read the current configuration.

First a structural commit:
- `gateway.go` keeps `Options`, `New` and `Run`; the configuration handling moves to `apply.go`;
- `loop` and `startLoop` move to `loops.go` (item 6);
- `newAcmeBed`, `serveAcme` and the bed builders move to `helpers_test.go` (item 2);
- item 3: the stale failure message goes, the "ignoring a peer of the address state" log with reason `not configured` is asserted, and `freePort` keeps its listener until use.

Item 1 (`deviceHealthy` takes `RLock`) is a separate `fix:` commit.

- [ ] **Step 1: Write the failing tests**

All run a gateway in the test process with `wgtest.Network`, the fake clientset and plan 2's short timings.

```go
func TestApplyAddsASite(t *testing.T)
// acme serves with an open echo connection; Apply adds other with remote C (10.33.0.7):
// within 15 s other's slice is ready and echoes through ProxyAddr("other", "http"); acme's
// connection echoed every 100 ms throughout, and Sent(gateway, remoteA).Initiation did not grow
func TestApplyRemovesASite(t *testing.T) // Review Focus 2
// acme and other serve, a caller holds a connection to each; Apply removes acme: acme's
// connection ends within 2 s, its slice is gone within 3 s, its listener refuses,
// Released["removed"] is 1 for its held peer, the device lists no acme peer; other's
// connection echoed throughout
func TestApplyChangesPorts(t *testing.T)
// add alt to acme: it listens and its probes pass; move http from 20001 to 20003: 20001
// refuses, 20003 echoes; alt's open connection is untouched
func TestApplyMovesAPeerToAnotherSite(t *testing.T)
// remote A's key moves from acme to other: a new handshake follows, A serves other, acme's
// slice is gone
func TestApplyBeforeRun(t *testing.T)            // Run starts with the configuration of the last Apply
func TestApplyRejectsInvalid(t *testing.T)       // a duplicate address: error, the served configuration unchanged
func TestApplyAfterRun(t *testing.T)             // ErrStopped
func TestRemovedListedPeerDoesNotDelayReadiness(t *testing.T)
// a restart with two listed peers; remote A comes back, B stays silent; 1 s after the start
// Apply removes B's site: the gateway is ready within 3 s after A's recovery
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/gateway/ -run Apply -count=1`
Expected: FAIL to compile: `Apply` undefined.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test && go test ./internal/gateway/ -race -count=5`
Expected: PASS on every run.

- [ ] **Step 5: Commit**

```bash
git add internal/gateway && git commit -m "refactor: split the gateway package by concern"
git add internal/gateway && git commit -m "fix: read the device health under the read lock"
git add internal/gateway internal/takeover && git commit -m "feat: apply site changes while the gateway runs"
```

### Task 8: Address state for the controller

C27.

**Files:**
- Modify: `internal/addrstate/store.go` (`PeerState` lives there), `internal/addrstate/store_test.go`, `internal/gateway/loops.go` (the state loop), `internal/gateway/gateway_test.go`

**Interfaces:**
- Consumes: the prober's `Snapshot`, the tracker's `Snapshot`.
- Produces:

```go
type PeerState struct {
	PublicKey     string          `json:"publicKey"`
	Endpoint      string          `json:"endpoint"`
	LastHandshake time.Time       `json:"lastHandshake"`
	Site          string          `json:"site,omitempty"`
	Held          bool            `json:"held"`
	Ports         map[string]bool `json:"ports,omitempty"` // port name: passing through this pod
}
// NodeConfigMapName returns "<gateway>-node-<node>", cut and hashed like ConfigMapName
// to a valid ConfigMap name.
func NodeConfigMapName(gateway, node string) string
```

A listed peer of the takeover that the pod does not hold stays in the state with `held: false` until its window closes. A change of `held` or of a port result is saved at the next check, like a change of the peer set.

- [ ] **Step 1: Write the failing tests**

```go
func TestStateRecordsSiteHeldAndPorts(t *testing.T) // gateway: a served acme gives {site: acme, held: true, ports: {http: true, alt: true}}
func TestPortFailureIsSavedAtTheNextCheck(t *testing.T)
// the remote stops serving 8081: within 2 probe intervals plus 6 s the saved state shows alt: false
func TestListedPeerIsNotHeld(t *testing.T)     // a restart whose listed remote stays silent: held false until its window closes
func TestOldStateParses(t *testing.T)          // addrstate: JSON without the new fields loads with Held false and Ports nil
func TestNodeConfigMapName(t *testing.T)       // "main-node-worker-1"; a 250-character node name gives a valid name of 253 characters or fewer
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/addrstate/ ./internal/gateway/ -run 'State|NodeConfigMap' -count=1`
Expected: FAIL to compile: `Held` and `NodeConfigMapName` undefined.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/addrstate internal/gateway && git commit -m "feat: record each peer's site, hold and probe results in the address state"
```

### Task 9: The API

The spec's "API" section, C22, C24, C28, C30, C33.

**Files:**
- Create (scaffold with `kubebuilder create api --group dialin --version v1alpha1 --kind DialinGateway --resource --controller=false`, then the same for `DialinSite`, and replace the generated bodies): `api/v1alpha1/groupversion_info.go`, `api/v1alpha1/dialingateway_types.go`, `api/v1alpha1/dialinsite_types.go`, `api/v1alpha1/conditions.go`, `api/v1alpha1/zz_generated.deepcopy.go`, `config/crd/` (bases and kustomization), `api/v1alpha1/crd_test.go`
- Create: `internal/envtestutil/envtestutil.go` (starts envtest with the CRDs and, when asked, the webhooks; used by every envtest package)
- Modify: `PROJECT`, `cmd/controller/main.go` (scheme registration only), `Makefile` (target `envtest-assets`, which prints the `KUBEBUILDER_ASSETS` path)

**Interfaces:**
- Consumes: nothing.
- Produces: the types below. JSON names follow the spec's example. Optional fields with a default are pointers. Every optional object field carries `+kubebuilder:default={}`, so the defaults inside it apply when it is left out.

```go
type DialinGatewaySpec struct {
	NodeSelector        map[string]string             `json:"nodeSelector"`            // required, at least one entry
	Tolerations         []corev1.Toleration           `json:"tolerations,omitempty"`
	ZoneLabel           *string                       `json:"zoneLabel,omitempty"`
	TunnelAddress       string                        `json:"tunnelAddress"`           // required
	Service             GatewayService                `json:"service,omitempty"`       // Type *corev1.ServiceType (NodePort|LoadBalancer), NodePort *int32, Annotations map[string]string
	PrivateKeySecretRef *corev1.LocalObjectReference  `json:"privateKeySecretRef,omitempty"`
	ForwardPortRange    PortRange                     `json:"forwardPortRange,omitempty"` // From, To *int32
	PeerIdleTimeout     *metav1.Duration              `json:"peerIdleTimeout,omitempty"`
	Probe               ProbeSpec                     `json:"probe,omitempty"`         // Interval, Timeout *metav1.Duration; FailureThreshold *int32
	MemberLease         MemberLeaseSpec               `json:"memberLease,omitempty"`   // Duration, RenewInterval *metav1.Duration
	NetworkPolicy       GatewayNetworkPolicy          `json:"networkPolicy,omitempty"` // Enabled *bool; MetricsFrom []networkingv1.NetworkPolicyPeer
	Metrics             GatewayMetrics                `json:"metrics,omitempty"`       // PeerDetail *bool (C24)
	PodTemplate         GatewayPodTemplate            `json:"podTemplate,omitempty"`   // Resources corev1.ResourceRequirements; PriorityClassName string
}
type DialinGatewayStatus struct {
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	PublicKey          string             `json:"publicKey,omitempty"`
	Endpoints          []GatewayEndpoint  `json:"endpoints,omitempty"`
	Sites              int32              `json:"sites"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}
type GatewayEndpoint struct {
	Node             string `json:"node"`
	Address          string `json:"address,omitempty"`          // "203.0.113.11:31820"; empty while the node has no public address
	Zone             string `json:"zone,omitempty"`
	Ready            bool   `json:"ready"`
	DuplicateAddress bool   `json:"duplicateAddress,omitempty"` // C30
}

type DialinSiteSpec struct {
	GatewayRef     GatewayReference                 `json:"gatewayRef"`               // Name string, required, minLength 1
	Peers          []SitePeer                       `json:"peers"`                    // PublicKey, Address string
	Ports          []SitePort                       `json:"ports"`                    // Name string; Port, TargetPort int32; Protocol *corev1.Protocol
	AllowedFrom    []networkingv1.NetworkPolicyPeer `json:"allowedFrom,omitempty"`
	Service        SiteService                      `json:"service,omitempty"`        // Name string; Annotations, Labels map[string]string
	MaxConnections *int32                           `json:"maxConnections,omitempty"` // C22
}
type DialinSiteStatus struct {
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	ServiceName        string             `json:"serviceName,omitempty"`
	Ports              []SitePortStatus   `json:"ports,omitempty"` // Name; GatewayPort int32; Reachable bool
	Peers              []SitePeerStatus   `json:"peers,omitempty"` // PublicKey, Address, State, Node, Zone string; LastHandshake *metav1.Time
	ReadyPeers         int32              `json:"readyPeers"`
	Zones              int32              `json:"zones"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}
```

Schema and CEL rules (K9):
- `tunnelAddress`: `isCIDR(self) && cidr(self).ip().family() == 4 && cidr(self).prefixLength() <= 30`, max length 18;
- `forwardPortRange`: each end 1024 to 65535; `self.from <= self.to`; contains neither 8080 nor 9090 (C31);
- `service.nodePort` 1 to 65535; `probe.failureThreshold` at least 1; durations as strings that `duration()` parses;
- `peers`: 1 to 16, list type `map` keyed by `publicKey`; key pattern `^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw480]=$`; address `isIP(self) && ip(self).family() == 4`, max length 15; addresses unique: `self.all(p, self.exists_one(q, q.address == p.address))`;
- `ports`: 1 to 32, list type `map` keyed by `name`; name a Service port name (at most 15 characters, `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`, `self.matches('[a-z]') && !self.contains('--')`); `port` and `targetPort` 1 to 65535; `protocol` enum `TCP`, default `TCP`; Service ports unique (rule as for addresses);
- `allowedFrom`: 1 to 32 entries when present;
- `service.name`: a DNS-1035 label, max length 63; at the root: when `spec.service.name` is empty, `metadata.name` is a DNS-1035 label;
- `maxConnections` at least 1, default 200.

`conditions.go` holds the condition types and reasons of C33:

| Condition | True | False |
|---|---|---|
| gateway `Ready` | `Serving` | `InvalidSpec`, `KeyNotReady`, `NoMemberAlive` |
| gateway `KeyReady` | `KeyReady` | `SecretNotFound`, `InvalidKey` |
| gateway `Degraded` | `DuplicateAddress`, `ZoneLabelMissing`, `MemberDown` | `AsExpected` |
| site `Accepted` | `Accepted` | `InvalidSpec`, `Conflict`, `ServiceNameConflict`, `PortRangeExhausted`, `GatewayNotFound`, `GatewayInvalid` |
| site `Ready` | `AllPortsReachable` | `GatewayUnavailable`, `NoPeerConnected`, `PortUnreachable`, `NotAccepted` |
| site `Degraded` | `PeerMissing` | `AllPeersConnected`, `NoPeerConnected` |
| site `ZoneRedundant` | `MultipleZones` | `SingleZone` |

Peer states: `Connected`, `ServerDown`, `NoHandshake`. Printer columns: gateways `Sites`, `Ready`, `Age`; sites `Gateway`, `Ready Peers`, `Zones`, `Ready`, `Age`. Both kinds have the status subresource.

- [ ] **Step 1: Write the failing tests**

`api/v1alpha1/crd_test.go`, against envtest:

```go
func TestGatewayDefaults(t *testing.T) // a gateway with only nodeSelector and tunnelAddress reads back with every default of the Global Constraints
func TestSiteDefaults(t *testing.T)    // maxConnections 200, protocol TCP
func TestSpecExamplesAccepted(t *testing.T) // the spec's two example objects, with valid keys
func TestSchemaRejects(t *testing.T)
// one case per rule above, each with the substring the API server's error must contain,
// among them: tunnelAddress 10.33.0.1/31 and fd00::1/64; range 8000-8100; a key of 43
// characters; address 10.33.0.256; two peers with one address; port name "HTTP" and
// "a--b"; protocol UDP; two ports with Service port 80; allowedFrom []; site name "1acme"
// without service.name; maxConnections 0; 17 peers
```

- [ ] **Step 2: Run them to verify they fail**

Run: `KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test ./api/... -count=1`
Expected: FAIL, the types and the CRDs do not exist yet.

- [ ] **Step 3: Implement** the types, markers and CEL rules; then `make manifests generate`.

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add api config/crd internal/envtestutil PROJECT cmd/controller Makefile && git commit -m "feat: add the DialinGateway and DialinSite API"
```

### Task 10: Validation and webhooks

The spec's "Validation" paragraph, C28, C31; carry-over items 31 and 33, and milestone 1's duplicate tunnel addresses.

**Files:**
- Create: `internal/validate/validate.go`, `internal/validate/validate_test.go`, `internal/webhook/webhook.go`, `internal/webhook/webhook_test.go`, `config/webhook/` (scaffold with `kubebuilder create webhook --group dialin --version v1alpha1 --kind DialinGateway --programmatic-validation`, the same for `DialinSite`)
- Modify: `PROJECT`, `config/default/kustomization.yaml` (only the webhook parts the scaffold enables)

**Interfaces:**
- Consumes: `api/v1alpha1`.
- Produces:

```go
// validate
// Gateway checks the rules of the schema again (for objects from before the webhook) and
// the cross-field ones: memberLease duration in whole seconds and at least 1 s, renew
// interval above 0 and at most a third of the duration (item 33, as cmd/gateway's
// checkLeaseFlags); probe timeout below the interval; peerIdleTimeout at least 3 probe
// intervals; the tunnel address neither the network nor the broadcast address.
func Gateway(gw *v1alpha1.DialinGateway) field.ErrorList
// Site checks the schema's rules and, when gw is not nil, that every peer address lies
// in the gateway's subnet and is neither the gateway's address nor the network or
// broadcast address.
func Site(site *v1alpha1.DialinSite, gw *v1alpha1.DialinGateway) field.ErrorList
// Conflicts names every key, address and Service name of site that another site of the
// same gateway in others already uses.
func Conflicts(site *v1alpha1.DialinSite, others []v1alpha1.DialinSite) field.ErrorList
// Older orders sites by creation time, then by name; the older one wins a conflict.
func Older(a, b *v1alpha1.DialinSite) bool
// ServiceName returns spec.service.name, or the site's name when it is empty.
func ServiceName(site *v1alpha1.DialinSite) string

// webhook
func Setup(mgr ctrl.Manager) error // registers both validators with ctrl.NewWebhookManagedBy(mgr, &T{}).WithValidator(...)
type GatewayValidator struct{}                     // admission.Validator[*v1alpha1.DialinGateway]
type SiteValidator struct{ Client client.Reader } // admission.Validator[*v1alpha1.DialinSite]
```

The site validator, on create and update:
- `validate.Site` with the referenced gateway, read through `Client`;
- `validate.Conflicts` with the other sites of the same gateway in the namespace;
- a Service named `ServiceName(site)` that exists and has no controller owner reference to a `DialinSite` of this name is rejected.

A missing gateway gives the warning `gateway "<name>" does not exist; the site is accepted once it does`. Deletes are not checked. Both webhooks: `failurePolicy: Fail`, `sideEffects: None`, timeout 10 s.

- [ ] **Step 1: Write the failing tests**

```go
func TestGateway(t *testing.T)   // validate, table, one case per rule, each with the field path in the error
func TestSite(t *testing.T)      // validate, table: address outside 10.33.0.0/24, 10.33.0.1, 10.33.0.0, 10.33.0.255
func TestConflicts(t *testing.T) // validate: a key, an address and a Service name of another site of the same gateway; the same key at another gateway is no conflict
func TestOlder(t *testing.T)
func TestSiteWebhook(t *testing.T) // envtest with webhooks: one rejected conflict, one rejected foreign Service, one accepted site with the missing-gateway warning
func TestGatewayWebhook(t *testing.T) // envtest with webhooks: memberLease renewInterval 4s with duration 10s is rejected; the defaults are accepted
```

- [ ] **Step 2: Run them to verify they fail**

Run: `KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test ./internal/validate/ ./internal/webhook/ -count=1`
Expected: FAIL, the packages do not exist yet.

- [ ] **Step 3: Implement**, then `make manifests`.

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/validate internal/webhook config PROJECT && git commit -m "feat: validate gateways and sites in webhooks"
```

### Task 11: The controller creates a gateway's objects

The spec's "Keys", "Services" (UDP Service), "Security" (the gateway's RBAC); C29, C30, C32; milestone 1's narrow Role.

**Files:**
- Create: `internal/render/gateway.go`, `internal/render/gateway_test.go`, `internal/controller/gateway.go`, `internal/controller/gateway_test.go`, `internal/controller/suite_test.go`
- Modify: `cmd/controller/main.go` (the reconciler and `--gateway-image`)

**Interfaces:**
- Consumes: `api/v1alpha1`, `validate.Gateway`, `wgdev.GeneratePrivateKey`, `wgdev.ParsePrivateKey`, `addrstate.ConfigMapName`, `addrstate.NodeConfigMapName`.
- Produces:

```go
// render
type GatewayInputs struct {
	Gateway         *v1alpha1.DialinGateway
	Image           string   // --gateway-image of the controller
	KeySecret       string   // the generated or referenced Secret
	PublicKey       string   // base64; goes into the pod template's annotation dialin.bluedynamics.eu/public-key
	StateConfigMaps []string // the address-state ConfigMap names the Role allows
}
func DaemonSet(in GatewayInputs) *appsv1.DaemonSet
func ServiceAccount(gw *v1alpha1.DialinGateway) *corev1.ServiceAccount
func Role(in GatewayInputs) *rbacv1.Role
func RoleBinding(gw *v1alpha1.DialinGateway) *rbacv1.RoleBinding
func WireGuardService(gw *v1alpha1.DialinGateway) *corev1.Service
func KeySecret(gw *v1alpha1.DialinGateway, key wgdev.PrivateKey) *corev1.Secret // data "privateKey": the base64 key, as `wg genkey` prints it
func Endpoints(gw *v1alpha1.DialinGateway, nodes []corev1.Node, svc *corev1.Service) []v1alpha1.GatewayEndpoint

// controller
type GatewayReconciler struct {
	Client  client.Client
	Reader  client.Reader // uncached, for referenced key Secrets
	Scheme  *runtime.Scheme
	Image   string
	Members MemberView    // Task 14; nil until then: no member counts as alive
}
func (r *GatewayReconciler) SetupWithManager(mgr ctrl.Manager) error
```

The DaemonSet (C29):
- `RollingUpdate` with `maxUnavailable: 1`, `terminationGracePeriodSeconds: 30`;
- the security settings of the Global Constraints, ports 51820/UDP, 8080, 9090, readiness `/readyz` and liveness `/healthz` on 8080;
- `nodeSelector`, `tolerations`, `resources` and `priorityClassName` from the spec;
- environment `NODE_NAME`, `POD_NAME` and `POD_IP` from the downward API;
- arguments: `--gateway-name`, `--namespace`, `--node-name=$(NODE_NAME)`, `--pod-name=$(POD_NAME)`, `--pod-ip=$(POD_IP)`, `--private-key-secret`, `--tunnel-address`, `--state-key` (`address` for NodePort, `node` for LoadBalancer), `--peer-idle-timeout`, `--probe-interval`, `--probe-timeout`, `--probe-failure-threshold`, `--lease-duration`, `--lease-renew-interval`, `--metrics-peer-detail`.

The Role (K1, K2):
- `dialinsites`: get, list, watch;
- `dialingateways`: get, list, watch, `resourceNames` the gateway;
- `secrets`: get, `resourceNames` the key Secret;
- `endpointslices`: get, list, create, update, delete, deletecollection;
- `leases`: get, list, create, update;
- `configmaps`: create;
- `configmaps`: get, update, `resourceNames` `StateConfigMaps`. This rule is left out while the list is empty, because an empty list would allow every name (K1).

The endpoints (C30):
- one entry per node that matches `nodeSelector`;
- the address is the node's annotation `dialin.bluedynamics.eu/public-address` or its first `ExternalIP`, with the node port; with `LoadBalancer`, the Service's first ingress IP with port 51820;
- the zone is the value of `zoneLabel`;
- `duplicateAddress` marks nodes whose address another node has (NodePort only);
- `ready` comes from `Members` (Task 14).

The reconcile steps:
1. Run `validate.Gateway`. When it fails, set `Ready=False`, reason `InvalidSpec`, and change no object.
2. Read the referenced key Secret, or create `<gateway>-key` once. Without a valid key, set `KeyReady=False` and `Ready=False` (`KeyNotReady`), and create no DaemonSet.
3. Create or update the other objects, all owned by the gateway.
4. Write `status.publicKey`, `status.endpoints`, `status.observedGeneration`, `KeyReady`, and `Degraded` with `DuplicateAddress` or `ZoneLabelMissing`.

Nodes are watched; a node maps to every gateway whose `nodeSelector` it matches, before and after the change.

- [ ] **Step 1: Write the failing tests**

```go
func TestDaemonSet(t *testing.T)        // render: the exact arguments for the defaults; LoadBalancer gives --state-key=node
func TestRoleOmitsEmptyNames(t *testing.T) // render: no ConfigMap get/update rule while StateConfigMaps is empty
func TestEndpoints(t *testing.T)        // render: annotation before ExternalIP; a node without either has no address; two nodes with one address are both duplicateAddress
// envtest, the reconciler running in a manager of the test:
func TestGatewayCreatesItsObjects(t *testing.T)
// a gateway with defaults: within 10 s the Secret main-key with a valid key, the
// ServiceAccount, Role and RoleBinding main-gateway, the Service main-wireguard (NodePort
// 31820, Local, publishNotReadyAddresses, UDP 51820) and the DaemonSet main-gateway, all
// owned by the gateway; status.publicKey matches the Secret; KeyReady True
func TestReferencedKeyIsNotTouched(t *testing.T) // no main-key, publicKey from the referenced Secret, its resourceVersion unchanged
func TestMissingKeySecret(t *testing.T)          // KeyReady False SecretNotFound, Ready False KeyNotReady, no DaemonSet
func TestEndpointsFollowNodes(t *testing.T)      // a node's annotation changes: its endpoint and the Role's ConfigMap names follow
func TestDuplicateAddressIsDegraded(t *testing.T)
func TestZoneLabelMissingIsDegraded(t *testing.T)
func TestSpecChangeRollsTheTemplate(t *testing.T) // peerIdleTimeout 60s: the DaemonSet's arguments change
func TestInvalidGatewayChangesNothing(t *testing.T) // envtest without webhooks: memberLease renewInterval 0s gives Ready False InvalidSpec and no DaemonSet
```

- [ ] **Step 2: Run them to verify they fail**

Run: `KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test ./internal/render/ ./internal/controller/ -count=1`
Expected: FAIL, the packages do not exist yet.

- [ ] **Step 3: Implement**, with RBAC markers for what the reconciler reads and writes; then `make manifests`.

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/render internal/controller cmd/controller config && git commit -m "feat: create each gateway's key, RBAC, UDP Service and DaemonSet"
```

### Task 12: The controller accepts sites, allocates ports and creates their Services

The spec's "Ports", "Validation" (the controller's re-check), "Services" (site Service); C28, C31; Review Focus 1 and 5.

**Files:**
- Create: `internal/ports/ports.go`, `internal/ports/ports_test.go`, `internal/render/site.go`, `internal/render/site_test.go`, `internal/controller/sites.go`, `internal/controller/sites_test.go`
- Modify: `cmd/controller/main.go`

**Interfaces:**
- Consumes: `validate.*` (Task 10), `epslices.LabelSite` and `epslices.ManagedBy`.
- Produces:

```go
// ports
type Key struct{ Site, Port string }
type Range struct{ From, To int32 }
type Allocation map[Key]int32
// Allocate keeps every entry of current, then gives each key of want without one the
// port of fromSlices when it is free, otherwise the lowest free port of r, in the order
// of want. It returns the new allocation and the keys it could not serve.
func Allocate(r Range, current Allocation, want []Key, fromSlices Allocation) (Allocation, []Key)

// render
func SiteService(site *v1alpha1.DialinSite, gatewayPorts map[string]int32) *corev1.Service

// controller
// SitesReconciler reconciles all sites of one gateway per request; requests are keyed by
// the gateway's namespace and name, also when the gateway does not exist.
type SitesReconciler struct {
	Client client.Client
	Scheme *runtime.Scheme
	// allocations per gateway, seeded at the gateway's first reconcile from the sites'
	// status.ports and, for ports missing there, from the slices labelled with the site
}
func (r *SitesReconciler) SetupWithManager(mgr ctrl.Manager) error
```

One reconcile:
1. List the gateway's sites (`gatewayRef`) and order them with `validate.Older`.
2. A missing gateway gives every site `Accepted=False`, reason `GatewayNotFound`. A gateway that fails `validate.Gateway` gives `GatewayInvalid`.
3. Accept each site in that order. It needs `validate.Site` (else `InvalidSpec`), no conflict with an already accepted site (else `Conflict`, naming the other site and the field), and no Service named `ServiceName(site)` that this site does not own (else `ServiceNameConflict`).
4. Allocate the ports of the accepted sites. A site with an unserved port gets `Accepted=False`, `PortRangeExhausted`.
5. Accepted sites get their Service (no selector, ports by name with `targetPort` the gateway port, labels and annotations from the spec plus the site and gateway labels, owned by the site), `status.serviceName` and `status.ports`.

Allocations of a deleted site or a removed port are freed. A site that loses acceptance keeps its allocation and its Service. Sites, the gateway, Services and slices labelled `managed-by: dialin.bluedynamics.eu` are watched and mapped to the gateway.

- [ ] **Step 1: Write the failing tests**

```go
func TestAllocate(t *testing.T) // ports, table: lowest free; kept outside a changed range; from slices when free; exhausted keys returned; order of want
// envtest:
func TestSiteIsAccepted(t *testing.T)
// gateway main and site acme: Accepted True; Service acme with ports http 80 and alt 81,
// no selector, owned by acme; status.ports http 20000, alt 20001
func TestPortsStayStable(t *testing.T)
// acme then other (20002, 20003); add port extra to acme: 20004; delete acme: other's ports
// unchanged; a new site gets 20000 and 20001
func TestOlderSiteWins(t *testing.T)            // Review Focus 1; envtest without webhooks
// a (older) and b share a key: a Accepted, b Accepted False Conflict naming a; delete a: b Accepted
func TestForeignServiceName(t *testing.T)       // a Service acme not owned by the site: ServiceNameConflict
func TestPortRangeExhausted(t *testing.T)       // range 20000-20001, sites of two ports and one port: the second is not accepted
func TestPortsComeBackFromSlices(t *testing.T)  // Review Focus 5
// acme has http 20005 in its slices; its status ports are cleared and a new reconciler
// starts with empty memory: status.ports shows http 20005 again
func TestSiteWaitsForItsGateway(t *testing.T)   // GatewayNotFound; creating the gateway: Accepted True
```

- [ ] **Step 2: Run them to verify they fail**

Run: `KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test ./internal/ports/ ./internal/controller/ -run 'Allocate|Site|Ports|Older|Foreign' -count=1`
Expected: FAIL to compile: `Allocate` and `SitesReconciler` undefined.

- [ ] **Step 3: Implement**, then `make manifests`.

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/ports internal/render internal/controller cmd/controller config && git commit -m "feat: accept sites, allocate their ports and create their Services"
```

### Task 13: The callers' NetworkPolicy

The spec's "Allowed callers"; milestone 1's `/status` without authentication.

**Files:**
- Create: `internal/render/policy.go`, `internal/render/policy_test.go`
- Modify: `internal/controller/sites.go`, `internal/controller/sites_test.go`

**Interfaces:**
- Consumes: the accepted sites and their allocation (Task 12).
- Produces:

```go
type SitePorts struct {
	Site         *v1alpha1.DialinSite
	GatewayPorts []int32
}
// CallersPolicy returns <gateway>-callers, selecting the gateway's pods, with ingress
// rules only: UDP 51820 from anywhere; TCP 9090 from spec.networkPolicy.metricsFrom, or
// from every namespace when it is empty; per site, its gateway ports from its
// allowedFrom, or from the pods of the gateway's namespace when allowedFrom is absent.
// Port 8080 gets no rule; the pod's node still reaches it (K4).
func CallersPolicy(gw *v1alpha1.DialinGateway, sites []SitePorts) *networkingv1.NetworkPolicy
```

The sites reconciler applies the policy when `spec.networkPolicy.enabled` is true and deletes it when it is false.

- [ ] **Step 1: Write the failing tests**

```go
func TestCallersPolicy(t *testing.T) // render: the exact policy for acme without allowedFrom and other with a podSelector
// envtest:
func TestPolicyFollowsSites(t *testing.T)
// adding other, changing its allowedFrom and deleting acme each update the policy; enabled
// false deletes it
```

- [ ] **Step 2: Run them to verify they fail**

Run: `KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test ./internal/render/ ./internal/controller/ -run 'Policy' -count=1`
Expected: FAIL to compile: `CallersPolicy` undefined.

- [ ] **Step 3: Implement**, then `make manifests`.

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/render internal/controller config && git commit -m "feat: limit each site's callers with the gateway's NetworkPolicy"
```

### Task 14: The controller watches the members

The spec's "Member Leases and cleanup" (the controller's part); C34; the metric `dialin_gateway_member_up`.

**Files:**
- Modify: `internal/member/member.go`, `internal/member/member_test.go`
- Create: `internal/member/observer.go`, `internal/member/observer_test.go`, `internal/controller/members.go`, `internal/controller/members_test.go`
- Modify: `cmd/controller/main.go`

**Interfaces:**
- Consumes: `member.Membership`, `epslices.DeletePod` (Task 2), `addrstate` names (Task 8).
- Produces:

```go
// member: the judging part of Membership, extracted; Membership uses it, unchanged in behaviour
type Observer struct{ /* … */ }
func NewObserver(duration time.Duration, now func() time.Time) *Observer
func (o *Observer) Observe(leases []coordinationv1.Lease) // one read; the lapse rule of the spec applies
func (o *Observer) Dead() []Member
func (o *Observer) Alive(node string) bool

// controller
type MemberView interface {
	Alive(namespace, gateway, node string) bool
}
// Members is a manager.Runnable that needs leader election. Per gateway it lists the
// member Leases every memberLease.renewInterval and judges them with an Observer. It
// deletes a newly dead member's slices with epslices.DeletePod (the Lease's holder),
// and again every 60 s while the member stays dead. It deletes expired Leases and
// address-state ConfigMaps as C34 says. It sends the gateway's key on Changes whenever
// a member turns alive or dead.
type Members struct{ /* … */ }
func (m *Members) Changes() <-chan event.GenericEvent
```

The `GatewayReconciler` (Task 11) gets `Members` as its `MemberView` and watches `Changes()` through `source.Channel`. It sets `status.endpoints[].ready`. Its Prometheus collector exports `dialin_gateway_member_up{namespace,gateway,node}` (C38) in controller-runtime's metrics registry.

First a structural commit that extracts `Observer` from `Membership`, with the existing member tests unchanged and passing.

- [ ] **Step 1: Write the failing tests**

```go
func TestObserver(t *testing.T) // member: the judging tests of Membership, now against Observer
// envtest:
func TestControllerDeletesDeadMembersSlices(t *testing.T)
// a Lease held by gw-old that is never renewed, slices of gw-old and of gw-new on its
// node: gw-old's slices are gone within the Lease duration plus 3 s; gw-new's stay
func TestLeaseOfARemovedNodeIsDeleted(t *testing.T) // the node loses the gateway label: its Lease goes once it has expired; a Lease of a matching dead node stays
func TestStateOfAGoneAddressIsDeleted(t *testing.T)
func TestEndpointReadyFollowsTheLease(t *testing.T) // status.endpoints[].ready and dialin_gateway_member_up turn false after the duration, true after a renewal
```

- [ ] **Step 2: Run them to verify they fail**

Run: `KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test ./internal/member/ ./internal/controller/ -run 'Observer|Dead|Lease|State|EndpointReady' -count=1`
Expected: FAIL to compile: `Observer` undefined.

- [ ] **Step 3: Implement**, then `make manifests`.

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/member && git commit -m "refactor: extract the member judgement into an observer"
git add internal/controller cmd/controller config && git commit -m "feat: clean up after dead and removed gateway members"
```

### Task 15: Status, Events and the controller's metrics

The spec's "Diagnosis", the controller rows of "Monitoring", the status fields of "API"; C33, C37, C38.

**Files:**
- Create: `internal/status/status.go`, `internal/status/status_test.go`, `internal/controller/metrics.go`, `internal/controller/status_test.go`
- Modify: `internal/controller/sites.go`, `internal/controller/gateway.go`

**Interfaces:**
- Consumes: `addrstate.State` (Task 8), `MemberView` (Task 14), the accepted sites and their allocation (Task 12).
- Produces:

```go
type Inputs struct {
	Gateway *v1alpha1.DialinGateway
	States  []addrstate.State          // every address-state ConfigMap of the gateway
	Alive   func(node string) bool
	Zone    func(node string) string   // from the gateway's status.endpoints
}
type SiteResult struct {
	Status   v1alpha1.DialinSiteStatus // all fields but Accepted, serviceName and the ports' gatewayPort
	HeldPods map[string]int            // per public key, the live members whose state holds the peer
}
// Site computes the status of an accepted site; previous supplies each peer's last node.
func Site(site *v1alpha1.DialinSite, previous v1alpha1.DialinSiteStatus, in Inputs) SiteResult
```

The rules, from the spec's "Diagnosis" and C33:
- **Connected peer:** a peer listed with `held: true` in the state of a live member.
- **ServerDown and NoHandshake:** a peer that is not connected is `ServerDown` when its node is dead, and `NoHandshake` otherwise. Its node is the node of a state that lists it, or else the node in `previous`.
- **Reachable port:** at least one connected peer passes it.
- **Ready:** `Ready=True` (`AllPortsReachable`) when at least one peer is connected and every port is reachable. Otherwise `Ready=False`:
  - `GatewayUnavailable` when no peer is connected and every peer is `ServerDown`;
  - `NoPeerConnected` when no peer is connected otherwise;
  - `PortUnreachable` when some peer is connected but a port is not reachable.
- **Degraded:** `PeerMissing` when some but not all peers are connected.
- **Zones:** the count of distinct non-empty zones of the connected peers' nodes.
- **ZoneRedundant:** `True` from 2 zones on, `False` (`SingleZone`) below.
- **Messages:** every condition's message names the affected peers by address and the affected ports.

The gateway's status gets `sites` (the accepted sites), `Ready` (`NoMemberAlive` when no member is alive) and `Degraded` (`MemberDown`, naming the nodes, after `DuplicateAddress` and `ZoneLabelMissing`).

Events (C37):
- one Event per change of a condition's status or reason;
- type `Normal` when the new state is the good one, otherwise `Warning`;
- the reason as the Event reason, the message as its note.

Metrics (C38), in controller-runtime's registry:
- `dialin_site_ready{namespace,gateway,site}`;
- `dialin_site_zones{namespace,gateway,site}`;
- `dialin_site_condition{namespace,gateway,site,condition,reason}`, with the value 1 for `True` and 0 for `False` and one series per condition, carrying the current reason;
- `dialin_peer_held_pods{namespace,gateway,site,peer}`.

A deleted site's series are removed. The address-state ConfigMaps (label `dialin.bluedynamics.eu/gateway`) are watched and mapped to the gateway.

- [ ] **Step 1: Write the failing tests**

```go
func TestSite(t *testing.T) // status, table, one case per peer state and per reason above, each with the expected message substring
// envtest:
func TestSiteStatusFollowsTheState(t *testing.T)
// the test renews the Lease of n1 (zone a) and writes n1's state: peer 10.33.0.5 held with
// http and alt passing, 10.33.0.6 absent: Ready True, Degraded True PeerMissing, readyPeers
// 1, zones 1, ZoneRedundant False SingleZone, 10.33.0.5 Connected on n1 in zone a,
// 10.33.0.6 NoHandshake; the test stops renewing: 10.33.0.5 ServerDown, Ready False
// GatewayUnavailable, gateway Degraded True MemberDown
func TestConditionChangesEmitEvents(t *testing.T)
func TestControllerMetrics(t *testing.T) // the four site and peer metrics for that state, and their removal with the site
```

- [ ] **Step 2: Run them to verify they fail**

Run: `KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test ./internal/status/ ./internal/controller/ -run 'Site|Event|Metrics' -count=1`
Expected: FAIL to compile: `status.Site` undefined.

- [ ] **Step 3: Implement**, then `make manifests`.

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/status internal/controller config && git commit -m "feat: write site and gateway status with events and metrics"
```

### Task 16: The gateway pod reads the API

C26, C28, C29, C30, C34; milestone 1's informer sync; carry-over items 7 and 32; Review Focus 1 and 3. After this task the e2e fixtures of plan 2 no longer start a gateway; Task 18 moves them onto the controller.

**Files:**
- Create: `internal/source/source.go`, `internal/source/translate.go`, `internal/source/source_test.go`, `internal/source/translate_test.go`
- Modify: `internal/sites/sites.go` (remove `Parse`; add `UID`), `internal/sites/sites_test.go`, `internal/epslices/slices.go` (owner reference from `Desired.SiteUID`), `internal/member/member.go` (`Options.Owner`), `internal/addrstate/store.go` (`ConfigMapStore.Owner`, `Discard`), `internal/gateway/serve.go`, `cmd/gateway/main.go`, `cmd/gateway/config.go`, `cmd/gateway/config_test.go`, `cmd/gateway/main_test.go`

**Interfaces:**
- Consumes: `api/v1alpha1`, `validate` (Task 10), `Gateway.Apply` (Task 7), `addrstate.NodeConfigMapName` (Task 8).
- Produces:

```go
// sites
type Site struct { /* as before, plus */ UID string } // the DialinSite's UID, for owner references; "" in tests

// epslices: a slice gets an owner reference to its site when SiteUID is set
type Desired struct { /* as before, plus */ SiteUID string }
// member and addrstate: the Lease and the state ConfigMaps get an owner reference
// (no blockOwnerDeletion, K3) when Owner is set; nil in tests
type Options struct { /* member, as before, plus */ Owner *metav1.OwnerReference }
type ConfigMapStore struct { /* as before, plus */ Owner *metav1.OwnerReference }

// source
type Options struct {
	Config               *rest.Config
	Namespace, Gateway   string
	Node                 string
	Logger               *slog.Logger
}
type Endpoint struct {
	Address          netip.Addr // invalid while the status has none
	Zone             string
	DuplicateAddress bool
}
type Source struct{ /* a controller-runtime cache of the namespace's DialinSites and, by
	field selector metadata.name (K1), of the one DialinGateway */ }
func New(opts Options) (*Source, error)
func (s *Source) Start(ctx context.Context) error // runs the cache; returns after its first sync, or with ctx's error
func (s *Source) Endpoint() (Endpoint, bool)      // this node's entry of status.endpoints
func (s *Source) GatewayUID() types.UID
func (s *Source) Sites() sites.Config             // Translate over the cache
func (s *Source) Changed() <-chan struct{}        // coalesced: a value after a change of a site of this gateway or of the gateway
// Translate returns the sites of gw that are Accepted and have every port allocated, in
// validate.Older order. It skips a site that fails validate.Site or conflicts with an
// older one already taken, and reports each skip with its reason.
func Translate(gw *v1alpha1.DialinGateway, list []v1alpha1.DialinSite) (sites.Config, []Skip)
type Skip struct{ Site, Reason string }

// addrstate
var Discard Store // Load returns an empty state, Save does nothing
```

The binary's flags:
- removed: `--config-file`, `--public-address`, `--private-key-file`, `--zone-label`;
- new: `--private-key-secret` (required), `--state-key` (`address` or `node`, default `address`).

`checkLeaseFlags` rejects a renew interval of 0 s or less (item 32).

Start, in this order:
1. Read the key Secret, retrying every 2 s.
2. Start the source and wait for its sync. This is the informer sync before the watch list.
3. Wait for this node's endpoint; with `--state-key=address`, also for its address. Log a Warn every 30 s meanwhile; `/readyz` answers 503.
4. Choose the store. With `duplicateAddress`: `addrstate.Discard` and no takeover, logged at Warn. Otherwise a `ConfigMapStore` named by `ConfigMapName(gateway, address)` or `NodeConfigMapName(gateway, node)`, owned by the gateway.
5. Build `gateway.New` with `Sites: source.Sites()` and the endpoint's zone.
6. Run it. A goroutine calls `Apply(source.Sites())` after every value of `Changed()` and logs an error at Error; a skipped site is logged at Warn, once per site and reason.
7. A second goroutine reads `source.Endpoint()` after every value of `Changed()` and compares it with the endpoint the pod started with (C30). When the address, the zone or `duplicateAddress` differs, it logs at Warn with the changed field and ends the run the way SIGTERM does: drain, then exit with code 0, after which the kubelet starts the container again. A missing entry is no change: the DaemonSet removes the pod when its node leaves the gateway. The comparison is the function `endpointChanged(started, now source.Endpoint) (field string, changed bool)` in `cmd/gateway`.

Slices are owned by their `DialinSite`, and the Lease and state ConfigMaps by the `DialinGateway` (C34, K3). After the first signal, `stop()` is called, so a second SIGTERM or SIGINT ends the process at once (item 7).

- [ ] **Step 1: Write the failing tests**

```go
func TestTranslate(t *testing.T) // table: a site not Accepted, one without an allocated port, one of another gateway, one with an invalid address are skipped with their reasons; maxConnections and UID are copied
func TestTranslateOlderWins(t *testing.T) // Review Focus 1: two Accepted sites share a key (stale status): only the older one is in the config, the newer one is skipped as a conflict
// envtest:
func TestSourceFollowsSites(t *testing.T)
// a site turns Accepted with ports: Changed fires and Sites has it; its Accepted turns
// False: Changed fires and Sites lacks it
func TestSourceEndpoint(t *testing.T) // the node's entry appears in the gateway status: Endpoint returns address, zone, duplicateAddress
// cmd/gateway, envtest, the start sequence up to gateway.New (the device is not opened):
func TestStartBuildsOptionsFromTheAPI(t *testing.T) // key, sites, zone, store name for address and for node keying, owner references
func TestStartWaitsForTheEndpoint(t *testing.T)     // no entry: blocks; the test writes the status: continues within 2 s
func TestStartWithoutController(t *testing.T)       // Review Focus 3: status present, no controller running: the options are built
func TestDuplicateAddressDisablesTheState(t *testing.T) // Discard and no takeover
func TestEndpointChanged(t *testing.T)              // table: address, zone and duplicateAddress each give their field name; equal entries give no change
func TestEndpointChangeEndsTheRun(t *testing.T)
// envtest: the run's context ends within 2 s after the test changes this node's zone in the
// status; changing another node's entry or removing this node's entry does not end it
func TestRenewIntervalMustBePositive(t *testing.T)  // item 32
func TestSecondSignalEndsTheDrain(t *testing.T)     // item 7: the binary as a subprocess with a fake API; a second SIGTERM during the drain ends it within 1 s
```

- [ ] **Step 2: Run them to verify they fail**

Run: `KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test ./internal/source/ ./cmd/gateway/ -count=1`
Expected: FAIL to compile: the package `source` does not exist.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint test`
Expected: PASS. (`make lint-e2e` passes too; the e2e fixtures still compile, but they no longer start a gateway until Task 18.)

- [ ] **Step 5: Commit**

```bash
git add internal cmd/gateway && git commit -m "feat: configure the gateway pod from the API and follow site changes"
```

### Task 17: Controller binary, manifests and images

C35; K2.

**Files:**
- Modify: `cmd/controller/main.go`, `config/default/kustomization.yaml`, `config/manager/manager.yaml`, `config/rbac/*`, `Dockerfile.controller`, `Makefile`
- Create: `config/certmanager/` (kubebuilder's overlay), `config/e2e/kustomization.yaml` (images `:dev`, `--gateway-image`, `imagePullPolicy: IfNotPresent`, one replica), `cmd/controller/main_test.go`, `internal/controller/rbac_test.go`

**Interfaces:**
- Consumes: the reconcilers, `Members`, `webhook.Setup`.
- Produces: the binary `cmd/controller` with the flags of the scaffold plus `--gateway-image` (required); in the Makefile, `IMG` defaults to `ghcr.io/bluedynamics/cloud-dialin-controller:dev` (the scaffold's `docker-build` builds it), and the new target `e2e-deploy` runs `kustomize build config/e2e | kubectl apply --server-side -f -` and waits for the controller's rollout.

The manager registers the API scheme, the gateway and sites reconcilers, `Members`, the webhooks and the controller's collector, with leader election ID `dialin.bluedynamics.eu`, and healthz and readyz checks. The ClusterRole the markers generate holds every permission the gateway's Role grants (K2). Events are created through the `events.k8s.io` API.

- [ ] **Step 1: Write the failing tests**

```go
func TestGatewayImageIsRequired(t *testing.T) // cmd/controller: no --gateway-image: error naming it
func TestControllerHoldsWhatItGrants(t *testing.T)
// internal/controller: parse config/rbac/role.yaml; every rule of render.Role for a sample
// gateway with two state ConfigMaps is covered by a rule of the ClusterRole
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./cmd/controller/ ./internal/controller/ -run 'GatewayImage|Grants' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**, then `make manifests generate`.

- [ ] **Step 4: Run them to verify they pass**

Run: `make lint lint-e2e test && make docker-build docker-build-gateway && bin/kustomize build config/e2e > /dev/null`
Expected: PASS, both images build, the overlay renders.

- [ ] **Step 5: Commit**

```bash
git add cmd/controller internal/controller config Dockerfile.controller Makefile && git commit -m "feat: run the controller with its webhooks and deploy it with kustomize"
```

### Task 18: The e2e tests run on the controller

C35, C36, C39; carry-over item 37. The gate for this task: the six e2e tests of plan 2 pass on kindnet with unchanged bounds.

**Files:**
- Create: `e2e/setup/install-cert-manager.sh` (v1.21.1, as cloud-vinyl's), `e2e/restart/cluster.go` (the slice, pod, status and metrics helpers out of `fixtures.go` and `dataplane_test.go`)
- Modify: `Makefile` (`e2e-cluster` installs cert-manager; `test-restart`, `test-dataplane` and `test-e2e` also build and load the controller image and run `e2e-deploy` before the tests), `e2e/restart/fixtures.go`, `e2e/restart/restart_test.go`, `e2e/restart/dataplane_test.go`, `e2e/restart/calls.go`, `e2e/restart/diagnostics.go`

**Interfaces:**
- Consumes: the CRDs and the controller (Task 17).
- Produces: a harness that sets up through the API.

Setup:
1. Recreate the namespace and create the key Secret `main-key` with the test key.
2. Annotate the four gateway nodes with `dialin.bluedynamics.eu/public-address`, set to their InternalIP.
3. Create `DialinGateway main` with `privateKeySecretRef: main-key`, the gateway node label as `nodeSelector` and `tunnelAddress: 10.33.0.1/24`.
4. Create `DialinSite acme` with remote A (10.33.0.5) and remote B (10.33.0.6) and the ports `http` and `alt`.
5. Wait for `Accepted`, read the gateway ports from `status.ports`, and wait for the DaemonSet `main-gateway`.

The hand-made Role, ClusterRole, DaemonSet, UDP Service, site Service and config ConfigMap go. `/status` and `/metrics` are read with `docker exec <node> curl -s http://<podIP>:<port>/…` (C39). `setTakeover` follows C36. Item 37: `startCalls` stops its loop in a `t.Cleanup`; the generic helpers move to `cluster.go`.

- [ ] **Step 1: Adapt the harness**

- [ ] **Step 2: Run the e2e tests**

Run: `make e2e-cluster CNI=kindnet && make test-e2e CNI=kindnet; make e2e-cluster-delete CNI=kindnet`
Expected: the six tests pass; milestone 1's bounds hold; no kind cluster is left.

- [ ] **Step 3: Commit**

```bash
git add e2e Makefile && git commit -m "test: set up the e2e tests through the controller and the API"
```

### Task 19: e2e tests for live changes, callers and status

Goals 7, 8 and 9 in a real cluster; Review Focus 2.

**Files:**
- Create: `e2e/restart/controller_test.go`
- Modify: `e2e/restart/fixtures.go` (remote C), `e2e/restart/dataplane_test.go` (`TestNodeOutageStopsCalls` checks the status), `Makefile` (`E2E_CONTROLLER_TESTS = TestChanging|TestCallers|TestSiteStatus`, run by `test-e2e` and a new `test-controller`)

**Interfaces:**
- Consumes: the harness of Task 18.
- Produces: the tests below.

Remote C (10.33.0.7) dials worker-4 (zone-b) for a second site `other`, created in the setup next to `acme`.

- [ ] **Step 1: Write the tests**

```go
func TestChangingOneSiteKeepsAnother(t *testing.T) // Review Focus 2
// a caller holds a connection through acme's Service and echoes over it every 200 ms, and
// calls acme every 200 ms; meanwhile: add a port to other, change other's maxConnections,
// remove other's peer and add it back, delete other, create it again. Throughout: the held
// connection echoes and no call to acme fails. other answers through its Service again
// within 30 s after it is created again.
func TestCallersOutsideAllowedFromAreRefused(t *testing.T)
// acme's allowedFrom selects app=allowed: the caller (no label) gets no answer within 5 s,
// a pod labelled app=allowed gets one; allowedFrom removed: the caller is answered again.
// A pod in another namespace is refused while allowedFrom is absent.
func TestSiteStatusShowsTheTunnels(t *testing.T)
// acme: Accepted and Ready True, readyPeers 2, zones 2, ZoneRedundant True; peers Connected
// on worker-1 (zone-a) and worker-3 (zone-b)
```

`TestNodeOutageStopsCalls` additionally requires, within 30 s of the pause:
- remote A's peer `ServerDown`, `Degraded=True` (`PeerMissing`) and `ZoneRedundant=False` on `acme`;
- `ready: false` for worker-1's endpoint, and `Degraded=True` (`MemberDown`) on the gateway.

After the unpause it requires `Connected` again within 60 s.

- [ ] **Step 2: Run them**

Run: `make e2e-cluster CNI=kindnet && make test-e2e CNI=kindnet; make e2e-cluster-delete CNI=kindnet`
Expected: every e2e test passes; no kind cluster is left.

- [ ] **Step 3: Commit**

```bash
git add e2e Makefile && git commit -m "test: prove live site changes, allowed callers and status in kind"
```

### Task 20: Cilium run, results, spec, gate

**Files:**
- Create: `docs/superpowers/milestones/2026-12-m3-api-controller.md`, `docs/superpowers/plans/p3-carryover-for-plan-4.md`
- Modify: `docs/superpowers/specs/2026-12-09-cloud-dialin-design.md`

- [ ] **Step 1: Run the e2e tests on Cilium**

Run: `make e2e-cluster CNI=cilium && make test-e2e CNI=cilium; make e2e-cluster-delete CNI=cilium`
Expected: `install-cilium.sh`'s datapath check passes, and every e2e test passes; no kind cluster is left.

- [ ] **Step 2: Run the remaining checks**

Run: `make lint lint-e2e test && make test-slow && make test-capacity`
Expected: PASS; record the slice times and the series counts.

- [ ] **Step 3: Write the results**

The results file holds:
- per CNI, each e2e test with its duration;
- the slice times and the series counts of the capacity check;
- every ruling of the execution that changed a call, with its reason stated in place;
- an outcome section like milestone 1's.

The carry-over for plan 4 holds every deferred finding, each with its file and symbol.

- [ ] **Step 4: Update the spec**

- "Calls made by Claude": C19 to C39 in the form of plan 2's list.
- "Gateway data plane": the pod watches only its sites and its gateway's status, and reads its key once (C29, C30). Update "EndpointSlices" and "Member Leases and cleanup" for C20 and C21, removing the 100-slice bound and the plan 3 sentence. Update "Proxy" for C22. Update "Isolation" for C23. Update "Address state" for C27.
- "API": `duplicateAddress`, `maxConnections`, `metrics.peerDetail`.
- "Rollouts and outages": the drain no longer stops at about 250 slices.
- "Monitoring": the `namespace` label of the controller's metrics, and the peer-detail switch.
- "Security": the gateway's Role as rendered, no Nodes.
- Wrap the prose lines over 100 characters (item 38).

- [ ] **Step 5: Commit**

```bash
git add docs/superpowers && git commit -m "docs: record plan 3's results and carry its open items into plan 4"
```

Gate: Steps 1 and 2 passed on the committed code, and Task 18's kindnet run passed on the same code after Task 19. If a test fails, stop and report; do not loosen a bound.
