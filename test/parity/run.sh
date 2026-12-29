#!/usr/bin/env bash
# Usage: run.sh <backend>
#
# Runs every scenario of the parity check on one backend of backends.yaml,
# with the chaos-lab on PATH and the plugins in bin/plugins. A scenario that
# fails does not stop the others, nor fail this script: the verdicts are in
# chaos-lab's history, and comparing the backends' histories decides. A
# scenario that is in parity.yaml and not here is missing from the history,
# which fails.
set -euo pipefail

backend="$1"
cd "$(dirname "$0")/../.."

opts=(-work-dir test/parity -backend "$backend")
if [[ "$backend" == remote ]]; then
  opts+=(-backend-set "cluster.kubeconfig=$HOME/.kube/config")
fi

run() {
  local started=$SECONDS status=0
  echo "::group::$1 on $backend"
  chaos-lab run "${opts[@]}" -s "$@" || status=$?
  echo "::endgroup::"
  echo "$1 on $backend: exit $status after $((SECONDS - started))s"
}

run HardKillRecovery -stack stack.yaml --set component=web
run CPUStressStaysReady -stack stack.yaml --set component=web
# These SKIP until a stand-in add-on is published (parity.yaml's differences).
run RedisRoundTrip -stack stack.yaml
run KafkaRoundTrip -stack stack.yaml
run DeclaredEnvironmentRecovery
