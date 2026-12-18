#!/usr/bin/env bash
# Install Cilium into a kind cluster. The values mirror the production
# target's datapath (checked 2026-12-10): Cilium v1.20.2, kube-proxy
# replacement, native routing with BPF host routing, BPF masquerading, TCX
# attach mode, NodePort SNAT mode, full socket LB and Cilium's WireGuard
# encryption with node encryption. TCX, SNAT and full socket LB are the
# defaults with kube-proxy replacement on a recent kernel, so they are not set
# here. The check at the end verifies them with the other modes. The pod MTU
# is 1400 as on the production target, below the 1500 bytes of the kind
# network. Cilium sets the pods' routes lower still, so the gateway derives
# a tunnel MTU below its maximum here.
# Usage: install-cilium.sh <kind cluster name>
# HELM names the helm binary; make e2e-cluster passes the Makefile's pinned one.
set -euo pipefail

cluster="${1:?usage: $0 <kind cluster name>}"
version="${CILIUM_VERSION:-1.20.2}"
helm="${HELM:-helm}"
context="kind-${cluster}"

# bpf.hostLegacyRouting=false states the intent. Cilium falls back to legacy
# host routing on its own when a prerequisite is missing; the check below
# catches that.
"${helm}" upgrade --install cilium cilium \
  --repo https://helm.cilium.io \
  --version "${version}" \
  --kube-context "${context}" \
  --namespace kube-system \
  --set kubeProxyReplacement=true \
  --set "k8sServiceHost=${cluster}-control-plane" \
  --set k8sServicePort=6443 \
  --set routingMode=native \
  --set autoDirectNodeRoutes=true \
  --set ipv4NativeRoutingCIDR=10.244.0.0/16 \
  --set ipam.mode=kubernetes \
  --set bpf.masquerade=true \
  --set bpf.hostLegacyRouting=false \
  --set encryption.enabled=true \
  --set encryption.type=wireguard \
  --set encryption.nodeEncryption=true \
  --set MTU=1400

kubectl --context "${context}" -n kube-system rollout status ds/cilium --timeout=300s
kubectl --context "${context}" wait --for=condition=Ready nodes --all --timeout=300s

# A silent fallback to legacy host routing or iptables masquerading would make
# every later Cilium run test the wrong datapath, so the harness checks the
# modes the agents report. It checks the agent on every gateway node, where the
# tests run. The control-plane node opts out of node encryption by Cilium's
# default (node-encryption-opt-out-labels), so its agent reports
# "NodeEncryption: OptedOut" and is not checked.
failed=0

# expect <node> <text> <label> <extended regex for the line> <expected value>
expect() {
  local node="$1" text="$2" label="$3" pattern="$4" expected="$5" line
  line="$(grep -m1 -E "^[[:space:]]*${label}:" <<<"${text}" || true)"
  if ! grep -qE "${pattern}" <<<"${line}"; then
    echo "install-cilium.sh: ${node}: expected '${label}: ${expected}', got '${line:-no ${label} line}'" >&2
    return 1
  fi
}

# check_agent <node> checks the modes of the Cilium agent on node.
check_agent() {
  local node="$1" agent status kpr_details ok=0
  agent="$(kubectl --context "${context}" -n kube-system get pods -l k8s-app=cilium \
    --field-selector "spec.nodeName=${node}" -o jsonpath='{.items[0].metadata.name}')"
  status="$(kubectl --context "${context}" -n kube-system exec "${agent}" -c cilium-agent -- cilium-dbg status --verbose)"
  # The NodePort mode and the socket LB coverage are only in this indented block.
  kpr_details="$(awk '/^KubeProxyReplacement Details:/ {in_block = 1; next} in_block && /^[^[:space:]]/ {exit} in_block' <<<"${status}")"

  expect "${node}" "${status}" "KubeProxyReplacement" "^KubeProxyReplacement:[[:space:]]+True" "True" || ok=1
  expect "${node}" "${status}" "Routing" "Network: Native" "Network: Native" || ok=1
  expect "${node}" "${status}" "Routing" "Host: BPF" "Host: BPF" || ok=1
  expect "${node}" "${status}" "Masquerading" "^Masquerading:[[:space:]]+BPF" "BPF" || ok=1
  expect "${node}" "${status}" "Attach Mode" "^Attach Mode:[[:space:]]+TCX" "TCX" || ok=1
  expect "${node}" "${status}" "Encryption" "^Encryption:[[:space:]]+Wireguard" "Wireguard" || ok=1
  expect "${node}" "${status}" "Encryption" "NodeEncryption: Enabled" "NodeEncryption: Enabled" || ok=1
  expect "${node}" "${kpr_details}" "Mode" "Mode:[[:space:]]+SNAT" "SNAT" || ok=1
  expect "${node}" "${kpr_details}" "Socket LB Coverage" "Socket LB Coverage:[[:space:]]+Full" "Full" || ok=1

  if [ "${ok}" -ne 0 ]; then
    echo "install-cilium.sh: ${node}: cilium-dbg status --verbose of ${agent}:" >&2
    echo "${status}" >&2
  fi
  return "${ok}"
}

nodes="$(kubectl --context "${context}" get nodes -l dialin.bluedynamics.eu/gateway -o jsonpath='{.items[*].metadata.name}')"
if [ -z "${nodes}" ]; then
  echo "install-cilium.sh: no node has the label dialin.bluedynamics.eu/gateway" >&2
  exit 1
fi
for node in ${nodes}; do
  check_agent "${node}" || failed=1
done

if [ "${failed}" -ne 0 ]; then
  echo "install-cilium.sh: Cilium does not run the expected datapath" >&2
  exit 1
fi
echo "install-cilium.sh: datapath verified on ${nodes}: kube-proxy replacement, native routing, BPF host routing, BPF masquerading, TCX, WireGuard with node encryption, NodePort SNAT, full socket LB"
