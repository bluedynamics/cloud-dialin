#!/bin/sh
# Throwaway spike, round 2. Gateway = userspace wireguard-go in a "pod" network
# namespace behind a "node" that DNATs VIP:51820 to the pod and masquerades pod
# egress to its node IP (like kube-proxy/CNI). Question: can the standby,
# after the VIP moved to its node, reach the stock client within 30s?
#
#   client --lan-- nat --wan-- sw(bridge) --wan-- nodea --pod-- poda (gwspike)
#                                        \--wan-- nodeb --pod-- podb (gwspike)
set -eu

VIP=203.0.113.100
KEYDIR=$(mktemp -d)
wg genkey > "$KEYDIR/gw"
wg genkey > "$KEYDIR/cl"
GW_PUB=$(wg pubkey < "$KEYDIR/gw")
CL_PUB=$(wg pubkey < "$KEYDIR/cl")
GW="/spike/gwspike -key $KEYDIR/gw -peer $CL_PUB"

log() { echo "[$(date +%H:%M:%S)] $*"; }
now() { python3 -c 'import time; print(time.time())'; }

teardown() {
  pkill -f gwspike 2>/dev/null || true
  pkill -f 'http.server' 2>/dev/null || true
  for n in client nat sw nodea nodeb poda podb; do ip netns del "$n" 2>/dev/null || true; done
}

setup() {
  teardown
  for n in client nat sw nodea nodeb poda podb; do ip netns add "$n"; ip -n "$n" link set lo up; done
  ip -n sw link add br0 type bridge
  ip -n sw link set br0 up
  for n in nat nodea nodeb; do
    ip link add "w-$n" type veth peer name "s-$n"
    ip link set "w-$n" netns "$n"
    ip link set "s-$n" netns sw
    ip -n "$n" link set "w-$n" name wan
    ip -n "$n" link set wan up
    ip -n sw link set "s-$n" master br0
    ip -n sw link set "s-$n" up
  done
  ip -n nat addr add 203.0.113.1/24 dev wan
  ip -n nodea addr add 203.0.113.11/24 dev wan
  ip -n nodeb addr add 203.0.113.12/24 dev wan

  # pods behind nodes; nodes DNAT the VIP to their local pod, masquerade egress
  for x in a b; do
    sub=$([ $x = a ] && echo 1 || echo 2)
    ip link add "n-pod$x" type veth peer name "p-pod$x"
    ip link set "n-pod$x" netns "node$x"
    ip link set "p-pod$x" netns "pod$x"
    ip -n "node$x" link set "n-pod$x" name pod
    ip -n "node$x" link set pod up
    ip -n "pod$x" link set "p-pod$x" name eth0
    ip -n "pod$x" link set eth0 up
    ip -n "node$x" addr add "10.244.$sub.1/24" dev pod
    ip -n "pod$x" addr add "10.244.$sub.2/24" dev eth0
    ip -n "pod$x" route add default via "10.244.$sub.1"
    ip netns exec "node$x" sysctl -qw net.ipv4.ip_forward=1
    ip netns exec "node$x" iptables -t nat -A PREROUTING -d $VIP -p udp --dport 51820 \
      -j DNAT --to-destination "10.244.$sub.2:51820"
    ip netns exec "node$x" iptables -t nat -A POSTROUTING -s "10.244.$sub.0/24" -o wan -j MASQUERADE
  done

  ip link add c-lan type veth peer name n-lan
  ip link set c-lan netns client
  ip link set n-lan netns nat
  ip -n client link set c-lan name lan
  ip -n client link set lan up
  ip -n nat link set n-lan name lan
  ip -n nat link set lan up
  ip -n client addr add 192.168.1.2/24 dev lan
  ip -n nat addr add 192.168.1.1/24 dev lan
  ip -n client route add default via 192.168.1.1
  ip netns exec nat sysctl -qw net.ipv4.ip_forward=1
  ip netns exec nat iptables -t nat -A POSTROUTING -o wan -j MASQUERADE
  ip netns exec nat iptables -A FORWARD -i lan -o wan -j ACCEPT
  ip netns exec nat iptables -A FORWARD -i wan -o lan -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
  ip netns exec nat iptables -P FORWARD DROP

  ip -n nodea addr add $VIP/32 dev wan

  # stock client (kernel WireGuard), keepalive 25s
  ip -n client link add wg0 type wireguard
  ip netns exec client wg set wg0 private-key "$KEYDIR/cl" \
    peer "$GW_PUB" endpoint $VIP:51820 allowed-ips 10.99.0.1/32 persistent-keepalive 25
  ip -n client addr add 10.99.0.2/24 dev wg0
  ip -n client link set wg0 up
  ip netns exec client python3 -m http.server 8080 --bind 10.99.0.2 >/dev/null 2>&1 &
  sleep 0.5
}

# $1 name, $2 standby mode, $3 cap seconds
scenario() {
  name=$1 mode=$2 cap=$3
  log "=== $name: $mode ==="
  setup
  rm -f /tmp/ep
  ip netns exec poda $GW -mode active -epfile /tmp/ep -cap 30 > /tmp/gwa.log 2>&1 &
  for _ in $(seq 60); do [ -s /tmp/ep ] && break; sleep 0.5; done
  if [ ! -s /tmp/ep ]; then log "initial tunnel via poda never came up"; cat /tmp/gwa.log; return; fi
  ep=$(cat /tmp/ep)
  log "tunnel up via poda; client's NAT address as poda sees it: $ep"
  sleep 10

  t0=$(now)
  pkill -f 'gwspike -key .* -mode active' || true
  ip -n nodea link set wan down
  ip -n nodea addr del $VIP/32 dev wan
  ip -n nodeb addr add $VIP/32 dev wan
  ip -n nat neigh flush dev wan
  ip netns exec podb $GW -mode "$mode" -endpoint "$ep" -t0 "$t0" -cap "$cap" 2>&1 \
    | sed "s/^/[$name] /" || true
  n=$(date +%s)
  log "client: last handshake $(ip netns exec client wg show wg0 latest-handshakes | awk -v n="$n" '{print n-$2}')s ago"
  log "nodeb conntrack for udp/51820:"
  ip netns exec nodeb conntrack -L -p udp 2>/dev/null | grep 51820 || true
}

scenario R2-wait standby-wait 60
scenario R2-early standby-early 90
teardown
log "done"
