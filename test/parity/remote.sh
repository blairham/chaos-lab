#!/usr/bin/env bash
# Stands in for the owner of the remote backend's cluster: creates a plain
# kind cluster. chaos-lab gets only its context, kind-parity-remote, through
# the existing provider, and never creates or deletes the cluster.
set -euo pipefail

cd "$(dirname "$0")/../.."
kind create cluster --name parity-remote --wait 2m
