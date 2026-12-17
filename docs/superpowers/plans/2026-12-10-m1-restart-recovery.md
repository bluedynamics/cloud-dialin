# Milestone 1: restart recovery, implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Prove, in kind with kube-proxy and with Cilium, that a restarted gateway pod gets its tunnels back within one remote keepalive interval and keeps them, before the rest of cloud-dialin is built.

**Architecture:** First a cheap pre-gate: the spike's gateway runs in a kind harness against a stock kernel-WireGuard remote behind NAT. If that passes, the real data-plane packages follow:
- a wireguard-go device with a gVisor netstack TUN and a bind that reports datagram sources (`internal/wgdev`);
- the listen-first restart takeover (`internal/takeover`);
- address state in a ConfigMap (`internal/addrstate`);
- an orchestrator with a status endpoint (`internal/gateway`).

Peers come from a static file for now; plan 3 replaces that with the CRD watch. An E2E test restarts the gateway pod on one node and measures recovery, then watches the tunnel through the first rekey.

**Tech Stack:** Go 1.27, kubebuilder v4.16 layout, controller-runtime v0.25, `golang.zx2c4.com/wireguard` (device, `conn/bindtest`, `tun/netstack`), client-go, testify, kind v0.32 with `kindest/node:v1.36.1`, Cilium 1.20.2 via Helm. The test cluster mirrors the production cluster: Kubernetes 1.36 is the newest that Cilium 1.20.2 supports.

**Spec:** [../specs/2026-12-09-cloud-dialin-design.md](../specs/2026-12-09-cloud-dialin-design.md). Read these sections before starting:
- "Gateway data plane": holding, sending only to peers that send transport data, restart takeover, address state;
- "Services";
- "Evidence";
- "Risks to verify early", items 1 and 2.

**Place in the sequence:** plan 1 of 4, with two gates. If the pre-gate (Task 3) or the final gate (Task 12) fails in either CNI variant, stop and revisit the design with the maintainer. Plans 2 to 4 are written after the final gate:

- **Plan 2, data plane:**
  - holding and letting go (peer reset), and the send guard;
  - proxy, probes per port, isolation tests;
  - member Leases, EndpointSlices, readiness, metrics.

  For the send guard: wireguard-go's `rx_bytes` also counts handshake messages (`device/receive.go:377`, `:404`), so "receives transport data" needs another signal. Milestone 1 has no guard.
- **Plan 3, API and controller:**
  - CRDs with CEL, webhooks, port allocation;
  - DaemonSet, Services, NetworkPolicy, key Secret;
  - status and diagnosis reasons, slice cleanup;
  - the gateway switches from the static peer file to the CRD watch.
- **Plan 4, delivery:**
  - Helm chart with PodMonitor, PrometheusRule and dashboards;
  - goreleaser, CI;
  - the Chainsaw E2E suite including the stickiness scenarios;
  - Sphinx docs, including a review of the data-plane explanation draft against the code.

## Global Constraints

