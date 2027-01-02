# cloud-dialin: design

**Date:** 2026-12-09, reworked 2026-12-10
**Status:** Approved on 2026-12-10
**Repository:** `github.com/bluedynamics/cloud-dialin`, Apache-2.0

## Intent

Workloads in a Kubernetes cluster need to call services that run at remote
sites: on-premises systems behind NAT and firewalls, where nobody opens an
inbound port. cloud-dialin is a Kubernetes operator that lets each remote site
dial out to the cluster over WireGuard, and exposes only the ports that the
site declares as ordinary Kubernetes Services. It is a **reverse port-forward
gateway**, not a VPN: nothing else of the tunnel is reachable, in either
direction.

### Why

cloud-dialin grows out of an in-house predecessor built from a Python
operator, a sidecar, a shell script and a shared ConfigMap. Its redundancy
model is deliberate and stays (see
[What the existing model gets right](#what-the-existing-model-gets-right)).
Its implementation restarted every tunnel on every peer change and had no
test that exercised a real tunnel.
cloud-dialin replaces it with a standalone, generic, open-source Go operator
with real tests at every layer.

### What the existing model gets right

1. **Redundancy comes from the remote site.** A site runs several replicas,
   each with its own WireGuard identity, so it has several independent
   tunnels.
2. **The tunnels spread over gateway servers in two regions.** The gateway
   servers have fixed public addresses; DNS round-robin over them spreads the
   tunnels, which spreads load and survives the loss of a server or a region.
3. **All gateway pods share one server key.** Any pod can serve any tunnel;
   the remote needs one server key and one hostname.
4. **The site's Service follows whoever holds a session** with one of the
   site's peers (today through pod labels).

cloud-dialin keeps all four and fixes the implementation.

## Goals

1. **Reverse port forwarding.** A remote site declares one or more TCP ports;
   each becomes a port of the site's cluster Service.
2. **Stock WireGuard on the remote side.** Any WireGuard implementation
   (`wg-quick`, a router, a NAS, a container) works with an ordinary config.
   No agent.
3. **The remote side always establishes the connection.** The remote never
   needs an open inbound port. The gateway only ever sends into a flow the
   remote opened.
4. **Load distribution.** Every gateway pod is active and serves the tunnels
   that reach its server.
5. **Server and zone outages.** Every site with a peer on a surviving
   server keeps working, so a site with peers in two zones survives the loss
   of a whole zone (see [Zones](#zones)). Callers stop being sent to a dead
   gateway pod within 15 s.
6. **Fast recovery after restarts.** A gateway pod that restarts on the same
   server has its tunnels back within one remote keepalive interval after it
   starts. A rollout causes no failed calls for sites with peers on more than
   one server.
7. **Isolation by construction.** Workloads in the cluster reach only the
   declared ports, and only the workloads a site allows (by default those in
   the gateway's namespace). Remote peers reach nothing: not each other, not
   the cluster, not the gateway itself.
8. **Live reconfiguration.** Adding, changing or removing a site never
   interrupts another site.
9. **Monitoring.** Metrics that allow alerting when a site or one of its ports
   becomes unreachable, or when a site's peers are not spread over zones;
   conditions on every resource.
10. **Scale.** Hundreds of sites per gateway (see
    [Capacity target](#capacity-target)).
11. **Runs on any conformant cluster** whose gateway servers are reachable on
    a UDP port. No privileges, no kernel module.

## Non-goals

- A routed VPN, mesh or site-to-site network.
- IP address management. The user supplies each peer's tunnel address.
- A remote-side agent. A client-side helper that re-resolves DNS stays
  compatible but is never required. Such a
  helper must not re-resolve a round-robin name: that moves a peer to a
  random server, possibly into the zone of its siblings, and a live
  endpoint change is pulled back anyway (see Roaming under
  [Constraints](#constraints)).
- Generating or distributing remote private keys.
- Moving public addresses between servers. Each gateway server keeps its own
  fixed address. If the platform moves one anyway, the operator follows it
  (see "Address state" under [Gateway data plane](#gateway-data-plane)).
- Keeping an individual tunnel alive when its gateway server dies. A stock
  client cannot switch servers on its own; the site's other peers carry the
  traffic.
- UDP port forwarding in v1. The API keeps a `protocol` field so it can be
  added later.
- Connections initiated by the remote side into the cluster.
- Multi-cluster.

## Anti-goals

These would make it a failure even if it technically works:

- A change to one site interrupts another site.
- Isolation that depends on firewall rules being correct.
- Gateway pods keeping each other's phantom sessions alive (issue #25).
- The gateway sending to an address the remote did not open (a hand-configured
  remote endpoint).
- A gateway pod that runs but does not serve, without a condition or metric
  saying so.
- A site whose peers all sit in one zone without anyone noticing.

## Constraints

- **Fixed gateway server addresses.** Gateway pods run on a fixed set of
  servers, each with its own public address. Providing the addresses is the
  platform's job: dedicated servers with their own addresses, or cloud instances with
  a static address attached at boot. Where an instance can
  be replaced, the platform attaches the address to the replacement.
- **WireGuard timers on a stock client** (verified in the spike): keepalive
  packets do not make the client start a new handshake; after the session
  breaks, a stock client only starts one at rekey (120 s after the session
  began, if it was the initiator) or after the session expires (180 s).
- **The remote must set `PersistentKeepalive`.** It keeps the remote's NAT
  mapping open and is the signal a restarted gateway pod waits for. 15 s is
  recommended.
- **All gateway pods of one gateway share one private key.**
- **Clock skew.** WireGuard rejects a handshake initiation whose timestamp is
  not newer than the last one the remote accepted from that key. Gateway
  servers need NTP-synchronised clocks; skew in milliseconds is harmless.
- **Roaming.** Both ends of a WireGuard session send to the address from
  which they last decrypted a valid packet. A gateway pod that sends to a
  peer over a session the remote still accepts pulls the remote to its own
  address. Two consequences shape the design: a pod sends only to peers
  it receives transport data from, and a remote moves to another
  server only with new session keys, that is, by restarting its WireGuard
  interface. A live endpoint change (`wg set … endpoint`) keeps the old
  keys, and the old pod's next probe pulls the remote back.
- **Conventions:**
  kubebuilder v4, domain `bluedynamics.eu`, Go 1.27, testify, envtest,
  Go E2E tests on kind, goreleaser, Helm chart in `charts/`, golangci-lint,
  GitHub Actions, Sphinx docs (Diátaxis, Vale).
- **License:** Apache-2.0.

## Approaches

### Data plane

**A. Userspace WireGuard with an L4 proxy (chosen).** WireGuard runs as a Go
library (`golang.zx2c4.com/wireguard`, device plus the gVisor `netstack` TUN)
inside the gateway process. For every forwarded port the process listens on a
normal TCP socket in the pod and dials the remote through the in-process
netstack. There is no WireGuard network device and no route into the tunnel
subnet.

**B. Kernel WireGuard in the pod, forwarding with nftables.** Today's
construction, cleanly in Go: `wgctrl` configures a kernel device, nftables
does DNAT plus default-deny forwarding.

**C. Kernel WireGuard in the node's network namespace (`hostNetwork`).**

| | A: userspace + proxy | B: kernel + nftables |
|---|---|---|
| Isolation | by construction | by rules; testable only end to end |
| Privileges | none, non-root | `NET_ADMIN`, kernel module on the node |
| Portability | any cluster | clusters with the WireGuard module |
| Testability | whole data path in Go unit tests (two peers in one process) | meaningful only as root or in E2E |
| Throughput | userspace; ample for API traffic | kernel; much higher |
| Protocols | TCP; UDP needs its own proxy | anything via DNAT |
| Metrics | per port: connections, errors, bytes | per peer; per port only via rule counters |

C was dropped first: it puts the WireGuard device and rules into the node's
network, exactly where they must not be, conflicts with the CNI, and leaves
debris on the node after crashes. The choice is **A**: it meets the isolation
goal without extra work, needs no privileges, runs anywhere, and is the most
testable, which is the point of the rewrite.

### Redundancy model

- **Active/standby per gateway with a floating address.** Rejected: the
  addresses cannot move between servers, a stock client stays on the address
  it resolved, and moving an address across regions took 90–110 s where
  measured. It also puts all load on one pod.
- **Every site dials two gateways (two `[Peer]` sections).** Rejected: it
  rebuilds the site-side redundancy the existing model already has through
  several replicas, and forces every client config to change.
- **All pods active on fixed server addresses, one shared key, redundancy from
  several peers per site (chosen).** The existing model, made robust.

## Evidence

Two spike rounds on 2026-12-09, code and raw output in
[../spikes/2026-12-09-failover/](../spikes/2026-12-09-failover/README.md).
A stock kernel-WireGuard client with keepalive 25 s sat behind a Linux NAT;
two gateways shared one key; the address the client dialled moved from one
gateway to the other.

| Case | New gateway | Traffic flows again |
|---|---|---|
| S0 | knows no endpoint, waits | 125.6 s (client rekey) |
| S1 | sends to the client's last endpoint from another address | not within 90 s |
| S2 | sends to the client's last endpoint from the dialled address | < 0.1 s |
| R2-wait | userspace gateway behind node DNAT; waits for the client's first datagram, then answers | 0.1 s (normally up to the keepalive interval) |
| R2-early | userspace gateway behind node DNAT; sends at once | not within 90 s (conntrack clash) |

The spike moved an address between gateways, which the final model no longer
does. Its findings still govern how a **restarted** gateway pod gets its
tunnels back: the client keeps sending to the same server address, the pod
behind it is new.

1. **Answer from the dialled address.** Behind a NodePort with
   `externalTrafficPolicy: Local` this happens when the packet is a reply in a
   flow that conntrack already knows.
2. **Listen first, then answer.** A new pod must not send to a remote before a
   datagram from that remote has arrived. Sending earlier creates a conntrack
   entry that blocks the right one.
3. **Without help, a stock client needs up to 180 s** to notice that its
   gateway lost the session.

## Design

### Overview

```mermaid
flowchart LR
  caller["cluster workload<br/>allowed by allowedFrom"]
  svc["site Service<br/>no selector"]

  subgraph zoneA["zone A"]
    subgraph srv1["gateway server 1 (fixed address)"]
      g1["gateway pod<br/>wireguard-go + netstack<br/>proxies calls into the tunnel"]
    end
    subgraph srv2["gateway server 2 (fixed address)"]
      g2["gateway pod<br/>serves other sites"]
    end
  end

  subgraph zoneB["zone B"]
    subgraph srv3["gateway server 3 (fixed address)"]
      g3["gateway pod<br/>wireguard-go + netstack<br/>proxies calls into the tunnel"]
    end
    subgraph srv4["gateway server 4 (fixed address)"]
      g4["gateway pod<br/>serves other sites"]
    end
  end

  subgraph site["remote site, no open ports"]
    p1["peer p1<br/>stock WireGuard"]
    p2["peer p2<br/>stock WireGuard"]
  end

  caller == "TCP call" ==> svc
  svc == "EndpointSlice<br/>written by pod 1" ==> g1
  svc == "EndpointSlice<br/>written by pod 3" ==> g3
  g1 <-->|"tunnel opened by p1<br/>UDP to server 1"| p1
  g3 <-->|"tunnel opened by p2<br/>UDP to server 3"| p2
```

Each remote peer opens a tunnel to one gateway server. The pod on that
server holds the peer and puts itself into the site's Service through its
own EndpointSlice. A call to the Service reaches one of these pods, which
proxies it through the tunnel to the peer. Pods that hold no peer of the
site get no calls for it.

Two components:

- **Controller** (`cmd/controller`, Deployment with two replicas spread over
  nodes by default, over zones too with the chart's `spreadOverZones`
  option, controller-runtime leader election): reconciles the custom
  resources, generates the gateway key, creates the gateway DaemonSet, the
  UDP Service, the site Services and the NetworkPolicy, allocates the internal
  ports, runs the admission webhooks, and writes all `DialinSite` and
  `DialinGateway` status.
- **Gateway** (`cmd/gateway`, one DaemonSet per `DialinGateway`): the data
  plane. Runs WireGuard, the proxies and probes, writes its own
  EndpointSlices, its member Lease and its address state, and exports metrics.

Two images, one Dockerfile per binary.

### API

Group `dialin.bluedynamics.eu`, version `v1alpha1`, both kinds namespaced.
The kinds carry the `Dialin` prefix
because Gateway API's `Gateway` kind is commonly installed and `kubectl get
gateway` would become ambiguous.

```yaml
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinGateway
metadata:
  name: main
  namespace: connectors
spec:
  nodeSelector:                    # the gateway servers; one pod per matching node
    dialin.bluedynamics.eu/gateway: main
  tolerations: []
  zoneLabel: topology.kubernetes.io/zone  # node label naming the failure domain, see "Zones"
  tunnelAddress: 10.33.0.1/24      # gateway tunnel address and tunnel subnet; immutable
  service:                         # the UDP Service remote sites dial
    type: NodePort                 # NodePort | LoadBalancer; immutable; trafficPolicy Local
    nodePort: 31820
    annotations: {}
  privateKeySecretRef:             # optional; generated when absent
    name: main-key                 # key "privateKey", base64 like `wg genkey`
  forwardPortRange:                # internal gateway-pod listener ports
    from: 20000
    to: 29999
  peerIdleTimeout: 45s             # see "Holding a peer"
  probe:
    interval: 5s                   # at least 1s
    timeout: 2s
    failureThreshold: 2
  memberLease:
    duration: 10s
    renewInterval: 2s              # at least 1s
  networkPolicy:
    enabled: true
    metricsFrom: []                # NetworkPolicy peers allowed to scrape; empty = all namespaces
  metrics:
    peerDetail: true               # false: the pods export no series with a peer label
  podTemplate:                     # optional overrides
    resources: {}
    priorityClassName: ""
status:
  publicKey: "base64…"
  endpoints:                       # one per gateway server
    - node: server-1
      address: "203.0.113.11:31820"
      zone: zone-a                 # the node's zoneLabel value
      ready: true
      duplicateAddress: false      # true when another node of the gateway has the same address
  sites: 120
  conditions: [...]                # Ready, KeyReady, Degraded
---
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinSite
metadata:
  name: acme
  namespace: connectors
spec:
  gatewayRef:
    name: main                     # same namespace
  peers:                           # 1..n WireGuard identities of the site
    - publicKey: "base64…"
      address: 10.33.0.5           # inside the gateway's tunnel subnet
    - publicKey: "base64…"
      address: 10.33.0.6
  ports:
    - name: http
      port: 80                     # Service port; free choice, may repeat across sites
      targetPort: 8080             # port on the remote peers
      protocol: TCP                # only TCP in v1
  allowedFrom:                     # optional; absent = pods in the gateway's namespace
    - podSelector:                 # same semantics as a NetworkPolicy peer
        matchLabels:
          app: builder
  service:
    name: ""                       # default: the site's name
    annotations: {}
    labels: {}
  maxConnections: 200              # proxied connections at a time per gateway pod, see "Proxy"
status:
  serviceName: acme
  ports:
    - name: http
      gatewayPort: 20001           # allocated by the controller
      reachable: true
  peers:
    - publicKey: "base64…"
      address: 10.33.0.5
      state: Connected             # Connected | ServerDown | NoHandshake, see Diagnosis
      node: server-1               # gateway server holding the peer, or that last held it
      zone: zone-a
      lastHandshake: "…"
  readyPeers: 2
  zones: 2                         # distinct zones of the connected peers
  conditions: [...]                # Accepted, Ready, Degraded, ZoneRedundant
```

Short names `dgw` and `dsite`; printer columns for ready peers, zones and
the main conditions.

The public address of a gateway server is the node's `ExternalIP`, or the
value of the node annotation `dialin.bluedynamics.eu/public-address` when set.
The controller writes one entry of `status.endpoints` per node that matches
the `nodeSelector`, with its address, zone and `ready`. It marks the entries
of nodes that report the same public address `duplicateAddress` and sets
`Degraded` on the gateway (reason `DuplicateAddress`); it also sets
`Degraded` when a node lacks the zone label (`ZoneLabelMissing`) or when the
member of a gateway node is not alive (`MemberDown`). The gateway is `Ready`
when its key is ready and at least one member is alive.

**Validation.** The rules live once, in one package that the webhooks, the
controller and the gateway pods share. The CRD schema and CEL rules check
formats and ranges (key format, IPv4 address, port ranges, `protocol: TCP`,
unique port names and Service ports within a site, non-empty `allowedFrom`
when present, positive durations, a probe interval and a member Lease renew
interval of at least 1 s, so that neither the prober nor the Lease readers
call back to back). Transition rules keep `tunnelAddress` and `service.type`
(an unset type counts as `NodePort`) as they were created: the pods take
both as flags at start, and a pod keys its address state by public address
behind a NodePort and by node behind a load balancer, so a change would
drain every pod at once or leave pods that check the sites against another
tunnel. Changing either means deleting the gateway and creating it again.
The webhook refuses the same changes. For the CEL cost estimate a site has at
most 16 peers, 32 ports and 32 `allowedFrom` entries. A gateway's name is a
DNS-1035 label of at most 53 characters, so that `<gateway>-wireguard` and
the other derived names stay valid. A site's name is a DNS-1123 label of at
most 63 characters, because it is a label value on the site's Service and
slices, and a DNS-1035 label when `spec.service.name` is empty, because it
then names the Service. `forwardPortRange` starts at 1024 or above and
contains neither 8080 nor 9090, the pods' own ports. A validating webhook
rejects what needs other objects or several fields: a peer public key or
tunnel address already used by another site of the same gateway, a peer
address outside the gateway's tunnel subnet, a Service name that collides
with a Service the operator does not own, a probe timeout that is not below
the interval, a `peerIdleTimeout` below three probe intervals, and member
Lease fields the gateway would refuse (a duration in whole seconds of at
least 1 s, a renew interval of at most a third of it). It does not check an
update of an object that is being deleted while the update leaves the spec
as it was, and the webhook configurations skip such updates
(`!has(object.metadata.deletionTimestamp) || object.spec !=
oldObject.spec`), so removing a finalizer always works, also while the
webhook is down; a spec change of a deleting object is checked, so a site
held in deletion cannot take another site's peer. A `gatewayRef` to a
missing gateway only produces a warning, so creation order does not matter.
The controller re-checks the same rules and sets `Accepted=False` with a
reason, because objects can exist from before the webhook ran. Gateway pods
ignore peers of sites that are not `Accepted`, and skip a site that fails
the rules or conflicts with an older one; between two conflicting sites the
older one wins. A pod serves a site with the ports that have a gateway port
in its status and leaves out only the others, so a port added to a site
waits for its allocation while the site's other ports and its peers stay
served; it skips the site only when none of its ports has a gateway port.

### Ports

Each site gets its own Service, so its Service ports can be chosen freely and
may be the same for every site. Only the listener port inside the gateway pod
must be unique per gateway. The controller allocates it from
`forwardPortRange` when a port first appears and records it in
`status.ports[].gatewayPort`. All pods of a gateway use the same allocation.
Each port without one gets the lowest free port of the range, in the order
site creation time, site name, port order. The site Service has no
selector; its EndpointSlices carry the gateway port under the port's name.
If the status is lost, the controller rebuilds the allocation from the
existing EndpointSlices. Allocations are stable for the life of the port,
also across a change of the range, and new ports need no pod restart. When
the range is exhausted, the site gets `Accepted=False` with reason
`PortRangeExhausted`.

### Allowed callers

A NetworkPolicy has to match the port inside the gateway pod, which only the
operator knows, so users cannot write per-site policies themselves. The
controller therefore owns one NetworkPolicy per gateway (`<gateway>-callers`),
selecting the gateway's pods, with these ingress rules:

- UDP 51820 (the pod's WireGuard port) from anywhere; with
  `externalTrafficPolicy: Local` the remote's source address is preserved;
- the metrics port from `spec.networkPolicy.metricsFrom` (all namespaces when
  empty);
- for every port of every accepted site: TCP `gatewayPort` from the site's
  `allowedFrom` peers, or from pods in the gateway's namespace when
  `allowedFrom` is absent.

The policy is rebuilt on every relevant change and never edited by hand. It
only takes effect where the CNI enforces NetworkPolicies; the docs say so,
and `spec.networkPolicy.enabled: false` turns it off for clusters that manage
policies differently.

### Gateway data plane

**WireGuard.** One `wireguard-go` device per pod with a `netstack` TUN
carrying the gateway's tunnel address, listening on UDP 51820 in the pod. The
pod watches the `DialinSite`s of its namespace and, by name, its
`DialinGateway` through the API (no mounted ConfigMap, so no volume delay)
and applies site changes with `IpcSet`. Of the gateway it uses its node's
entry in `status.endpoints` and, to check the sites, `spec.tunnelAddress`,
which is immutable, so it is always the tunnel of the pod's own flag.
The gateway's settings reach the pod as flags of the DaemonSet, and the
public key as an annotation of its pod template, so changing either rolls
the DaemonSet one server at a time; only sites change at run time. The pod
reads its key Secret once at start. Every pod has every peer of the gateway
configured, each with exactly its own address as `/32` allowed IP. Adding or
removing a peer never touches other peers. No peer ever gets an endpoint from
configuration.

**Changes at run time.** A pod applies a new set of sites without a
restart. A removed peer is released with reason `removed` before the device
removes it, and its connections end. A peer whose tunnel address changes is
removed and added again, which drops its session. A peer whose key moves to
another site with the same tunnel address keeps its device peer and its
session; only its connections through the old site's ports end. A port
whose gateway port changes is closed and opened again, and a gateway port
that the old configuration frees is closed before its new owner opens it.
The pod probes a site's new ports at once, before its slices list them, and
judges the site by its old ports meanwhile. A peer that is removed and added
again has no session afterwards and comes back when the remote starts a new
handshake, at its rekey after up to about 135 s, unless the remote had
unanswered data, which makes it start one 15 s later. When the proxy cannot
open a new port, the pod serves what the proxy serves (the old configuration
without the removed ports) and tries the change again every 5 s. A change
that leaves the translated sites as they were is not applied again.

**Isolation.** The netstack does not forward packets, so a packet from one
peer to another peer's address is dropped. Nothing listens on the netstack, so
a remote cannot open a connection to the gateway or anything behind it. The
proxies only dial from the cluster side into the tunnel. Unit tests prove all
three.

Only TCP and ICMP from the tunnel enter the netstack; UDP and every other
protocol are dropped before it. The gateway's tunnel address answers a ping,
so a site admin can check the tunnel. ICMP errors that the remote host sends
from its own tunnel address reach the TCP stack: a dial to a host that is
down fails at once instead of at the dial timeout, and "fragmentation
needed" lowers the send MTU. ICMP errors from other hosts of the site never
arrive, because WireGuard accepts from a peer only packets whose source is
the peer's own address. Of the ICMP from the tunnel, only echo requests and
errors that quote a packet from the gateway to the error's sender enter, so
one peer cannot end or slow down the gateway's connections to another.
IP fragments from the tunnel are dropped, of TCP as of ICMP: TCP on both
ends sizes its segments by the tunnel MTU and sets "don't fragment", so a
fragment comes only from a broken or hostile remote, and no remote can fill
the reassembly memory that all peers share. A ping to the gateway address
must therefore fit into one packet.

The tunnel MTU is the MTU of the pod's route to the internet less the 80
bytes WireGuard adds over IPv6, at most 1280; a gateway whose route leaves
less than 576 bytes for the tunnel does not start. The netstack announces
its MSS from that MTU, so TCP on both ends keeps the encrypted datagrams at
1360 bytes or less, whatever MTU the remote's interface has. The pod sends
them unfragmented, and common internet paths, consumer lines with PPPoE or
DS-Lite among them, carry them whole. WireGuard does not set "don't
fragment": a remote at WireGuard's default of 1420 would send datagrams of
1480 bytes, which a smaller path fragments, and the internet loses
fragments too often to rely on them.

**Holding a peer.** A pod *holds* a peer while it has received an
authenticated packet from that peer within `peerIdleTimeout` (45 s, three
recommended keepalive intervals). Only held peers are probed and used by the
proxies, and only while the pod receives transport data from them (below).
When a pod stops holding a peer, it removes the peer from the device
and adds it back unchanged. That drops the session and the learned endpoint,
so the pod cannot start a handshake towards that peer any more. This is how
the rule "a gateway pod never starts a handshake" is enforced, with one
exception: the restart takeover below. A remote that moves to another server
with new session keys (after restarting its interface) is held by the new
pod as soon as it handshakes there; the old pod's probes fail because the
remote no longer has the old keys, and the old pod lets go after
`peerIdleTimeout`. Phantom sessions cannot keep each other alive,
because no pod ever initiates towards a peer it does not hold.

The pod reads the device's counters every second and measures the idle time
on its own clock, which advances by at most 3 s per read. A process that was
paused, or a jump of the wall clock, therefore ages the peers by a few
seconds instead of making the pod let go of every peer at its next read.

**Sending only to peers that send transport data.** wireguard-go starts a
handshake by itself when the pod sends data to a peer without a usable
session. A pod can hold a peer without one: under one-way packet loss it
receives only the remote's handshake attempts, and its answers get lost. A
probe or a proxied connection would then make the pod initiate, against the
rule above. Probes and proxied connections therefore go out only while the
pod has received transport data (including keepalives, excluding handshake
messages) from the peer within `peerIdleTimeout`. Otherwise the pod sends
nothing to the peer, and the port counts as unreachable through this pod
(probe failure reason `no-session`). While the peer sends transport data, a
rekey that wireguard-go starts on sending is allowed and needed: after a
restart takeover the gateway is the initiator of the session and rekeys at
120 s, because a stock client in the responder role only starts a new
handshake after the session expired at 180 s.

The pod tells transport data from handshake messages by the peer's
received-bytes counter in the device, which it reads every second. Every
authenticated packet raises the counter: a handshake initiation by 148
bytes, a handshake response by 92, a transport datagram by its padded
plaintext plus 32, so a keepalive by 32. Only initiations add multiples of
148, so a growth that is not a multiple of 148 contains transport data. A
handshake response counts as transport data too: it only answers the pod's
own initiation and proves the path in both directions. A burst whose sizes
happen to add up to a multiple of 148 is missed for that one read. The pod
also sends only while the session is alive, that is, while the peer's last
handshake is less than 180 s old, and while its last read of the device
succeeded: a probe sent just after the session expired would start a
handshake.

**Initiation gate.** The guard above stops the pod's own probes and
connections, but not wireguard-go: 15 s after a data packet went out and no
authenticated packet came back, the device starts a handshake by itself and
repeats it every 5 s, while the pod still holds the peer. A remote that
moved to another pod and kept its source port would answer and be pulled
back. The pod's UDP bind therefore lets a handshake initiation leave only
towards an endpoint the restart takeover expects (until the peer's first
transport data, or until its takeover window ends), or towards the endpoint
of a peer whose transport data the pod saw within the last 12 s on its own
clock. The pod sees a packet at most one read late and judges at its reads,
so an initiation can pass until 14 s after the peer's last transport data.
The device's own handshake comes at least 15 s after it and is refused,
while the rekey of a working session passes, because the probes bring
transport data every 5 s. The bind drops a refused initiation, counts it in
`dialin_gateway_blocked_initiations_total`, and the device tries again 5 s
later. Handshake responses, cookie replies and transport data always pass.
The gate leaves two cases open: a rekey that falls into the 12 s after a
remote moved away still leaves towards the old endpoint, and so does a
handshake right after a process pause, because the pod's clock then runs
behind (see "Holding a peer").

**Proxy.** For every port of every accepted site, each pod listens on
`podIP:gatewayPort`. On accept it picks one of its held peers of the site
round-robin among those whose last probe of that port passed, dials
`peerAddress:targetPort` through the netstack and splices both directions. On
a dial error it tries its next held peer once before closing the connection.
A pod that holds no usable peer of the site is not in the site's
EndpointSlices, so it should not receive such connections; if one arrives
anyway it is refused at once.

The listeners are always open, also for sites the pod holds no peer of. A
dial through the tunnel times out after 5 s. A pod proxies at most 2,000
connections at a time over all its sites, and at most the site's
`maxConnections` (default 200) for one site, so one hung site with retrying
callers cannot fill the pod. A connection over either limit is closed at
once and counted with the result `limit`; the log says which limit it hit.
There is no idle timeout, which could cut off long requests. When the pod
lets go of a peer, it closes every connection that runs or dials through
that peer at once, so nothing more is sent to the peer.

**Health.** Every `probe.interval` each pod opens a TCP connection to every
port of every held peer it receives transport data from. A peer is
`connected` while held; a port is `reachable` through a pod when at least
one held peer answered its last probe of that port (`failureThreshold`
consecutive failures turn it off).

The pod keeps one probe state per port and peer, and the proxy's peer
selection, the `ready` flag of the EndpointSlices and the metrics all read
it. A port passes at a peer after one successful probe and stops passing
after `failureThreshold` failed probes in a row. A probe of a held peer the
pod may not send to fails at once with reason `no-session`; a connection the
remote resets fails with `refused`, any other failure with `timeout`. The
prober ticks every second and keeps its entries indexed by site. A tick
starts the probes that are due and does not wait for them; an entry whose
probe still runs is not started again, so a port that waits for its timeout
delays no other. A peer the pod holds again is probed at once, not at the
next interval. Each entry's second probe follows after a fraction of the
interval derived from a hash of the entry, every later one an interval after
the one before, so the probes of peers held in the same tick, such as those
a restart takes back, spread over the interval. When a probe finds no
session, the entry gets an extra probe at the next tick at which the pod may
send to the peer; that probe leaves the schedule as it is. A peer the pod
lets go of stops passing on every port at the prober's next tick, within
about 1 s. The proxy stops using the peer at once, because its peer
selection also asks whether the pod may send to the peer.

**EndpointSlices.** Each pod writes one EndpointSlice per site for which it
holds at least one peer: one endpoint (its pod IP, node name and zone), the
site's ports by name with their gateway ports, and `ready` when every port of
the site is reachable through this pod. It deletes the slice when it holds no
peer of the site any more. The slice carries the
`kubernetes.io/service-name` label of the site Service, an owner reference to
the `DialinSite`, and `endpointslice.kubernetes.io/managed-by:
dialin.bluedynamics.eu`. Every slice has exactly one writer. Per-site pod
labels, as today, would mean hundreds of labels per pod and several writers
per object.

Each site slice also carries the labels `dialin.bluedynamics.eu/node`, the
node of the pod that wrote it, and `dialin.bluedynamics.eu/pod`, the identity
of that pod's start: the pod's name, `-` and a random suffix the process
picks at start. A container that restarts in place keeps the pod's name but
gets a new identity, so the slices of every start can be selected apart. A
value longer than a label value may be is cut and ends in a hash. A site
slice is named `<serviceName>.<identity>`: a Service name has no dot and an
identity is unique per start, so two starts of a pod never share the name of
a site slice. Such a name has at most 127 characters; the cut with a hash at
253 characters stays as a guard. Site slices that earlier versions named
`<serviceName>.<node>` are found by their labels like all others and need no
migration. Each pod also writes one slice of the gateway's UDP Service, which
follows rules of its own (see [Services](#services)).

The pod reports ready only when its takeover has allowed it and one complete
slice sync has written its sites' slices with their first probe results, so a
rollout moves to the next server only when this one is back in its sites'
Services. A port has its result at a held peer when a probe has dialed it
since the pod holds the peer: the connection opened, was refused or timed
out. A probe that finds no session is no result, and the first probe of a
newly held peer often finds none. A site has its results when each of its
ports passes at some held peer or has a result at every held peer. The pod
waits for them for two rounds of the probe loop and one probe timeout at
most, 4 s with the defaults, counted from the moment the takeover allows
readiness. A service that is down thus delays readiness by one probe at most,
and a peer that never gets a session by 4 s. A pod that holds no peer waits
for nothing. Before it waited for the results, a pod turned ready up to 1.9 s
before its site's endpoint did (K34 of the follow-up plan), and a rollout
that then took the site's other server left the site without a ready endpoint
(finding 1 of the [plan 4c findings](../milestones/2026-12-m4c-findings.md)).

**Member Leases and cleanup.** Each pod renews a Lease
`<gateway>-member-<node>` every `memberLease.renewInterval`; the Lease's
holder is the identity of the pod's start. When a member Lease expires
(server or pod dead), the site slices of that member are deleted by the
controller and, independently, by every live gateway pod (idempotent), each
with one `DeleteCollection` that selects the gateway's slices labelled with
the dead Lease's holder. The gateway pods do it too because the controller
may sit in the failed zone and needs its own leader election before it
acts. The deletes run on their own goroutine, never on the loop that renews
the pod's own Lease, so a slow API server cannot make a pod miss its
renewal. Callers therefore stop being sent to a dead pod within
`memberLease.duration` plus the EndpointSlice propagation, about 12 s, also
for a pod with hundreds of sites: one call deletes 500 slices in about
0.3 s.

The new pod on the node is never hit, because its site slices carry another
identity in their labels and in their names. The API server's
`DeleteCollection` lists its matches and then deletes each by name, without
a UID precondition; since a slice's name carries the identity of its start
(see "EndpointSlices"), a name that one start's delete listed is never a
name the next start writes. Per-object deletes with preconditions, which
would turn one call per dead member into one per slice, were rejected. The
dead member's slice of the UDP Service names no identity and stays (see
[Services](#services)).

A pod judges another member dead when that member's Lease keeps the same
`renewTime` and holder for the Lease's duration, timed on the observing
pod's own clock. It never compares the timestamps other nodes wrote with its
own clock. After a lapse of more than half the duration in its own reads of
the Leases, every count starts again. A pod acts only on Leases that exist,
and only after a round in which both its own renewal and its read of the
Leases succeeded, so a pod cut off from the API server deletes nothing.
While a member stays dead, the pod deletes its site slices again every 60 s, in
case its pod wrote one meanwhile; a delete that failed is tried again at the
next read of the Leases. The controller logs such a delete at Info the first
time and at the first success after a failure, and the repeats every 60 s and
the failures after the first only at V(1).

A starting pod deletes all site slices of the gateway labelled with its
node, with one call, before it writes its own, which removes those a crashed
predecessor left. When a renewal of its own Lease succeeds at least half the
Lease duration after the previous one, and every 5 minutes besides, the pod
reads its slices from the API again and writes back those that other pods
deleted meanwhile. Writing the slices of 500 sites after a start takes about
8 s at the pod's client limit of a burst of 100 calls and then 50 per
second; the limit stays.

The controller judges the member Leases on its own clock as the pods do,
reading them every `memberLease.renewInterval`, and deletes a dead member's
site slices as above. Until its first read after a start it takes the members'
liveness from `status.endpoints[].ready`. When a count starts, at that read
or after a lapse, a member the status carries as not ready counts as alive
only once its Lease's `renewTime` or holder has changed, so a member that
died before is not reported alive for one duration; a change of the Lease
duration keeps the counts. It deletes a member Lease once it has expired and
its node no longer exists or no longer matches the gateway's `nodeSelector`.
Every 60 s it deletes the gateway's slices whose node label names no gateway
node, the site slices of a gateway node that failed (its `Ready` condition is
`False` or `Unknown` and no live member runs there), and an address-state
ConfigMap when no gateway node has its address (or its node, when keyed by
node) and its recorded node is no longer a gateway node; it decides on the
ConfigMaps it listed and reads none of them again. After a failed sweep the
next one waits 5 s, doubling up to the sweep interval of 60 s, and a
successful sweep resets that, so an API server that refuses the sweep is not
called at every read of the Leases. The pods set owner references (without
blocking deletion): on their Lease, their address state and their slice of
the UDP Service to the `DialinGateway`, on their site slices to the
`DialinSite`, so deleting a gateway or a site removes them.

The controller writes a site's status as its peers' handshakes change: at
the capacity target about 8 status patches a second, one per rekey. A site
update therefore reaches the gateway pods' informers, and passes the
controller's site watch, only when it changes what the pods translate: the
site's generation (its spec, and the start of a deletion), the status of
its `Accepted` condition, `status.serviceName`, or `status.ports` as pairs
of name and gateway port. A test ties this to the fields `Translate` reads.
Status-only patches thus make no pod translate the sites and run no sites
reconcile; at the target one translation of 500 sites takes about 27 ms and
7.5 MB, which every pod would otherwise spend 8 times a second. A deleting
site stays served until it is gone, because the translation does not read
`deletionTimestamp`. Gateway updates still reach the pods at every write;
they are rare. Without status-only events, a status patch that meets a
conflict is no longer followed by the newer version's event: the sites and
the gateway reconciler log the conflict at V(1) and try again after 1 s.

**Address state.** Each pod writes the peers it holds, with their observed
endpoint and last handshake, to a ConfigMap named after the public address
it serves (`<gateway>-addr-<address>`, encoded to a valid name, recording
the node as well), on change and at most every 5 s. Each peer in the state
also has its `site`, whether the pod `held` it, and its `ports`: per port
name, whether the port passes through this pod. A peer the pod still keeps
for its takeover but does not hold is saved with `held` false. A remote
dials an address, not a node, so the state belongs to the address:
when the platform moves an address to another machine (a static address
attached to a replacement instance or a spare, a failover IP), the pod
there finds the state of the tunnels it now receives. With
`service.type: LoadBalancer` all pods share the load balancer's address,
so the state is keyed by node name instead (`<gateway>-node-<node>`). Pods
on nodes with a `DuplicateAddress` write no state and take nothing over.
The controller builds all status from these ConfigMaps, the member Leases,
the Nodes and the EndpointSlices; it is the only writer of `DialinSite` and
`DialinGateway` status.

The pod checks its state every 5 s. A change of the peer set, of an
endpoint, of `held` or of a port result is saved at the next check, because
a restarted pod takes over only the peers and endpoints it finds and the
controller reads the rest. A change of handshake times only is saved at
most every 30 s: with many peers some handshake changes in nearly every
check. When the pod shuts down, it saves the state once more after its site
ports have closed, so the next pod on the address finds the newest
endpoints. The checks start when the takeover ends, not at readiness, which
also waits for the first probe results and a slice sync: a pod that shuts
down before its takeover ended saves nothing and leaves the stored state as
it found it, so it never overwrites its predecessor's state early.

**The pod's own endpoint.** The pod reads its node's address, zone and
`duplicateAddress` from its node's entry in the gateway's
`status.endpoints`, which the controller writes from the Nodes; the pod
reads no Node and needs no cluster-scoped permission. At start it waits
until the entry exists and, with `service.type: NodePort`, until the entry
has an address. A pod whose entry exists starts and serves without the
controller, for example while the controller sits in a failed zone. While
it runs, the pod watches the entry: when the zone or `duplicateAddress`
changes, or the address with `service.type: NodePort`, where the address
names the state, the pod drains and exits, and its next start uses the new
values. A start after an address change finds no state under the new name
and so has no takeover; address changes are rare. With `LoadBalancer` the
state is keyed by node, so a new load balancer address drains nothing.
While the start waits for the key Secret, the API or the entry, the pod
answers alive and not ready, so the kubelet does not restart it.

**Restart takeover: listen first, then answer.** A pod starting on a server
reads the state of its public address, whichever node wrote it last. With
`service.type: NodePort` it waits for its node's public address in the
gateway's status first (a cloud instance may get its static address only
after boot). For every peer listed in the state it knows the endpoint the
peer used, but it does not configure it. It wraps WireGuard's UDP bind to
see the source of every datagram, including ones it cannot decrypt (the
remote still uses the session of the previous pod). When a datagram arrives
from a listed endpoint, the pod waits 100 ms, then sets that endpoint on the
peer and starts a handshake by probing through it. The wait lets the pod
first answer a handshake the remote starts at the same moment: a restarted
remote begins with one, and a remote whose session is older than 120 s sends
one right behind its keepalive. WireGuard keeps the pod's own handshake back
for 5 s after such an answer, so the two cannot cross. Crossing handshakes
fail on both sides and cost a 5 s retry. Peers whose endpoint changed in the
meantime recover on the remote's own timers. The takeover matters while the
remote still uses the session of the previous pod, up to 180 s after its
last handshake; after a longer outage the remote starts a new handshake on
its own, and the pod answers it. The takeover ends once every listed peer is
held again or two keepalive intervals (30 s) have passed; the pod reports
Ready after that and one complete slice sync with its sites' first probe
results, for which it waits 4 s at most (see "EndpointSlices"), so a rollout
does not move on to the next server before this one has its tunnels back and
is in its sites' Services. Readiness does not end the takeover: the pod
keeps waiting for each listed peer until 180 s after that peer's recorded
last handshake, and keeps the peer in its address state until then. A listed
peer whose window has already passed is skipped.

**Duplicate identities.** If two remote instances use the same key and reach
two servers, both pods hold the peer and both serve it, which works because
both instances are real. `dialin_peer_held_pods` above 1 and
`dialin_peer_endpoint_changes_total` make it visible; it is a remote
misconfiguration.

**Pod.** Non-root, read-only root filesystem, all capabilities dropped,
`RuntimeDefault` seccomp, no `hostNetwork`. Liveness covers the process and
the WireGuard device; readiness as described under restart takeover.

### Services

- **UDP Service** per gateway (`<gateway>-wireguard`): type `NodePort` (or
  `LoadBalancer` where a UDP load balancer exists), port 51820/UDP,
  `externalTrafficPolicy: Local`, no selector. With `Local`, a packet that
  reaches a server only goes to the pod on that server, so a remote stays
  with the pod it dialled. With `LoadBalancer` the load balancer picks the
  pod instead: a remote no longer chooses its server, so its peers cannot be
  spread over zones on purpose, and when a target dies its tunnels are
  expected to recover only on the remote's own timers (up to 3 minutes).
  Fixed node addresses are the recommended setup.

  **Who writes its endpoints.** Each gateway pod writes one EndpointSlice of
  this Service, `<gateway>-wireguard.<node>`. The slice names the pod's
  address with its node and zone and the port `wireguard` (51820/UDP), and it
  says `ready`, `serving` and not `terminating` from its first write to its
  deletion, whatever the pod's readiness is. The remote's datagrams have to
  reach a pod while its restart takeover still holds it unready: the takeover
  would never see them otherwise, and no other pod could take them. The pod
  writes the slice and not the controller, because a pod has to take its
  tunnels back while the controller is away.

  **Why not a selector.** With a selector and `publishNotReadyAddresses:
  true`, which the Service had up to v0.1.0, the control plane writes
  `ready=true, serving=false` for a pod that is not ready. Since Kubernetes
  v1.32 kube-proxy deletes the UDP flows of a Service to every endpoint that
  does not serve, at each sync in which some Service with a UDP port changed
  its endpoints. A tunnel that loses its flow works in one direction only:
  what the pod sends leaves the node from port 51820 instead of the NodePort,
  and the remote's NAT drops it until the remote sends by itself, 10 or 15 s
  later. The only pod of a gateway has the opposite trouble: while it is not
  ready the Service has no serving endpoint, kube-proxy then leaves the flows
  to the former pod's address, and the new pod hears no remote until it turns
  ready at the takeover's deadline. An endpoint that always serves closes
  both. `publishNotReadyAddresses` has no effect on a Service without a
  selector and went with it. The facts are K43 to K47 of the [remedies'
  plan](../plans/2027-01-01-p4c-remedies.md#behaviour-this-plan-relies-on),
  the runs are in the
  [findings](../milestones/2026-12-m4c-findings.md#the-returned-pods-timeouts-on-kindnet).

  **From the first write to the deletion.** A pod writes this slice in its
  first slice sync, which starts with the device and waits for neither the
  takeover nor a probe. It takes the slice it finds under its node's name as
  it is: it writes nothing when the slice already says what the pod would
  write, as after a container restart in place, and it updates the slice in
  one call when it names another address. It never deletes the slice to
  create it again, because kube-proxy could delete the flows in between
  (K52). The slice carries the labels of the Service, the gateway and the
  node, and neither a site nor a pod identity, so the deletes of a pod's
  start, of the drain's first step and of a dead member leave it. It is
  deleted by the last act of the pod's drain, while it still names that pod's
  address; by the controller's sweep when its node has left the gateway; and
  with the gateway, which owns it. It stays when the member Lease has expired
  or the node has failed: a pod whose node was away for a while still carries
  tunnels when it is back. A slice that is left names an address on its own
  node, and `externalTrafficPolicy: Local` keeps the remotes of other nodes
  away from it.
- **Site Service** per site: ClusterIP without selector, ports from
  `spec.ports`, owner reference to the site; endpoints come from the gateway
  pods' EndpointSlices.

### Rollouts and outages

- **Rollout:** the DaemonSet updates one server at a time
  (`maxUnavailable: 1`). On SIGTERM a pod first deletes its sites'
  EndpointSlices, waits 5 s for the data plane to drop it, lets running
  connections finish within the grace period, then exits. Callers of sites
  with peers on other servers see no failed calls. The new pod takes its
  tunnels back (restart takeover), writes its site slices with the first probe
  results and only then reports Ready, so the next server waits. That holds
  for a rollout of healthy nodes. It does not hold when a node returns during
  the rollout: the DaemonSet then takes a second server while the returned
  node has no ready pod, or takes it when the returned node's new pod is
  Ready and its remotes are not back yet. This is measured and not remedied,
  see the
  [carry-over](../plans/p4c-carryover-for-later.md#findings-of-plan-4c).

  The drain in detail: on SIGTERM the pod answers not ready and deletes its
  sites' EndpointSlices with one call, within at most 3 s; 500 slices take
  about 0.3 s. Its site ports, the proxy, the probes and the tunnels keep
  working until 5 s after the signal (`--drain-delay`), counted from the
  signal, so the slice deletion runs inside the delay. Then the pod closes
  its site ports, which refuses new connections at once, and gives the
  running ones up to 20 s (`--drain-timeout`); it closes those still open
  after that. It counts its held peers as released with reason `shutdown`,
  saves its address state one last time and, as its last act, deletes its
  slice of the UDP Service; the save and this delete share 3 s. The slice
  goes last because the tunnels carry the running connections until then. The
  pod reads the slice first, leaves it when it names another pod's address,
  and deletes only the version it read, so a pod that ends late never removes
  the slice of the pod that followed it on the node. Then it stops renewing
  its member Lease and exits. That takes at most 28 s, within the pod's
  `terminationGracePeriodSeconds` of 30.
- **Upgrade from a version whose UDP Service has a selector** (v0.1.0):
  the controller changes the Service in place, before it changes the
  DaemonSet, so the Service keeps its addresses and ports. The control plane
  leaves the slice it wrote when the selector goes (K48 of the [remedies'
  plan](../plans/2027-01-01-p4c-remedies.md#behaviour-this-plan-relies-on)),
  and the pods of the former version stay reachable through it. Each new pod,
  before its first write, removes its node's endpoints from every slice of
  the UDP Service that it does not manage, and deletes such a slice when no
  endpoint is left. So no pod address is ever in two slices of the Service,
  which a data plane answers by dropping the address or by taking the
  conditions of either slice (K50), and the leftover is gone when the last
  pod has been replaced. It stays when a node leaves the gateway after the
  selector went and before its pod was replaced: no new pod takes that node's
  endpoint out, and the controller's sweep deletes the operator's slices
  only. A new pod looks for such slices at its first sync only.

  The selector goes in two steps, because the control plane also keeps an
  `Endpoints` object for a Service with a selector, leaves it when the
  selector goes, and mirrors it into one more slice then, with every address
  in it (K51). It mirrors no object with the label
  `endpointslice.kubernetes.io/skip-mirror: "true"`, and it copies a
  Service's labels to the object while the selector is there. The rendered
  Service therefore always carries that label. When the controller finds the
  Service with a selector, it takes the second step only when both hold: the
  Service already carries the label, and the object has it or does not exist.
  Otherwise it takes the first step: it writes the Service's labels, leaves
  the selector and `publishNotReadyAddresses`, logs what it waits for, ends
  the reconcile before it lists the nodes and writes the Role and the
  DaemonSet, and comes back after 1 s, or sooner when the Service's change
  itself wakes it. In the second step it writes the Service without the
  selector and goes on. The label comes first also when there is no object:
  the control plane may be writing one at that moment, for a young Service or
  after a delete by hand, and it copies no label to it once the selector is
  gone. The object stays, inert, until the Service goes. On a cluster where
  nothing copies the label to an object that exists, the controller waits
  until somebody deletes the object by hand; only its log says so.

  The controller and the gateway image are of one version: a pod of this
  version under a Service with a selector would be named twice. There is no
  way back to a version with the selector without an interruption, because
  its controller puts the selector back while the pods still write their own
  slices.
- **Server outage:** the member Lease expires, the pod's site slices are
  deleted within about 12 s, the controller reports the server's member down
  and the affected peers `ServerDown`, and the site runs on its peers on other
  servers. The tunnels to the dead server come back when it does (restart
  takeover), or earlier if the remote re-resolves DNS on its own.
- **Zone outage:** the same for every server of the zone at once. Sites
  with `ZoneRedundant=True` keep running.

### Zones

A zone is the failure domain a gateway spreads over: the unit whose loss a
site with peers in another zone survives. Each gateway reads it from the
node label named in `spec.zoneLabel`, by default
`topology.kubernetes.io/zone`, the Kubernetes convention. What that label
holds depends on the platform:

- On most cloud providers it is the availability zone, the failure domain
  inside the cluster's cloud region.
- On some providers it is a datacenter while the region label holds the
  location, so a gateway on such nodes sets
  `zoneLabel: topology.kubernetes.io/region` to spread over locations.
- Dedicated servers carry whatever labels the cluster setup gives them;
  check the nodes.

Peers on a node without the label do not count towards a site's zones, and
the gateway reports `Degraded` (`ZoneLabelMissing`).

With DNS round-robin, a site's peers spread over servers by chance: with three
peers and two zones, a quarter of all sites end up with all peers in one
zone. The operator cannot change which address a stock client dials, but it
makes the result visible: `status.zones`, the condition `ZoneRedundant` and
the metric `dialin_site_zones`. The docs recommend giving each peer a server
address from a different zone in its config (for example peer 0 in zone A,
peer 1 in zone B) instead of relying on round-robin. `status.endpoints`
lists the addresses with their zone for that purpose. Moving a peer to
another server later means restarting its WireGuard interface (see Roaming
under [Constraints](#constraints)).

### Capacity target

One gateway is built and benchmarked for up to 500 sites, 1,500 peers and
1,500 forwarded ports in total, and per pod 1,000 concurrent proxied
connections and 100 Mbit/s. Larger deployments use several gateways. At this
size an address-state ConfigMap stays well below 1 MiB, the EndpointSlices stay
around 2,000 objects, and probing is a few hundred TCP connects per second
per pod at worst; the benchmark in the unit-test harness is the pass/fail
check. The first deployment needs tens of sites today, hundreds later.

### Keys

Without `privateKeySecretRef` the controller generates a key into the Secret
`<gateway>-key`, which names the gateway as its controller, so deleting the
gateway deletes its key. With it, the controller uses the
given Secret and never modifies it; this lets an existing deployment keep its
server key so remote configs stay unchanged. The public key goes into the
gateway's status. The docs show how to build a remote config from
`status.publicKey`, `status.endpoints` and the peer's own address, and say
to back up `<gateway>-key` or to use `privateKeySecretRef`.

**The key guard.** A new key would break every remote's config, so the
controller never replaces a generated key that existed. `status.publicKey`
is its memory that one did. For `<gateway>-key`:

| The Secret | `status.publicKey` | The controller |
|---|---|---|
| missing | empty | generates the key into it |
| missing | set | `KeyReady=False`, reason `GeneratedKeyMissing`; creates nothing |
| present, controlled by this gateway | empty, or the Secret's public key | uses it |
| present, without a controller (restored from a backup) | empty, or the Secret's public key | adopts it as the gateway's and uses it |
| present, controlled by this gateway or by none | set to another public key (a wrong backup, or edited by hand) | `KeyReady=False`, reason `GeneratedKeyChanged`; neither uses nor adopts it |
| present, controlled by another object (a deleted gateway's Secret that the garbage collector has not removed yet) | any | `KeyReady=False`, reason `SecretNotOwned`; does not use it, and continues once the garbage collector has deleted it |

The messages of `GeneratedKeyMissing` and `GeneratedKeyChanged` name the two
ways out: restore the Secret with the gateway's key, or delete the gateway
and create it again for a new key, which changes every remote config. With
`KeyReady=False` the reconcile stops as before: the DaemonSet, the pods and
`status.publicKey` stay, and the controller checks again every 10 s. The
guard applies while the gateway's pods use the generated Secret, as the
DaemonSet's `--private-key-secret` flag shows, or while there are no pods;
after `privateKeySecretRef` is removed, the pods still name the referenced
Secret, and the generated Secret is generated or adopted as for a new
gateway. `privateKeySecretRef` is not guarded: a Secret the user manages may
change on purpose. Secrets are not watched, because a watch needs list and
watch on every Secret, so `KeyReady` reflects the Secret as of the
gateway's last reconcile, which node, pod, DaemonSet and site changes
trigger. A status lost together with its Secret still yields a new key.

### Monitoring

The gateway pods export Prometheus metrics with the prefix `dialin_`; every
series carries the pod's `gateway` and `node`. Site-level signals aggregate
over pods (`max by (site, port)`, then `min by (site)`); the controller also
exports the aggregated site state. The controller's series carry the
`namespace` too, because gateway and site names repeat across namespaces; a
pod's series get theirs from the scrape target.

| Metric | Source | Purpose |
|---|---|---|
| `dialin_site_ready{namespace,gateway,site}` | controller | main alert signal: every port reachable through some pod |
| `dialin_site_zones{namespace,gateway,site}` | controller | alert when below 2 |
| `dialin_site_condition{namespace,gateway,site,condition,reason}` | controller | the site's conditions with their reason, see Diagnosis |
| `dialin_port_reachable{gateway,site,port,node}` | pod | per-port alert |
| `dialin_port_probe_success{…,peer}` | pod | which peer fails |
| `dialin_port_probe_failures_total{…,peer,reason}` | pod | why probes fail: timeout, refused, no-session |
| `dialin_port_probe_duration_seconds{…,peer}` | pod | latency through the tunnel: a gauge with the duration of the last successful probe |
| `dialin_peer_connected{gateway,site,peer,node}` | pod | peer held by this pod |
| `dialin_peer_held_pods{namespace,gateway,site,peer}` | controller | above 1 means a duplicate identity |
| `dialin_peer_handshake_age_seconds{…}` | pod | |
| `dialin_peer_transfer_bytes_total{…,direction}` | pod | |
| `dialin_peer_endpoint_changes_total{…}` | pod | two remotes using one key, or a remote pulled between servers |
| `dialin_peer_released_total{gateway,site,peer,node,reason}` | pod | why a pod let go of a peer: idle, removed, shutdown |
| `dialin_proxy_connections_total{gateway,site,port,node,result}` | pod | errors seen by callers |
| `dialin_proxy_active_connections{…}` | pod | |
| `dialin_proxy_bytes_total{…,direction}` | pod | |
| `dialin_gateway_member_up{namespace,gateway,node}` | controller | a gateway server is gone |
| `dialin_gateway_takeover_seconds{gateway,node}` | pod | start until the pod is ready: every listed peer is held again, or 30 s have passed, and then the first slice sync with the sites' first probe results |
| `dialin_gateway_peers{gateway,node}` | pod | configured peers |
| `dialin_gateway_blocked_initiations_total{gateway,node}` | pod | handshake initiations the initiation gate refused |

`peer` is the peer's tunnel address. The pod serves its metrics on a port of
their own, 9090, apart from status and health on 8080, so a NetworkPolicy
can open the metrics port alone. The controller also exports the
standard controller-runtime metrics. The controller emits Kubernetes Events
when a condition or its reason changes; the pods emit none, so hundreds of
pods do not repeat one site's change. Both components log structured JSON.

**Peer detail.** The series with a `peer` label are the bulk of a pod's
series: at the capacity target of 1,500 peers and 4,500 probed entries
about 22,500 per pod, against about 6,000 without them (`make
test-capacity`). With `spec.metrics.peerDetail: false` the pods export none
of them; `dialin_port_reachable`, the proxy series and the gateway series
remain, and the controller's `dialin_site_*` and `dialin_peer_held_pods`
still say which peer is missing. The default is `true`.

**Diagnosis.** The conditions of a site say where it fails, so the people
running the gateway and the people running the site can tell whose side
a problem is on:

| Condition | Reason | Meaning |
|---|---|---|
| `Ready=False` | `GatewayUnavailable` | no peer connected, and the gateway servers its peers last used are down |
| `Ready=False` | `NoPeerConnected` | no peer connected while those servers are up: the cause is on the remote side or in the network between |
| `Ready=False` | `PortUnreachable` | peers connected, but at least one port answers through no pod: the service at the site does not respond |
| `Degraded=True` | `PeerMissing` | the site works, but some of its peers are not connected |
| `ZoneRedundant=False` | `SingleZone` | all connected peers sit in one zone |

Each peer in `status.peers` carries the matching state: `Connected`,
`ServerDown` (its last gateway server is down) or `NoHandshake` (its server
is up, but the peer was not heard within `peerIdleTimeout`, or never). The
message of a condition names the affected peers and ports. The metric
`dialin_site_condition` mirrors the conditions for alerts and dashboards.

After a controller start, and until its first pass over a gateway's member
Leases, the controller takes each node's liveness from the gateway's stored
`status.endpoints[].ready`. A controller restart or a leader change so
writes no status and emits no Event for liveness it has not judged yet; a
node that joins in that window counts as down until the first pass.

**Availability.** Recording rules compute the share of time each site was
ready over 1, 7 and 30 days from `dialin_site_ready`, for reports and
service level objectives. They average `dialin_site_ready` over 5 minutes
first and then over the longer windows, which keeps a 30-day rule cheap;
scrape gaps count as unknown, not as down.
The records and the alerts aggregate by the site's labels (the node's for
a gateway server, the peer's for a duplicate identity) with `max`, so a
controller rollout or leader change leaves one series per site and does
not restart an alert's `for`.

**Shipped with the Helm chart**, each part off by default and switched on in
the chart's `monitoring` values, because the Prometheus Operator's CRDs and
a Grafana sidecar are the cluster's:

- a `PodMonitor` for the gateway pods' port `metrics` in every namespace,
  because the gateways live in their owners' namespaces;
- a `ServiceMonitor` for the controller's metrics over HTTPS (8443), with
  the scraping ServiceAccount's token, which the controller accepts only
  from a subject bound to the metrics-reader ClusterRole (the chart binds
  the subjects listed in its values); it keeps the series' own `namespace`
  label (`honorLabels`), which names the gateway's namespace, not the
  controller's;
- a `PrometheusRule` with the recording rules and four example alerts, each
  with its own switch, `for` and severity: site down for 2 minutes, one
  alert per site and reason, so a change of the reason starts the 2 minutes
  again; site not zone-redundant; gateway server gone; duplicate identity;
- two Grafana dashboards, one ConfigMap each, for the Grafana sidecar
  (label `grafana_dashboard: "1"`, configurable): an overview of all sites
  (ready, connected peers n of m, zones, availability, current reason) and
  of the gateway servers (up, peers held, takeover times), and a site
  detail dashboard with a site selector (peers with their server, ports,
  probe latency, calls and errors, traffic, handshakes, endpoint changes,
  release reasons). The site dashboard shows each peer's server (node), not
  its zone, because no metric carries a peer's zone; the site's zone count
  comes from `dialin_site_zones`.

Which alerts a deployment enables is its own decision. The dashboards and
rules use only metrics the components export; a test checks that.

### Security

- No privileges; isolation by construction (above); callers limited per site.
- RBAC. The gateway's pods get one Role in the gateway's namespace, which
  the controller renders per gateway, and nothing cluster-scoped:
  - `dialinsites`: get, list, watch;
  - `dialingateways`: get, list, watch on its own gateway only
    (`resourceNames`; the pod watches with a `metadata.name` field selector,
    because a watch without one is refused);
  - its key Secret: get, by name;
  - `endpointslices`: get, list, create, update, delete, deletecollection;
  - `leases`: get, list, create, and update on the member Leases of the
    gateway's nodes, by name (`<gateway>-member-<node>`), which the Role
    follows as nodes join and leave; the update rule is left out while the
    gateway has no node, for the same reason as below;
  - `configmaps`: create, and get and update on the address-state ConfigMaps
    of the gateway's nodes, by name. RBAC cannot limit create by name, and
    an empty name list would allow every name, so the get/update rule is
    left out while the gateway has no node.

  The controller writes the Role before the status that lists a new node,
  so a joining node's pod, which waits for its node's entry in the status,
  finds its Lease named in the Role. RBAC cannot limit list or create by
  name, so the pods still read and create every Lease of their namespace;
  a gateway in a namespace of its own keeps that reach to its own Leases.
  The pods read no Nodes: their zone and address come from the gateway's
  status (C30). The controller's ClusterRole reads Nodes and the CRDs;
  reads `Endpoints` objects (`get`), for the upgrade of a UDP Service with a
  selector (see [Rollouts and outages](#rollouts-and-outages)); manages
  DaemonSets, ServiceAccounts, Roles, RoleBindings, Services,
  NetworkPolicies and ConfigMaps; creates, reads and updates Secrets (the
  update adopts a restored generated key, see "Keys"); reads, lists
  and deletes EndpointSlices, Leases and the address-state ConfigMaps;
  writes the status of its CRDs; and creates Events. It holds every
  permission of the gateway's Role, because RBAC lets only such a client
  write the Role.
- Webhook certificates from cert-manager, which the chart requires: by
  default from a self-signed Issuer the chart creates, or from an existing
  issuer named in its values.

### Testing

Three layers, each used for what only it can prove.

- **Unit (Go):** two `wireguard-go` devices talking over an in-memory bind in
  one test process. Covers proxying and peer selection; isolation (peer →
  peer dropped, peer → gateway refused, nothing reachable from the tunnel);
  holding and letting go of peers; that a pod never sends a handshake
  initiation to a peer it does not hold; that probes and proxied connections
  send nothing to a peer the pod receives no transport data from; that after
  a takeover the gateway's own rekey at 120 s keeps the tunnel up; the
  restart takeover with a fake bind, keyed by address; EndpointSlice
  content; port allocation; validation; that the dashboards and rules use
  only exported metrics; the capacity benchmark.
- **envtest:** controller reconciliation, webhooks (duplicate keys and
  addresses, Service name collisions, empty `allowedFrom`), status built from
  address state, the `DuplicateAddress` and `ZoneLabelMissing` reasons, the
  site diagnosis reasons and peer states, port
  allocation rebuilt from EndpointSlices, the generated
  NetworkPolicy, slice cleanup after an expired member Lease, the key guard,
  the two steps in which a UDP Service loses its selector.
- **Chart:** helm-unittest suites for the rendered objects, `helm lint` with
  the default and the e2e values, and a check that the chart's copies of
  controller-gen's CRDs, ClusterRole rules and webhooks are up to date.
- **E2E (Go tests on kind):** the package `e2e/restart` (build tag
  `restart`), run by `make test-e2e`. A kind cluster with four gateway
  nodes labelled as two zones, NodePort with `externalTrafficPolicy:
  Local`, cert-manager, and the controller installed from the Helm chart, so
  the tests check what users install; remote sites as containers on the
  kind network behind NAT, running stock kernel WireGuard and a test
  server, each peer dialling a node address. Runs once with kube-proxy
  (kindnet) and once with Cilium's production datapath, which the setup
  script checks. Proves: a site is reachable through its Service; several
  ports; several peers; isolation; a pod outside `allowedFrom` is refused
  while an allowed pod gets through; changing site B does not interrupt
  site A; the site status shows the tunnels and their zones; the drain
  loses no call; pausing one node keeps sites with peers elsewhere working
  and stops calls to it within 15 s; a restarted gateway pod has its
  tunnels back within one keepalive interval, and without the takeover it
  does not; a container that restarts in place never leaves two slices of a
  site for its pod and leaves its node's slice of the UDP Service as it was,
  the same object in the same version; two slices that name one pod lose no
  call.
- **E2E scenarios (Go tests on kind), plan 4c:** more tests in the same
  package, listed here by make target. There is no probe binary: the Go
  harness drives the network checks. The runs, their numbers and the
  findings are in the
  [plan 4c results](../milestones/2026-12-m4c-e2e.md).
  - `make test-zones`, part of `make test-e2e`: pausing both nodes of a
    zone keeps a zone-redundant site working and flags the others; a
    rollout of the gateway pods, a rollout that waits for a paused node,
    and a rollout of the controller, each under calls and with the
    expectation of no failed call for a site with two servers; one remote
    host with two WireGuard interfaces that loses a zone; two such hosts
    crosswise over the zones that lose a zone and then one host. Every
    failover is checked in three steps: the server's slice of the site is
    gone or not ready within 15 s of the fault; the caller's node holds
    none of the gone pods as a backend of the site's Service within 3 s
    of the slice's change; and calls in a row answer from the servers
    that are left within 5 s of that change. The node step reads the
    caller's node: Cilium's load-balancing map or kube-proxy's rules.
    Result of plan 4c: all pass with kindnet. With Cilium the two rollouts of
    the gateway pods lost calls to the site with two servers (5 to 19 calls
    in three of four rollouts), and the crosswise test lost one call in one
    of two runs. The causes are in the [plan 4c
    findings](../milestones/2026-12-m4c-findings.md). A rollout that took a
    site's two servers one right after the other could leave the API without
    a ready endpoint of the site, for up to 1.8 s in the runs on record and
    with both CNIs, because a new pod was ready before its endpoint for the
    site was. A pod now reports Ready after its sites' first probe results
    (see "EndpointSlices"), and the exception that let the two rollout tests
    fail by this cause has ended (C99): a call they lose is a finding.
    `TestRolloutWaitsForADownNode` still meets the returning node (K42, see
    [Rollouts and outages](#rollouts-and-outages)), whose return alone cannot
    cost acme a call, because acme has no server there. A failure counts as
    the returning node's only when the test's log shows that the DaemonSet
    took one of acme's two servers while the other had no ready pod, after the
    node's return: the rollout log, which names each node's pod and its
    readiness once a second, or a negative `pod_ready_to_delete_ms` in the
    hand-over's line. Any other failure is a finding. The lost call of the
    crosswise test was likely a weakness of the test's settle step, which the
    node step solves; for that one run the cause is not established, because
    it had no recorder.
  - `TestRolloutHandsOverBetweenASitesServers`, also in `make test-zones`:
    the order of a rollout is random, so this test forces the one that lost
    calls. With the controller scaled to zero and the update strategy
    `OnDelete` it deletes the pod on one of a site's two servers, waits until
    the API shows the new pod Ready and deletes the pod on the other server
    at once, in four rounds with the order swapped each round. No call fails,
    and the API always shows a ready endpoint of the site. On Cilium it
    failed before the readiness above and passes with it. It passes on
    kindnet too, where it has run with that readiness only.
  - `TestRestartingPodKeepsItsTunnelsBeforeReady` in `make test-restart`,
    part of `make test-e2e`: a restarted pod with four listed peers, of which
    one remote is cut off, so the takeover stays open. When the other three
    are back and the pod is not ready yet, the test changes the endpoint of a
    Service with a UDP port that has nothing to do with the gateway. In the
    next 20 s no call to the three sites fails, at least a quarter of each
    site's calls goes through the restarted pod, and the pod's endpoints of
    the three peers stay as they were. Two rounds.
  - `TestRestartRecoveryOfTheOnlyPod` in `make test-restart`: a gateway with
    one node, one site and one remote. After each of two restarts the
    remote's datagram reaches the new pod within 16 s and the tunnel is back
    within 18 s, the bounds of `TestRestartRecovery`. This test and the one
    before it failed with kube-proxy while the UDP Service had a selector,
    passed then with Cilium, where no kube-proxy runs, and pass with
    kube-proxy since each pod writes its own slice of the Service.
  - `make test-stickiness`, on demand: three tests that measure instead
    of asserting a target. They assert the end state only: the site
    answers through the peer again within 240 s, and exactly one pod
    holds it. The two moves are sampled every 2 s. One line of result
    each, from the runs with both CNIs:
    - A peer moved live with `wg set … endpoint` (expected: pulled back
      to its server with a bounded number of endpoint changes): back at
      its server within one sample, no failed call.
    - A peer moved by restarting its interface (expected: settles on the
      new server with one endpoint change): the remote's endpoint changed
      once, the new pod held the peer within one sample, the old pod let
      go 46 s to 48 s after the move, and 3 to 9 calls failed.
      `dialin_peer_endpoint_changes_total` read 0, because it counts per
      pod.
    - Packet loss between a peer and its server until the pod lets go of
      the peer, which took 45 s to 47 s (records how long the tunnel
      needs after the path heals): the site's calls settled on its other
      peer after 7 s to 10 s, and the tunnel was back 2.1 s to 77.1 s
      after the path healed.
  - `make test-controller-memory`, on demand, with kindnet only: the
    controller's working set with 500 sites, 1500 peers and 1500 ports
    and no remote, against a bound of half the chart's memory limit. The
    peak was 52.9 MiB to 66.4 MiB in seven runs, and the chart's limit
    became 192Mi.
  - `make test-measure`, on demand: four measurements that print
    `measure:` lines and assert the end state only. They record a
    rollout's hand-overs, a forced hand-over between a site's two
    servers, the time the caller's node needs to follow a change of an
    EndpointSlice, and a rollout that meets a returning node, with three
    sites that each have a peer on that node. The
    [plan 4c findings](../milestones/2026-12-m4c-findings.md) hold their
    numbers.

### Packaging and project

**Helm chart** `charts/cloud-dialin`: the CRDs in `crds/`, which Helm
installs at the first install only, so an upgrade applies them with
`kubectl apply --server-side --force-conflicts` first; the controller Deployment, its webhook
and metrics Services, RBAC, and the optional PodMonitor, ServiceMonitor,
PrometheusRule and Grafana dashboards. The ClusterRole's rules and the
webhook configuration come from controller-gen's files, which `make
manifests` copies into the chart, so the escalation check and the webhooks'
match conditions cannot drift; `config/` keeps only those generated files,
and there are no kustomize overlays. Two controller replicas by default,
spread over nodes (`kubernetes.io/hostname`, `DoNotSchedule`, honouring
node taints), with a PodDisruptionBudget of `minAvailable: 1` that lets a
replica that is not ready be evicted, so it never blocks a drain;
`spreadOverZones: true` adds a preference for spreading over
`topology.kubernetes.io/zone`, for clusters that have zones. cert-manager
is a required dependency, which the chart does not install: it requests
the webhook certificate from a self-signed Issuer or from an existing
issuer. Kubernetes 1.31 or later.

**Images** `ghcr.io/bluedynamics/cloud-dialin-controller` and
`ghcr.io/bluedynamics/cloud-dialin-gateway`, from
`gcr.io/distroless/static:nonroot`, for `linux/amd64` and `linux/arm64`:
the Dockerfiles cross-compile in a builder stage on the build machine's
platform, so one buildx job builds both without emulation. A release tags
them with the version without `v`; `latest` moves only with a final
release. **goreleaser** builds the release binaries
`cloud-dialin-controller` and `cloud-dialin-gateway`, the archives, the
checksums, the changelog and the GitHub release.

**CI on GitHub Actions:** on every push to `main` and every pull request,
lint (Go, the e2e code and the workflows), unit and envtest tests, the
generated files, the chart's lint and unit tests, `make test-slow`, `make
test-capacity` and `goreleaser check`. The kind e2e on kindnet runs on
pushes to `main` that touch code, the chart, the e2e tests or the Makefile,
on a pull request with the label `e2e`, weekly and on demand; on Cilium's
production datapath weekly, on a pull request with the label `e2e-cilium`,
on demand and before every release. A tag `v*` runs the release workflow:
CI and the e2e on both CNIs, and only when both pass the images, goreleaser
and the chart, pushed to `oci://ghcr.io/bluedynamics/charts` with its
version and appVersion from the tag. Tools come from the Makefile's pinned
targets, not from setup actions, so CI runs what a person runs; actions are
pinned by commit; no secret beyond `GITHUB_TOKEN`.

**Documentation** in Sphinx
(Diátaxis: a tutorial that connects one `wg-quick` site, how-tos for
spreading peers over zones, for moving a peer to another server, for
monitoring sites with the shipped alerts and dashboards, for fixed
gateway addresses on cloud providers
and for migrating from an existing WireGuard
setup, reference for the CRDs and metrics, explanations of the redundancy
model and of the gateway data plane). The data-plane explanation (one
wireguard-go device with a gVisor netstack per pod, the path of a call,
why isolation holds, reconfiguration, trade-offs) exists as a draft in
[docs/sources/explanation/gateway-data-plane.md](../../sources/explanation/gateway-data-plane.md);
plan 4b, the documentation plan, checks it against the code. A
second explanation, "How calls find a gateway pod", is written in plan 4b
for readers new to selector-less Services: what a Service
and its EndpointSlices are, the usual case with a selector against a
Service without one, the fields of a slice (`kubernetes.io/service-name`,
`managed-by`, ports matched by name, `ready`, node and zone), why the
gateway pods write their own slices (readiness per site and pod, ports
allocated without restarts, one writer per object), the lifecycle of a
slice including cleanup after a dead pod and the drain on shutdown, and
why write access to slices is a sensitive permission (CVE-2021-25740).

## Prior art

- **The in-house predecessor**. Its redundancy model, its
  Service-follows-sessions routing and its tunnel check (handshake age plus
  TCP probe) are kept.

## Decided by the maintainer

- Reverse port-forward gateway, not a VPN; the WireGuard device and the
  tunnel subnet are not exposed to the cluster.
- Several ports per site.
- The remote always establishes the connection and never has open ports.
- Neutral naming ("Gegenstelle" in German); generic first, integration
  into the first deployment later; the API is free to change.
- Remote identity supplied by the user (public key and tunnel address); the
  operator rejects duplicates; no IPAM.
- Stock WireGuard client; an agent only if unavoidable.
- Not tied to one provider; must run on other clusters.
- Metrics that allow alerting when a site fails.
- Approach A.
- Ports allocated on the fly; nobody coordinates them by hand.
- A site limits which cluster workloads may call it (`allowedFrom`); without
  a list only pods in the gateway's namespace may.
- Load distribution besides redundancy; hundreds of remote clients.
- Everything keeps running when a region fails (a zone in the operator's
  terms, see [Zones](#zones)).
- Addresses cannot move: plan for 4 servers with 4 fixed addresses.
- The existing redundancy model is deliberate and stays.
- Open source under the bluedynamics GitHub organisation; MIT, Apache or BSD;
  the conventions under [Constraints](#constraints); documentation in Sphinx.
- On 2026-12-17, for plan 4 and from the review of
  [plan 4a](../plans/2026-12-17-p4a-ship.md#decided-by-the-maintainer-on-2026-12-17):
  - Plan 4 is split into 4a (ship: the last plan 3 items, the chart, the
    images, goreleaser and CI) and 4b (the Sphinx documentation); the
    Chainsaw suite of "Testing" becomes plan 4c, after 4a.
  - A re-added peer gets no takeover-style initiation: "never start a
    handshake" keeps its single exception, the restart takeover. Deleting a
    site and creating it again interrupts its peers for up to about 2
    minutes; the documentation says to edit sites in place.
  - The name limits stay: a gateway name is a DNS-1035 label of at most 53
    characters, a site name a DNS-1123 label of at most 63 characters, and
    a DNS-1035 label when `spec.service.name` is empty.
  - The key guard (see [Keys](#keys)), with the key Secret's owner
    reference kept, so deleting a gateway deletes its key; it also refuses
    a generated Secret whose key does not match `status.publicKey`. The
    documentation says to back up `<gateway>-key` or to use
    `privateKeySecretRef`, and explains the guard well.
  - The window in which a dead member's slice delete could remove a new
    start's slice is closed by the start's identity in the slice name;
    per-object deletes with preconditions were rejected.
  - Controller replicas: two by default, spread over nodes; spreading over
    zones is an option for clusters that have zones, since many have only
    one.
  - cert-manager is a required dependency of the chart.
  - CI: the kind e2e on kindnet runs on pushes to `main`; in pull requests
    only on request, because one run takes long. Cilium's production
    datapath runs weekly, on request and before every release.
  - The repository goes public before the first CI run on GitHub, without
    announcement; the packages on ghcr.io are public too.
- On 2026-12-23, for
  [plan 4c](../plans/2026-12-23-p4c-e2e.md#decided-by-the-maintainer-on-2026-12-23):
  - Go, not Chainsaw: the Chainsaw suite that "Testing" described becomes
    Go tests in the package `e2e/restart`, because the Go harness covers
    the scenarios. There is no probe binary.
  - The remote layouts of the maintainer's use case become scenarios and a
    how-to. The service runs on the remote host. One host has two
    WireGuard interfaces, each with its own key and peer, `Table = off`
    and source policy routing, and `AllowedIPs` set to the gateway's
    tunnel address. The stronger layout has two such hosts crosswise over
    the zones. Each interface dials one gateway server's address.
  - The chart gets no cert-manager capability check.
  - The ServiceMonitor keeps `bearerTokenFile`; it changes only if it
    causes trouble.
  - Plan 4c is executed without a review of the plan first; its calls are
    checked with the pull request.
- On 2026-12-28, for the
  [follow-up plan to plan 4c](../plans/2026-12-28-p4c-findings.md#decided-by-the-maintainer-on-2026-12-28):
  - Pull request 12 stays a draft. The cause of the lost calls of a
    rollout is established first; then the maintainer decides how the
    rollout waits. He decided it on 2027-01-01, see below.
  - The lost call after the settle step must be solved.
  - The returning node: at least tests are added; then its relevance is
    looked at; then the maintainer decides anew.
  - The controller's memory limit of 192Mi and its request of 96Mi stand.
  - Plan files need not follow the documentation style rules as long as
    they are not part of the published documentation.
  - The labels `e2e` and `e2e-cilium` exist in the repository and are on
    pull request 12.
- On 2027-01-01, for
  [the two remedies](../plans/2027-01-01-p4c-remedies.md#decided-by-the-maintainer-on-2027-01-01):
  - A pod reports Ready only when the endpoints of its sites have been
    written with a probe result. That is built in: no switch, and no
    `minReadySeconds` beside it. One result is enough, pass or fail.
  - The remedy is built before pull request 12 is merged, on its branch.
  - The returning node, and with it a rollout that the operator drives, is
    deferred.
  - The timeouts of a returned pod are investigated. The cause is found, and
    its remedy, the pod's own slice of the UDP Service, is built on the same
    branch.
  - The limit of 3 s of the tests' node step stands (C85 of the follow-up
    plan).

## Calls made while designing (please check)

- Name `cloud-dialin`; kinds
  `DialinGateway` and `DialinSite` (Gateway API's `Gateway` would clash).
- License Apache-2.0.
- One DaemonSet pod per gateway server, selected by `nodeSelector`; NodePort
  with `externalTrafficPolicy: Local` by default, `LoadBalancer` allowed with
  weaker recovery and no deliberate zone spread.
- A peer is held by the pod that received from it within 45 s; a pod never
  starts a handshake except in the restart takeover, enforced by resetting
  peers it lets go. Replaces today's Lease per peer.
- Site Services without selector; each pod writes its own EndpointSlices.
  Replaces per-site pod labels (same principle, scales to hundreds of sites,
  one writer per object).
- Member Leases per pod; dead members' site slices removed by the controller
  and by all live gateway pods.
- The controller is the only writer of status, built from per-address state
  ConfigMaps. The state follows the public address, not the node, so the
  takeover also works when the platform moves an address.
- "Zone" as the failure domain, read from a configurable node label
  (`zoneLabel`, default `topology.kubernetes.io/zone`); `ZoneRedundant`
  condition; the recommendation to assign each peer a server in a
  different zone instead of relying on round-robin.
- Restart takeover gates readiness, so rollouts wait for the tunnels. The
  sites' first probe results gate it too (C96, below).
- The takeover waits 100 ms after a remote's first datagram before it
  probes, so it answers a handshake the remote starts at the same moment
  instead of crossing it.
- Recommended remote keepalive 15 s; `peerIdleTimeout` 45 s.
- Probes and proxied connections only to peers the pod receives transport
  data from; a rekey the gateway starts on sending is then allowed, which a
  takeover needs at 120 s.
- The UDP Service publishes not-ready pods, so a pod in its restart takeover
  receives the remote's datagrams. Amended: the Service has no selector, and
  each pod writes its own endpoint of it, which serves whatever the pod's
  readiness is (C100 to C105, C110 and C111, below).
- Moving a peer to another server requires restarting its interface; a live
  endpoint change is documented as pulled back. "Newest handshake wins" and
  "re-acquire" are deferred to risk 6, to be decided with test data.
- Capacity target per gateway (500 sites, 1,500 peers and ports).
- Diagnosis reasons on site conditions and peer states, mirrored as
  `dialin_site_condition`; availability recording rules over 1, 7 and
  30 days; two Grafana dashboards (overview, site detail) in the chart.
- Sites reference a gateway in the same namespace only.
- TCP only in v1; round-robin over a pod's healthy peers.
- One controller-owned NetworkPolicy per gateway; on by default, can be
  switched off; metrics scrapable from all namespaces unless restricted; an
  empty `allowedFrom` is rejected.
- The private key may come from an existing Secret, for migrations.
- Conntrack and Cilium verification as the first milestone (below).
- The data plane's calls, C1 to C18 of
  [plan 2](../plans/2026-12-10-p2-data-plane.md#calls-made-while-planning-please-check):
  - C1: sites, ports and peers come from a static JSON file
    (`--config-file`), read once at start, until plan 3 brings the CRD
    watch. Replaced in plan 3 by the watch of the sites (C26, C29).
  - C2: transport data is told from handshake messages by the peer's
    received-bytes counter: a growth that is not a multiple of 148 bytes.
    A handshake response counts as transport data.
  - C3: the pod sends to a peer only while the peer's last handshake is
    less than 180 s old.
  - C4: an initiation gate at the UDP bind lets a handshake initiation
    leave only towards an endpoint the restart takeover expects, or towards
    a peer whose transport data the pod saw within 12 s; metric
    `dialin_gateway_blocked_initiations_total`.
  - C5: idle time is measured on the pod's own clock, which advances by at
    most 3 s per read of the device.
  - C6: TCP, ICMP echo requests and ICMP errors about the sender's own
    connections enter the netstack from the tunnel; UDP and all other ICMP
    do not; ICMP fragments are dropped, so a ping must fit into one
    packet; the gateway's tunnel address answers a ping. Narrowed from all
    ICMP after the final review of plan 2, because a peer could forge errors
    about the gateway's connections to another peer.
  - C7: one probe state for health and peer selection; a port passes after
    one successful probe and stops after `failureThreshold` failures in a
    row; a newly held peer is probed at once, and again at the next tick
    once the pod may send to it when that probe found no session.
  - C8: the proxy's listeners are always open; a connection without a
    usable peer is closed at once; dial timeout 5 s; 2,000 connections per
    pod over all sites, no per-site limit; no idle timeout; connections
    through a peer the pod lets go of are closed at once. Plan 3 adds the
    per-site limit (C22).
  - C9: `dialin_port_probe_duration_seconds` is a gauge with the duration
    of the last successful probe, not a histogram.
  - C10: the metrics have their own port, 9090; status and health stay on
    8080.
  - C11: a member is dead when its Lease's `renewTime` has not changed for
    the Lease's duration on the observer's clock; Lease timestamps of other
    nodes are never compared with the local clock.
  - C12: an EndpointSlice is named `<serviceName>.<node>`; its zone comes
    from the node label named by `--zone-label`; the owner reference
    follows with plan 3. In plan 3 the zone comes from the gateway's status
    (C30), and the owner reference is set (C34). In plan 4a the name
    carries the start's identity instead of the node (C45). The slice of the
    UDP Service is named by the node (C111).
  - C13: "recovered" in the restart takeover means a completed handshake
    after the pod's start, not a successful TCP probe, so a site whose
    service is down does not hold the takeover open. It delays readiness by
    one probe at most, and a site that has no result at all by 4 s (C96).
  - C14: a change of the peer set or of an endpoint is saved at the next
    5 s check of the address state, a change of handshake times only at
    most every 30 s, and once more at shutdown.
  - C15: the drain keeps the site ports open for 5 s, then gives running
    connections up to 20 s; `terminationGracePeriodSeconds: 30`.
  - C16: the slow unit tests (a silent remote, and a rekey after a
    takeover) run in `make test-slow`, not in `make test`.
  - C17: the capacity check (500 sites, 1,500 peers and ports, 50 active
    remotes, 1,000 connections, 100 Mbit/s) runs in `make test-capacity`,
    not in `make test`.
  - C18: the data-plane e2e tests share the restart tests' kind harness;
    a node outage is simulated by pausing the node's container.
- The API and controller's calls, C19 to C39 of
  [plan 3](../plans/2026-12-11-p3-api-controller.md#calls-made-while-planning-please-check),
  with the rulings that refined them while it was built (R numbers as in
  [the results](../milestones/2026-12-m3-api-controller.md#rulings)):
  - C19: plan 3 first closed the data-plane items of plan 2's results,
    then built the API and the controller, then moved the e2e tests onto
    them.
  - C20: every slice carries a node and a pod label; a dead member's
    slices go with one `DeleteCollection` by the dead Lease's holder. The
    holder is the pod's name plus a random suffix per process start
    (R14), so a container restart under the same pod name also counts as
    a new holder. A starting pod deletes its node's slices with one call,
    the drain deletes the pod's own with one call, and the dead-member
    deletes run on a goroutine of their own. A failed delete is retried at
    the next pass, and every 60 s while the member stays dead (R13). Rest
    (R12): `DeleteCollection` deletes by name without a UID check, so in
    a window of about 250 ms a new pod's slice of the same name can be
    lost; it comes back at the next full read, at most 5 minutes later.
    Plan 4a closes that rest with the identity in the slice name (C45).
    Amended by C103 and C111: all this holds for the site slices. The slice
    of the UDP Service has no pod label, and a starting pod takes it over in
    place; the deletes for a dead member and the drain's first step leave it,
    and the drain deletes it as its last act.
  - C21: a pod is ready only after the takeover and one complete slice sync.
    Amended by C96: that sync carries the sites' first probe results, for
    which the pod waits 4 s at most. The address-state saves start at the
    takeover's end, not at readiness (R16), because their purpose is not to
    overwrite the predecessor's state before the takeover has read it.
  - C22: `DialinSite.spec.maxConnections`, default 200, beside the
    pod-wide 2,000; a connection over either limit is closed at once and
    counted as `limit` (decided on 2026-12-11).
  - C23: IP fragments from the tunnel are dropped, TCP fragments too.
  - C24: `spec.metrics.peerDetail: false` removes every series with a
    `peer` label from the pods.
  - C25: `Tick` does not wait for running probes; after a new peer's first
    probe, the next comes after a fraction of the interval derived from a
    hash of the entry. The extra probe after a first probe without a
    session does not move that schedule. A peer the pod lets go of stops
    passing within about 1 s.
  - C26: `Gateway.Apply` changes the served sites at run time. Order
    (R23): proxy, tracker without the moved and new peers, prober, device
    removes, device adds, tracker, prober. Deviation (R24): a key that
    moves to another site with the same tunnel address keeps its device
    peer and session; only the old site's connections end. Only an address
    change or a removal removes the device peer. A gateway port that a
    removed or moved port frees is closed before its new owner opens it
    (R21, R22). A failed proxy change leaves the served state at what the
    proxy serves and is retried every 5 s (R26). New entries are probed at
    once (R25). An unchanged translation is not applied again (R47).
  - C27: each peer in the address state has `site`, `held` and `ports`; a
    state keyed by node is named `<gateway>-node-<node>`, cut and hashed
    over 253 characters (R28).
  - C28: one validation package for the CRD schema and CEL, the webhook,
    the controller and the pod. Every duration is positive (R30). A
    gateway name has at most 53 characters (R29); a site name is a
    DNS-1123 label of at most 63 (R35, R44). The pod serves a site with
    the ports that have an allocation and leaves out only the others
    (R54).
  - C29: gateway settings are flags in the DaemonSet, the public key a
    pod-template annotation; the pod reads its key once. A key with a
    trailing newline is accepted (R46). A deleted generated key Secret is
    regenerated with a new key (R32); plan 4a replaces that with the key
    guard (C47).
  - C30: the pod takes its address, zone and `duplicateAddress` from the
    gateway's status and drains when they change. The address counts only
    with `--state-key=address` (R45, deviates from C30's wording, follows
    its reason).
  - C31: ports are allocated per gateway in creation time, name and port
    order, kept across range changes; `PortRangeExhausted` when none is
    free. A site that loses its acceptance keeps its allocation and
    Service (R33). A changed `spec.service.name` deletes the old Service
    only if this site owns it (R34); since plan 4a only once neither the
    site's spec nor its status names it, so the old Service stays until the
    new one exists, also through a rejected rename (C48).
  - C32: the gateway's DaemonSet, ServiceAccount, Role and RoleBinding are
    named `<gateway>-gateway`.
  - C33: gateway `Ready` needs a ready key and a live member; `Degraded`
    reasons `DuplicateAddress`, `ZoneLabelMissing` and `MemberDown`,
    which applies whenever a gateway node's member is not alive (R40).
  - C34: the controller deletes expired Leases and address-state
    ConfigMaps of nodes that left the gateway, and every 60 s the slices
    whose node label names no gateway node (R37); the pods set owner
    references on Leases, state ConfigMaps and slices. Deviation (R38):
    the controller's member observer takes the time from its caller
    (`Observe(now, leases)`), who reads the clock before it lists the
    Leases, and its per-gateway workers start and stop from a 1 s poll.
  - C35: webhook certificates come from cert-manager, installed in the e2e
    cluster by a script in the style of `install-cilium.sh` (R50).
  - C36: the e2e control case without the takeover scales the controller
    to 0 and patches the DaemonSet's `--takeover=false`.
  - C37: Events come from the controller only.
  - C38: the controller's metrics carry `namespace`.
  - C39: the e2e harness reads a pod's `/status` and `/metrics` from the
    pod's own node. The e2e controller runs on the control-plane node, so
    no paused gateway node freezes it (R53). The e2e gateway probes every
    3 s (R51). A re-added peer's recovery is bounded by the remote's rekey,
    150 s (R52). The node-outage test waits for the caller's data plane
    before it counts the calls (R55).
- The shipping calls, C40 to C57 of
  [plan 4a](../plans/2026-12-17-p4a-ship.md#calls-made-while-planning-please-check),
  with the rulings that refined them while it was built (R numbers as in
  [the results](../milestones/2026-12-m4a-ship.md#rulings)):
  - C40: plan 4a first closed the site-update filter (plan 3's item 44),
    then pinned and fixed the member observer's timers, named the slices by
    the start, added the key guard and closed the small carry-over items;
    then it built the chart, moved the e2e tests onto it, and added the
    images, goreleaser and CI.
  - C41: a site update notifies the pods' informers, and passes the
    controller's site watch, only when the site's generation, its
    `Accepted` status, `status.serviceName` or `status.ports` as (name,
    gateway port) pairs changed; a test ties this to what `Translate`
    reads. A deleting site notifies but stays served until it is gone,
    because `Translate` does not read `deletionTimestamp` (R67). Gateway
    updates still notify at every write.
  - C42: a status patch that meets a conflict is logged at V(1) and tried
    again after 1 s, by the sites and the gateway reconciler.
  - C43: during 30 s of status-only patches at 8 per second over 500
    sites, no notification; a served change within 2 s; one `Translate`
    of 500 sites under 100 ms and 16 MiB (`make test-capacity`). The
    capacity test starts its own envtest (R69).
  - C44: after a failed sweep the next one waits 5 s, doubling up to 60 s;
    a successful sweep resets it. A dead member's slice delete still
    retries at every pass; its log says Info at the first delete and at
    the first success after a failure, V(1) otherwise. The sweep decides
    on the ConfigMaps it listed, without reading each again.
  - C45: a slice is named `<serviceName>.<identity>`, so two starts of a
    pod never share a slice name and a `DeleteCollection` that listed one
    start's slices cannot delete the next start's; this closes R12's rest.
    Deletes stay one `DeleteCollection` each; slices with the old names go
    by their labels, without migration code. Per-object deletes with
    preconditions were rejected (the maintainer). Amended by C102 and C111:
    this holds for the site slices. The slice of the UDP Service is named
    `<gateway>-wireguard.<node>`, and the drain deletes it by its name, with
    the version it read as the precondition.
  - C46: the e2e tests `TestContainerRestartInPlace` (a killed container
    never leaves two slices of a site for its pod; the site slice changes
    its name) and
    `TestTwoSlicesForOnePod` (a copied slice loses no call), on both
    CNIs. Deviation (R72): on Cilium, deleting one of two slices that name
    one pod drops that pod's backend until its remaining slice changes, so
    the test records the share of calls there instead of asserting it;
    the code never leaves such a pair, because a start deletes its node's
    site slices before it writes, and takes its node's endpoint of the UDP
    Service over from any other slice (C104).
  - C47: the key guard (see [Keys](#keys)): `status.publicKey` is the
    memory that a generated key existed; a missing, foreign or changed
    `<gateway>-key` sets `KeyReady=False` with `GeneratedKeyMissing`,
    `SecretNotOwned` or `GeneratedKeyChanged` and is never replaced; a
    Secret without a controller is adopted; the owner reference stays.
    The guard reacts at the gateway's next reconcile, because Secrets are
    not watched (R73), and applies only while the pods use the generated
    Secret, so removing `privateKeySecretRef` switches back to it (R74).
  - C48: a site's Service is deleted only when neither the site's spec nor
    its status names it; the status names the new Service only after it is
    applied.
  - C49: the webhooks and their match conditions skip a deleting object
    only when its spec is unchanged.
  - C50: the pod's Role updates only the member Leases of the gateway's
    nodes, by name, and has no update rule while the gateway has no node;
    the controller writes the Role before the status lists a new node.
  - C51: the gateway binary checks `--probe-interval` (at least 1 s) and
    `--probe-timeout` (positive and below the interval), and parses its
    flags with `ContinueOnError`; `--help` still exits 0 and a bad flag 2
    (R75), and the 1 s floor is repeated in `cmd/gateway` instead of
    exported from `internal/validate` (R76).
  - C52: the e2e tests install the Helm chart, and the kustomize overlays
    are gone; controller-gen's outputs stay in `config/` and `make
    manifests` copies them into the chart. Before the overlays went, the
    chart was compared with them: only names, labels and selectors differ,
    and the chart declares the metrics port.
  - C53: the chart: two controller replicas spread over nodes, zones with
    `spreadOverZones`, a PodDisruptionBudget with more than one replica;
    webhook certificates from cert-manager only, a cluster prerequisite
    that the chart does not install (R78), with an optional `issuerRef`
    and otherwise a self-signed Issuer in the certificate template (R79);
    CRDs in `crds/`; the ClusterRole's rules and the webhooks through
    `.Files.Get` from controller-gen's copied files; `kubeVersion:
    ">=1.31.0-0"`; `version` and `appVersion` placeholders that the release
    sets (R80).
  - C54: monitoring as shipped (see [Monitoring](#monitoring)): a
    PodMonitor, a ServiceMonitor for the controller's HTTPS metrics, the
    availability rules over a 5-minute average, four alerts each with its
    own switch, "site down" per site and reason, and the two dashboards,
    one ConfigMap each (R81), checked for JSON validity and metric names
    but not rendered in Grafana (R82); no zone per peer.
  - C55: the Dockerfiles cross-compile in a `FROM --platform=$BUILDPLATFORM`
    builder stage, so one buildx job builds `linux/amd64` and `linux/arm64`
    of both images; goreleaser builds the binaries, archives, changelog and
    GitHub release; image tags are the version without `v`, `latest` only
    with a final release.
  - C56: which CI runs where and when, as in "Packaging and project";
    tools come from the Makefile's pinned targets, also the Helm that
    installs Cilium in the e2e cluster; the workflows are checked locally
    with actionlint until their first run on GitHub, which is the
    maintainer's (R83).
  - C57: a tag `v*` runs the release workflow, which calls CI and the e2e
    on both CNIs and only then pushes the images, runs goreleaser and
    pushes the chart to `oci://ghcr.io/bluedynamics/charts` with `version`
    and `appVersion` from the tag, set by `helm package`, so `Chart.yaml`
    keeps its placeholders. Pushing the tag is the maintainer's.
- The calls of the two remedies, C96 to C111 of
  [their plan](../plans/2027-01-01-p4c-remedies.md#calls-made-while-planning-please-check):
  - C96: readiness waits for the first probe results of every site of which
    the pod holds a peer, 4 s at most; this amends C21 and bounds C13.
  - C97: no switch and no `minReadySeconds` (the maintainer).
  - C98: `TestRolloutHandsOverBetweenASitesServers` forces the order of a
    rollout that lost calls.
  - C99: C95 of the follow-up plan ends: a call that a rollout test loses is
    a finding, whatever its logged hand-over says. The one exception is a
    failure of `TestRolloutWaitsForADownNode` whose log shows the returning
    node as the cause (see [Testing](#testing)).
  - C100 to C103 and C111: each pod writes its own slice of the UDP Service,
    named by the node; the slice always serves, a start takes it over in
    place, and the drain deletes it last (see [Services](#services)).
  - C104, C105 and C110: the UDP Service has neither a selector nor
    `publishNotReadyAddresses`; a Service of an earlier version gets a label
    first and loses its selector second, for which the controller reads the
    Service's `Endpoints` object (see
    [Rollouts and outages](#rollouts-and-outages)).
  - C106 and C107: the two tests of the own slice, for a pod that is not
    ready and for the only pod of a gateway.
  - C108: the upgrade from the released version is run once by hand and is no
    test of the repository, because a test would pin the repository to a
    release's images.
  - C109: "the next server waits" holds for a rollout of healthy nodes.

## Left to the builder

Package layout; the port allocator's algorithm; exact label sets of the
controller's metrics; netstack buffer sizes; webhook certificate mechanics;
how addresses are encoded in ConfigMap
names; garbage collection of state for addresses that do not come back; log
fields.

## Risks to verify early

1. **Stale UDP conntrack after a pod restart.** When a gateway pod restarts on
   the same server it gets a new pod IP, but the server's conntrack may still
   hold the remote's flow pointing at the old pod IP. The remote's keepalives
   would refresh that entry and never reach the new pod. kube-proxy deletes
   UDP conntrack entries of removed endpoints; Cilium handles this in eBPF and
   must be checked. This and the next item are the **first milestone**: a
   minimal gateway in kind with kube-proxy and with Cilium, before the rest
   is built. If restart recovery does not work, stop and revisit the design.

   *Outcome (milestone 1, 2026-12-10):* no stale entry kept the remote's
   datagrams from the new pod, with kube-proxy (iptables) and with Cilium
   v1.20.2's kube-proxy replacement. The Cilium result that counts ran on
   the production target's datapath: native routing with BPF host routing,
   BPF masquerading and Cilium's WireGuard encryption with node
   encryption. Earlier Cilium runs without node encryption, and with legacy
   host routing and iptables masquerading, gave the same picture. With
   kube-proxy the node's conntrack list held no entry for the WireGuard
   ports right after the delete, consistent with kube-proxy having flushed
   the stale one. Without node encryption and on the iptables datapath,
   Cilium kept its service entry, still naming the deleted backend, but
   sent the next datagram to the new pod, also with the takeover off. BPF
   masquerading did not touch the tunnel's flow: the NAT map held no entry
   for the remote. With node encryption the tunnel's datagrams did not
   cross Cilium's WireGuard interface. On the production datapath the first
   datagram reached the new pod 8.5 s to 8.8 s after the takeover's start,
   and in all 21 restarts 8.1 s to 9.4 s (bound 16 s). See the
   [milestone 1 results](../milestones/2026-12-m1-restart-recovery.md).

   *Found later (2027-01-01):* with kube-proxy two cases stayed open. Since
   v1.32 kube-proxy deletes the UDP flows of an endpoint that does not serve,
   and it leaves a Service alone that has no serving endpoint. With the
   selector, a pod that was not ready yet could therefore lose the flows of
   tunnels it had already taken back, and when the former pod was the
   gateway's only one, the remote's flow to its address stayed until the new
   pod was ready. Each pod's own slice of the UDP Service remedies both (see
   [Services](#services)).
2. **Listen-first under Cilium.** The spike modelled kube-proxy with iptables;
   Cilium does NAT in eBPF.

   *Outcome (milestone 1, 2026-12-10):* the gateway's listen-first takeover
   brought the tunnel back with both CNIs and on every Cilium datapath
   tested, including the production target's (BPF host routing, BPF
   masquerading, WireGuard encryption with node encryption). There it took
   8.6 s to 8.9 s after the takeover's start, and in all 21 restarts 8.2 s
   to 9.5 s (bound 18 s), about 0.1 s
   after the first datagram, so no handshakes crossed. The tunnel held
   through the gateway's own rekeys. Without the takeover it stayed down
   until the remote's rekey, so the recovery is the takeover's and not the
   remote's timers.
   See the [milestone 1 results](../milestones/2026-12-m1-restart-recovery.md).
3. **Zone spread depends on client configs.** Round-robin leaves a quarter
   of three-peer sites in one zone; the operator only reports it. The
   integration has to assign servers per peer.
4. **wireguard-go throughput and CPU** against the
   [capacity target](#capacity-target).

   *Outcome (plan 2, 2026-12-11):* the capacity check (`make
   test-capacity`) builds one pod's data plane in one process, with 500
   sites, 1,500 peers and 1,500 ports configured and 50 remotes active on
   an in-memory network, and passes every threshold. On a laptop with 8
   CPU threads, reading the counters of 1,500 peers took about 2 ms, a
   round of 150 probes about 6 ms, and 1,000 connections were set up at
   once within about 0.1 s. The 1,000 connections moved 735 to 925 Mbit/s
   of echo traffic in three runs, against the target of 100 Mbit/s per
   pod, while the same process also ran the remotes and the callers. That
   is the data plane's CPU throughput. It says nothing about datagrams a
   pod drops under bursts: without `CAP_NET_ADMIN` a pod's UDP receive
   buffer is capped at the node's `net.core.rmem_max`, far below the
   harness's queues. See the
   [plan 2 results](../milestones/2026-12-m2-data-plane.md).
5. **Clock sync** between gateway servers: document, and expose a metric or
   condition if feasible.
6. **Tunnel stickiness under live moves and long packet loss.** Two gaps
   stay open for now. A remote moved with a live endpoint change is pulled
   back by its old pod's probes; the docs say to move a peer by restarting
   its interface. After `peerIdleTimeout` of total packet loss, a pod lets
   go of a peer whose session is still alive at the remote; once the path
   heals, that tunnel waits for the remote's own timers (up to 3 minutes),
   while sites with peers on other servers keep working. Candidate fixes,
   not adopted:
   - *Newest handshake wins:* a pod lets go at once when another pod's
     address state shows a newer handshake of the same peer from the same
     source IP. It only helps where the remote really handshakes
     elsewhere, not with live moves. Drawbacks: a data-plane decision
     that depends on the API server and on clocks across nodes, more API
     writes, and duplicate identities behind one NAT address would break
     each other.
   - *Re-acquire:* a pod takes back a peer it let go when a datagram from
     the peer's stored endpoint reaches its own address, with the
     listen-first rule. A mistaken let-go then costs one keepalive.
     Drawbacks: pods initiate again, which needs the first fix to rule out
     a handshake war, and adds states to the most delicate part.

   Decide with data from the stickiness E2E scenarios (plan 4c) and the
   `dialin_peer_endpoint_changes_total` and `dialin_peer_released_total`
   metrics.

   *Data (plan 4c):* the measurements are in the
   [plan 4c results](../milestones/2026-12-m4c-e2e.md#data-for-risk-6).
   They cover a live move, a move by interface restart, and packet loss
   until a pod lets go. They do not cover the two cases that the
   initiation gate leaves open (see below). The decision is still open.

   *What the initiation gate changes (plan 2):* for a remote that moves to
   another server by restarting its interface, the gate closes one way of
   being pulled back. The old pod still holds the peer for
   `peerIdleTimeout` and keeps probing it over the old session, which the
   remote no longer has, so nothing comes back. 15 s after the first
   unanswered probe, wireguard-go on the old pod would start a handshake
   towards the remote's old endpoint; a remote that kept its source port
   would answer it, get a session with the old pod and move back to it. The
   gate refuses that handshake, because the remote's last transport data is
   then more than 12 s old. Two cases stay open: a rekey of the old pod (as
   the session's initiator, after 120 s) that falls into the 12 s after the
   move still leaves, and so does a handshake right after a pause of the old
   pod's process. A live endpoint change is not affected: there the old
   pod's probes pull the remote back over the old session, without a
   handshake.
