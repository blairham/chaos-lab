#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Blair Hamilton
# SPDX-License-Identifier: Apache-2.0
#
# Stands a vcluster up on make integration's kind cluster and writes a
# kubeconfig for it: it-vcluster.sh <host kubeconfig> <vcluster kubeconfig>
# <host port> <vcluster version>. The kind cluster must map the host port to
# node port 31443 (testdata/vcluster.yaml's httpsNodePort).
set -euo pipefail
host=$1 out=$2 port=$3 version=$4
td=internal/kubetarget/testdata
helm --kubeconfig "$host" install rig vcluster --repo https://charts.loft.sh --version "$version" \
	-n vcluster-it --create-namespace -f "$td/vcluster.yaml" --wait --timeout 6m
# The kubeconfig Secret is written a few seconds after the control plane is Ready.
for _ in $(seq 60); do
	kubectl --kubeconfig "$host" -n vcluster-it get secret vc-rig >/dev/null 2>&1 && break
	sleep 2
done
kubectl --kubeconfig "$host" -n vcluster-it get secret vc-rig -o jsonpath='{.data.config}' | base64 -d |
	sed -E "s#server: .*#server: https://127.0.0.1:$port#" >"$out"
kubectl --kubeconfig "$out" config rename-context "$(kubectl --kubeconfig "$out" config current-context)" vcluster-it
for _ in $(seq 60); do
	kubectl --kubeconfig "$out" --context vcluster-it get ns default >/dev/null 2>&1 && break
	sleep 2
done
kubectl --kubeconfig "$out" --context vcluster-it apply -f "$td/prometheus-relay.yaml"
kubectl --kubeconfig "$out" --context vcluster-it -n monitoring rollout status deploy/prometheus-relay --timeout=3m
