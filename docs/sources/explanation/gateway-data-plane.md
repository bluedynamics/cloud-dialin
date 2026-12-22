---
myst:
  html_meta:
    "description": "How a gateway pod carries calls into the tunnels, why the tunnels stay isolated, and what the design costs."
    "property=og:description": "How a gateway pod carries calls into the tunnels, why the tunnels stay isolated, and what the design costs."
    "property=og:title": "Gateway data plane"
    "keywords": "cloud-dialin, WireGuard, wireguard-go, gVisor, netstack, isolation, MTU"
---

# Gateway data plane

This page explains how a gateway pod carries calls from the cluster into the tunnels of remote sites.
It covers the following topics:

- the WireGuard device inside the gateway process
- the path of one call
- the size of the tunnel packets
- why the tunnels stay isolated
- how the pod changes its configuration
- what this design costs, and the alternatives

(gateway-data-plane-one-device)=
## One process, one device, many tunnels

WireGuard calls the other end of a tunnel a *peer*.
A WireGuard device has one private key and one UDP port.
A device can have any number of peers.
Each peer has its own handshake, session keys, endpoint, and timers.
In WireGuard terms, a tunnel is one peer on a device.

Each gateway pod runs one Go process with one WireGuard device.
The process adds every peer of every site of the gateway to that device.
A kernel WireGuard configuration with many `[Peer]` sections has the same shape.

The reason for a single device is the remote side.
A remote knows one server public key and one host and port.
All pods of a gateway share that key.
The gateway's UDP Service exposes one port.
WireGuard tells the peers on that port apart by the keys and sessions in their packets.
A device per site would need its own UDP port for every site.

(gateway-data-plane-userspace)=
## WireGuard in user space

