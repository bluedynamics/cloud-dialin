#!/bin/sh
# Restarts the interface wg0 of a remote in its single-interface mode with
# another gateway endpoint, as wg-quick down and up with a changed Endpoint
# do: it deletes wg0 in netns site and creates it again from the container's
# environment, with the same key, no fixed listen port and the endpoint of
# its argument. It sets the address and the routes as entrypoint.sh's
# single-interface branch does; keep the two alike.
#
# The HTTP servers keep running: their sockets stay bound to the tunnel
# address and serve it again once wg0 has it back.
#
# Usage: /reconnect.sh <gateway endpoint as ip:port>
set -eu

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
  echo "reconnect: usage: /reconnect.sh <gateway endpoint as ip:port>" >&2
  exit 2
fi
endpoint=$1

for v in REMOTE_PRIVATE_KEY GATEWAY_PUBLIC_KEY TUNNEL_ADDRESS GATEWAY_TUNNEL_ADDRESS KEEPALIVE; do
  eval "val=\${$v:-}"
  [ -n "$val" ] || { echo "reconnect: $v is required" >&2; exit 1; }
done

ip -n site link del wg0
# Creating wg0 inside "site" puts its UDP socket there too.
ip -n site link add wg0 type wireguard
keyfile=$(mktemp)
echo "$REMOTE_PRIVATE_KEY" > "$keyfile"
allowed_ips="${ALLOWED_IPS:-$GATEWAY_TUNNEL_ADDRESS/32}"
ip netns exec site wg set wg0 private-key "$keyfile" \
  peer "$GATEWAY_PUBLIC_KEY" endpoint "$endpoint" \
  allowed-ips "$allowed_ips" persistent-keepalive "$KEEPALIVE"
rm -f "$keyfile"
ip -n site addr add "$TUNNEL_ADDRESS" dev wg0
ip -n site link set wg0 up
for prefix in $(echo "$allowed_ips" | tr ',' ' '); do
  ip -n site route replace "$prefix" dev wg0
done

echo "reconnect: wg0 up again, tunnel address $TUNNEL_ADDRESS, gateway endpoint $endpoint"
