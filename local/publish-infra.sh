#!/usr/bin/env bash
# publish-infra.sh <project> <version>...   pushes the stand-in infra chart to the local registry
set -euo pipefail
cd "$(dirname "$0")"
docker run --rm --network ploceus -v "$PWD/infra:/src:ro" alpine/k8s:1.34.1 bash -euc '
  cp -r /src /tmp/i; cd /tmp/i; helm dependency build demo-infra >/dev/null; p=$1; shift
  for v in "$@"; do helm package demo-infra --version "$v" >/dev/null
    helm push "demo-infra-$v.tgz" "oci://registry.local:5000/$p" --plain-http >/dev/null 2>&1; done' _ "$@"
