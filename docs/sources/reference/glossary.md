# Glossary

This page defines the terms and acronyms of the documentation for cloud-dialin.

```{glossary}
API
  Application programming interface.
  In cloud-dialin, the API is the set of Kubernetes resources the operator serves.

CNI
  Container Network Interface.
  A cluster plugin that connects pods to the network and enforces NetworkPolicies.

CPU
  Central processing unit.

DNAT
  Destination network address translation.
  A kernel rule that rewrites the destination of a packet.

gateway server
  A `DialinGateway` that describes the servers remote sites dial in to.

hold
  The state of a gateway pod that serves a peer.
  A pod holds a peer while it carries the peer's calls.

IP
  Internet Protocol.

member
  One gateway pod of a gateway server.

NAT
  Network address translation.
  A router rewrites addresses so that many hosts share one public address.

netstack
  The TCP/IP stack of gVisor.
  The gateway process runs it in user space.

peer
  The other end of a WireGuard tunnel.
  A site lists one peer for each remote machine that dials in.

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
```
