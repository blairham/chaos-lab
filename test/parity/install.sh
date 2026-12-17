#!/usr/bin/env bash
# Usage: install.sh <bin dir> <tool>...
#
# Installs the released linux/amd64 binaries of the named tools, at the versions
# mise.toml pins. blairham's come from their GitHub releases, once their build
# provenance verifies (gh, with a token); kind is built from source at its tag,
# so the Go checksum database vouches for it.
set -euo pipefail

bin="$1"
shift
here="$(cd "$(dirname "$0")" && pwd)"
mkdir -p "$bin"
bin="$(cd "$bin" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

version() { # the version mise.toml pins for a key
  local v
  v="$(awk -F' = ' -v key="$1" '{gsub(/"/, "")} $1 == key {print $2}' "$here/mise.toml")"
  [[ "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "mise.toml pins no version for $1 (read '$v')" >&2; exit 1; }
  echo "$v"
}

for tool in "$@"; do
  if [[ "$tool" == kind ]]; then
    v="$(version kind)"
    GOBIN="$bin" go install "sigs.k8s.io/kind@v$v"
  else
    v="$(version "github:blairham/$tool")"
    archive="${tool}_Linux_x86_64.tar.gz"
    gh release download "v$v" --repo "blairham/$tool" --pattern "$archive" --dir "$tmp"
    gh attestation verify "$tmp/$archive" --repo "blairham/$tool" \
      --signer-workflow blairham/.github/.github/workflows/go-release.yml > /dev/null
    tar -xzf "$tmp/$archive" -C "$bin" "$tool"
  fi
  echo "installed $tool v$v"
done
