# Milestone 2: data-plane results

Plan 2 ([2026-12-10-p2-data-plane.md](../plans/2026-12-10-p2-data-plane.md)) built the gateway's data plane: holding and letting go of peers, sending only to peers that send transport data, the initiation gate, probes, the proxy, EndpointSlices, member Leases, the drain and the metrics.
Sites still come from a static file.
Its gate is this record: the data-plane e2e tests pass with kube-proxy and with Cilium's production datapath, and milestone 1's restart tests still pass with their bounds unchanged.

Code: branch `feat/p2-data-plane`.
The Cilium run, the slow tests and the capacity check ran on 3bab602.
The kindnet run ran on the same tree, as one commit that was split into three afterwards (bdba6ad, b0e5ce7, 3bab602) without a change to the tree, so these records cite 3bab602 for it.
The kindnet run was repeated on 940da3c after the final review's fix wave (see [the re-run](#kindnet-re-run-after-the-fix-wave)); Cilium was not.
All other runs came before the fix wave; see [Outcome](#outcome).

## e2e tests in kind

Setup in both variants:

- kind with one control-plane node and four gateway nodes, worker-1 to worker-4.
  DaemonSet `main-gateway` on the gateway nodes, and Service `main-wireguard`: NodePort 31820/UDP to 51820, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`.
- The gateway pod runs non-root, with a read-only root filesystem, all capabilities dropped and no host network, with `terminationGracePeriodSeconds: 30`.
  The site file has the site `acme` with the ports `http` (Service port 80, gateway port 20001, target port 8080) and `alt` (81, 20002, 8081), and the peers A (`10.33.0.5`) and B (`10.33.0.6`).
  The selector-less ClusterIP Service `acme` gets its endpoints only from the gateway pods' EndpointSlices.
- Remote A is a NAT'd container on the `kind` network that dials worker-1's InternalIP on port 31820; remote B dials worker-3's.
  Both run kernel WireGuard with a keepalive of 15 s and HTTP servers on 8080 and 8081, which answer `remote-a` or `remote-b`.
- The caller is a pod on worker-2 that calls `http://acme/` with `wget -T 2`.
- The gateway runs with `--probe-interval=2s`, so that `watchStable` sees a newer probe in every 5 s poll; all other values are the defaults.
- Versions: kind v0.32.0, node image `kindest/node:v1.36.1` (Kubernetes v1.36.1); wireguard-go `golang.zx2c4.com/wireguard v0.0.0-20261024220952-b3bc704ef0ee`; the gateway image `sha256:f47828e0096d…` in both runs; Go 1.27.4 for the test.

Command: `make e2e-cluster CNI=<variant> && make test-e2e CNI=<variant>`.
`make test-e2e` runs the four data-plane tests and milestone 1's two restart tests in one `go test`.

What the tests check, with their bounds:

| Test | What it does | Bounds |
|---|---|---|
| `TestServiceReachesSite` | 20 calls through the Service; one call to port 81; the metrics of worker-1's pod | both remotes answer; `:81` answers with a remote's body; `dialin_port_reachable{site="acme",port="http"}` and `dialin_peer_connected{site="acme",peer="10.33.0.5"}` are 1 |
| `TestIsolation` | from remote A's container: a ping to the gateway address `10.33.0.1`, a ping to remote B, TCP to `10.33.0.1:20001`, to `10.33.0.6:8080` and to the API server's Service address `10.96.0.1:443` | the ping to the gateway answers; the other four fail with exit status 1; a call through the Service works afterwards |
| `TestDrainKeepsCallsWorking` | a call every 100 ms through the Service while worker-1's gateway pod is deleted | the pod's slice is gone within 2 s of the delete call; no call fails; some call reaches remote B |
| `TestNodeOutageStopsCalls` | `docker pause` on worker-1; 20 calls; `docker unpause` 25 s after the pause | worker-1's slice is gone within 15 s of the pause; all 20 calls reach remote B; the slice is back and ready within 60 s of the unpause; the pod still holds remote A, and `dialin_peer_released_total` for A did not grow |
| `TestRestartRecovery` | milestone 1's test: three deletes of worker-1's pod, then `watchStable` for 240 s | the remote's first datagram at the new pod within 16 s, the tunnel back within 18 s, both from the takeover's start |
| `TestRestartWithoutTakeover` | milestone 1's control case with `--takeover=false` | no handshake and no ProbeOK for 30 s after the container started; then the tunnel back on the remote's own timers within 240 s |

### kindnet (kube-proxy iptables)

Date: 2026-12-11.
Result: pass, exit code 0, 851.3 s for all six tests (Task 16's run B).

| Test | Result | Time | Numbers |
|---|---|---|---|
| `TestServiceReachesSite` | pass | 36.6 s | 20 calls: 10 to remote A, 10 to remote B; `:81` answered `remote-a`; both metrics 1 |
| `TestIsolation` | pass | 43.6 s | ping to `10.33.0.1` answered; the four negatives exit 1; the call afterwards reached remote B |
| `TestDrainKeepsCallsWorking` | pass | 62.5 s | slice gone 0.12 s after the delete call; new pod ready 14.1 s after it; 283 calls, 0 failed |
| `TestNodeOutageStopsCalls` | pass | 60.4 s | slice gone 8.3 s after the pause; the 20 calls reached remote B by 9.5 s; unpaused at 25.1 s; slice back and ready 1.0 s after the unpause; released total for A 0 before and after |
| `TestRestartRecovery` | pass | 322.6 s | see the restart table below |
| `TestRestartWithoutTakeover` | pass | 325.5 s | see below |

The drain test logs every call as one character (a = remote A, b = remote B):

```text
aabbbabaabaaabbbabbbbababbbbbaabaaaabbaababbbabbbbababbbbbaabbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbababaaabbbbabbabbbabababbbbabababaabaaabababaabbabaababbbabaabbbabaabbabaaaaaabaabbababa
```

Remote B served alone while worker-1's pod drained and its successor took the tunnel back; then both served again.

Task 16 also ran the four data-plane tests alone once before, on the same cluster: all passed (175.7 s).
That run's numbers: slice gone 0.12 s after the delete call, 299 calls with 0 failed; slice gone 10.3 s after the pause, slice back and ready 1.0 s after the unpause.

### Cilium on the production datapath

This is the Cilium result that counts: the install script's datapath check passed on every gateway node before the tests (see [The checked Cilium datapath](#the-checked-cilium-datapath)).

Date: 2026-12-11.
Test code and gateway at 3bab602.
Cilium v1.20.2 with the Helm values of `e2e/setup/install-cilium.sh` at 3bab602: kube-proxy replacement, native routing with BPF host routing, BPF masquerading, TCX attach mode, NodePort SNAT mode, full socket LB, and Cilium's WireGuard encryption with node encryption; no kube-proxy DaemonSet.
Worker-1 is `cloud-dialin-cilium-worker` (10.200.1.3), remote A is 10.200.1.7 and dials 10.200.1.3:31820, remote B is 10.200.1.8 and dials worker-3 at 10.200.1.2:31820.
Result: pass, exit code 0, 827.5 s for all six tests, at the first try.

| Test | Result | Time | Numbers |
|---|---|---|---|
| `TestServiceReachesSite` | pass | 11.5 s | 20 calls: 9 to remote A, 11 to remote B; `:81` answered `remote-a`; both metrics 1 |
| `TestIsolation` | pass | 41.5 s | ping to `10.33.0.1` answered; the four negatives exit 1; the call afterwards reached remote A |
| `TestDrainKeepsCallsWorking` | pass | 66.2 s | slice gone 0.11 s after the delete call; new pod ready 16.6 s after it; 301 calls, 0 failed |
| `TestNodeOutageStopsCalls` | pass | 55.3 s | slice gone 10.5 s after the pause; the 20 calls reached remote B by 12.0 s; unpaused at 25.1 s; slice back and ready 1.0 s after the unpause; released total for A 0 before and after |
| `TestRestartRecovery` | pass | 323.5 s | see the restart table below |
| `TestRestartWithoutTakeover` | pass | 329.5 s | see below |

The drain test's trace; the test gives the letters in the order the bodies first appear, so here a is remote B:

```text
calls to http://acme/: 301 ok, 0 failed; in order (a = "remote-b", b = "remote-a", x = failed):
aabaaaaabababbaaabaaabbaabbabbabbaabbbaabbbaaabaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaabaababbbabbbbbabbabbaaabaabaabaaaabaabaaabaaaabababbabababaabbaabababbbaaaabbbbabababababababbaabba
```

As with kindnet, remote B served alone while worker-1's pod drained and its successor took the tunnel back.

The outage numbers differ from kindnet's by about 2 s (slice gone 10.5 s against 8.3 s after the pause).
Both are inside the 15 s bound and consistent with C11: the observer counts the Lease duration of 10 s from the moment it saw the last `renewTime` change, which lies up to one renewal interval (2 s) before the pause, and it reads the Leases every 2 s.

### Comparison

| Test | Bound | kindnet | Cilium |
|---|---|---|---|
| `TestServiceReachesSite` | both remotes answer | 10 / 10 of 20 | 9 / 11 of 20 |
| `TestIsolation` | four negatives exit 1 | pass | pass |
| `TestDrainKeepsCallsWorking`: slice gone after the delete | 2 s | 0.12 s | 0.11 s |
| `TestDrainKeepsCallsWorking`: failed calls | 0 | 0 of 283 | 0 of 301 |
| `TestNodeOutageStopsCalls`: slice gone after the pause | 15 s | 8.3 s | 10.5 s |
| `TestNodeOutageStopsCalls`: slice back and ready after the unpause | 60 s | 1.0 s | 1.0 s |
| `TestRestartRecovery`: first datagram after the takeover's start | 16 s | 7.7 s to 8.3 s | 7.9 s to 9.0 s |
| `TestRestartRecovery`: tunnel back after the takeover's start | 18 s | 7.8 s to 8.4 s | 8.0 s to 9.1 s |
| `TestRestartWithoutTakeover`: no recovery in the window | 30 s | held | held |

## Restart recovery against milestone 1

The restart tests are milestone 1's, with their bounds unchanged (first datagram within 16 s, tunnel back within 18 s, the control window of 30 s).
What changed around them: the site has two ports and two peers, the gateway runs the gate, the prober, the proxy, the slices and the member Lease, and the old pod drains before it exits.
"Source" and "recovered" are the new pod's own numbers from the takeover's start; "after delete" is the test's, from the delete call to the status read that saw the takeover done (polled once a second); "old pod gone" is from the delete call until the pod object was gone.

| Run | Restart | Handshake age at delete | Source | Recovered | After delete | Old pod gone |
|---|---|---|---|---|---|---|
| Milestone 1, kindnet (f7fb872) | 1 | – | 8.7 s | 8.8 s | 10.3 s | 0.8 s |
| | 2 | – | 9.2 s | 9.3 s | 11.0 s | 1.0 s |
| | 3 | – | 8.4 s | 8.5 s | 10.0 s | 1.0 s |
| Plan 2, kindnet (3bab602) | 1 | 4.3 s | 7.7 s | 7.8 s | 14.0 s | 6.0 s |
| | 2 | 3.2 s | 8.2 s | 8.3 s | 14.3 s | 5.8 s |
| | 3 | 0.2 s | 8.3 s | 8.4 s | 15.0 s | 6.0 s |
| Milestone 1, Cilium production datapath (f984d5c) | 1 | 5.1 s | 8.5 s | 8.6 s | 10.3 s | 0.8 s |
| | 2 | 5.9 s | 8.6 s | 8.7 s | 10.0 s | 1.0 s |
| | 3 | 0.4 s | 8.8 s | 8.9 s | 10.0 s | 1.0 s |
| Plan 2, Cilium production datapath (3bab602) | 1 | 2.3 s | 7.9 s | 8.0 s | 14.3 s | 5.8 s |
| | 2 | 4.4 s | 8.1 s | 8.2 s | 15.0 s | 6.0 s |
| | 3 | 0.9 s | 9.0 s | 9.1 s | 15.0 s | 6.0 s |

| Run | `watchStable` (240 s) | Control: back after rollout | Control: window | Control: back after delete |
|---|---|---|---|---|
| Milestone 1, kindnet | ProbeOK held; 1 rekey, 120.0 s after the takeover's handshake | 117 s | no handshake, no ProbeOK (31 reads) | 117 s |
| Plan 2, kindnet | ProbeOK held, no failed round, no failed read; 1 rekey, 121.2 s after the takeover's handshake | 114 s | no handshake, no ProbeOK (30 reads; listed 1, recovered 0) | 116 s |
| Milestone 1, Cilium production datapath | ProbeOK held; 2 rekeys, 120.0 s and 240.0 s | 117 s | no handshake, no ProbeOK (31 reads) | 117 s |
| Plan 2, Cilium production datapath | ProbeOK held, no failed round, no failed read; 1 rekey, 121.0 s after the takeover's handshake | 117 s | no handshake, no ProbeOK (31 reads; listed 1, recovered 0) | 115 s |

The control case's times are seconds after the new container started.

What the comparison shows:

- Source and recovered stay in milestone 1's range: about 8 s after the takeover's start, and the tunnel back about 0.1 s after the first datagram, without a crossing.
- "Old pod gone" grew from about 1 s to about 6 s, and "after delete" from about 10 s to about 14 s to 15 s.
  That is the drain: the old pod keeps its site ports open for 5 s after SIGTERM (`--drain-delay`) before it exits.
  The time from the old pod's end until the test saw the takeover done ("after delete" minus "old pod gone") stays in milestone 1's range, 8 s to 10 s.
- `watchStable` held ProbeOK for 240 s through the gateway's own rekey, which the initiation gate let pass: the probes bring transport data every 2 s here.
- The control case still shows no recovery without the takeover in its 30 s window.

## The checked Cilium datapath

`make e2e-cluster CNI=cilium` installs Cilium v1.20.2 with `e2e/setup/install-cilium.sh` (Helm chart 1.20.2, agent image `quay.io/cilium/cilium:v1.20.2`; no kube-proxy DaemonSet).
After the rollout the script reads `cilium-dbg status --verbose` from the agent on every gateway node and fails if one of the production datapath's modes is not in effect there.
It reported:

```text
install-cilium.sh: datapath verified on cloud-dialin-cilium-worker cloud-dialin-cilium-worker2 cloud-dialin-cilium-worker3 cloud-dialin-cilium-worker4: kube-proxy replacement, native routing, BPF host routing, BPF masquerading, TCX, WireGuard with node encryption, NodePort SNAT, full socket LB
```

The script prints the status lines only when a check fails, so they were read once more from the same agents right after the install, before the tests.
The lines it checks, on worker-1 (`cloud-dialin-cilium-worker`, 10.200.1.3):

```text
KubeProxyReplacement:   True   [eth0    10.200.1.3 fc00:f853:ccd:e793::3 fe80::18ec:a9ff:fefd:3c2b (Direct Routing)]
Routing:                Network: Native   Host: BPF
Attach Mode:            TCX
Masquerading:           BPF   [eth0]   10.244.0.0/16  [IPv4: Enabled, IPv6: Disabled]
Encryption:       Wireguard       [NodeEncryption: Enabled, cilium_wg0 (Pubkey: s2cccqlayv26b2aBfWuR5i/Ibrb1e2b8DpPsSmwNoz0=, Port: 51871, Peers: 4)]
```

and in its kube-proxy replacement details:

```text
  Socket LB Coverage:   Full
  Mode:                 SNAT
```

The agents on worker-2 to worker-4 reported the same modes, each with `NodeEncryption: Enabled`.
The agent on the control-plane node reported `NodeEncryption: OptedOut`, as in milestone 1: Cilium opts control-plane nodes out of node encryption by default.
The cluster's `cilium-config` has `enable-wireguard` true, `encrypt-node` true and `wireguard-persistent-keepalive` 0s.

## Slow tests

`make test-slow` runs the unit tests that wait for WireGuard's own timers (C16), with real wireguard-go devices on the in-memory network: `go test -tags slow ./internal/... -run 'Silent|RekeyAfterTakeover' -count=1 -timeout 10m`.

Date: 2026-12-11, on 3bab602, right after the Cilium run, with the idle kind cluster still up.
Result: pass, exit code 0, 2 min 33 s.

| Test | What it shows | Result |
|---|---|---|
| `TestSilentRemoteGetsNoInitiation` | a remote that stops answering gets no handshake initiation from the gated device | pass, 42.0 s; 5 initiations blocked in 40 s, none left |
| `TestSilentRemoteGetsInitiationsWithoutGate` | the control: without the gate the device's own initiation does leave | pass, 16.2 s |
| `TestRekeyAfterTakeoverPassesTheGate` | after a restart takeover the gateway's rekey at 120 s passes the gate and the tunnel stays up for 135 s | pass, 150.2 s; recovered 15.1 s after the start, first datagram after 15.0 s; the handshake 15.0 s old at the end, 0 initiations blocked |
| `TestSilentPeerDoesNotBlockOthers` (`internal/takeover`) | matches the `-run` pattern; a quick unit test | pass, 1.0 s |

The blocked initiations come at about 15 s after the unanswered dial and then every 5 s, so a 40 s window holds 5 or 6 of them; Task 7's run had 6.
A handshake 15 s old at the end of the rekey test means the rekey ran about 120 s after the takeover's handshake, at its first attempt.

## Capacity check

`make test-capacity` (C17, Task 15) builds one pod's data plane from the packages in one test process, in the order of `gateway.Run`, with the production timings, on the in-memory network of `internal/wgtest`:

- 500 sites with 3 ports and 3 peers each: 1,500 peers, 1,500 ports and 4,500 probe entries; the proxy listens on `127.0.0.1`.
- 50 remotes, the first peer of each of the first 50 sites, with a keepalive of 15 s and an echo server on their three target ports.
- The tunnel is `10.33.0.1/21`, because 1,500 peers do not fit into a `/24`.
- Every socket's inbox in the harness holds 64 Ki datagrams, and the test logs the datagrams a full inbox lost, so that the harness does not limit the measurement.

Machine: one laptop, Intel Core i7-11370H (4 cores, 8 threads, 3.3 GHz base, 4.8 GHz boost), 64 GB of memory (62.5 GiB usable), TUXEDO OS 24.04.5 LTS (based on Ubuntu 24.04), Linux 7.0.0, x86_64; Go 1.27.4; open-file limit 1,048,576.
The test, the 50 remote devices, their netstacks and echo servers, and the callers all share the 8 threads and the process with the pod's data plane.

| Step | Threshold | Task 15, run 1 (0d9e16a) | Task 15, run 2 (0d9e16a) | Final commit (3bab602) |
|---|---|---|---|---|
| open the device and add 1,500 peers | under 10 s | 167 ms | 163 ms | 176 ms |
| open 1,500 listeners | succeeds | 41 ms | 68 ms | 48 ms |
| all 50 remotes held and all their 150 entries passing | within 60 s | 6.0 s | 7.1 s | 2.0 s |
| `tracker.Poll` over 1,500 peers, median of 20 | under 100 ms | 2.09 ms (1.93 to 2.71) | 1.92 ms (1.82 to 8.87) | 2.48 ms (2.23 to 4.12) |
| one `prober.Tick` over the 150 held entries | under 2 s | 6.2 ms | 5.2 ms | 6.4 ms |
| 1,000 echo connections at once, 20 per active site | all within 15 s | 1,000, slowest 87 ms | 1,000, slowest 85 ms | 1,000, slowest 113 ms |
| each sends and reads 64 KiB blocks for 10 s | no failure; at least 125,000,000 bytes (100 Mbit/s) | 0 failed; 1,144,311,128 bytes, 915.4 Mbit/s | 0 failed; 1,156,687,716 bytes, 925.4 Mbit/s | 0 failed; 919,389,268 bytes, 735.5 Mbit/s |
| bytes per connection in those 10 s | logged | 655,360 to 2,424,832 | 668,760 to 2,883,584 | 506,260 to 1,900,544 |
| datagrams lost to a full harness inbox | logged | 0 | 0 | 0 |
| `json.Marshal` of an address state with 1,500 peers and IPv6 endpoints | under 512 KiB | 262,529 bytes | 262,529 bytes | 262,529 bytes |
| `Writer.Sync` for 500 sites, then once more | the second makes no API call | 500 creates, then 0 calls | 500 creates, then 0 calls | 500 creates, then 0 calls |
| whole test | | 16.6 s | 17.7 s | 12.7 s |

Every threshold holds in all three runs.
Task 15's two runs ran directly one after the other.
The final run came right after the slow tests, with the idle five-node kind cluster of the Cilium run still up (about half a CPU thread, read with `docker stats`); its throughput was about 20 % lower, still more than 7 times the target.
Task 15's other full runs gave 878 to 931.5 Mbit/s; the one at 878 Mbit/s ran with the old inbox of 4,096 datagrams, which lost 4,969 datagrams while other work ran on the machine.

The hold step's time depended on one remote: a tracker poll can fall between a remote's handshake initiation and its first keepalive, so the peer was held but `CanSend` still false, the prober recorded `no-session` and probed again only after the full 5 s interval.
Task 15's runs hit that case, the final run did not.
The final review's fix wave changed the prober after these runs (baef9a9): it probes such a peer again at the next tick once the pod may send to it, so the delay is now about one tick (1 s), unless a slow probe holds that tick (carry-over item 13).

What the numbers say about risk 4 of the spec (wireguard-go throughput and CPU against the capacity target):

- The CPU cost of the data plane at the target size is far below the limits: reading 1,500 peers' counters takes about 2 ms a second, a round of 150 probes about 6 ms, and 1,000 connections are set up within about 0.1 s.
- One process moved 735 to 925 Mbit/s through 1,000 connections on 8 threads, while it also ran both ends of every tunnel and connection. That is several times the 100 Mbit/s per pod of the target.
- This is CPU throughput, not a statement about datagrams lost under bursts.
  The harness inbox of 64 Ki datagrams is deeper than a pod's UDP receive buffer: wireguard-go asks for 7 MiB, but without `CAP_NET_ADMIN` the kernel caps the buffer at the node's `net.core.rmem_max` (212,992 bytes by the kernel's default).
  A short stall therefore drops datagrams earlier in a pod, where the callers' TCP congestion control reacts.
- The harness bind sends one datagram per call, where Linux's standard bind batches, and both ends of every tunnel encrypt and decrypt in the same process, so the figure is conservative for the pod.

## What the initiation gate does not close

The gate (C4, Task 7) lets a handshake initiation leave only towards an endpoint the restart takeover expects, or towards a peer whose transport data the pod saw within 12 s on its own clock.
It stops wireguard-go's own handshake, which comes at least 15 s after the peer's last packet.
The slow test `TestSilentRemoteGetsNoInitiation` shows it: 5 initiations blocked in 40 s and none left in this run, 6 in Task 7's.
Two cases stay open, by design of the 12 s window:

- **A rekey that falls into the 12 s after a remote moved away.**
  A pod that is the initiator of its session (after a restart takeover) rekeys when it sends after 120 s.
  If that send falls into the 12 s after the remote's last transport data, the initiation passes the gate and goes to the remote's old endpoint.
  A remote that moved by restarting its interface and kept its source port answers it and is pulled back to the old pod.
- **A handshake right after a process pause.**
  The tracker's clock advances by at most 3 s per read (C5), so after a pause the pod counts the peer's last transport data as only a few seconds older than before, and the window is still open.
  A handshake the device starts right after the pause, when its overdue timers fire, passes.

Both cases concern a peer the pod held and received transport data from, and a remote is pulled back only when it kept its source port.
The stickiness scenarios of the spec's e2e layer (a peer moved by restarting its interface; 45 s of packet loss), which come with the Chainsaw suite of plan 4, measure how often it matters.

A blocked initiation still counts in the peer's tx bytes, because the bind reports it as sent; the help text of `dialin_peer_transfer_bytes_total` says so.

## Deviations from the plan

Decisions and fixes during execution that changed what the plan's text prescribes, each with its reason.
Process decisions (models, commit trailers, review rounds) are left out.

| Task | Change | Reason |
|---|---|---|
| 1 | Extra commit bbced92 renames the log key `err` to `error` everywhere. | The Global Constraints name `error`; every later task adds logs, so one rename early is cheapest. |
| 3 | Extra refactor commit 586e762 (shared remote start); `wgtest.Unreachable` is built and tested here. | The review change to C6 added `Unreachable` after the plan was written, and Task 4 needs it. |
| 4 | Extra commit 772116e: the raw remote's gateway peer gets the allowed IP `0.0.0.0/0`, and peer B of the peer-to-peer test is a raw remote. `DialContext` returns the netstack error unwrapped. | With a `/32` the isolation tests could never fail: wireguard-go drops such packets on its own. |
| 4 | Extra commit 9b8f4c9: `wgtest.Ping` instead of `tuntest.Ping`. | `tuntest.Ping`'s checksums are complemented twice, and gVisor drops the packet. |
| 4 | Extra commit 4187c19: gVisor's log lines go through slog (`netstack.SetLogger`), which sets the emitter and level on gVisor's logger instead of `log.SetTarget`. | gVisor printed a glog line ("Martian packet dropped") that a remote can trigger, against the JSON log rule; its package loggers capture the logger at init. |
| 7 | Extra refactor commits 6a378fd (`wgtest.DialEvery`) and 5ace895 (test helper split, fix round 1); files beyond the plan's list (`tracker.go` and its tests, `wgtest/dial.go`, `device_test.go`, `.golangci.yml`); the `slow` tag in `.golangci.yml` and `go vet -tags slow` in `make lint`. | The slow tests need the split helpers; structural changes go first; an unlinted tagged file escapes the gates. |
| 9 | Extra fix commit 82bf6e5: wireguard-go's "no known endpoint for peer" lines go to Debug. | A send to a peer without endpoint is expected by design after a let-go and logged up to about 20 times per peer at Error. |
| 12 | Extra test commit da1befe asserts the tracker's display fields by value. | Task 12 publishes them; the Task 6 review found them unasserted. |
| 13 | Extra refactor commit 1bb4e46 (the gateway uses `hold.SessionLifetime`) and fix commit a48d3dc (the proxy asks the selector again after it attached a connection to its peer). | A connection admitted while its peer was let go could miss the abort. |
| 13 | Two milestone 1 unit assertions now expect ProbeOK within 2 s after Recovered, not at once or within 100 ms. | C13: recovery means a completed handshake, and ProbeOK means every port passes, which the prober decides at its 1 s ticks. The e2e bounds are unchanged. |
| 13 | The plan's two feat commits are one, 574f956; extra fix commit 1ac1adc shares one device read among the takeover's recovery probes. | The first commit did not build alone; the review found a full device read every 50 ms per probing peer. |
| 14 | `DrainDelay` counts from the drain's start, so the slice deletion (3 s limit) runs inside it; worst case 5 + 20 + 3 = 28 s. | The plan's steps in sequence could take 31 s, over the 30 s grace period. |
| 14 | A takeover the drain cuts short still resets every listed peer it did not recover. | Otherwise those peers kept the takeover's endpoint while the device stayed open, against "never start a handshake". |
| 15 | The `capacity` tag joins `make lint` and `.golangci.yml`; extra harness commit 8b0be5c adds `Network.Overflows` and `NewNetworkWithInbox`, and the check uses inboxes of 64 Ki; its tunnel is `10.33.0.1/21`, not `/24`. | The tagged test must be linted; a capacity number must measure the gateway, not the harness (a first run lost 4,969 datagrams to the 4,096 inbox); 1,500 peers do not fit into a `/24`. |
| 16 | The plan's one commit is three: bdba6ad (refactor: the remote type), b0e5ce7 (milestone 1's finding-13 test fixes), 3bab602 (the new tests). The gateway runs with `--probe-interval=2s` in the e2e. | Structural changes go first. With the default 5 s interval and 1 s ticks, the prober's period is 5 s to 6 s, so `watchStable`'s 5 s polls could miss a newer probe. |
| Final review | The netstack takes from the tunnel only ICMP echo requests, and ICMP errors only when they quote a packet from the gateway to the error's sender (commit b360359). C6 as first decided let every ICMP packet in. | gVisor hands an ICMP error to the TCP connection its quote names, without checking that it comes from that connection's peer. A peer could therefore forge errors about the gateway's connections to another peer: a host unreachable ended a dial to that peer at once, and a fragmentation needed with MTU 0 shrank its segments to one byte, both shown by unit tests. The dropped ICMP carries nothing the gateway needs. |
| Final review | `--lease-duration` must be whole seconds and at least 1 s, and `--lease-renew-interval` at most a third of it; a Lease with a duration of 0 s or less counts with the observing pod's own `--lease-duration` (commit b86a055). | The Lease stores its duration in whole seconds: a duration below 1 s was written as 0 s, and every other pod judged the pod dead at once and deleted its slices. |
| Final review | The prober probes an entry again at the next tick when its last probe found no session and the pod may now send to the peer (commit baef9a9); C7 probes a newly held peer at once and then only after the interval. | The first probe of a newly held peer often came before its first keepalive, so a new site turned ready up to about 5 s late. |
| After the final review | The netstack drops every ICMP fragment, the first one too. | The first fragment was checked like a whole message and later fragments passed, which was safe only through the pinned gVisor's reassembly overlap policy, and no test pinned it. The cost is that a ping must fit into one packet. |

## kindnet re-run after the fix wave

`make e2e-cluster CNI=kindnet && make test-e2e CNI=kindnet` ran again on 940da3c, the head after the final review's fix wave.
All six tests pass, in 822.7 s in all:

| Test | Result | Time |
|---|---|---|
| `TestServiceReachesSite` | pass | 12.7 s |
| `TestIsolation` | pass | 41.5 s |
| `TestDrainKeepsCallsWorking` | pass | 63.1 s |
| `TestNodeOutageStopsCalls` | pass | 60.3 s |
| `TestRestartRecovery` | pass | 324.7 s |
| `TestRestartWithoutTakeover` | pass | 320.3 s |

- **Service:** 20 calls, bodies from remote A 12 times and from remote B 8 times; the call on port 81 succeeds; `dialin_port_reachable{http,acme}` and `dialin_peer_connected` are 1.
- **Isolation, with the narrowed ICMP filter:** the ping to remote B fails; TCP to a site port at the gateway address, to remote B's site port and to the API server's Service address each fail; the call afterwards succeeds. The ping to the gateway address succeeds, as the test requires.
- **Drain:** the slice was gone 0.11 s after the delete call, the new pod was ready 14.6 s after it, and 285 calls succeeded with none failed.
- **Node outage:** the slice was gone 8.5 s after the pause (bound 15 s); 20 calls reached remote B 9.8 s after it; after the unpause the slice was back and ready 1.0 s later, and remote A stayed held throughout.
- **Restarts** (bounds 16 s for the first datagram, 18 s for recovery): 8.9 s and 9.0 s, 7.6 s and 7.7 s, 9.3 s and 9.4 s in three restarts. `watchStable` held `probeOK` for 4 minutes through one handshake change.
- **Control without takeover:** the tunnel came back on the remote's own timers after 116 s and 117 s, with no handshake and `probeOK` false for 30 s.

Cilium was not run again: the fix wave changed the pod-internal netstack filter, the Lease validation, the prober and the documents, and nothing that depends on the CNI.

## Decisions on these results

The project owner decided on the results of plan 2 as follows.

### Decided

1. **The narrowed ICMP filter** (the deviation from C6 as first decided, which let all ICMP in; see the row "Final review" of [Deviations from the plan](#deviations-from-the-plan)): accepted.
   Only echo requests and errors about the sender's own connections enter the netstack.
2. **The ICMP fragment rule:** ICMP fragments are dropped, the first one too (`acceptedICMPv4` in `internal/netstack/tun.go`).
   Before, non-first fragments passed, which was safe only because of the pinned gVisor's reassembly overlap policy, and no test pinned that policy.
   Now the filter's decision never depends on how the stack reassembles packets.
   The cost: a ping whose packet does not fit into one tunnel packet (more than about 1,392 bytes of payload at MTU 1420) gets no answer; a normal ping fits.
   A test covers an unfragmented echo request and error (accepted) and every kind of fragment (dropped).
3. **The EndpointSlice limits at the capacity target** (final review; carry-over items 21 and 22): accepted for now.
   A pod writes and deletes its slices with one API call per slice, in sequence, and its client allows a burst of 100 calls and then 50 per second.
   At the target of 500 sites per pod this gives:
   - the drain deletes only about 250 slices within its 3 s; above about 250 held sites per pod, the rest stay ready for a pod whose site ports close 5 s after the signal, until its member Lease expires 15 s to 40 s later, so a rollout sends calls to a closed port;
   - the cleanup after a dead member takes 18 s to 20 s instead of about 12 s (Goal 5: 15 s), because deleting 500 slices adds about 8 s, on the goroutine that also renews the pod's own Lease;
   - a restarted pod needs about 8 s to write its slices;
   - a dead member's cleanup can delete the fresh slices of a pod that has just restarted on that node; that pod then serves no caller until its writer reads its slices again, up to 5 minutes later, and no metric shows it.

   The numbers follow from the client's rate limit; they are not measured, because the capacity check has no API server.
   They stay the first data-plane items of plan 3, unchanged: it deletes a node's slices with one call, moves the deletes off the member loop, writes the slices in parallel and lets the owner check its own slices often.
4. **What the initiation gate still lets through** (the two open cases in [What the initiation gate does not close](#what-the-initiation-gate-does-not-close)): it stays a documented known rest.
   The stickiness scenarios of the plan 4 e2e layer measure how often it matters, and it is revisited then.

5. **A per-site connection limit** (C8): plan 3 adds an optional limit as a field on the site resource, with a default of about 200 connections.
   The proxy has no idle timeout, and the 2,000-connection limit per pod is shared by all sites on that pod, so one slow or hung site with retrying callers could fill it, and the pod would then refuse new connections for every site.
   A per-site limit contains that to the one site.
   It is preferred over an idle timeout, which could cut off legitimately long requests.
   Normal use, a handful of concurrent requests per site, never comes near 200, and `dialin_proxy_active_connections{site,port}` already shows the count.
   See the spec items of the carry-over.

### Decided, with work for a later plan

6. **Metric cardinality at the capacity target:** the project owner cannot size the Prometheus budget yet and thinks the number of series may become a problem.
   Plan 3 estimates the series per pod at the target and designs a reduction, for example optional per-peer series (carry-over item 24).
   The first estimate from the collector's label sets is about 24,000 series per pod, up to about 46,500 when every reason label occurs.
7. **The pod's UDP receive buffer:** a pod cannot raise its socket buffer above the node's `net.core.rmem_max`, and the capacity number is CPU throughput, which does not cover bursts.
   This must go into the user documentation: plan 4's Sphinx documentation names the sysctl, says why it matters and states the limit of the capacity figure (carry-over item 39).

## Outcome

Plan 2's gate holds.
The data-plane e2e tests pass with kube-proxy (kindnet) and with Cilium's production datapath, on Cilium at the first try, and milestone 1's restart tests still pass with their bounds unchanged.
In the six restarts of the two variants the remote's first datagram reached the new pod 7.7 s to 9.0 s after the takeover's start (bound 16 s), and the tunnel was back 7.8 s to 9.1 s after it (bound 18 s), without a crossing.
The drain lost no call (0 of 283 and 0 of 301), and the pod's slice was gone 0.11 s to 0.12 s after the delete call (bound 2 s).
After a node outage the slice was gone 8.3 s and 10.5 s after the pause (bound 15 s), and back and ready 1.0 s after the unpause.
The isolation test found the gateway address answering a ping and nothing else reachable from a remote.
The slow tests show the initiation gate at work: 5 initiations blocked in 40 s, none left.
The capacity check met every threshold at the target size, and one process moved 735 to 925 Mbit/s through 1,000 connections, several times the 100 Mbit/s per pod of the target.

The final whole-branch review found one critical gap, which its fix wave closed before the merge: a peer could forge ICMP errors about the gateway's connections to another peer.
The same wave made the gateway reject Lease durations the API cannot express, made the prober probe a newly held peer again once the pod may send to it, and corrected comments and these records (see the last rows of [Deviations from the plan](#deviations-from-the-plan)).
The Cilium, slow and capacity runs above ran on 3bab602, before the fix wave, and Cilium was not run again, because nothing in the wave depends on the CNI.
Unit tests cover the fix wave's changes, `make test-slow` passed again on 028ad9d, and the kindnet e2e tests passed again on 940da3c, `TestIsolation` with the narrowed ICMP filter (see [the re-run](#kindnet-re-run-after-the-fix-wave)).
The project owner accepted the narrowed ICMP filter and decided to drop every ICMP fragment, which a later commit implements; the slice API limits, the initiation gate's known rest, the metric cardinality, the UDP receive buffer and the per-site connection limit have decisions and a place in the carry-over, and nothing is still open (see [Decisions on these results](#decisions-on-these-results)).

Limits of these results: one host; kind with two remotes, each dialing one gateway node; two peers for one site in the e2e; and a capacity check on an in-memory network without an API server, so the EndpointSlice limits at the target (decision 3) are derived, not measured.
The full list of what plan 3 inherits is [p2-carryover-for-plan-3.md](../plans/p2-carryover-for-plan-3.md).
