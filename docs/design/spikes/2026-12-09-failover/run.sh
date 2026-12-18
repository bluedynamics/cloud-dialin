#!/bin/sh
# Throwaway spike. Question: can a stock WireGuard client behind NAT recover
# within 30s when the gateway's shared address moves to a standby gateway that
# holds the same private key?
#
# Topology (all network namespaces inside one privileged container):
#
#   client (10.99.0.2 on wg0, 192.168.1.2 on lan)
#     |  lan
#   nat    (MASQUERADE, only ESTABLISHED/RELATED back in; 203.0.113.1 on wan)
#     |  wan
#   sw     (bridge = the shared L2 segment)
#    /  \
#  gwa  gwb  (203.0.113.11 / .12; the VIP 203.0.113.100 sits on the active one)
set -eu

VIP=203.0.113.100
PORT=51820
KEYDIR=$(mktemp -d)
wg genkey > "$KEYDIR/gw"
wg genkey > "$KEYDIR/cl"
GW_PUB=$(wg pubkey < "$KEYDIR/gw")
CL_PUB=$(wg pubkey < "$KEYDIR/cl")

log() { echo "[$(date +%H:%M:%S)] $*"; }
now() { python3 -c 'import time; print(time.time())'; }

teardown() {
  pkill -f 'http.server' 2>/dev/null || true
  for n in client nat sw gwa gwb; do ip netns del "$n" 2>/dev/null || true; done
}

setup() {
  teardown
  for n in client nat sw gwa gwb; do ip netns add "$n"; ip -n "$n" link set lo up; done

  ip -n sw link add br0 type bridge
  ip -n sw link set br0 up
  for n in nat gwa gwb; do
    ip link add "w-$n" type veth peer name "s-$n"
    ip link set "w-$n" netns "$n"
    ip link set "s-$n" netns sw
    ip -n "$n" link set "w-$n" name wan
    ip -n "$n" link set wan up
    ip -n sw link set "s-$n" master br0
    ip -n sw link set "s-$n" up
  done
  ip -n nat addr add 203.0.113.1/24 dev wan
  ip -n gwa addr add 203.0.113.11/24 dev wan
  ip -n gwb addr add 203.0.113.12/24 dev wan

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

  # Both gateways: same private key, same peer, no endpoint for the client.
  for n in gwa gwb; do
    ip -n "$n" link add wg0 type wireguard
    ip netns exec "$n" wg set wg0 private-key "$KEYDIR/gw" listen-port $PORT \
      peer "$CL_PUB" allowed-ips 10.99.0.2/32
    ip -n "$n" addr add 10.99.0.1/24 dev wg0
    ip -n "$n" link set wg0 up
  done
  ip -n gwa addr add $VIP/32 dev wan

  # Stock client: endpoint is the VIP, keepalive 25s, nothing else.
  ip -n client link add wg0 type wireguard
  ip netns exec client wg set wg0 private-key "$KEYDIR/cl" \
    peer "$GW_PUB" endpoint $VIP:$PORT allowed-ips 10.99.0.1/32 persistent-keepalive 25
  ip -n client addr add 10.99.0.2/24 dev wg0
  ip -n client link set wg0 up
  ip netns exec client python3 -m http.server 8080 --bind 10.99.0.2 >/dev/null 2>&1 &
  sleep 0.5
}

# $1 name, $2 mode (passive | proactive-nodeip | proactive-vip), $3 cap seconds
scenario() {
  name=$1 mode=$2 cap=$3
  log "=== $name: $mode ==="
  setup
  if ! ip netns exec gwa python3 /spike/probe.py 10.99.0.2 8080 30 >/dev/null; then
    log "initial tunnel via gwa never came up"
    return
  fi
  ep=$(ip netns exec gwa wg show wg0 endpoints | awk '{print $2}')
  log "tunnel up via gwa; client's NAT address as gwa sees it: $ep"
  sleep 10

  # gwa's node dies; the address moves to gwb.
  t0=$(now)
  ip -n gwa link set wan down
  ip -n gwa addr del $VIP/32 dev wan
  ip -n gwb addr add $VIP/32 dev wan
  ip netns exec gwb arping -q -U -c 1 -I wan $VIP || true
  ip -n nat neigh flush dev wan   # take ARP timing out of the measurement

  case $mode in
    passive) ;;
    proactive-nodeip)
      ip netns exec gwb wg set wg0 peer "$CL_PUB" endpoint "$ep" ;;
    proactive-vip)
      ip netns exec gwb wg set wg0 peer "$CL_PUB" endpoint "$ep"
      ip -n gwb route replace 203.0.113.0/24 dev wan src $VIP ;;
  esac

  ip netns exec gwb python3 /spike/probe.py 10.99.0.2 8080 "$cap" "$t0" \
    | sed "s/^/[$name] /" || true
  log "client endpoint now: $(ip netns exec client wg show wg0 endpoints | awk '{print $2}')"
}

scenario S2 proactive-vip 60
scenario S1 proactive-nodeip 90
scenario S0 passive 240
teardown
log "done"
