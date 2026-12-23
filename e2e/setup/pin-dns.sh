#!/usr/bin/env bash
# Pin the cluster DNS of a kind cluster to its control-plane node.
# kind does not place CoreDNS: with Cilium, installed after the nodes exist,
# it can start on any worker. The e2e tests pause worker nodes, and a paused
# DNS pod would break the caller's name lookups instead of the gateway, so
# the tests refuse to pause a node with a DNS pod (C84). kubeadm's CoreDNS
# tolerates the control-plane taint.
# The script returns once the Deployment's rollout is complete and no DNS pod
# is left on another node. It can run again on a cluster where the DNS is
# already pinned.
# Usage: pin-dns.sh <kind cluster name>
set -euo pipefail

cluster="${1:?usage: $0 <kind cluster name>}"
context="kind-${cluster}"
selector='node-role.kubernetes.io/control-plane'

kubectl --context "${context}" -n kube-system patch deployment coredns --type merge \
  -p "{\"spec\":{\"template\":{\"spec\":{\"nodeSelector\":{\"${selector}\":\"\"}}}}}"

kubectl --context "${context}" -n kube-system rollout status deployment/coredns --timeout=180s

# The rollout is complete while the old pods still terminate, and the tests'
# check lists a terminating pod too; it ends within its 30 s grace period.
control_plane="$(kubectl --context "${context}" get nodes -l "${selector}=" \
  -o jsonpath='{.items[*].metadata.name}')"
nodes=""
for _ in $(seq 1 60); do
  nodes="$(kubectl --context "${context}" -n kube-system get pods -l k8s-app=kube-dns \
    -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u)"
  if [ "${nodes}" = "${control_plane}" ]; then
    echo "pin-dns.sh: the cluster DNS runs on ${control_plane} only"
    exit 0
  fi
  sleep 2
done
echo "pin-dns.sh: DNS pods still run on other nodes than ${control_plane} after 120 s: ${nodes//$'\n'/ }" >&2
exit 1
