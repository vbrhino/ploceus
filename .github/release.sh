#!/usr/bin/env bash
# The build of a release.
#   release.sh binaries             into dist/, the same bytes for every run of one commit
#   release.sh image <flag>...      the image from dist/; the buildx flags choose platforms and output
set -euo pipefail
cd "$(dirname "$0")/.."
BUILDKIT=moby/buildkit:v0.27.0@sha256:054d632d0d7e94b11cdc6048674773499a5170cf7d8ce0c326daaff6be43c8e0 # version as in platform/chart/templates/builder.yaml

binaries() {
  rm -rf dist && mkdir dist
  for p in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
    CGO_ENABLED=0 GOOS=${p%-*} GOARCH=${p#*-} go build -trimpath -buildvcs=true -o "dist/ploceus-$p" ./cmd/ploceus
    go version -m "dist/ploceus-$p" | grep 'vcs.modified=false' >/dev/null || { echo "the checkout is not clean" >&2; exit 1; }
  done
  got=$(dist/ploceus-linux-amd64 version)
  if [[ ${GITHUB_REF:-} == refs/tags/* && $got != "ploceus ${GITHUB_REF#refs/tags/}" ]]; then
    echo "built '$got' for $GITHUB_REF; give a new, higher version to a commit of main that has no other tag" >&2; exit 1
  fi
  (cd dist && sha256sum ploceus-* > SHA256SUMS && cat SHA256SUMS)
}

image() {
  for a in amd64 arm64; do install -m 755 "dist/ploceus-linux-$a" "platform/ploceus-linux-$a"; done # an artifact drops the mode
  docker buildx inspect release >/dev/null 2>&1 ||
    docker buildx create --name release --driver docker-container --driver-opt "image=$BUILDKIT" >/dev/null
  docker buildx --builder release build platform --build-arg MULTI=1 \
    --build-arg "SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)" --provenance=false --sbom=false "$@"
}

case ${1:-} in
  binaries) binaries ;;
  image) shift; image "$@" ;;
  *) echo "usage: release.sh binaries | image <buildx flags>" >&2; exit 2 ;;
esac