- **Module:** `github.com/bluedynamics/cloud-dialin`; `go 1.27.0` in `go.mod`; Docker builders `golang:1.27`; license Apache-2.0; boilerplate `hack/boilerplate.go.txt` as kubebuilder generates it ("Copyright 2026.").
- **Versions:** libraries and build tools at their newest releases as of 2026-12-10: the kubebuilder v4.16.0 scaffold, controller-runtime v0.25.3, `k8s.io/*` v0.37.4, controller-gen v0.23.0, kustomize v5.8.3, golangci-lint v2.16.0 (the first release that reads Go 1.27 export data).
- **Layout:** kubebuilder v4, domain `bluedynamics.eu`, project name `cloud-dialin`. The controller binary lives in `cmd/controller` and the gateway in `cmd/gateway`.
- **WireGuard:** `golang.zx2c4.com/wireguard` pinned at `v0.0.0-20261024220952-b3bc704ef0ee`, the spike's version.
- **Unit tests:** `testing` with testify `require` and `assert`, as most cloud-vinyl tests do. They need no root, no kernel module and no cluster.
- **Gateway pod:** non-root, read-only root filesystem, `allowPrivilegeEscalation: false`, all capabilities dropped, `RuntimeDefault` seccomp, no `hostNetwork`. Image `ghcr.io/bluedynamics/cloud-dialin-gateway:dev` from `gcr.io/distroless/static:nonroot`.
- **UDP Service:** WireGuard port in the pod 51820, NodePort 31820, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`.
- **Addresses in tests and examples:** tunnel subnet `10.33.0.1/24`, first peer `10.33.0.5`.
- **Timers:**
  - remote keepalive 15 s; takeover readiness deadline 30 s;
  - probe interval 5 s, probe timeout 2 s; takeover probe attempts every 500 ms with a 1 s timeout;
  - address-state write interval 5 s;
  - a session counts as alive for 180 s after its last handshake.
- **Listen first:** a gateway never sends to a remote before a datagram from that remote has arrived at its own address.
- **Takeover window:** readiness comes when every listed peer is back or at the 30 s deadline. The takeover itself keeps waiting for each listed peer until 180 s after that peer's recorded last handshake, and the peer stays in the address state until then.
- **Address state:** ConfigMap `<gateway>-addr-<encoded public address>`, key `state.json`. It is first written once the pod is Ready.
- **Language and commits:**
  - code, comments and logs in English;
  - commits: `type: subject`, a short body, and an `Assisted-by:` trailer naming the model(s); no `Co-Authored-By`;
  - the commit commands below show only the subject line; every commit adds the body and the trailer.

## Review Focus

1. **A listed peer that has not recovered when readiness comes:** it must stay in the address state until its window closes. A second restart then can still take it over (tests in Task 9).
2. **A listed peer whose remote never sends again:** readiness must still come at the 30 s deadline, and the other peers must recover normally (tests in Tasks 7 and 9).
3. **The takeover sends nothing to a listed endpoint before a datagram from it arrives:** this is the conntrack clash from spike case R2-early (test in Task 7).
4. **The first start on a fresh cluster with no address-state ConfigMap:** this is an empty state, not an error (tests in Tasks 8 and 9).
5. **Datagrams from endpoints that no listed peer used:**
   - they must not set an endpoint on any peer;
   - the watcher must not record them, because senders on a public UDP port can spoof any source (tests in Tasks 6 and 7).

---

### Task 1: Repository scaffold

**Files:**
- Create (generated): `PROJECT`, `Makefile`, `cmd/main.go`, `Dockerfile`, `config/`, `hack/boilerplate.go.txt`, `.github/workflows/`, `.gitignore`, `.dockerignore`, `.custom-gcl.yml`, `README.md`, `go.mod`, `go.sum`
- Move: `cmd/main.go` → `cmd/controller/main.go`; `Dockerfile` → `Dockerfile.controller`
- Delete (generated, unused): `test/e2e/`, `test/utils/`, `.github/workflows/test-e2e.yml`, `AGENTS.md`, `.devcontainer/`
- Copy: `.golangci.yml` from cloud-vinyl (`github.com/bluedynamics/cloud-vinyl`)
- Create: `LICENSE` (Apache-2.0 text)

**Interfaces:**
- Produces: a buildable module; `make build`, `make test` and `make lint` targets.

- [ ] **Step 1: Scaffold with kubebuilder**

Run in the repository root: `go run sigs.k8s.io/kubebuilder/v4@v4.16.0 init --domain bluedynamics.eu --repo github.com/bluedynamics/cloud-dialin --project-name cloud-dialin`
Expected: exit 0. A warning about the existing `docs/` tree is fine.

- [ ] **Step 2: Adjust the scaffold**

- Run `go mod edit -go=1.27.0`. Bring `sigs.k8s.io/controller-runtime` and `k8s.io/*` to the versions above if the scaffold pins older ones. wireguard-go and testify are added by the first task that imports them (Tasks 4 and 5).
- Do the moves and deletions listed above, copy `.golangci.yml`, add `LICENSE`.
- In `Dockerfile.controller`: builder `golang:1.27`, build `./cmd/controller`.
- In the `Makefile`: `build` and `run` use `./cmd/controller`, and `docker-build` uses `-f Dockerfile.controller`.
- Keep the `test` target's filter on `/e2e`, so the later `e2e/` tree stays out of `make test`.
- Run `go mod tidy`.

- [ ] **Step 3: Verify**

Run: `make build lint test`
Expected: all succeed.

- [ ] **Step 4: Commit**

```bash
git add -A && git commit -m "chore: scaffold project with kubebuilder"
```

### Task 2: kind harness with two CNI variants and a NAT'd remote

**Files:**
- Create: `e2e/setup/kind-kindnet.yaml`, `e2e/setup/kind-cilium.yaml`, `e2e/setup/install-cilium.sh`, `e2e/remote/Dockerfile`, `e2e/remote/entrypoint.sh`
- Modify: `Makefile`
  - targets `e2e-remote-image`, `e2e-cluster`, `e2e-cluster-delete`;
  - variables `CNI ?= kindnet`, `KIND_CLUSTER = cloud-dialin-$(CNI)`, `KIND_NODE_IMAGE = kindest/node:v1.36.1`, `CILIUM_VERSION = 1.20.2`;
  - a comment that only one cluster should exist at a time (this host has `fs.inotify.max_user_instances=256`).

**Interfaces:**
- Produces:
  - **Clusters** `cloud-dialin-kindnet` and `cloud-dialin-cilium`, each with one control plane and four workers. All workers carry the label `dialin.bluedynamics.eu/gateway: main`. Workers 1 and 2 are in `topology.kubernetes.io/zone: zone-a`, workers 3 and 4 in `zone-b`.
  - **The remote image** `cloud-dialin-remote:dev`. Its environment:
    - `REMOTE_PRIVATE_KEY`, `GATEWAY_PUBLIC_KEY`;
    - `GATEWAY_ENDPOINT` (node IP and 31820);
    - `TUNNEL_ADDRESS` (`10.33.0.5/24`), `GATEWAY_TUNNEL_ADDRESS` (`10.33.0.1`);
    - `KEEPALIVE` (15);
    - optional `LISTEN_PORT`, which fixes wg's source port so the NAT'd endpoint becomes predictable (the container's IP and that port).

    It writes `/tmp/ready` once it is up.

**Cluster details:**
- `kind-kindnet.yaml` uses kind's defaults (kindnet, kube-proxy in iptables mode).
- `kind-cilium.yaml` sets `disableDefaultCNI: true`, `kubeProxyMode: none` and `podSubnet: 10.244.0.0/16`.
- `install-cilium.sh <cluster>` runs `helm upgrade --install cilium cilium --repo https://helm.cilium.io --version 1.20.2 -n kube-system` with the values below, then waits for `ds/cilium`. The values mirror the production cluster (checked 2026-12-10: v1.20.2, kube-proxy replacement on, native routing):
  - `kubeProxyReplacement=true`
  - `k8sServiceHost=<cluster>-control-plane`, `k8sServicePort=6443`
  - `routingMode=native`, `autoDirectNodeRoutes=true`, `ipv4NativeRoutingCIDR=10.244.0.0/16`
  - `ipam.mode=kubernetes`
- `make e2e-cluster` creates the cluster, runs `install-cilium.sh` for `CNI=cilium`, and loads the images present locally with `kind load docker-image`: the gateway image from Task 10 and the pre-gate image from Task 3.

**Remote image:** based on `alpine` with `wireguard-tools`, `iproute2`, `iptables`, `conntrack-tools` and `busybox-extras` (for `httpd`). The entrypoint:
- moves a veth into netns `site` and masquerades it behind the container's `eth0`, as in the spike;
- configures `wg0` in `site` with the given keys, endpoint, keepalive and optional listen port;
- serves TCP on `TUNNEL_ADDRESS:8080` with `busybox-extras httpd` inside `site`;
- fails with a clear message if `ip link add … type wireguard` is not possible. It needs `--privileged` and the host's `wireguard` kernel module.

- [ ] **Step 1: Bring up and check the kindnet variant**

Run: `make e2e-remote-image e2e-cluster CNI=kindnet`
Expected: `kubectl --context kind-cloud-dialin-kindnet get nodes -L topology.kubernetes.io/zone,dialin.bluedynamics.eu/gateway` shows four workers with the labels above.

- [ ] **Step 2: Check the remote image starts**

Run: `K=$(docker run --rm --entrypoint wg cloud-dialin-remote:dev genkey) && P=$(echo "$K" | docker run --rm -i --entrypoint wg cloud-dialin-remote:dev pubkey) && docker run -d --rm --privileged --network kind --name remote-smoke -e REMOTE_PRIVATE_KEY="$K" -e GATEWAY_PUBLIC_KEY="$P" -e GATEWAY_ENDPOINT=127.0.0.1:31820 -e TUNNEL_ADDRESS=10.33.0.5/24 -e GATEWAY_TUNNEL_ADDRESS=10.33.0.1 -e KEEPALIVE=15 -e LISTEN_PORT=51821 cloud-dialin-remote:dev && sleep 3 && docker exec remote-smoke test -f /tmp/ready && docker rm -f remote-smoke`
Expected: exit 0.

- [ ] **Step 3: Swap to the Cilium variant and check it**

Run: `make e2e-cluster-delete CNI=kindnet && make e2e-cluster CNI=cilium`
Expected: nodes Ready, and `kubectl --context kind-cloud-dialin-cilium -n kube-system exec ds/cilium -c cilium-agent -- cilium-dbg status | grep KubeProxyReplacement` shows `True`. Then delete it: `make e2e-cluster-delete CNI=cilium`.

- [ ] **Step 4: Commit**

```bash
git add e2e Makefile && git commit -m "test: add kind harness with kindnet and Cilium variants and a NAT'd remote"
```

### Task 3: Pre-gate with the spike gateway

**Files:**
- Create: `e2e/pregate/Dockerfile`, `e2e/pregate/run.sh`
- Modify: `Makefile` (target `pregate`: build the image, then `e2e/pregate/run.sh $(KIND_CLUSTER)`)
- Create: `docs/superpowers/milestones/2026-12-m1-restart-recovery.md` (pre-gate section)

**Interfaces:**
- Consumes:
  - Task 2's clusters and remote image (with `LISTEN_PORT=51821`).
  - The spike gateway at `docs/superpowers/spikes/2026-12-09-failover/gw`. `e2e/pregate/Dockerfile` builds it with the repo root as context, into `cloud-dialin-pregate:dev` (distroless static nonroot). Its modes and output lines are in the spike's `gw/main.go`. `standby-wait` exits 0 after printing `OK: traffic flows …`, and 1 after `FAIL: …`.

`run.sh <cluster>` in namespace `dialin-pregate`:
1. Generate the gateway and remote keys with the remote image (`wg genkey`, `wg pubkey`), and store the gateway key as Secret `gw-key`.
2. Create Service `pregate`: NodePort 31820/UDP to 51820, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`, selector `app=pregate`.
3. Start the remote container `dialin-pregate-remote` on network `kind`, dialling `<cluster>-worker`'s InternalIP on 31820 with `LISTEN_PORT=51821`. Read its IP with `docker inspect`.
4. Start pod A: `nodeName: <cluster>-worker`, label `app=pregate`, `restartPolicy: Never`, Secret `gw-key` mounted at `/key`, args `-mode active -key /key/privateKey -peer <remote pub> -allowed 10.33.0.5/32 -addr 10.33.0.1 -port 51820 -target 10.33.0.5:8080 -cap 120`. Wait for `OK: traffic flows` in its log.
5. Wait until the remote's `wg show wg0 latest-handshakes` (in netns `site`) is under 10 s old.
6. Record `t0` as Unix seconds (`date +%s.%N`, the format of the spike's `-t0`), delete pod A and wait for it to be gone. Start pod B, the same but `-mode standby-wait -endpoint <remote IP>:51821 -t0 <t0> -cap 90`. Wait for it to finish.
7. Print pod B's log, then pod B's start time minus `t0`. On `FAIL`, also print:
   - for kindnet: `docker exec <cluster>-worker conntrack -L -p udp`;
   - for Cilium: `cilium-dbg bpf ct list global` from the agent on that node;
   - the remote's `wg show`.
8. Clean up: namespace and container. Exit with pod B's exit code.

- [ ] **Step 1: Run against kindnet**

Run: `make e2e-cluster CNI=kindnet && make pregate CNI=kindnet`
Expected: exit 0; pod B's log shows `first datagram from <remote IP>:51821 after …` and `OK: traffic flows …`.

- [ ] **Step 2: Run against Cilium**

Run: `make e2e-cluster-delete CNI=kindnet && make e2e-cluster CNI=cilium && make pregate CNI=cilium && make e2e-cluster-delete CNI=cilium`
Expected: exit 0 with the same two log lines.

- [ ] **Step 3: Record and decide**

Write both runs into the pre-gate section of the milestone file: the log lines, the times, and on failure the diagnostics. If either run fails, stop here and report to the maintainer.

- [ ] **Step 4: Commit**

```bash
git add e2e/pregate Makefile docs/superpowers/milestones && git commit -m "test: pre-gate restart recovery with the spike gateway in kind"
```

### Task 4: Keys and the WireGuard configuration protocol

**Files:**
- Create: `internal/wgdev/key.go`, `internal/wgdev/ipc.go`
- Test: `internal/wgdev/key_test.go`, `internal/wgdev/ipc_test.go` (package `wgdev`)

**Interfaces:**
- Produces:
  - `type Key [32]byte`; `func ParseKey(b64 string) (Key, error)`; `func GenerateKey() (Key, error)`; `func (k Key) PublicKey() Key`; `func (k Key) String() string` (base64); `func (k Key) Hex() string`.
  - `type PeerStats struct { PublicKey Key; Endpoint string; LastHandshake time.Time; RxBytes, TxBytes uint64 }`.
  - Unexported: `peerConfig(pub Key, allowed netip.Prefix) string`, `removePeerConfig(pub Key) string`, `endpointConfig(pub Key, endpoint string) string`, `parsePeers(ipc string) ([]PeerStats, error)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestPublicKeyRFC7748(t *testing.T) {
	// RFC 7748 section 6.1, Alice.
	priv := mustHexKey(t, "77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a")
	want := mustHexKey(t, "8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a")
	require.Equal(t, want, priv.PublicKey())
}
func TestParseKeyRoundTrip(t *testing.T) // ParseKey(k.String()) == k for a generated key
func TestParseKeyRejects(t *testing.T)   // "", "abc", base64 of 31 bytes: all return an error
func TestPeerConfig(t *testing.T)
// peerConfig(k, 10.33.0.5/32) == "public_key=" + k.Hex() + "\nreplace_allowed_ips=true\nallowed_ip=10.33.0.5/32\n";
// removePeerConfig ends with "remove=true\n"; endpointConfig contains "endpoint=172.18.0.9:41234\n".
func TestParsePeers(t *testing.T)
// Input: an IpcGet dump with private_key, listen_port and two peers.
// Peer 1: endpoint=172.18.0.9:41234, last_handshake_time_sec=1765370000,
//   last_handshake_time_nsec=5, rx_bytes=100, tx_bytes=200.
// Peer 2: no endpoint line, last_handshake_time_sec=0.
// Want: two PeerStats in input order; peer 1 LastHandshake == time.Unix(1765370000, 5);
//   peer 2 Endpoint == "" and LastHandshake.IsZero().
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/wgdev/ -v`
Expected: FAIL, undefined identifiers.

- [ ] **Step 3: Implement `key.go` and `ipc.go`**

- `PublicKey` uses `curve25519.X25519(k[:], curve25519.Basepoint)`.
- `GenerateKey` clamps like `wg genkey`: `k[0] &= 248; k[31] = (k[31] & 127) | 64`.
- `parsePeers` starts a new peer at each `public_key=` line and ignores keys it does not know.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/wgdev/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/wgdev && git commit -m "feat: add WireGuard keys and configuration protocol helpers"
```

### Task 5: Userspace WireGuard device and a test remote

**Files:**
- Create: `internal/wgdev/device.go`, `internal/wgtest/remote.go`
- Test: `internal/wgdev/device_test.go` in package `wgdev_test`, because it imports `wgtest`, which imports `wgdev`. Key generation in tests goes through the exported `wgdev.GenerateKey`.

**Interfaces:**
- Consumes: Task 4.
- Produces:
  - `type Config struct { PrivateKey Key; ListenPort int; Address netip.Prefix; MTU int; Bind conn.Bind; WatchEndpoints []string; Logger *slog.Logger }`. `MTU` 0 means 1420. A nil `Bind` means `conn.NewStdNetBind()`. `WatchEndpoints` is used by Task 6.
  - `func New(cfg Config) (*Device, error)`: netstack TUN with `cfg.Address.Addr()`, private key and listen port set, device up.
  - `func (d *Device) AddPeer(pub Key, allowed netip.Prefix) error`, `RemovePeer(pub Key) error`, `SetEndpoint(pub Key, endpoint string) error`, `Peers() ([]PeerStats, error)`, `DialContext(ctx context.Context, addr netip.AddrPort) (net.Conn, error)`, `Close() error`.
  - Package `wgtest`, test helper only:
    - `type RemoteConfig struct { Key, GatewayKey wgdev.Key; Address, GatewayAddress netip.Addr; GatewayEndpoint string; Keepalive time.Duration }`;
    - `func NewRemote(t testing.TB, bind conn.Bind, cfg RemoteConfig) *Remote` emulates a stock client: a raw wireguard-go device with one peer, its endpoint and `persistent_keepalive_interval`;
    - `func (r *Remote) Serve(t testing.TB, port uint16)` runs a TCP accept loop on `Address:port` in the remote's netstack;
    - `func (r *Remote) Close()` stops the remote's device.

    `Device` itself never listens.
  - **The bindtest wiring the later tests rely on:** the gateway uses `binds[0]`, and the remote uses `binds[1]` with `GatewayEndpoint` `"127.0.0.1:2"`. The gateway sees the remote's datagrams as coming from `"127.0.0.1:3"`, and that is the endpoint it records and later sets. A closed bindtest bind reopens on the next `Open`.

- [ ] **Step 1: Write the failing tests**

```go
func TestDialThroughTunnel(t *testing.T)
// binds := bindtest.NewChannelBinds(); gateway key G, remote key R.
// gw := wgdev.New(Config{PrivateKey: G, ListenPort: 51820, Address: 10.33.0.1/24, Bind: binds[0]})
// gw.AddPeer(R.PublicKey(), 10.33.0.5/32)
// remote := wgtest.NewRemote(t, binds[1], RemoteConfig{Key: R, GatewayKey: G.PublicKey(),
//   Address: 10.33.0.5, GatewayAddress: 10.33.0.1, GatewayEndpoint: "127.0.0.1:2", Keepalive: time.Second})
// remote.Serve(t, 8080)
// require.Eventually (5 s): gw.DialContext(ctx, 10.33.0.5:8080) succeeds
// gw.Peers(): one entry, Endpoint == "127.0.0.1:3", LastHandshake not zero
func TestRemovePeerStopsTraffic(t *testing.T)
// after RemovePeer, DialContext to 10.33.0.5:8080 fails within 2 s
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/wgdev/ -v`
Expected: FAIL, undefined `New`.

- [ ] **Step 3: Implement `device.go` and `wgtest/remote.go`**

The setup follows the spike's `gw/main.go`: `netstack.CreateNetTUN`, `device.NewDevice`, `IpcSet`, `Up`. All configuration goes through the Task 4 helpers.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/wgdev/ -v -race`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/wgdev internal/wgtest && git commit -m "feat: add userspace WireGuard device on a gVisor netstack"
```

### Task 6: Seeing datagram sources

**Files:**
- Create: `internal/wgdev/watch.go`
- Modify: `internal/wgdev/device.go` (`New` wraps `cfg.Bind` with the watcher, armed for `cfg.WatchEndpoints` before `Up`)
- Test: `internal/wgdev/watch_test.go` (package `wgdev_test`)

**Interfaces:**
- Produces:
  - `var ErrNotWatched = errors.New("endpoint not watched")`.
  - `func (d *Device) WaitForSource(ctx context.Context, endpoint string) error`:
    - returns nil once a datagram from `endpoint` has arrived since `New`, whether or not WireGuard can decrypt it;
    - returns `ctx.Err()` on timeout;
    - returns `ErrNotWatched` if `endpoint` was not in `WatchEndpoints`, or after `StopWatching`.
  - `func (d *Device) StopWatching()`: disarms the watcher; receiving then costs one atomic load.

Endpoints are normalized with `netip.ParseAddrPort(e).String()` and compared with the datagram endpoint's `DstToString()`. Only registered endpoints are recorded, so the watcher's memory is bounded by the listed peers.

- [ ] **Step 1: Write the failing tests**

```go
func TestWaitForSourceSeesUndecryptable(t *testing.T)
// Gateway has NO peer configured, WatchEndpoints ["127.0.0.1:3"]; the remote sends keepalives.
// WaitForSource(ctx 3 s, "127.0.0.1:3") == nil.
func TestWaitForSourceRemembersEarlierDatagrams(t *testing.T)
// The remote sends for 1.5 s first; WaitForSource with a 100 ms context == nil.
func TestWaitForSourceTimesOut(t *testing.T)
// No remote: WaitForSource(ctx 200 ms, "127.0.0.1:3") == context.DeadlineExceeded.
func TestWaitForSourceUnwatched(t *testing.T)
// WatchEndpoints empty: WaitForSource(ctx, "127.0.0.1:3") == ErrNotWatched, returned at once.
func TestStopWatching(t *testing.T)
// After StopWatching, WaitForSource returns ErrNotWatched, and traffic through the tunnel still works.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/wgdev/ -run 'Source|StopWatching' -v`
Expected: FAIL.

- [ ] **Step 3: Implement `watch.go`**

A `conn.Bind` wrapper, as in the spike's `watchBind`, generalised to a set of endpoints. It wraps the receive functions from every `Open`, because wireguard-go reopens the bind when the listen port changes.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/wgdev/ -v -race`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/wgdev && git commit -m "feat: report datagram sources from listed endpoints"
```

### Task 7: Restart takeover

**Files:**
- Create: `internal/takeover/takeover.go`
- Test: `internal/takeover/takeover_test.go` (fake device), `internal/takeover/takeover_wg_test.go` (real WireGuard over bindtest)

**Interfaces:**
- Consumes: `wgdev.Key`, `(*wgdev.Device).WaitForSource`, `SetEndpoint`, `DialContext`; `wgtest.NewRemote`.
- Produces:

```go
type Device interface {
	WaitForSource(ctx context.Context, endpoint string) error
	SetEndpoint(pub wgdev.Key, endpoint string) error
}
type Peer struct {
	PublicKey wgdev.Key
	Endpoint  string         // endpoint the peer used before the restart
	ProbeAddr netip.AddrPort // tunnel address and a port that accepts TCP
	Until     time.Time      // recorded last handshake + 180 s
}
type ProbeFunc func(ctx context.Context, addr netip.AddrPort) error
type Result struct {
	PublicKey   wgdev.Key
	SourceSeen  bool
	SourceAfter time.Duration // from Start to the first datagram from Endpoint
	Recovered   bool
	After       time.Duration // from Start to the first successful probe
}
type Takeover struct{ /* unexported */ }
func Start(ctx context.Context, dev Device, peers []Peer, probe ProbeFunc) *Takeover
func (t *Takeover) Results() []Result   // snapshot, input order
func (t *Takeover) Done() <-chan struct{} // closed when every peer recovered or passed Until
```

Behavior, one goroutine per peer:
- a peer whose `Until` has passed gets its result at once (not recovered);
- otherwise the goroutine waits for the endpoint as a source until `Until`;
- then it calls `SetEndpoint` and probes every 500 ms (1 s per attempt) until a probe succeeds or `Until` passes.

Readiness is not decided here; the gateway reads `Results()` (Task 9).

- [ ] **Step 1: Write the failing tests with a fake device**

```go
func TestNoEndpointBeforeSource(t *testing.T)
// The fake releases WaitForSource for "203.0.113.7:4000" after 300 ms. SetEndpoint is
// never called before that, then exactly once with that endpoint; SourceAfter ≈ 300 ms.
func TestSilentPeerDoesNotBlockOthers(t *testing.T)
// Peers A and B, Until = now+1s; only A's source is released; probes succeed.
// Done closes within 1.2 s; A Recovered, B not Recovered and not SourceSeen.
func TestUnknownSourceTriggersNothing(t *testing.T)
// A listed with endpoint X; only source Y is released. After Done (Until = now+500ms):
// SetEndpoint never called; Recovered false.
func TestExpiredPeerSkipped(t *testing.T)
// Until in the past: Done closes within 10 ms; WaitForSource and SetEndpoint never called.
func TestEmptyListDoneAtOnce(t *testing.T)
// Start with no peers: Done closes within 10 ms; Results empty.
```

- [ ] **Step 2: Write the failing tests with real WireGuard**

The probe adapter is `func(ctx, a) error { c, err := g2.DialContext(ctx, a); if err == nil { c.Close() }; return err }`.

```go
func TestTakeoverRecoversStaleSession(t *testing.T)
// G1 (key K, binds[0]) and remote R (binds[1], keepalive 1 s, Serve 8080) establish a
// session. Close G1. G2 := wgdev.New with key K on the same binds[0], WatchEndpoints
// ["127.0.0.1:3"], AddPeer(R). Start(G2, [{R, "127.0.0.1:3", 10.33.0.5:8080, now+10s}]).
// Within 3 s: Results()[0].Recovered and SourceSeen.
func TestNoTakeoverNoRecovery(t *testing.T)
// Same setup without Start: dialing 10.33.0.5:8080 through G2 keeps failing for 3 s,
// which proves the test can tell the mechanism apart.
func TestTakeoverSendsNothingBeforeFirstDatagram(t *testing.T)
// A fresh bind pair with nothing on binds[1]. G2 on binds[0] wrapped in a counter of
// Send calls; WatchEndpoints ["127.0.0.1:3"]; Start with Until = now+1s.
// After Done: zero Sends.
```

- [ ] **Step 3: Run them to verify they fail**

Run: `go test ./internal/takeover/ -v`
Expected: FAIL, undefined `Start`.

- [ ] **Step 4: Implement `takeover.go`**

- [ ] **Step 5: Run them to verify they pass**

Run: `go test ./internal/takeover/ -v -race -count=3`
Expected: PASS on all three runs.

- [ ] **Step 6: Commit**

```bash
git add internal/takeover && git commit -m "feat: add listen-first restart takeover"
```

### Task 8: Address state in a ConfigMap

**Files:**
- Create: `internal/addrstate/store.go`
- Test: `internal/addrstate/store_test.go`

**Interfaces:**
- Produces:

```go
type PeerState struct {
	PublicKey     string    `json:"publicKey"` // base64
	Endpoint      string    `json:"endpoint"`
	LastHandshake time.Time `json:"lastHandshake"`
}
type State struct {
	Node  string      `json:"node"`
	Peers []PeerState `json:"peers"`
}
type Store interface {
	Load(ctx context.Context) (State, error)
	Save(ctx context.Context, s State) error
}
func ConfigMapName(gateway string, addr netip.Addr) string
type ConfigMapStore struct {
	Client    kubernetes.Interface
	Namespace string
	Gateway   string
	Name      string // from ConfigMapName
}
```

`ConfigMapName` uses `addr.String()` for IPv4. For IPv6 it uses `addr.StringExpanded()` with `:` replaced by `-`, so the name never ends in `-`. `Save` does a get-then-create-or-update inside `retry.RetryOnConflict`.

- [ ] **Step 1: Write the failing tests (client-go fake clientset)**

```go
func TestConfigMapName(t *testing.T)
// ("main", 203.0.113.11) -> "main-addr-203.0.113.11"
// ("main", 2001:db8::1)  -> "main-addr-2001-0db8-0000-0000-0000-0000-0000-0001"
// ("main", 2001:db8::)   -> ends in "-0000", and is a valid DNS subdomain
func TestLoadMissingIsEmpty(t *testing.T)    // empty fake: State{}, nil error
func TestSaveCreatesThenUpdates(t *testing.T) // two Saves with different Peers: the ConfigMap holds the second;
                                              // labels dialin.bluedynamics.eu/gateway=main and
                                              // app.kubernetes.io/managed-by=cloud-dialin; data key "state.json"
