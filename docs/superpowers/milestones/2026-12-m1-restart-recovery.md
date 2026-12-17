# Milestone 1: restart recovery results

## Pre-gate

The pre-gate runs the throwaway spike gateway (`docs/superpowers/spikes/2026-12-09-failover/gw`) in kind.
It answers one question: does a freshly started gateway pod on the same node receive the remote's WireGuard datagrams after the previous pod died, and does traffic flow again when the gateway listens first and sets the endpoint afterwards?

Setup in both variants:

- Service `pregate`: NodePort 31820/UDP to 51820, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`.
- The remote is a NAT'd container on the `kind` network with `LISTEN_PORT=51821` and a keepalive of 15 s.
- Pod A runs `-mode active`, pod B runs `-mode standby-wait -endpoint <remote IP>:51821 -cap 90`, both on `<cluster>-worker`.
- `t0` is taken (`date +%s.%N`) immediately before pod A is deleted, after the remote's handshake is younger than 10 s.
- Pod A is deleted with `--grace-period=1`, and the script waits until it is gone.
  The spike handles no SIGTERM, and as PID 1 it would otherwise linger for the full 30 s grace period.
- Pod B starts once pod A is gone.
- Versions: kind v0.32.0, node image `kindest/node:v1.36.1`, spike wireguard-go `golang.zx2c4.com/wireguard v0.0.0-20261024220952-b3bc704ef0ee`.

Command: `make e2e-cluster CNI=<variant> && make pregate CNI=<variant>`.

### kindnet (kube-proxy iptables)

Date: 2026-12-10.
Result: pass, exit code 0.

Pod A log:

```text
ERROR: wg: 2026/12/10 14:16:11 peer(jrpu…9og4) - Failed to send handshake initiation: no known endpoint for peer
OK: traffic flows 3.9s after the switch
```

Pod B log:

```text
first datagram from 10.200.1.7:51821 after 9.2s
OK: traffic flows 9.2s after the switch
```

- Pod B's start time minus `t0`: 0.9 s (the pod's `startTime` has a resolution of one second).
- Pod A IP 10.244.1.4, pod B IP 10.244.1.5, remote IP 10.200.1.7, node IP 10.200.1.5.
- The first datagram arrives with the next keepalive, so its time is bounded by the 15 s keepalive.
- Traffic flows in the same instant as the first datagram.
- A first run of the same cluster hit a harness bug in the timing line (a locale problem in `printf`), not in the gate; its gateway result was the same (first datagram after 9.8 s, traffic after 9.8 s).

### Cilium (kube-proxy replacement)

Date: 2026-12-10.
Cilium v1.20.2 (`quay.io/cilium/cilium:v1.20.2`), kubeProxyReplacement=true, native routing.
The cluster used the Helm values of a571b5c, the same as the restart runs on the iptables datapath below.
The pre-gate was not repeated on the production datapath.
Result: pass, exit code 0.

Pod A log:

```text
ERROR: wg: 2026/12/10 14:19:11 peer(V5xB…N0Aw) - Failed to send handshake initiation: no known endpoint for peer
OK: traffic flows 3.1s after the switch
```

Pod B log:

```text
first datagram from 10.200.1.7:51821 after 9.8s
OK: traffic flows 9.8s after the switch
```

- Pod B's start time minus `t0`: 0.3 s (resolution one second).
- Pod A IP 10.244.4.50, pod B IP 10.244.4.206, remote IP 10.200.1.7, node IP 10.200.1.5.
- Same pattern as kindnet: the first datagram arrives with the next keepalive, and traffic flows at once.

### Decision input

Both variants pass.
A fresh pod on the same node receives the remote's datagrams after the old pod died, with kube-proxy iptables and with Cilium's kube-proxy replacement.
Both clusters were deleted afterwards.

## Restart recovery with the gateway

The restart test runs the real gateway (`cmd/gateway`, image `ghcr.io/bluedynamics/cloud-dialin-gateway:dev`) with its listen-first takeover in kind.
It answers both risks with the gateway's own code, not the spike: does the remote's next datagram reach a restarted pod (risk 1), and does the takeover bring the tunnel back (risk 2)?

Setup in both variants:

- DaemonSet `main-gateway` on the four workers, and Service `main-wireguard`: NodePort 31820/UDP to 51820, `externalTrafficPolicy: Local`, `publishNotReadyAddresses: true`.
- The gateway pod runs non-root, with a read-only root filesystem, all capabilities dropped and no host network.
- The remote is a NAT'd container on the `kind` network with a keepalive of 15 s.
  It dials worker-1's InternalIP on port 31820.
- Before each restart the test waits until the remote's handshake is younger than 10 s and the address state lists the remote.
  With a young session the remote does not rekey on its own within the bounds.
- The test deletes worker-1's gateway pod with the default grace period, three times in a row.
- Bounds: the remote's first datagram at the new pod within 16 s (risk 1), and a probe through the tunnel within 18 s (risk 2).

What the numbers are:

- "Source" and "recovered" are the gateway's own numbers, from the new pod's `/status`.
  They count from the takeover's start in the new container.
- "After delete" is measured by the test, from the delete call to the status read that saw the takeover done.
  The test reads the status once a second, so this value includes up to one second of polling.
- "Old pod gone" is the time from the delete call until the pod object was gone (polled every 250 ms).
- "Handshake age at delete" is the age of the remote's last handshake at the delete call, taken from the status the test read before the delete.
  The test logs it since 516723d, so the runs at f7fb872 do not have it.

The takeover waits a settle time of 100 ms (`takeover.SettleTime` in `internal/takeover/takeover.go`) after the remote's first datagram, before it sets the endpoint and probes.
In that time the gateway answers a handshake the remote starts at the same moment, for example a restarted remote, or a rekey right behind its keepalive.
WireGuard then holds back the gateway's own handshake for 5 s, so the two handshakes cannot cross.
A crossing would cost about 5 s.
In every restart below, recovery came about 0.1 s after the source: the settle time plus one handshake and one probe.
So no crossing happened.

The 18 s bound is above the remote's own handshake timer for unanswered data, which fires after 15 s.
A pass alone therefore does not show that the takeover brought the tunnel back.
The measured values do.
Until the delete the old pod answered the remote, so that timer can fire 15 s after the delete at the earliest.
Every takeover below was done 9.5 s to 11.3 s after the delete, polling included, so well before that.
The recovery is the takeover's.
The control case below confirms it from the other side.

After restart 1 the test watches the tunnel for 240 s (`watchStable`).
After a takeover the gateway is the initiator, so it rekeys about 120 s after the takeover's handshake.
Each poll, every 5 s, checks ProbeOK and a newer probe time, and two failed polls in a row fail the test.
The test logs each handshake change.
No poll failed in any run below.

The control case runs the gateway with `--takeover=false`:

- The rollout to `--takeover=false` restarts worker-1's pod without a takeover.
  The test first waits until the tunnel is back on the remote's own timers.
- Then it deletes the pod as above.
  The new pod must report no handshake and no ProbeOK for 30 s after its container started (plus 1 s, because the API reports whole seconds).
- Afterwards the tunnel must come back on the remote's own timers within 240 s.
  That proves that the remote and its path were alive, so the 30 s window shows the missing takeover and not a dead remote.

The test also checks that the new pod's gateway container did not restart while it measured, because a restarted container would report a fresh takeover.

Versions:

- kind v0.32.0, node image `kindest/node:v1.36.1` (Kubernetes v1.36.1, containerd 2.3.1).
- Cilium v1.20.2 (Helm chart 1.20.2 from `e2e/setup/install-cilium.sh`, agent image `quay.io/cilium/cilium:v1.20.2`).
- wireguard-go `golang.zx2c4.com/wireguard v0.0.0-20261024220952-b3bc704ef0ee`, as pinned in `go.mod` and as recorded in the gateway binary.
- The gateway binary was built with Go 1.27.5 (the `golang:1.27` builder image); the test ran with Go 1.27.4.
- The runs at f7fb872 and before used the gateway image with ID `7b1683ba3cd2`.
  A rebuild from the tree at f7fb872 hit the build cache and gave the same image ID, so the image holds that code.
- The runs at b73c5da, aba8517 and f984d5c used the gateway image with ID `011402e636e0`, which `make test-restart` built from b73c5da.
  No Go file changed between these commits, so the builds at aba8517 and f984d5c hit the build cache and gave the same image ID.

Command: `make test-restart CNI=<variant>`, after `make e2e-cluster CNI=<variant>`.

### kindnet (kube-proxy iptables)

Date: 2026-12-10.
Test code at f7fb872.
Result: pass, exit code 0 (TestRestartRecovery 299.10 s, TestRestartWithoutTakeover 274.09 s).

| restart | source | recovered | after delete | old pod gone |
|---|---|---|---|---|
| 1 | 8.7 s | 8.8 s | 10.3 s | 0.8 s |
| 2 | 9.2 s | 9.3 s | 11.0 s | 1.0 s |
| 3 | 8.4 s | 8.5 s | 10.0 s | 1.0 s |

Test output:

```text
restart 1: old pod main-gateway-kjhk4 gone 0.8s after delete
restart 1: pod IP 10.244.2.14 -> 10.244.2.15
restart 1: source after 8.7s, recovered after 8.8s, 10.3s after delete
watchStable: start: handshake 17:35:06.804 (0.5s old), endpoint 10.200.1.7:49341, probeOK true
watchStable: handshake 17:35:06.804 -> 17:37:06.807, 120.0s after the takeover's handshake
watchStable: probeOK held for 4m0s through 1 handshake change(s)
restart 2: old pod main-gateway-pbpwp gone 1.0s after delete
restart 2: pod IP 10.244.2.15 -> 10.244.2.16
restart 2: source after 9.2s, recovered after 9.3s, 11.0s after delete
restart 3: old pod main-gateway-jjgbj gone 1.0s after delete
restart 3: pod IP 10.244.2.16 -> 10.244.2.17
restart 3: source after 8.4s, recovered after 8.5s, 10.0s after delete
control: tunnel back on the remote's timers after the rollout: handshake 17:41:53.232, 117s after the container started
control: old pod main-gateway-875v8 gone 1.3s after delete
control: pod IP 10.244.2.19 -> 10.244.2.20
control: no handshake and probeOK false for 30s after the container started (31 status reads; takeover done true, listed 1, recovered 0; ...)
control: tunnel back on the remote's timers 117 s after the container started
```

The handshake times are UTC, as the gateway's status reports them.

- Worker-1 is `cloud-dialin-kindnet-worker` (10.200.1.6), and the remote is 10.200.1.7.
- `watchStable`: one handshake change, the gateway's own rekey 120.0 s after the takeover's handshake.
  ProbeOK held for all 240 s.
- Control: no handshake and no ProbeOK in the 30 s window (31 status reads; listed 1, recovered 0).
  The tunnel came back on the remote's own timers 117 s after the container started.
  That matches the remote's 120 s rekey, counted from the young handshake before the delete.
- A second sample, an earlier run of the same test at 96ddf21, gave nearly the same numbers.
  Source 8.7 s, 9.2 s and 8.5 s; recovered 8.8 s, 9.3 s and 8.6 s; after delete 10.0 s, 11.0 s and 10.0 s.
  Its rekey also came 120.0 s after the takeover's handshake.
  That version of the control case checked only ProbeOK in the window: it stayed false for 30 s (30 status reads), and the last read showed no handshake.
  It did not yet wait for the later recovery.

Conntrack (`conntrack -L -p udp` on worker-1, filtered to ports 31820 and 51820), from a scratch test that deleted worker-1's pod and dumped the test's diagnostics:

- Right after the delete the filtered list was empty.
  That is consistent with kube-proxy having flushed the stale entry before the remote sent again, but the dump does not show the flush itself.
- A throwaway remote showed the entry format, so the filter does match the node's entries: `udp 17 26 src=10.200.1.7 dst=10.200.1.6 sport=53681 dport=31820 [UNREPLIED] src=10.244.2.11 dst=10.200.1.7 sport=51820 ...`.

### Cilium on the production datapath

This is the Cilium result that counts.

Date: 2026-12-10.
Test code and gateway at f984d5c, image `011402e636e0`.
Cilium v1.20.2 with the Helm values of `e2e/setup/install-cilium.sh` at f984d5c; no kube-proxy DaemonSet.
The values mirror the production target's datapath: kube-proxy replacement, native routing with BPF host routing, BPF masquerading, TCX attach mode, NodePort SNAT mode, full socket LB, and Cilium's WireGuard encryption with node encryption.
The cluster's `cilium-config` has the same encryption keys as the production target: `enable-wireguard` true, `encrypt-node` true, `wireguard-persistent-keepalive` 0s.
After the rollout the script reads `cilium-dbg status` from the agent on every gateway node and fails if one of these modes is not in effect there.
The agent on worker-1 reported:

```text
KubeProxyReplacement:    True   [eth0    10.200.1.2 fc00:f853:ccd:e793::2 fe80::284f:6cff:fef8:edee (Direct Routing)]
Routing:                 Network: Native   Host: BPF
Attach Mode:             TCX
Masquerading:            BPF   [eth0]   10.244.0.0/16  [IPv4: Enabled, IPv6: Disabled]
Encryption:              Wireguard       [NodeEncryption: Enabled, cilium_wg0 (Pubkey: jGPz0n9H1JrlCeNn25KrBhXPe9mISwBrXfOUvaN/NlA=, Port: 51871, Peers: 4)]
```

Its kube-proxy replacement details showed `Socket LB Coverage: Full` and `Mode: SNAT`.
The agents on the other three gateway nodes reported the same modes.
The agent on the control-plane node reported `NodeEncryption: OptedOut`.
Cilium opts control-plane nodes out of node encryption by default (`node-encryption-opt-out-labels` is `node-role.kubernetes.io/control-plane`).
Result: pass, exit code 0 (TestRestartRecovery 287.75 s, TestRestartWithoutTakeover 275.83 s).

| restart | handshake age at delete | source | recovered | after delete | old pod gone |
|---|---|---|---|---|---|
| 1 | 5.1 s | 8.5 s | 8.6 s | 10.3 s | 0.8 s |
| 2 | 5.9 s | 8.6 s | 8.7 s | 10.0 s | 1.0 s |
| 3 | 0.4 s | 8.8 s | 8.9 s | 10.0 s | 1.0 s |

Test output:

```text
restart 1: handshake 21:34:43.377 was 5.1s old at the delete; old pod main-gateway-sddpp gone 0.8s after delete
restart 1: pod IP 10.244.1.125 -> 10.244.1.4
restart 1: source after 8.5s, recovered after 8.6s, 10.3s after delete
watchStable: start: handshake 21:34:57.890 (0.8s old), endpoint 10.200.1.7:39511, probeOK true
watchStable: handshake 21:34:57.890 -> 21:36:57.893, 120.0s after the takeover's handshake
watchStable: handshake 21:36:57.893 -> 21:38:57.895, 240.0s after the takeover's handshake
watchStable: probeOK held for 4m0s through 2 handshake change(s)
restart 2: handshake 21:38:57.895 was 5.9s old at the delete; old pod main-gateway-95hgl gone 1.0s after delete
restart 2: pod IP 10.244.1.4 -> 10.244.1.140
restart 2: source after 8.6s, recovered after 8.7s, 10.0s after delete
restart 3: handshake 21:39:13.379 was 0.4s old at the delete; old pod main-gateway-7qmps gone 1.0s after delete
restart 3: pod IP 10.244.1.140 -> 10.244.1.102
restart 3: source after 8.8s, recovered after 8.9s, 10.0s after delete
control: tunnel back on the remote's timers after the rollout: handshake 21:41:38.685, 117s after the container started
control: handshake 21:41:38.685 was 3.9s old at the delete; old pod main-gateway-rfqdh gone 0.5s after delete
control: pod IP 10.244.1.186 -> 10.244.1.85
control: no handshake and probeOK false for 30s after the container started (31 status reads; takeover done true, listed 1, recovered 0; ...)
control: tunnel back on the remote's timers 117 s after the container started
```

- Worker-1 is `cloud-dialin-cilium-worker` (10.200.1.2), the control-plane node is 10.200.1.3, and the remote is 10.200.1.7.
- `watchStable`: two handshake changes, the gateway's own rekeys 120.0 s and 240.0 s after the takeover's handshake.
  The second one fell just inside the 240 s watch, which started 0.8 s after the takeover's handshake.
  ProbeOK held for all 240 s.
- Control: no handshake and no ProbeOK in the 30 s window (31 status reads; listed 1, recovered 0).
  The tunnel came back on the remote's own timers 117 s after the container started.

What node encryption changes, from a 30 s packet capture on all interfaces of worker-1 (tcpdump in worker-1's network namespace, during `watchStable` after restart 1, gateway pod 10.244.1.4):

- The tunnel's datagrams did not cross `cilium_wg0`.
  They passed `eth0` as plain UDP between the remote (10.200.1.7) and worker-1's NodePort (10.200.1.2:31820).
- The gateway's requests to the API server (10.200.1.3:6443) left `eth0` unencrypted, and the API server's replies arrived over `cilium_wg0`.
  The API server's proxied requests to the gateway's `/status` (the test's status reads) also arrived over `cilium_wg0`, and the replies left `eth0` unencrypted.
  So worker-1 does not encrypt towards the opted-out control-plane node, but the control-plane node encrypts towards worker-1's pod.

The connection tracking observations below were made on the cluster without node encryption.
Node encryption does not carry the tunnel's datagrams, as the capture shows.

### Cilium with BPF host routing and BPF masquerading, without node encryption (history)

This run used the production target's datapath except node encryption, which the production target has on.
The run on the production datapath above replaces it as the Cilium result that counts.

Date: 2026-12-10.
Test code and gateway at aba8517, image `011402e636e0`.
Cilium v1.20.2 with the Helm values of `e2e/setup/install-cilium.sh` at aba8517; no kube-proxy DaemonSet.
The values set kube-proxy replacement, native routing with BPF host routing, BPF masquerading, TCX attach mode, NodePort SNAT mode, full socket LB and Cilium's WireGuard encryption, without node encryption.
After the rollout the script read `cilium-dbg status` from one agent and failed if one of these modes was not in effect.
The agent on worker-1 reported:

```text
KubeProxyReplacement:    True   [eth0    10.200.1.3 fc00:f853:ccd:e793::3 fe80::6050:dcff:fed6:7ce6 (Direct Routing)]
Routing:                 Network: Native   Host: BPF
Attach Mode:             TCX
Masquerading:            BPF   [eth0]   10.244.0.0/16  [IPv4: Enabled, IPv6: Disabled]
Encryption:              Wireguard       [NodeEncryption: Disabled, cilium_wg0 (Pubkey: sN/9QOxiGTcbBKthBCc+TCYqma9R0vYtfyS0Cijn2HQ=, Port: 51871, Peers: 4)]
```

Its kube-proxy replacement details showed `Socket LB Coverage: Full` and `Mode: SNAT`.
The other four agents reported the same modes.
`NodeEncryption: Disabled` means that the values turned on Cilium's WireGuard encryption, but not its node-to-node encryption.
The tunnel's datagrams do not cross nodes: with `externalTrafficPolicy: Local` worker-1 delivers them to its own gateway pod.
Result: pass, exit code 0 (TestRestartRecovery 293.49 s, TestRestartWithoutTakeover 301.84 s).

| restart | handshake age at delete | source | recovered | after delete | old pod gone |
|---|---|---|---|---|---|
| 1 | 5.0 s | 8.5 s | 8.6 s | 10.0 s | 0.5 s |
| 2 | 5.6 s | 9.1 s | 9.2 s | 10.0 s | 1.0 s |
| 3 | 0.0 s | 9.1 s | 9.2 s | 11.0 s | 1.0 s |

Test output:

```text
restart 1: handshake 21:03:35.632 was 5.0s old at the delete; old pod main-gateway-cw2rd gone 0.5s after delete
restart 1: pod IP 10.244.4.18 -> 10.244.4.122
restart 1: source after 8.5s, recovered after 8.6s, 10.0s after delete
watchStable: start: handshake 21:03:50.115 (0.6s old), endpoint 10.200.1.7:37555, probeOK true
watchStable: handshake 21:03:50.115 -> 21:05:50.119, 120.0s after the takeover's handshake
watchStable: probeOK held for 4m0s through 1 handshake change(s)
restart 2: handshake 21:07:55.117 was 5.6s old at the delete; old pod main-gateway-cckzg gone 1.0s after delete
restart 2: pod IP 10.244.4.122 -> 10.244.4.178
restart 2: source after 9.1s, recovered after 9.2s, 10.0s after delete
restart 3: handshake 21:08:10.722 was 0.0s old at the delete; old pod main-gateway-wd7dz gone 1.0s after delete
restart 3: pod IP 10.244.4.178 -> 10.244.4.219
restart 3: source after 9.1s, recovered after 9.2s, 11.0s after delete
control: tunnel back on the remote's timers after the rollout: handshake 21:10:52.414, 129s after the container started
control: handshake 21:10:52.414 was 1.1s old at the delete; old pod main-gateway-k8z7p gone 0.5s after delete
control: pod IP 10.244.4.220 -> 10.244.4.201
control: no handshake and probeOK false for 30s after the container started (31 status reads; takeover done true, listed 1, recovered 0; ...)
control: tunnel back on the remote's timers 133 s after the container started
```

- Worker-1 is `cloud-dialin-cilium-worker` (10.200.1.3), and the remote is 10.200.1.7.
- `watchStable`: one handshake change, the gateway's own rekey 120.0 s after the takeover's handshake.
  ProbeOK held for all 240 s.
- Restart 3's handshake (21:08:10.722) came 10.0 s after restart 2's delete, so it was the handshake of restart 2's takeover.
  The test deleted the pod as soon as the address state listed that handshake, so its age at the delete was 0.0 s.
- Control: no handshake and no ProbeOK in the 30 s window (31 status reads; listed 1, recovered 0).
  The tunnel came back on the remote's own timers 133 s after the container started.
  That is later than the 116 s and 117 s of the other runs.
  The remote starts its rekey with the first packet it sends after 120 s, and while the tunnel is down that packet is a keepalive, sent every 15 s.
  So the rekey can come up to 15 s after the 120 s mark.
  The traced repeat below saw it 120.8 s after the handshake before the delete.

Cilium's connection tracking and NAT on this datapath, from two scratch tests (not committed).
They dumped `cilium-dbg bpf ct list global` and `cilium-dbg bpf nat list` in the agent on worker-1, filtered to the remote's IP, with `cilium-dbg service list` and `cilium-dbg bpf lb list --backends`.

- Takeover on, before the delete: a service entry `UDP SVC 10.200.1.7:44760 -> 10.200.1.3:31820` with backend ID 29 (the old pod, 10.244.4.55), and entries `UDP IN` and `UDP OUT 10.200.1.7:44760 -> 10.244.4.55:51820`.
- 1.3 s after the delete, with the new pod (10.244.4.182, backend ID 33) running: the entries for the old pod's IP were gone.
  The service entry was still there and still named backend ID 29, which the backend list no longer held.
- After the takeover (source 8.6 s, recovered 8.7 s): the service entry named backend ID 33, and new `UDP IN` and `UDP OUT` entries pointed at the new pod.
- Takeover off: before the delete the service entry named backend ID 41 (the old pod, 10.244.4.206).
  1.3 s after the delete it still named backend ID 41, and the old pod's entries were gone.
  32 s after the new pod's container started, the service entry named backend ID 42 (the new pod, 10.244.4.118), and `UDP IN` and `UDP OUT` entries pointed at the new pod.
  The new pod still had no endpoint and no handshake.
  The remote's rekey brought the tunnel back 116.1 s after the container started, 120.8 s after the handshake before the delete.
- The NAT map held no entry for the remote's IP in any of the seven dumps.
  A separate read of the whole NAT map on worker-1, between the two scratch tests, showed 27 entries for other flows, for example the node's connection to the API server.
  The gateway's packets to the remote left through the service's reverse NAT (the `UDP OUT` entry with the flag `NodePort`), not through masquerading.

So on this datapath, as on the iptables datapath, the service entry outlived the pod, but the next datagram went to the new pod, with and without the takeover.
BPF masquerading did not touch the tunnel's flow.
With BPF host routing the entries followed the same pattern, and the times stayed in the range of the iptables datapath.

### Cilium on the iptables datapath (history)

The runs below used Cilium v1.20.2 with kube-proxy replacement and native routing, but without the BPF settings and the encryption that `install-cilium.sh` sets since aba8517.
The agent's status reported `KubeProxyReplacement: True`, host routing Legacy, masquerading with iptables, and encryption disabled.
They do not cover the production target's datapath; the run on the production datapath does.

#### Test code at f7fb872

Date: 2026-12-10.
Test code at f7fb872.
Result: pass, exit code 0 (TestRestartRecovery 293.89 s, TestRestartWithoutTakeover 284.73 s).

| restart | source | recovered | after delete | old pod gone |
|---|---|---|---|---|
| 1 | 8.9 s | 9.0 s | 10.3 s | 1.3 s |
| 2 | 8.4 s | 8.5 s | 10.8 s | 1.3 s |
| 3 | 8.1 s | 8.2 s | 9.5 s | 1.5 s |

Test output:

```text
restart 1: old pod main-gateway-gcxw5 gone 1.3s after delete
restart 1: pod IP 10.244.4.68 -> 10.244.4.14
restart 1: source after 8.9s, recovered after 9.0s, 10.3s after delete
watchStable: start: handshake 19:34:59.343 (0.5s old), endpoint 10.200.1.7:38696, probeOK true
watchStable: handshake 19:34:59.343 -> 19:36:59.345, 120.0s after the takeover's handshake
watchStable: handshake 19:36:59.345 -> 19:38:59.347, 240.0s after the takeover's handshake
watchStable: probeOK held for 4m0s through 2 handshake change(s)
restart 2: old pod main-gateway-z6tl7 gone 1.3s after delete
restart 2: pod IP 10.244.4.14 -> 10.244.4.141
restart 2: source after 8.4s, recovered after 8.5s, 10.8s after delete
restart 3: old pod main-gateway-k2ntx gone 1.5s after delete
restart 3: pod IP 10.244.4.141 -> 10.244.4.124
restart 3: source after 8.1s, recovered after 8.2s, 9.5s after delete
control: tunnel back on the remote's timers after the rollout: handshake 19:41:50.889, 117s after the container started
control: old pod main-gateway-blt4m gone 1.3s after delete
control: pod IP 10.244.4.156 -> 10.244.4.143
control: no handshake and probeOK false for 30s after the container started (31 status reads; takeover done true, listed 1, recovered 0; ...)
control: tunnel back on the remote's timers 116 s after the container started
```

- Worker-1 is `cloud-dialin-cilium-worker` (10.200.1.2), and the remote is 10.200.1.7.
- `watchStable`: two handshake changes, the gateway's own rekeys 120.0 s and 240.0 s after the takeover's handshake.
  The second one fell just inside the 240 s watch, which started 0.5 s after the takeover's handshake.
  ProbeOK held for all 240 s.
- Control: no handshake and no ProbeOK in the 30 s window (31 status reads; listed 1, recovered 0).
  The tunnel came back on the remote's own timers 116 s after the container started.
- A second sample, the first run on the same cluster, gave nearly the same numbers.
  Source 8.9 s, 9.2 s and 8.4 s; recovered 9.0 s, 9.3 s and 8.5 s; after delete 10.3 s, 11.0 s and 10.0 s.
  Its rekey came 120.0 s after the takeover's handshake, and its control window held (31 status reads, no handshake, no ProbeOK).
  Its last control line reads "tunnel back on the remote's timers 5168 s after the container started".
  That is not a gateway result: the host was suspended (laptop lid closed) from 17:57:45 to 19:23:15 UTC, just after the window had ended.
  The 31 reads show that the window ran in full before the suspend.
  After the resume the remote handshook at once, so that line proves only that the remote was alive.
  The rerun above is clean.
- A traced repeat of the control case (a scratch test, not committed) read the status every second.
  The new pod had no endpoint and no handshake until the remote's handshake, 117.3 s after its container started.
  That handshake came 121.3 s after the one before the delete, so it was the remote's 120 s rekey.

Cilium's connection tracking (`cilium-dbg bpf ct list global` in the agent on worker-1, filtered to the remote's IP), from a scratch test with the takeover on:

- Before the delete: a service entry `UDP SVC 10.200.1.7:44910 -> 10.200.1.2:31820` with backend ID 43, and entries `UDP IN` and `UDP OUT 10.200.1.7:44910 -> 10.244.4.222:51820` for the old pod.
- 1.5 s after the delete, with the new pod (10.244.4.92) running: the entries for the old pod's IP were gone.
  The service entry was still there and still named backend ID 43, the deleted pod.
- After the takeover (source 8.4 s, recovered 8.5 s): the service entry named backend ID 46, and new `UDP IN` and `UDP OUT` entries pointed at the new pod.
- So the service entry outlived the pod, but it did not hold the remote's datagrams: the next datagram went to the new pod.
- In the traced control case (takeover off) the same happened.
  About 32 s after the container started, the service entry had a new backend ID, and the `UDP IN` and `UDP OUT` entries pointed at the new pod.
  So Cilium sent the remote's datagrams to the new pod without the takeover, but no tunnel came up.
  This separates the two risks: Cilium delivers the datagrams (risk 1), and the takeover brings the tunnel back (risk 2).

The Cilium branch of the test's diagnostics (`dumpDiagnostics`) ran for the first time in these scratch tests and worked as written.

#### Re-run at b73c5da

Date: 2026-12-10.
Test code and gateway at b73c5da, image `011402e636e0`, on the same cluster as the runs at f7fb872.
Result: pass, exit code 0 (TestRestartRecovery 299.83 s, TestRestartWithoutTakeover 274.32 s).

| restart | handshake age at delete | source | recovered | after delete | old pod gone |
|---|---|---|---|---|---|
| 1 | 4.0 s | 9.1 s | 9.2 s | 10.3 s | 0.8 s |
| 2 | 5.2 s | 9.4 s | 9.5 s | 11.3 s | 1.3 s |
| 3 | 0.9 s | 8.1 s | 8.2 s | 9.5 s | 1.0 s |

- `watchStable`: one handshake change, the gateway's own rekey 120.0 s after the takeover's handshake (20:42:35.234 to 20:44:35.238).
  ProbeOK held for all 240 s.
- Control: after the rollout the tunnel came back on the remote's timers 113 s after the container started.
  At the delete the handshake was 3.4 s old, and the old pod was gone 1.0 s after the delete.
  No handshake and no ProbeOK in the 30 s window (31 status reads; listed 1, recovered 0).
  The tunnel came back on the remote's own timers 116 s after the container started.

### Outcome

Both variants pass.
kindnet passed in two runs, Cilium in five: one on the production target's datapath, one on that datapath without node encryption, and three on the iptables datapath.
The Cilium result that counts is the run on the production target's datapath, with BPF host routing, BPF masquerading and Cilium's WireGuard encryption with node encryption.
In its three restarts the remote's first datagram reached the new pod 8.5 s to 8.8 s after the takeover's start (bound 16 s), and the tunnel was back 8.6 s to 8.9 s after it (bound 18 s).
In the earlier kindnet run the control case checked only ProbeOK in its window, and it did not wait for the later recovery.
In all 21 restarts the remote's first datagram reached the new pod 8.1 s to 9.4 s after the takeover's start (bound 16 s).
The tunnel was back 8.2 s to 9.5 s after the takeover's start (bound 18 s), about 0.1 s after the first datagram, without a crossing.
Counted by the test from the delete call, the takeover was done after 9.5 s to 11.3 s, polling included.
The recovery time of about 9 s is a property of this harness's timing.
The test deletes the pod shortly after one of the gateway's 5 s status ticks, and the remote's next datagram is timed from its last exchange with the old pod.
The mechanism's range is up to the remote's 15 s keepalive after its last exchange, plus the 100 ms settle time and the probe's round trip.
The tunnel held through the gateway's own rekeys.
Without the takeover the tunnel stayed down for the whole 30 s window and came back only with the remote's rekey, 116 s to 133 s after the container started.
On the iptables datapath and on the BPF datapath without node encryption the service entry outlived the deleted pod, but the next datagram went to the new pod, also with the takeover off.
With node encryption the tunnel's datagrams did not cross `cilium_wg0`.
In every e2e restart the remote was still in its old session when its first datagram reached the new pod.
The case where that first datagram is the remote's own handshake initiation is covered by unit tests against wireguard-go (`TestTakeoverWithRestartedRemote` in `internal/takeover`), not by the e2e.
Limits of this setup: one host, one remote behind a container NAT, and one peer per gateway.
The gateway does not log which datagram arrived first, so whether it was a keepalive or data is not recorded.
