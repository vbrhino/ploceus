#!/usr/bin/env bash
# publish-infra.sh <project> <version>...   pushes the stand-in infra chart to the local registry
set -euo pipefail
cd "$(dirname "$0")"
login=$(cd .. && pwd)/.state/registry.json mounts=()
[ ! -f "$login" ] || mounts=(-v "$login:/registry.json:ro" -e HELM_REGISTRY_CONFIG=/registry.json)
docker run --rm --network ploceus -v "$PWD/infra:/src:ro" ${mounts[@]+"${mounts[@]}"} alpine/k8s:1.34.1 bash -euc '
  cp -r /src /tmp/i; cd /tmp/i; helm dependency build demo-infra >/dev/null; p=$1; shift
  for v in "$@"; do helm package demo-infra --version "$v" >/dev/null
    said=$(helm push "demo-infra-$v.tgz" "oci://registry.local:5000/$p" --plain-http 2>&1) || { echo "$said" >&2; exit 1; }; done' _ "$@"