func TestLoadAfterSave(t *testing.T)          // round trip equals the saved State (times compared with Equal)
func TestSaveRetriesOnConflict(t *testing.T)  // PrependReactor returns a Conflict on the first update; Save succeeds
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/addrstate/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement `store.go`**

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/addrstate/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/addrstate && git commit -m "feat: keep gateway address state in a ConfigMap"
```

### Task 9: Gateway orchestration and status

**Files:**
- Create: `internal/gateway/gateway.go`, `internal/gateway/status.go`, `internal/gateway/peers.go`
- Test: `internal/gateway/gateway_test.go`, `internal/gateway/peers_test.go`

**Interfaces:**
- Consumes: Tasks 5 to 8.
- Produces:

```go
type PeerConfig struct {
	PublicKey wgdev.Key
	Address   netip.Addr
	ProbePort uint16
}
func ParsePeersFile(data []byte) ([]PeerConfig, error)
// JSON: [{"publicKey":"<base64>","address":"10.33.0.5","probePort":8080}]

type Options struct {
	Device           wgdev.Config // WatchEndpoints is filled by Run
	Peers            []PeerConfig
	Store            addrstate.Store
	Node             string
	Takeover         bool
	TakeoverDeadline time.Duration // 30 s in production
	ProbeInterval    time.Duration // 5 s
	ProbeTimeout     time.Duration // 2 s
	StateInterval    time.Duration // 5 s
}
func New(opts Options) *Gateway
func (g *Gateway) Run(ctx context.Context) error // closes the device and returns ctx.Err() on shutdown
func (g *Gateway) Status() Status
func (g *Gateway) Handler() http.Handler         // GET /status (JSON), /readyz, /healthz

