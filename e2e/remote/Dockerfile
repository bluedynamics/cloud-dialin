# A customer site behind NAT: a veth into netns "site" masqueraded behind eth0,
# with a WireGuard peer and a small HTTP server inside "site".
FROM alpine:3.25
RUN apk add --no-cache wireguard-tools iproute2 iptables conntrack-tools busybox-extras
COPY entrypoint.sh /entrypoint.sh
COPY reconnect.sh /reconnect.sh
RUN mkdir -p /www && echo "remote site" > /www/index.html
ENTRYPOINT ["/entrypoint.sh"]
