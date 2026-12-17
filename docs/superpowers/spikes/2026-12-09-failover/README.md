# Spike: failover with a stock WireGuard client (2026-12-09)

Throwaway code. It answers one question for the design in
[../../specs/2026-12-09-cloud-dialin-design.md](../../specs/2026-12-09-cloud-dialin-design.md):
can a stock WireGuard client behind NAT keep working when the gateway's shared
address moves to a standby gateway that holds the same private key, and how
fast?

Everything runs in network namespaces inside one privileged container.
Creating the container's WireGuard links autoloads the `wireguard` kernel
module on the host.

## Run

```shell
docker build -t wg-spike:local .
# round 1: kernel WireGuard gateways directly on the shared segment
docker run --rm --privileged -v "$PWD":/spike:ro wg-spike:local sh /spike/run.sh
# round 2: userspace gateway (wireguard-go + netstack) in a pod namespace
# behind a node that DNATs the shared address, like kube-proxy
(cd gw && CGO_ENABLED=0 go build -o ../gwspike .)
docker run --rm --privileged -v "$PWD":/spike:ro wg-spike:local sh /spike/run2.sh
```

## Results

Round 1 ([result-round1.txt](result-round1.txt)), client keepalive 25 s,
switch 10 s after the last traffic, ARP and failure detection excluded:

| Case | New active gateway | Traffic flows again |
|---|---|---|
| S0 | knows no client endpoint, waits | 125.6 s (client rekey timer) |
| S1 | sets the client's last endpoint, sends from its node IP | not within 90 s (client NAT drops it) |
| S2 | sets the client's last endpoint, sends from the shared address | < 0.1 s |

Round 2 ([result-round2.txt](result-round2.txt)), userspace gateway behind
node DNAT and pod egress masquerade:

| Case | New active gateway | Traffic flows again |
|---|---|---|
| R2-wait | waits for the first datagram from the client's address, then sets the endpoint and dials | 0.1 s (the client's passive keepalive happened to arrive at once; normally up to the keepalive interval) |
| R2-early | sets the endpoint and dials at once | not within 90 s |

R2-early fails because the gateway's own outbound handshake creates an
unreplied masquerade conntrack entry (pod to client, source rewritten to the
node IP). The client's next keepalive then gets a DNAT entry with a remapped
reply port, because its reply tuple clashes with the first entry. The
gateway's replies keep matching the masquerade entry, and the client's NAT
drops them. Every handshake retry refreshes the wrong entry.

Conclusion: listen first, then answer. The round models kube-proxy with
iptables; Cilium's eBPF NAT is not covered.