type Status struct {
	Ready    bool           `json:"ready"`
	Takeover TakeoverStatus `json:"takeover"`
	Peers    []PeerStatus   `json:"peers"`
}
type TakeoverStatus struct {
	Done      bool           `json:"done"`
	Listed    int            `json:"listed"`
	Recovered int            `json:"recovered"`
	Peers     []TakeoverPeer `json:"peers"`
}
type TakeoverPeer struct {
	PublicKey          string  `json:"publicKey"`
	SourceSeen         bool    `json:"sourceSeen"`
	SourceAfterSeconds float64 `json:"sourceAfterSeconds"`
	Recovered          bool    `json:"recovered"`
	AfterSeconds       float64 `json:"afterSeconds"`
}
type PeerStatus struct {
	PublicKey     string    `json:"publicKey"`
	Address       string    `json:"address"`
	Endpoint      string    `json:"endpoint"`
	LastHandshake time.Time `json:"lastHandshake"`
	ProbeOK       bool      `json:"probeOK"`
	ProbeAt       time.Time `json:"probeAt"`
}
```

`Run` in order:
1. Load the address state.
2. Pick the listed peers: those in the state that are also configured, have an endpoint, and whose `LastHandshake + 180 s` is still ahead.
3. Create the device with `WatchEndpoints` set to their endpoints, and add every configured peer with its `/32`.
4. If `Takeover` is on, call `takeover.Start` with `Until = LastHandshake + 180 s` per peer.
5. Set `Ready` when every listed peer has recovered or `TakeoverDeadline` has passed, whichever comes first. With no listed peers, or with `Takeover` off, `Ready` is set at once. Then start the probe loop and the state loop.
6. Call `StopWatching` once `Done` closes.

The loops:
- **Probe loop:** its first round is immediate. It dials `Address:ProbePort` for every peer whose last handshake is under 180 s old.
- **Takeover result:** when a takeover result turns `Recovered`, it sets that peer's `ProbeOK` and `ProbeAt` at once.
- **State loop:** it saves the peers that have an endpoint and a handshake under 180 s old. It keeps every listed peer that has not recovered and whose `Until` is still ahead, with its old `PeerState`. Peers are sorted by key, and the loop saves only when the result changed.

`/readyz` returns 200 once `Ready` is set and 503 before.

- [ ] **Step 1: Write the failing tests**

They use bindtest, `wgtest`, an in-memory `Store` fake that records every `Save`, probe and state intervals of 200 ms, and a remote keepalive of 1 s.

```go
func TestParsePeersFile(t *testing.T)        // valid file; bad key, bad address, missing probePort: errors
func TestFreshStartIsReadyAtOnce(t *testing.T)
// Empty store: Ready within 100 ms; Takeover.Listed == 0. After the remote connects,
// the peer's ProbeOK becomes true and a Save holds one PeerState with Endpoint "127.0.0.1:3".
func TestRestartRecoversViaTakeover(t *testing.T)
// G1 runs until the store holds the peer; cancel G1 (its device closes). G2 with the same
// bind and store, Takeover on, deadline 5 s: Ready within 3 s; Takeover.Recovered == 1;
// the peer's ProbeOK is true within 100 ms of recovery.
func TestRestartWithoutTakeoverStaysDown(t *testing.T)
// Same with Takeover off: ProbeOK stays false for 3 s.
func TestNoStateWriteBeforeReady(t *testing.T)
// The store lists a peer whose remote is gone; deadline 2 s: no Save in the first 1.5 s.
func TestStateKeepsPendingPeer(t *testing.T)
// G1 and R establish the peer; close R, then cancel G1. G2: deadline 500 ms, the peer's
// Until 10 s ahead. Ready within 700 ms. Every Save before recovery still lists the peer.
// After 1.5 s a new remote with R's key starts (keepalive 1 s): the peer recovers, and
// the next Save holds a newer LastHandshake.
func TestExpiredOrUnconfiguredPeerNotListed(t *testing.T)
// The store holds a key not in Peers, and a configured peer whose LastHandshake is 200 s
// ago: Takeover.Listed == 0.
func TestReadyzBeforeAndAfter(t *testing.T)
// /readyz returns 503 while waiting for a listed peer and 200 after recovery.
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/gateway/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement `peers.go`, `gateway.go`, `status.go`**

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/gateway/ -v -race -count=3`
Expected: PASS on all three runs.

- [ ] **Step 5: Commit**

```bash
git add internal/gateway && git commit -m "feat: orchestrate gateway start, takeover, probes and address state"
```

### Task 10: Gateway binary and image

**Files:**
- Create: `cmd/gateway/main.go`, `Dockerfile.gateway`
- Modify: `Makefile` (targets `build-gateway`, `docker-build-gateway`; variable `GATEWAY_IMG ?= ghcr.io/bluedynamics/cloud-dialin-gateway:dev`)

**Interfaces:**
- Consumes: Task 9.
- Produces these flags, used verbatim by Task 11's DaemonSet:

| Flag | Default |
|---|---|
| `--gateway-name` | |
| `--namespace` | |
| `--node-name` | |
| `--public-address` | |
| `--private-key-file` | |
| `--peers-file` | |
| `--tunnel-address` | `10.33.0.1/24` |
| `--listen-port` | 51820 |
| `--status-address` | `:8080` |
| `--takeover` | true |
| `--takeover-deadline` | 30s |
| `--probe-interval` | 5s |
| `--probe-timeout` | 2s |
| `--state-interval` | 5s |

`main`:
- reads the key file (base64, trimmed) and the peers file;
- builds an in-cluster client-go client;
- names the store `ConfigMapName(gatewayName, publicAddress)` and serves `Handler()`;
- runs `Gateway.Run` until SIGTERM.

`Dockerfile.gateway` follows cloud-vinyl's `Dockerfile.agent`: a `golang:1.27` builder with `CGO_ENABLED=0`, distroless static nonroot, `USER 65532:65532`, and image labels for the title `cloud-dialin-gateway`, the source and the license.

- [ ] **Step 1: Build the binary and the image**

Run: `make build-gateway docker-build-gateway`
Expected: both succeed.

- [ ] **Step 2: Smoke-test the image**

Run: `docker run --rm ghcr.io/bluedynamics/cloud-dialin-gateway:dev --help`
Expected: usage lists every flag above, exit code 0.

- [ ] **Step 3: Run lint and unit tests**

Run: `make lint test`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add cmd/gateway Dockerfile.gateway Makefile && git commit -m "feat: add gateway binary and container image"
```

