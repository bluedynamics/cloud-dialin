#!/usr/bin/env bash
# Collect what is needed to debug a failed e2e run: logs, the dialin objects,
# events and the remotes' logs. Best effort: a missing resource or a pod
# without a previous container must not hide the rest, so no `set -e`.
# Usage: dump.sh <kind cluster name> <output dir>
set -u

cluster=${1:?usage: dump.sh <kind cluster name> <output dir>}
out=${2:?usage: dump.sh <kind cluster name> <output dir>}
remote_img=${REMOTE_IMG:-cloud-dialin-remote:dev}
ctx="kind-${cluster}"

mkdir -p "${out}"

kc() { kubectl --context "${ctx}" "$@"; }

pod_logs() { # <namespace> <selector> <file prefix>
  local ns=$1 selector=$2 prefix=$3 pod
  for pod in $(kc get pods -n "${ns}" -l "${selector}" -o name 2>/dev/null); do
    pod=${pod#pod/}
    kc logs -n "${ns}" "${pod}" --all-containers >"${out}/${prefix}-${pod}.log" 2>&1
    kc logs -n "${ns}" "${pod}" --all-containers --previous >"${out}/${prefix}-${pod}.previous.log" 2>&1
  done
}

pod_logs cloud-dialin-system app.kubernetes.io/name=cloud-dialin,app.kubernetes.io/component=controller controller
# The gateway pods live in the tests' namespaces, so list them cluster-wide.
for entry in $(kc get pods -A -l app.kubernetes.io/name=cloud-dialin-gateway \
  -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' 2>/dev/null); do
  ns=${entry%%/*}
  pod=${entry#*/}
  kc logs -n "${ns}" "${pod}" --all-containers >"${out}/gateway-${ns}-${pod}.log" 2>&1
  kc logs -n "${ns}" "${pod}" --all-containers --previous >"${out}/gateway-${ns}-${pod}.previous.log" 2>&1
done

kc get dialingateways,dialinsites -A -o yaml >"${out}/dialin-kinds.yaml" 2>&1
kc get endpointslices,leases -A -o yaml >"${out}/endpointslices-leases.yaml" 2>&1
kc get configmaps -A -l dialin.bluedynamics.eu/gateway -o yaml >"${out}/gateway-configmaps.yaml" 2>&1
kc get events -A --sort-by=.lastTimestamp >"${out}/events.txt" 2>&1
kc get pods -A -o wide >"${out}/pods.txt" 2>&1

for id in $(docker ps -a --filter "ancestor=${remote_img}" --format '{{.Names}}' 2>/dev/null); do
  docker logs "${id}" >"${out}/remote-${id}.log" 2>&1
done

exit 0
