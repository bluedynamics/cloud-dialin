# Carry-over from milestone 1 into plan 2

Draft input for writing plan 2, not a plan itself.
Source: the final whole-branch review of milestone 1 (7d026c3..c47b9f8, 2026-12-10), the per-task reviews, and the execution ledger.
Line numbers refer to c47b9f8 on branch `feat/m1-restart-recovery` (worktree `.worktrees/m1-restart-recovery`).
Items fixed in milestone 1's final fix wave are not listed here.

## Deferred findings for plan 2

1. **Readiness waits the full 30 s when the takeover is already finished.**
   `internal/gateway/gateway.go:262-278`, `internal/gateway/loops.go:63-66`, `internal/gateway/status.go:212`.
   `allRecovered` closes only when every result is Recovered.
   A peer whose window closed early, or that ended with an error, leaves the pod unready until the deadline, which slows rollouts and delays the first state write.
   Fix: also return when the takeover is done.
2. **The unconditional `SetEndpoint` can overwrite a newer authenticated endpoint** (refines ruling R21).
   `internal/takeover/takeover.go:209`.
   If the remote already completed a handshake with this pod from a new source, a late or spoofed datagram from the stored endpoint resets the endpoint to the old one until the remote's next packet.
   Fix: skip `SetEndpoint` when the device already holds an endpoint for the peer; needs an endpoint query on the takeover's `Device`.
   Compatible with R21: after the device answered a handshake it holds an endpoint anyway.
3. **`until` is not clamped.** `internal/gateway/gateway.go:188`.
   A stored handshake time in the future (clock skew, edited ConfigMap) stretches the takeover window without bound.
   Fix: clamp to now + `sessionLifetime`.
4. **`/healthz` does not cover the device.** `internal/gateway/status.go:137-139`.
   wireguard-go's receive routine can exit after a non-temporary error or ten consecutive errors and logs it only at Verbosef (Debug); the binary has no log-level flag.
   Fix: record the receive loop's end in `watchBind` and fail `/healthz`; add a log-level flag.
5. **`StopWatching` is not called on `Run`'s early returns** (takeover off, no listed peers). `internal/gateway/gateway.go:249-256`. Cost: one map lookup per datagram.
6. **`ReadHeaderTimeout` reuses `shutdownTimeout`.** `cmd/gateway/main.go:65`. Give it its own constant. Also: `shutErr` from `srv.Shutdown` is dropped silently on a signal exit (`cmd/gateway/main.go:92-96`); log a warning.
7. **`Key.String()` prints private keys in base64.** `internal/wgdev/key.go:70`.
   One `%v` or slog attribute on a config leaks the gateway key.
   Fix before plan 3 reads keys from Secrets: a separate private-key type with a redacting `String`/`LogValue`.
8. **Test-only surface in production packages.**
   `internal/netstack/tun.go:219-223` (`ListenTCPAddrPort`, used only by tests) and `:56` (UDP and ICMP transports still registered); `internal/wgtest` is a normal package.
   A remote can ping the gateway address although the explanation page promises "no listeners".
   Fix with plan 2's isolation work.
9. **Some test margins are tight**, for example the 50 ms slack in `TestUntilEndsSettle` (`SettleTime − 10 ms` would give 90 ms), and that test pins the outcome but not that the wait ends at Until; ctx cancel during the settle is untested.
10. **The explanation page describes unbuilt features in the present tense.** `docs/sources/explanation/gateway-data-plane.md:144` ("Unit tests prove all four cases"). Review it against the code (plan 4 also lists that review).
11. **State write rate at capacity.** `internal/gateway/loops.go:146-180`. With many peers some handshake time changes in nearly every 5 s round, so the ConfigMap is rewritten almost every round. Coarsen or debounce.
12. **Open test: a remote that re-initiates.** No gateway-level test covers a returning remote that starts with its own handshake initiation, and the e2e always meets the remote in its old session. The path is covered only by takeover unit tests against wireguard-go.
13. **Smaller test and harness items:**
    - the e2e control window check applies only when `len(st.Peers) == 1` (`e2e/restart/restart_test.go:443`); use the same peer lookup as the main test;
    - the takeover guard in the e2e checks only the count, not that the public key is the remote's;
    - watchStable counts status read errors as failed probe rounds (wrong failure message);
    - `waitNewRunningPod` drops List errors (no cause in its timeout message);
    - R16's error log path for a non-recovered peer is untested (`internal/gateway/loops.go:76-86`);
    - nil `Options.Store` panics in `Run`; `Options.Peers` duplicates are validated only by `ParsePeersFile` (plan 3 must validate at the `Options` boundary);
    - `internal/gateway/gateway_test.go` is about 690 lines; move test doubles to a helpers file;
    - no allocation test guards the watcher's no-allocation fast path for standard endpoints;
    - wgtest silently turns a sub-second keepalive into 0; the unlisted-source watcher test uses a fixed 2 s sleep;
    - `ErrUntilPassed`'s doc says "joined" where the code wraps;
    - the custom golangci-lint binary is rebuilt on every `make lint`.

## Notes for later plans (from the final review)

- "Recovered" means a TCP probe to one probe address succeeded. A site whose service is down therefore delays readiness to the deadline; the spec's word is "held".
- Peer state is keyed by index in `listed`; a CRD watch needs it keyed by public key.
- A controller-fed gateway must wait for informer sync before it builds the watch list, because the watch set is fixed at device creation.
- Duplicate tunnel addresses become an isolation problem once peers are dynamic.
- The Role should be narrowed to the gateway's own ConfigMap names.
- `/status` exposes peer endpoints without authentication.
- For the send guard: wireguard-go's `rx_bytes` also counts handshake messages (`device/receive.go:377`, `:404`), so "receives transport data" needs another signal.

## Target datapath

The production cluster (read 2026-12-10): Cilium v1.20.2, kube-proxy replacement on, native routing with BPF host routing, BPF masquerading, NodePort SNAT mode, socket LB, Cilium's own WireGuard node encryption enabled.
Milestone 1 re-runs its Cilium variant with this datapath (Task 12a) before the branch is finished.
Plan 2's e2e work should keep using that configuration.