### Task 11: Restart recovery test

**Files:**
- Create: `e2e/restart/restart_test.go`, `e2e/restart/fixtures.go`, `e2e/restart/diagnostics.go` (all with build tag `restart`)
- Modify: `Makefile`. Target `test-restart` runs `go vet -tags restart ./e2e/...`, `golangci-lint run --build-tags restart ./e2e/...`, then `go test -tags restart ./e2e/restart/ -v -count=1 -timeout 40m`, with `KIND_CLUSTER` and `GATEWAY_IMG` in the environment.

**Interfaces:**
- Consumes:
  - Task 10's flags and Task 2's clusters and remote image;
  - Task 9's `/status` JSON, read through the API server pod proxy: `CoreV1().Pods(ns).ProxyGet("http", pod, "8080", "status", nil)`.
- Produces: `TestRestartRecovery`, `TestRestartWithoutTakeover`.

**Fixtures** (client-go typed objects, namespace `dialin-restart`):
- **Keys and peers:** Secret `main-key` (`privateKey`) and ConfigMap `main-peers` (`peers.json` with the remote: `10.33.0.5`, probe port 8080). The test generates both keypairs with `wgdev.GenerateKey`.
- **RBAC:** ServiceAccount `gateway`, Role `gateway` (`configmaps`: get, create, update), RoleBinding `gateway`.
- **DaemonSet `main-gateway`:**
  - `serviceAccountName: gateway`, nodeSelector `dialin.bluedynamics.eu/gateway: main`;
  - image `GATEWAY_IMG` with `IfNotPresent`;
  - ports 51820/UDP and 8080/TCP;
  - readiness probe `GET /readyz` on 8080 every 2 s, liveness probe `GET /healthz`;
  - pod security settings from the global constraints;
  - volumes: Secret `main-key` at `/etc/dialin/key` and ConfigMap `main-peers` at `/etc/dialin/peers`, both read-only;
  - env from the downward API: `NODE_NAME` (`spec.nodeName`), `POD_NAMESPACE` (`metadata.namespace`), `HOST_IP` (`status.hostIP`);
  - args: `--gateway-name=main --namespace=$(POD_NAMESPACE) --node-name=$(NODE_NAME) --public-address=$(HOST_IP) --private-key-file=/etc/dialin/key/privateKey --peers-file=/etc/dialin/peers/peers.json`.
