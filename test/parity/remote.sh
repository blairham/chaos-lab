#!/usr/bin/env bash
# Stands in for the owner of the remote mode's cluster: creates a plain kind
# cluster with a Prometheus in it. The provider gets only its context,
# kind-parity-remote, and never creates or changes the cluster.
set -euo pipefail

cd "$(dirname "$0")/../.."
kind create cluster --name parity-remote --wait 2m
kubectl --context kind-parity-remote apply -f internal/kubetarget/testdata/prometheus.yaml
kubectl --context kind-parity-remote -n monitoring rollout status deployment/prometheus --timeout 3m
