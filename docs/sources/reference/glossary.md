# Glossary

This page defines the terms and acronyms of the documentation for cloud-dialin.

```{glossary}
address state
  The ConfigMap in which a gateway pod records the peers it holds, with their endpoints and last handshakes.
  A pod that starts on the same gateway server reads it for the restart takeover.
  Behind a NodePort Service, a replacement machine with the same address reads it too.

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

gateway
  A `DialinGateway` that describes the gateway pods that remote sites dial in to, with their shared key and tunnel network.

gateway server
  A node that runs a gateway pod of a gateway.
  With a NodePort Service, remote sites dial in to its own fixed public address.

handshake initiation gate
  A check on a gateway pod that decides whether the WireGuard device may send a handshake initiation to a peer.
  The gate blocks the initiation unless the peer sent data recently or the restart takeover expects it.
  Without the gate, a pod that still holds a peer could pull the remote back from the gateway server it moved to.

hold
  The state of a gateway pod toward a peer that has sent it an authenticated packet within the gateway's `peerIdleTimeout`.
  Only a pod that holds a peer probes the peer and carries its calls.

HTML
  HyperText Markup Language.
  The format of web pages, such as the pages of this documentation.

HTTPS
  Hypertext Transfer Protocol Secure.
  The encrypted form of the protocol of the web.

ICMP
  Internet Control Message Protocol.
  The protocol of pings and of error reports about IP packets.

IP
  Internet Protocol.

JSON
  JavaScript Object Notation.
  A text format for structured data.

member
  The gateway pod on one gateway server, seen as a part of its gateway.
  Its member Lease tells the controller and the other pods whether it is alive.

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
  A site lists one peer for each WireGuard interface that dials in.

RBAC
  Role-based access control.
  The Kubernetes system that grants permissions through roles.

restart takeover
  The way a gateway pod that starts on a gateway server takes back the tunnels of the pod before it.
  It waits until a datagram arrives from a peer's recorded endpoint.
  Then it starts a handshake toward that endpoint.
  It is the only case in which a gateway pod starts a session with a remote.

roaming
  The WireGuard behavior by which each end of a tunnel sends to the address of the last valid packet it decrypted.

site
  A `DialinSite` that describes one remote location with its peers and ports.

SYN
  Synchronize.
  The first packet of a TCP connection.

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