- **Service `main-wireguard`:** NodePort 31820/UDP to 51820, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`.
- **Remote:** container `dialin-remote` on docker network `kind`, dialling `<KIND_CLUSTER>-worker`'s InternalIP on 31820.

- [ ] **Step 1: Write `TestRestartRecovery`**

```go
// Setup: fixtures applied, DaemonSet ready on 4 nodes, remote started,
// worker-1's gateway reports the peer with ProbeOK.
for i := 1; i <= 3; i++ {
	waitHandshakeYoungerThan(t, 10*time.Second, 130*time.Second) // the remote's own timers cannot recover within the budget
	waitAddressStateListsPeer(t)                                 // ConfigMap main-addr-<worker-1 IP> holds the endpoint
	old := gatewayPodOn(t, worker1)
	deletedAt := time.Now()
	deletePod(t, old)
	pod := waitNewRunningPod(t, worker1, old.UID)
	t.Logf("restart %d: pod IP %s -> %s", i, old.Status.PodIP, pod.Status.PodIP)
	st := waitTakeoverDone(t, pod, 240*time.Second) // poll /status every second
	p := st.Takeover.Peers[0]
	t.Logf("restart %d: source after %.1fs, recovered after %.1fs, %.1fs after delete",
		i, p.SourceAfterSeconds, p.AfterSeconds, time.Since(deletedAt).Seconds())
	if !p.SourceSeen || p.SourceAfterSeconds > 16 {
		dumpDiagnostics(t)
		t.Fatalf("restart %d: no datagram reached the new pod within 16 s (risk 1: stale conntrack or no delivery)", i)
	}
	if !p.Recovered || p.AfterSeconds > 18 {
		dumpDiagnostics(t)
		t.Fatalf("restart %d: datagram arrived but no tunnel within 18 s (risk 2: listen-first or NAT path)", i)
	}
	if i == 1 {
		watchStable(t, pod, 240*time.Second)
	}
}
```

`watchStable` polls `/status` every 5 s for 240 s, through the first rekey after a takeover (the gateway is the initiator then):
- It requires `ProbeOK` with `ProbeAt` advancing, and fails on two failed probe rounds in a row.
- It logs every change of `LastHandshake`. A change about 120 s after the takeover is the gateway's own rekey.

- [ ] **Step 2: Write `TestRestartWithoutTakeover`**

This is the control case:
1. Patch the DaemonSet args with `--takeover=false` and wait for the rollout.
2. Wait up to 240 s for the tunnel to come back on the remote's timers.
3. Wait for a handshake under 10 s old, then delete worker-1's pod.
4. Assert that `ProbeOK` stays false for 30 s after the new container starts. Otherwise: `t.Fatalf("control case recovered without takeover; the test cannot tell the mechanism apart")`.
5. Restore `--takeover=true` at the end.

- [ ] **Step 3: Write `dumpDiagnostics`**

It logs the following, without failing if a command is missing:
- the remote's `wg show wg0` from netns `site`;
- the old and new gateway pod logs;
- for kindnet, `docker exec <worker-1> conntrack -L -p udp`, filtered to 31820 and 51820;
- for Cilium, `cilium-dbg bpf ct list global` from the agent on worker-1, filtered to the remote's IP.

- [ ] **Step 4: Run against kindnet**

Run: `make docker-build-gateway e2e-cluster CNI=kindnet && make test-restart CNI=kindnet`
Expected: vet, lint and both tests PASS. The log shows three restarts with the source within 16 s and recovery within 18 s, and a stable tunnel through the first rekey.

- [ ] **Step 5: Commit**

```bash
git add e2e/restart Makefile && git commit -m "test: measure gateway restart recovery in kind"
```

### Task 12: Cilium run, results, gate

**Files:**
- Modify: `docs/superpowers/milestones/2026-12-m1-restart-recovery.md` (final section)
- Modify: `docs/superpowers/specs/2026-12-09-cloud-dialin-design.md` ("Risks to verify early", items 1 and 2)

- [ ] **Step 1: Run against Cilium**

Run: `make e2e-cluster-delete CNI=kindnet && make e2e-cluster CNI=cilium && make test-restart CNI=cilium`
Expected: both tests PASS. On a failure, keep the diagnostics output: the failure message already tells risk 1 from risk 2.

- [ ] **Step 2: Write the results**

Record in the milestone file, per variant:
- the three source and recovery times, and the time from delete to recovery;
- the handshake changes seen during `watchStable`;
- the control result;
- what the conntrack diagnostics showed;
- the versions: kind, node image, Cilium, wireguard-go.

Update spec risks 1 and 2 with the outcome and a link to the file.

- [ ] **Step 3: Commit**

```bash
git add docs/superpowers && git commit -m "docs: record milestone 1 restart recovery results"
```

- [ ] **Step 4: Gate**

Report the results to the maintainer and delete the cluster (`make e2e-cluster-delete CNI=cilium`). If both variants pass, plan 2 gets written next. If one fails, stop: the design needs revisiting before any further plan.
