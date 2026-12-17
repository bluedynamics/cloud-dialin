#!/usr/bin/env bash
# Install cert-manager into a kind cluster from its official release manifest.
# It issues the controller's webhook certificate through kubebuilder's
# config/certmanager overlay (C35), so make e2e-deploy needs it running first.
# The script returns once cert-manager's three Deployments are Available and
# its webhook admits an Issuer.
# Usage: install-cert-manager.sh <kind cluster name>
set -euo pipefail

cluster="${1:?usage: $0 <kind cluster name>}"
version="${CERT_MANAGER_VERSION:-v1.21.1}"
context="kind-${cluster}"

kubectl --context "${context}" apply \
  -f "https://github.com/cert-manager/cert-manager/releases/download/${version}/cert-manager.yaml"

kubectl --context "${context}" -n cert-manager wait --for=condition=Available --timeout=300s \
  deployment/cert-manager deployment/cert-manager-cainjector deployment/cert-manager-webhook

# An Available webhook Deployment does not mean that the API server can call
# it yet: the cainjector must first put the webhook's CA into the webhook
# configurations. A server-side dry run of an Issuer passes through the
# webhook and creates nothing; it is retried until the API server accepts it.
issuer='apiVersion: cert-manager.io/v1
kind: Issuer
metadata:
  name: install-check
  namespace: cert-manager
spec:
  selfSigned: {}'
out=""
for _ in $(seq 1 60); do
  if out="$(kubectl --context "${context}" apply --dry-run=server -f - <<<"${issuer}" 2>&1)"; then
    echo "install-cert-manager.sh: cert-manager ${version} runs and its webhook admits an Issuer"
    exit 0
  fi
  sleep 2
done
echo "install-cert-manager.sh: the cert-manager webhook did not admit an Issuer within 120 s: ${out}" >&2
exit 1
