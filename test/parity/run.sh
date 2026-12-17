#!/usr/bin/env bash
# Usage: run.sh <mode>
#
# Runs every scenario of the parity check in one mode of chaos-lab.yaml, with
# the chaos-lab on PATH and the plugins in bin/plugins. A scenario that fails
# does not stop the others, nor fail this script: the verdicts are in
# chaos-lab's history, and comparing the modes' histories decides. A scenario
# that is in parity.yaml and not here is missing from the history, which fails.
set -euo pipefail

mode="$1"
cd "$(dirname "$0")/../.."

run() {
  local started=$SECONDS status=0
  echo "::group::$1 in $mode"
  chaos-lab run -config test/parity/chaos-lab.yaml -mode "$mode" -s "$@" || status=$?
  echo "::endgroup::"
  echo "$1 in $mode: exit $status after $((SECONDS - started))s"
}

services=(-mode-opt services=test/parity/kind-aws.yml)
run HardKillRecovery --set component=web
run CPUStressStaysReady --set component=web
run RedisRoundTrip "${services[@]}"
run KafkaRoundTrip "${services[@]}"
run DeclaredEnvironmentRecovery
