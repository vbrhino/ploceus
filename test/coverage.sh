#!/usr/bin/env bash
# Adds up what the unit tests and the end-to-end checks covered, and writes the badge.
# What runs inside the cluster during the end-to-end checks is not counted.
set -euo pipefail
usage='usage: test/coverage.sh <unit profile> <badge.json> <e2e data dir>...'
unit=${1:?$usage} badge=${2:?$usage} dirs=("${@:3}")
[ ${#dirs[@]} -gt 0 ] || { echo "$usage" >&2; exit 1; }
# Each part of the end-to-end checks has a folder: one without data would only lower the percentage.
for dir in "${dirs[@]}"; do
  compgen -G "$dir/covmeta.*" >/dev/null || { echo "no coverage data in $dir" >&2; exit 1; }
done
profile=$(mktemp)
trap 'rm -f "$profile" "$profile.all"' EXIT
go tool covdata textfmt -i="$(IFS=,; echo "${dirs[*]}")" -o="$profile"
[ "$(head -1 "$unit")" = "$(head -1 "$profile")" ] # the same mode, so go counts a line in both once
{ grep -v '/internal/kubetest/' "$unit"; tail -n +2 "$profile"; } > "$profile.all" # kubetest is test code
percent=$(go tool cover -func="$profile.all" | awk '/^total:/ {printf "%d", $3}')
if [ "$percent" -ge 80 ]; then color=brightgreen; elif [ "$percent" -ge 60 ]; then color=green; else color=yellow; fi
printf '{"schemaVersion":1,"label":"coverage","message":"%s%%","color":"%s"}\n' "$percent" "$color" | tee "$badge"
if [ "$percent" -lt 75 ]; then echo "coverage fell below 75%" >&2; exit 1; fi
