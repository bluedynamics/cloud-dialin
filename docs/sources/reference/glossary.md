# Glossary

This page defines the terms and acronyms of the documentation for cloud-dialin.

```{glossary}
API
  Application programming interface.
  In cloud-dialin, the API is the set of Kubernetes resources the operator serves.

CIDR
  Classless Inter-Domain Routing.
  A notation for an IP address range, such as `10.33.0.0/24`.

CNI
  Container Network Interface.
  A cluster plugin that connects pods to the network and enforces NetworkPolicies.

CPU
  Central processing unit.

CVE
  Common Vulnerabilities and Exposures.
  A public catalog of security flaws.
  Each flaw has an identifier such as `CVE-2021-25740`.

DNAT
  Destination network address translation.
  A kernel rule that rewrites the destination of a packet.

DNS
  Domain Name System.
  Kubernetes names its objects by DNS label rules.

gateway server
  A `DialinGateway` that describes the servers remote sites dial in to.

handshake initiation gate
  A check on a gateway pod that decides whether the WireGuard device may send a handshake initiation to a peer.
  The gate blocks the initiation unless the peer sent data recently or the restart takeover expects it.
  Without the gate, a pod that still holds a peer could pull the peer back from the pod that took it over.

hold
  The state of a gateway pod that serves a peer.
  A pod holds a peer while it carries the peer's calls.

ICMP
  Internet Control Message Protocol.
  The protocol of pings and of error reports about IP packets.

IP
  Internet Protocol.

member
  One gateway pod of a gateway server.

MTU
  Maximum transmission unit.
  The largest packet that a network interface or route carries without fragmenting it.

NAT
  Network address translation.
  A router rewrites addresses so that many hosts share one public address.

netstack
  The TCP/IP stack of gVisor.
  The gateway process runs it in user space.

peer
  The other end of a WireGuard tunnel.
  A site lists one peer for each remote machine that dials in.

RBAC
  Role-based access control.
  The Kubernetes system that grants permissions through roles.

site
  A `DialinSite` that describes one remote location with its peers and ports.

SYN
  Synchronize.
  The first packet of a TCP connection.

takeover
  The change of the gateway pod that holds a peer.

TCP
  Transmission Control Protocol.

TUN
  A virtual network device that passes IP packets to a program.

tunnel address
  The IP address of a peer inside the tunnel network.

UDP
  User Datagram Protocol.

UID
  Unique identifier.
  Kubernetes gives every object a UID, which a new object of the same name does not share.
```