The device is [wireguard-go](https://github.com/WireGuard/wireguard-go), the Go implementation of WireGuard that the WireGuard project maintains.
It runs as a library inside the gateway process.
It handles the handshakes, the encryption, the timers, and the mapping from tunnel addresses to peers.

A WireGuard device connects to the outside world on two sides.
The *bind* is the UDP side, where encrypted packets enter and leave.
In a gateway pod, the bind is an ordinary UDP socket on port 51820.
{ref}`gateway-pod-receive-buffer` describes the receive buffer of this socket and the node setting that limits it.
The *TUN* is the plaintext side, where decrypted IP packets come out and outgoing packets go in.

Most WireGuard setups use a kernel network interface for the plaintext side.
Creating one needs the `NET_ADMIN` capability.
Decrypted packets then enter the kernel's network stack with its routes and forwarding rules.
The kernel can route whatever reaches the interface onward.
Isolation then depends on complete firewall rules.

cloud-dialin replaces the kernel interface with a TUN backed by the TCP/IP stack of [gVisor](https://gvisor.dev/).
The TUN is a trimmed copy of the `tun/netstack` package that ships with wireguard-go.
The stack runs inside the gateway process.
The gateway process gets a private network that exists only in its own memory.
Its own address in that network is the gateway's tunnel address, for example `10.33.0.1`.
The device delivers packets only to the tunnel addresses of the peers.
The process uses this network through Go calls such as `DialContext`.
The call needs no network interface, no route, and no privilege.
The gateway pods run with all capabilities dropped.
{ref}`permissions-security-context` lists their security settings.

(gateway-data-plane-call)=
## The path of one call

The following diagram shows the parts of a gateway pod that a call passes through.

```mermaid
flowchart LR
  caller["caller pod"]
  subgraph pod["gateway pod: one Go process"]
    subgraph kernel["the pod's kernel sockets"]
      tcp["TCP listeners<br/>one per site port<br/>podIP:20001, podIP:20002"]
      udp["UDP socket :51820"]
    end
    proxy["proxy<br/>picks a usable peer of the site"]
    ns["gVisor netstack<br/>address 10.33.0.1<br/>no forwarding, no listeners"]
    wg["wireguard-go device<br/>one private key, all peers<br/>peer A: 10.33.0.5/32<br/>peer B: 10.33.0.6/32"]
  end
  ra["remote peer A"]
  rb["remote peer B"]

  caller -->|TCP| tcp
  tcp --> proxy
  proxy -->|"DialContext 10.33.0.5:8080"| ns
  ns <-->|"plaintext IP packets"| wg
  wg <-->|"encrypted packets"| udp
  udp <--> ra
  udp <--> rb
```

A call from a cluster workload to a site travels through these stages.

1. The caller connects to the site's Service.
   The cluster's data plane sends the connection to `podIP:20001` on a gateway pod that holds a peer of the site.
   This listener is an ordinary kernel TCP socket.
   {doc}`finding-a-gateway-pod` explains how the Service finds the pod.
2. The proxy accepts the connection.
   It picks a peer of the site in round-robin order, here peer A.
   It considers only the peers that this pod holds and that pass the probes of this port.
3. The proxy calls `DialContext` for `10.33.0.5:8080`, the tunnel address of peer A and the site's target port.
   gVisor builds a TCP SYN as an IP packet from `10.33.0.1` to `10.33.0.5`.
4. gVisor hands the packet to wireguard-go through a Go channel.
   The packet never passes through the kernel.
5. wireguard-go finds the peer whose allowed IP matches `10.33.0.5/32`.
   It encrypts the packet with the session key of peer A.
   It sends the result from the UDP socket to the endpoint of peer A.
   The endpoint is the address from which the last authenticated packet of peer A arrived.
   This address often belongs to a NAT router at the remote site.
6. The reply of peer A arrives on the UDP socket.
   wireguard-go decrypts it and checks that its inner source address belongs to peer A.
   It hands the packet to gVisor.
   gVisor delivers it to the proxy's connection.

The proxy then copies bytes in both directions.
When one side stops sending, the other direction keeps flowing.
The proxy closes both connections when both directions have ended or one of them fails.
When a dial fails, the proxy tries the next usable peer of the site once.
A pod without a usable peer closes the caller's connection at once.

Each call consists of two TCP connections that the proxy joins.
The first runs in the kernel between the caller and the pod.
The second runs in gVisor between the pod and the peer.

The split into two connections shows in a few places.
The remote sees every call arrive from the gateway's tunnel address.
It cannot tell callers apart by their address.
The cluster decides which workloads may call a site, before a call reaches the proxy.
The caller's TCP keepalives end at the gateway pod.
The proxy sets no idle timeout on either connection.

(gateway-data-plane-packet-size)=
## Tunnel packet size

Each tunnel packet travels inside a UDP datagram between the gateway and a remote.
Over IPv6, WireGuard adds 80 bytes to each packet: 40 bytes of IPv6 header, 8 of UDP, and 32 of its own.
Over IPv4, it adds 20 bytes less.
The pod subtracts these 80 bytes from the MTU of its route to the internet.
A full-size datagram then fits through the pod's route in one piece.

The tunnel MTU also stays at 1280 or below.
WireGuard does not set "don't fragment" on its datagrams.
A path with a smaller MTU splits a larger datagram into fragments.
The internet loses fragments too often to rely on them.
The loss of one fragment drops the whole datagram.
Small packets, such as those of a TCP handshake, still pass.
A connection can then open and stall at its first full-size segment.

At a tunnel MTU of 1280, a datagram has at most 1360 bytes over IPv6 and 1340 over IPv4.
Common internet paths carry datagrams of that size in one piece.
Consumer lines and most mobile networks are among them.
The netstack announces the largest TCP segment that fits the tunnel MTU.
TCP on both ends keeps its segments within the tunnel MTU, whatever MTU the remote's interface has.
{ref}`gateway-pod-mtu` states the rule and its lower limit.

(gateway-data-plane-isolation)=
## Why the tunnels stay isolated

A gateway must not let one remote reach another remote or the cluster.
A remote must not open a connection to the gateway itself either.
In this design, the isolation follows from what the process lacks.
gVisor forwards no packets.
Its only network interface is the WireGuard device.
Nothing listens in gVisor.
The TUN also filters what reaches gVisor.
It passes only TCP and ICMP.
Of ICMP, it passes only pings and errors about the gateway's connections to the sender.
It drops every other protocol and every IP fragment.

Consider what happens when a peer sends something unexpected.

- **Peer A sends a packet to the address of peer B, `10.33.0.6`.**
  wireguard-go accepts the packet, because its source address belongs to peer A.
  It passes the packet to gVisor.
  gVisor accepts only packets addressed to its own address, `10.33.0.1`.
  It drops this one.
- **Peer A opens a connection to the gateway address `10.33.0.1`.**
  Nothing listens there.
  gVisor answers the SYN with a reset.
  The remote sees the connection refused.
- **Peer A pings the gateway address.**
  gVisor answers the ping.
  A site's administrator can check the tunnel that way.
- **Peer A sends a UDP datagram to the gateway address.**
  The filter drops it before it reaches gVisor.
  No answer comes back.
- **Peer A tries to reach the cluster.**
  gVisor has no route to the pod's real network.
  The only link between the two is the proxy.
  The proxy dials only into the tunnel.
- **Peer A sends a packet with the address of peer B as its source.**
  wireguard-go drops it, because the source does not match the allowed IP of peer A.
- **Peer A sends an ICMP error about a connection to peer B.**
  The filter passes an ICMP error only when it quotes a packet from the gateway to the error's sender.
  It drops this one.
  A peer can affect only its own connections.

With a kernel interface and IP forwarding switched on, the first case depends on a firewall rule.
A missing or wrong rule lets peer A reach peer B.
In user space, nothing exists that could route the packet.
Unit tests check these cases with a gateway device and two simulated remotes in one test process.

The cluster side works differently.
A NetworkPolicy on the gateway pods limits which workloads may connect to the ports of a site.
That limit takes effect only where the cluster's CNI enforces NetworkPolicies.
{ref}`permissions-network-policies` lists the rules of the policy.

(gateway-data-plane-reconfiguration)=
## Live reconfiguration

wireguard-go takes its configuration through `IpcSet`.
`IpcSet` reads the text format of the WireGuard [cross-platform interface](https://www.wireguard.com/xplatform/).
Keys are in hexadecimal.
Adding a peer with its tunnel address looks like this:

```text
public_key=<peer public key, hex>
replace_allowed_ips=true
allowed_ip=10.33.0.5/32
```

Removing a peer names its key, followed by `remove=true`.

Each change touches only the peers it names.
The sessions of all other peers keep running.
A gateway pod applies a change of its sites as soon as it sees it through the Kubernetes API.
It needs no restart and rewrites no file.
The pod removes a peer whose tunnel address changes and adds it again.
That drops the session of this one peer.
A setup that rewrites a configuration file and restarts the interface drops every session on every change.
A change of a gateway setting that the pods run with replaces the pods instead, one server at a time.
Examples are `peerIdleTimeout`, `probe`, and `podTemplate`.
A change of `service` or `networkPolicy` leaves the pods running.

The same mechanism serves a rule of the redundancy model.
A gateway pod starts no handshake toward a peer it does not hold.
Such a handshake would pull the remote away from the pod that serves it.
No peer gets an endpoint from the configuration.
When a pod lets go of a peer, it removes the peer and adds it back unchanged, in one `IpcSet`.
That clears the session of the peer and its learned endpoint.
Without an endpoint, the device has no address to send a handshake to.
The restart takeover is the one exception to the rule.
A restarted pod sets the last known endpoint of a peer that it does not hold yet.
It does so only after a datagram from that endpoint has arrived.

For observation, `IpcGet` returns the endpoint, the last handshake time, and the byte counters of each peer.
The pod reads these values every second.
They feed the metrics and the decision whether the pod holds a peer.
The process also wraps the bind.
The wrapper sees the source of every incoming datagram, including datagrams the device cannot decrypt.
A restarted pod uses it to recognize remotes that still send with the session of its predecessor.
The wrapper also drops the handshake initiations that the {term}`handshake initiation gate` refuses.

(gateway-data-plane-trade-offs)=
## Trade-offs

**Throughput and CPU.**
Kernel WireGuard is faster.
wireguard-go spreads encryption over all CPU cores.
gVisor adds copying between the network stack and the proxy.
The design targets API traffic, with 1,000 concurrent connections and 100 Mbit/s per pod.
Bulk data transfer is outside that target.

**One process per server.**
If the process crashes or runs out of memory, every tunnel on that server drops at once.
Sites with peers on other servers keep working.
The restarted pod takes a tunnel back when the remote's next keepalive reaches it.
A process per site would contain such failures better.
It would also need its own UDP port for every site.

**Memory.**
gVisor keeps send and receive buffers for each TCP connection.
The proxy limits the open connections per pod and per site.
These limits cap that memory too.

**TCP only.**
The proxy forwards TCP connections.
Forwarding UDP would need a datagram relay of its own.
Kernel forwarding with DNAT carries any protocol.

**Testability.**
The whole data path runs inside a Go test.
A gateway device and its remotes connect through an in-memory UDP network.
Tests of isolation, proxying, and reconfiguration need no root, no kernel module, and no cluster.
Testability is one of the main reasons for this design.

(gateway-data-plane-alternatives)=
## Alternatives

Two other constructions run WireGuard in the kernel.

**Kernel WireGuard in the pod with firewall rules.**
A kernel WireGuard device runs in the pod's network namespace.
DNAT rules map the ports.
A default-deny policy blocks all other forwarding.
This variant is faster and forwards any protocol.
It needs `NET_ADMIN` and the WireGuard kernel module on every gateway node.
Its isolation depends on the rules.
Only an end-to-end test can check those rules.

**Kernel WireGuard in the node's network namespace.**
The pod runs with `hostNetwork`.
The WireGuard device and its rules then sit in the node's own network, next to the rules of the CNI.
A crash leaves the device and the rules behind on the node.
The tunnel ends up in the network that it must stay out of.

```{seealso}
- [WireGuard protocol](https://www.wireguard.com/protocol/)
- [wireguard-go](https://github.com/WireGuard/wireguard-go)
- [gVisor](https://gvisor.dev/)
```
