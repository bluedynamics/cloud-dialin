#!/bin/sh
# Plays a customer site behind NAT. Needs --privileged and the host's
# wireguard kernel module.
#
# Environment: REMOTE_PRIVATE_KEY, GATEWAY_PUBLIC_KEY, GATEWAY_ENDPOINT,
# TUNNEL_ADDRESS (CIDR), GATEWAY_TUNNEL_ADDRESS, KEEPALIVE, and optionally:
# - LISTEN_PORT: fixes wg's source port, so the NAT'd endpoint the gateway
#   sees is <container IP>:<LISTEN_PORT>;
# - SITE_BODY (default "remote site"): the text both HTTP servers answer;
# - ALLOWED_IPS (default GATEWAY_TUNNEL_ADDRESS/32): comma-separated allowed
#   IPs of the gateway peer. Each gets a route through wg0, so the site
#   really sends packets for them into the tunnel;
# - PATH_MTU: the router drops every datagram longer than this that it
#   forwards to or from eth0, as an internet path that loses fragments does.
#   A smaller MTU on eth0 would not do: WireGuard does not set "don't
#   fragment", and kind reassembles the fragments.
#
# HTTP servers on the tunnel address: ports 8080 and 8081.
set -eu

# The container is set up once and is to be recreated, not restarted: a second
# run fails at "ip netns add site".

for v in REMOTE_PRIVATE_KEY GATEWAY_PUBLIC_KEY GATEWAY_ENDPOINT TUNNEL_ADDRESS GATEWAY_TUNNEL_ADDRESS KEEPALIVE; do
  eval "val=\${$v:-}"
  [ -n "$val" ] || { echo "remote: $v is required" >&2; exit 1; }
done

if ! ip link add wgprobe type wireguard 2>/dev/null; then
  echo "remote: cannot create a wireguard interface; run with --privileged and load the wireguard kernel module on the host" >&2
  exit 1
fi
ip link del wgprobe

ip netns add site
ip -n site link set lo up

# veth: the container side is the "router", site is the customer LAN.
ip link add veth-host type veth peer name veth-site
ip link set veth-site netns site
ip addr add 192.168.77.1/24 dev veth-host
ip link set veth-host up
ip -n site addr add 192.168.77.2/24 dev veth-site
ip -n site link set veth-site up
ip -n site route add default via 192.168.77.1

sysctl -qw net.ipv4.ip_forward=1
# No --random: the source port stays as wg picked it when it is free.
iptables -t nat -A POSTROUTING -s 192.168.77.0/24 -o eth0 -j MASQUERADE
if [ -n "${PATH_MTU:-}" ]; then
  iptables -A FORWARD -o eth0 -m length --length "$((PATH_MTU + 1)):65535" -j DROP
  iptables -A FORWARD -i eth0 -m length --length "$((PATH_MTU + 1)):65535" -j DROP
fi

# Creating wg0 inside "site" puts its UDP socket there too.
ip -n site link add wg0 type wireguard
keyfile=$(mktemp)
echo "$REMOTE_PRIVATE_KEY" > "$keyfile"
allowed_ips="${ALLOWED_IPS:-$GATEWAY_TUNNEL_ADDRESS/32}"
ip netns exec site wg set wg0 private-key "$keyfile" \
  ${LISTEN_PORT:+listen-port "$LISTEN_PORT"} \
  peer "$GATEWAY_PUBLIC_KEY" endpoint "$GATEWAY_ENDPOINT" \
  allowed-ips "$allowed_ips" persistent-keepalive "$KEEPALIVE"
rm -f "$keyfile"
ip -n site addr add "$TUNNEL_ADDRESS" dev wg0
ip -n site link set wg0 up
# A packet reaches wg0, and so the gateway peer, only along a route; the
# allowed IPs alone route nothing. "replace", as the tunnel's own prefix
# already has the address's connected route.
for prefix in $(echo "$allowed_ips" | tr ',' ' '); do
  ip -n site route replace "$prefix" dev wg0
done

echo "${SITE_BODY:-remote site}" > /www/index.html
# A 2 MiB file of a known pattern; TestLargeDownload makes the same in the
# caller pod. Its download fills the remote's datagrams to the gateway's MSS.
yes "cloud-dialin large file" | head -c 2097152 > /www/large.bin
addr="${TUNNEL_ADDRESS%/*}"
for port in 8080 8081; do
  ip netns exec site httpd -h /www -p "$addr:$port"
done

# httpd daemonizes, so a failed bind would not show up above.
for port in 8080 8081; do
  i=0
  until ip netns exec site nc -z -w 1 "$addr" "$port" 2>/dev/null; do
    i=$((i + 1))
    if [ "$i" -ge 10 ]; then
      echo "remote: nothing accepts TCP connections on $addr:$port in netns site" >&2
      exit 1
    fi
    sleep 0.5
  done
done

touch /tmp/ready
echo "remote: up, tunnel address $TUNNEL_ADDRESS, gateway endpoint $GATEWAY_ENDPOINT"
# Long-running wait that still reacts to SIGTERM.
trap 'exit 0' TERM INT
tail -f /dev/null &
wait $!
