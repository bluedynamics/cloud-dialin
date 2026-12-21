# Gateway data plane

This page explains how a gateway pod carries calls from the cluster into the tunnels of remote sites.
It covers the following topics:

- the WireGuard device inside the gateway process
- the path of one call
- why remote peers reach nothing
- how the pod changes its configuration
- what this design costs

(data-plane-one-device)=

## One process, one device, many tunnels

WireGuard calls the other end of a tunnel a *peer*.
A WireGuard device has one private key and one UDP port.
It holds any number of peers.
Each peer has its own handshake, session keys, endpoint, and timers.
In WireGuard terms, a tunnel is one peer on a device.

Each gateway pod runs one Go process with one WireGuard device.
The gateway configures every peer of every site that uses it on that device.
A kernel WireGuard configuration with many `[Peer]` sections has the same shape.

The reason for a single device is the remote side.
A remote knows one server public key and one host and port.
The gateway's UDP Service exposes one port.
WireGuard tells the peers apart on that port by their sessions.
A device per site would need its own key and its own port for every site.

(data-plane-userspace)=

## WireGuard in user space

The device is [wireguard-go](https://github.com/WireGuard/wireguard-go), the Go implementation of WireGuard that the WireGuard project maintains.
It runs as a library inside the gateway process.
It handles the handshakes, the encryption, the timers, and the mapping from tunnel addresses to peers.

A WireGuard device connects to the outside world on two sides.
The *bind* is the UDP side, where encrypted packets enter and leave.
In a gateway pod, the bind is an ordinary UDP socket on port 51820.
The *TUN* is the plaintext side, where decrypted IP packets come out and outgoing packets go in.

Most WireGuard setups use a kernel TUN interface for the plaintext side.
Creating one needs the `NET_ADMIN` capability.
Decrypted packets then enter the kernel's network stack with its routes and forwarding rules.
Whatever reaches the interface can travel onward.
Isolation then depends on firewall rules being complete.

cloud-dialin replaces the kernel interface with the `tun/netstack` package that ships with wireguard-go.
This package provides a TUN backed by the TCP/IP stack of [gVisor](https://gvisor.dev/), running inside the process.
The gateway process gets a private network that exists only in its own memory.
Its own address in that network is the gateway's tunnel address, for example `10.33.0.1`.
The only other addresses in it are the tunnel addresses of the peers.
The process uses this network through Go calls such as `DialContext`.
The call needs no network interface, no route, and no privilege.

(data-plane-call)=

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
    proxy["proxy<br/>picks a held peer of the site"]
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

A call from a cluster workload to a site travels through these steps.

1. The caller connects to the site's Service.
   The cluster's data plane sends the connection to `podIP:20001` on a gateway pod that holds a peer of the site.
   This listener is an ordinary kernel TCP socket.
2. The proxy accepts the connection.
   It picks a peer of the site that this pod holds and whose last probe passed, here peer A.
3. The proxy calls `DialContext` for `10.33.0.5:8080`, the tunnel address of peer A and the site's target port.
   gVisor builds a TCP SYN as an IP packet from `10.33.0.1` to `10.33.0.5`.
4. gVisor hands the packet to wireguard-go through a function call.
   The packet never passes through the kernel.
5. wireguard-go finds the peer whose allowed IP matches `10.33.0.5/32`.
   It encrypts the packet with the session key of peer A.
   It sends the result from the UDP socket to the endpoint of peer A, the NAT address it learned from the packets of peer A.
6. The reply of peer A arrives on the UDP socket.
   wireguard-go decrypts it and checks that its inner source address belongs to peer A.
   It hands the packet to gVisor, which delivers it to the proxy's connection.

The proxy then copies bytes in both directions until either side closes.
Each call consists of two TCP connections joined by the proxy.
The first runs in the kernel between the caller and the pod.
The second runs in gVisor between the pod and the peer.

This construction has two visible effects.
The remote sees every call arrive from the gateway's tunnel address.
It cannot tell callers apart by their address.
The cluster decides which workloads may call a site, before a call reaches the proxy.
Timeouts and TCP keepalives also apply to each of the two connections.

(data-plane-isolation)=

## Why remote peers reach nothing

A gateway must not let one remote reach another remote, the cluster, or the gateway itself.
In this design, the isolation follows from what the process lacks.
Consider what happens when a peer sends something unexpected.

- **Peer A sends a packet to the address of peer B, `10.33.0.6`.**
  wireguard-go accepts the packet, because its source address belongs to peer A.
  It passes the packet to gVisor.
  gVisor only accepts packets addressed to `10.33.0.1`.
  It does not forward packets and drops this one.
- **Peer A opens a connection to the gateway address `10.33.0.1`.**
  Nothing listens in gVisor.
  The gateway refuses the connection.
- **Peer A tries to reach the cluster.**
  gVisor is a separate network stack with no route to the pod's real network.
  The only link between the two is the proxy.
  The proxy only dials into the tunnel.
- **Peer A sends a packet with the address of peer B as its source.**
  wireguard-go drops it, because the source does not match the allowed IP of peer A.

With a kernel interface and IP forwarding switched on, the first case depends on a firewall rule.
A missing or wrong rule lets peer A reach peer B.
In user space, nothing exists that could route the packet.
Unit tests prove all four cases with two devices in one test process.

The cluster side works differently.
A NetworkPolicy on the gateway pods limits which workloads may connect to the ports of a site.
That limit takes effect only where the cluster's CNI enforces NetworkPolicies.

(data-plane-reconfiguration)=

## Live reconfiguration

wireguard-go takes its configuration through `IpcSet`.
`IpcSet` reads the text format of the WireGuard [cross-platform interface](https://www.wireguard.com/xplatform/), the same format that `wg set` uses.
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
A gateway pod applies a change as soon as it sees it through the Kubernetes API.
It needs no restart and rewrites no file.
Tools that rewrite a configuration file and restart the interface drop every session on every change.

The same mechanism enforces one rule of the redundancy model.
A gateway pod never starts a handshake towards a peer it does not hold.
When a pod lets go of a peer, it removes the peer and adds it back unchanged.
That clears the session of the peer and its learned endpoint.
Without an endpoint, the device has no address to send a handshake to.

For observation, `IpcGet` returns the endpoint, the last handshake time, and the byte counters of each peer.
These values feed the metrics and the decision whether the pod holds a peer.
The process also wraps the bind.
The wrapper sees the source of every incoming datagram, including datagrams the device cannot decrypt.
A restarted pod uses it to recognize remotes that still send with the session of its predecessor.

(data-plane-trade-offs)=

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
The restarted pod takes its tunnels back within one remote keepalive interval.
A process per site would contain such failures better.
It would also need its own key and its own port for every site.

**Memory.**
gVisor keeps send and receive buffers for each TCP connection.
The connection limit of the proxy caps the memory as well.

**TCP only.**
The proxy forwards TCP connections.
Forwarding UDP would need a datagram relay of its own.
Kernel forwarding with DNAT carries any protocol.

**Testability.**
The whole data path runs inside a Go test.
Two devices connect through an in-memory bind.
Tests of isolation, proxying, and reconfiguration need no root, no kernel module, and no cluster.
This was a main reason for the choice.

(data-plane-alternatives)=

## Alternatives

The design considered two other constructions.

**Kernel WireGuard in the pod with nftables.**
This construction runs a kernel device in the pod's network namespace.
DNAT rules map the ports, and a default-deny policy blocks all other forwarding.
This construction is faster and forwards any protocol.
It needs `NET_ADMIN` and the WireGuard kernel module on every gateway node.
Its isolation depends on the rules, which only an end-to-end test can prove.

**Kernel WireGuard in the node's network namespace.**
The pod runs with `hostNetwork`.
The WireGuard device and its rules then sit in the node's own network, next to the rules of the CNI.
A crash leaves the device and the rules behind on the node.
This construction puts the tunnel into the network it must stay out of.

```{seealso}
- [WireGuard protocol](https://www.wireguard.com/protocol/)
- [wireguard-go](https://github.com/WireGuard/wireguard-go)
- [gVisor](https://gvisor.dev/)
```
