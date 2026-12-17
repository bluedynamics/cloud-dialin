#!/usr/bin/env bash
# Pre-gate: does a fresh gateway pod on the same node receive the remote's
# datagrams after the previous pod died, and does traffic flow again?
# Runs the throwaway spike gateway (pod A active, pod B standby-wait) behind a
# NodePort UDP Service with externalTrafficPolicy Local.
# Usage: run.sh <kind cluster name>
# Exits with pod B's exit code; 3 on a harness error or timeout.
set -euo pipefail

cluster="${1:?usage: $0 <kind cluster name>}"
context="kind-${cluster}"
ns=dialin-pregate
remote=dialin-pregate-remote
node="${cluster}-worker"
gw_img="${PREGATE_IMG:-cloud-dialin-pregate:dev}"
remote_img="${REMOTE_IMG:-cloud-dialin-remote:dev}"
k() { kubectl --context "$context" -n "$ns" "$@"; }

die() { echo "pregate: $*" >&2; exit 3; }

cleanup() {
  docker rm -f "$remote" >/dev/null 2>&1 || true
  kubectl --context "$context" delete namespace "$ns" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}
trap cleanup EXIT

# Start from a clean slate; a leftover container or namespace is from a failed run.
docker rm -f "$remote" >/dev/null 2>&1 || true
kubectl --context "$context" delete namespace "$ns" --ignore-not-found --wait=true >/dev/null

node_ip=$(kubectl --context "$context" get node "$node" -o jsonpath='{.status.addresses[?(@.type=="InternalIP")].address}')
[ -n "$node_ip" ] || die "no InternalIP for node $node"

gw_priv=$(docker run --rm --entrypoint wg "$remote_img" genkey)
gw_pub=$(echo "$gw_priv" | docker run --rm -i --entrypoint wg "$remote_img" pubkey)
rm_priv=$(docker run --rm --entrypoint wg "$remote_img" genkey)
rm_pub=$(echo "$rm_priv" | docker run --rm -i --entrypoint wg "$remote_img" pubkey)

kubectl --context "$context" create namespace "$ns" >/dev/null
k create secret generic gw-key --from-literal=privateKey="$gw_priv" >/dev/null

k apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata:
  name: pregate
spec:
  type: NodePort
  externalTrafficPolicy: Local
  publishNotReadyAddresses: true
  selector:
    app: pregate
  ports:
    - name: wg
      protocol: UDP
      port: 51820
      targetPort: 51820
      nodePort: 31820
YAML

docker run -d --name "$remote" --privileged --network kind \
  -e REMOTE_PRIVATE_KEY="$rm_priv" -e GATEWAY_PUBLIC_KEY="$gw_pub" \
  -e GATEWAY_ENDPOINT="${node_ip}:31820" -e TUNNEL_ADDRESS=10.33.0.5/24 \
  -e GATEWAY_TUNNEL_ADDRESS=10.33.0.1 -e KEEPALIVE=15 -e LISTEN_PORT=51821 \
  "$remote_img" >/dev/null
remote_ip=$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' "$remote")
[ -n "$remote_ip" ] || die "no IP for $remote on network kind"

for _ in $(seq 1 30); do
  docker exec "$remote" test -f /tmp/ready 2>/dev/null && break
  sleep 1
done
docker exec "$remote" test -f /tmp/ready || { docker logs "$remote" >&2; die "remote did not become ready"; }

pod_yaml() { # <name> <extra args>
  cat <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $1
  labels:
    app: pregate
spec:
  nodeName: $node
  restartPolicy: Never
  containers:
    - name: gw
      image: $gw_img
      imagePullPolicy: IfNotPresent
      args: [$2]
      volumeMounts:
        - name: key
          mountPath: /key
  volumes:
    - name: key
      secret:
        secretName: gw-key
YAML
}
common="-key, /key/privateKey, -peer, $rm_pub, -allowed, 10.33.0.5/32, -addr, 10.33.0.1, -port, \"51820\", -target, \"10.33.0.5:8080\""

pod_yaml pod-a "-mode, active, $common, -cap, \"120\"" | k apply -f - >/dev/null
echo "pregate: pod A started, remote $remote_ip, node $node ($node_ip)"

ok=""
for _ in $(seq 1 130); do
  if k logs pod-a 2>/dev/null | grep -q 'OK: traffic flows'; then ok=1; break; fi
  sleep 1
done
if [ -z "$ok" ]; then
  k logs pod-a >&2 || true
  die "pod A never logged OK: traffic flows"
fi
echo "pregate: pod A log:"
k logs pod-a

hs_age() {
  local ts
  ts=$(docker exec "$remote" ip netns exec site wg show wg0 latest-handshakes | awk '{print $2}')
  [ -n "$ts" ] && [ "$ts" != 0 ] && echo $(($(date +%s) - ts))
}
young=""
for _ in $(seq 1 60); do
  age=$(hs_age || true)
  if [ -n "$age" ] && [ "$age" -lt 10 ]; then young=1; break; fi
  sleep 1
done
[ -n "$young" ] || die "no handshake younger than 10 s within 60 s"

old_ip=$(k get pod pod-a -o jsonpath='{.status.podIP}')
t0=$(date +%s.%N)
# The spike handles no SIGTERM and as PID 1 would otherwise linger for the
# whole 30 s grace period.
k delete pod pod-a --grace-period=1 --wait=true >/dev/null
echo "pregate: pod A deleted"

pod_yaml pod-b "-mode, standby-wait, $common, -endpoint, \"${remote_ip}:51821\", -t0, \"$t0\", -cap, \"90\"" | k apply -f - >/dev/null

phase=""
for _ in $(seq 1 150); do
  phase=$(k get pod pod-b -o jsonpath='{.status.phase}' 2>/dev/null || true)
  [ "$phase" = Succeeded ] || [ "$phase" = Failed ] && break
  sleep 1
done
[ "$phase" = Succeeded ] || [ "$phase" = Failed ] || { k logs pod-b >&2 || true; die "pod B did not finish within 150 s"; }

code=$(k get pod pod-b -o jsonpath='{.status.containerStatuses[0].state.terminated.exitCode}')
# Without a terminated state there is no exit code: a harness error.
code=${code:-3}
new_ip=$(k get pod pod-b -o jsonpath='{.status.podIP}')
start=$(k get pod pod-b -o jsonpath='{.status.startTime}')
echo "pregate: pod B log:"
k logs pod-b
# startTime has whole-second resolution.
start_s=$(date -d "$start" +%s)
LC_ALL=C awk -v s="$start_s" -v t="$t0" 'BEGIN { printf "pregate: pod B start minus t0: %.1fs (startTime has 1 s resolution)\n", s - t }'
echo "pregate: pod A IP $old_ip, pod B IP $new_ip, remote $remote_ip, t0 $t0, pod B exit code $code"

if [ "$code" != 0 ]; then
  echo "pregate: diagnostics"
  echo "--- remote wg show"
  docker exec "$remote" ip netns exec site wg show wg0 || true
  if [ "$(kubectl --context "$context" -n kube-system get ds cilium -o name 2>/dev/null)" ]; then
    agent=$(kubectl --context "$context" -n kube-system get pod -l k8s-app=cilium \
      --field-selector "spec.nodeName=$node" -o name | head -n1)
    echo "--- cilium-dbg bpf ct list global ($agent)"
    kubectl --context "$context" -n kube-system exec "$agent" -c cilium-agent -- cilium-dbg bpf ct list global || true
  else
    echo "--- conntrack -L -p udp on $node"
    docker exec "$node" conntrack -L -p udp || true
  fi
fi
exit "$code"
