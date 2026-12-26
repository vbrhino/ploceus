#!/usr/bin/env bash
# Fails when an unchanged deploy or a wake takes clearly longer than it should. Nothing else may run in the cluster:
# a busy machine makes every number larger. The best of several runs counts, because noise only adds time.
set -euo pipefail
cd "$(dirname "$0")/.."
P=./ploceus ns=speed-$RANDOM failed=0
export PLOCEUS_CONFIG=$PWD/.state/speed.yaml KUBECONFIG=$PWD/.state/admin.yaml log=$PWD/.state/speed.log
echo '{}' > "$PLOCEUS_CONFIG"; : > "$log"
trap '$P env delete "$ns" --yes >/dev/null; rm -f "$PLOCEUS_CONFIG" "$log" .state/"$ns".yaml .state/"$ns".toolbox.yaml' EXIT

judge() { # <what> <limit in s> <times in s>...
  local what=$1 limit=$2 best verdict=ok; shift 2
  best=$(printf '%s\n' "$@" | sort -n | head -1)
  awk -v b="$best" -v l="$limit" 'BEGIN{exit !(b+0 <= l+0)}' || { verdict="TOO SLOW"; failed=1; }
  [ -n "$best" ] || { verdict="NO TIME MEASURED"; failed=1; }
  echo "| $what | $best | $limit | $* | $verdict |" | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
}
number() { tee -a "$log" | sed -nE "s/^$1 ([0-9.]+) s.*/\1/p"; }
asleep() { # a pod that still stops can count as ready, and then a wake looks faster than it is
  $P sleep -n "$ns" >/dev/null
  for _ in $(seq 60); do [ -z "$(kubectl -n "$ns" get pods -o name)" ] && return; sleep 1; done
  echo "pods of $ns don't stop" >&2; return 1
}

$P env create "$ns" --owner speed >/dev/null
$P deploy local/demo/demo-api -n "$ns" >/dev/null
deploys=() wakes=()
for _ in 1 2 3 4 5; do deploys+=("$($P deploy local/demo/demo-api -n "$ns" | number took)"); done
for _ in 1 2 3; do asleep; wakes+=("$($P wake demo-api -n "$ns" | number waited)"); done
printf '| | best, s | limit, s | all | |\n|---|---:|---:|---|---|\n' | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
# Deploy: the best time of a run in CI reaches 3.2 s, and a deploy that waits for what already runs takes 6 s.
# Wake: nearly twice the slowest best time in CI, 9 s.
judge "deploy without changes" 4 "${deploys[@]}"
judge "wake one service and its infra" 16 "${wakes[@]}"
[ $failed = 0 ] || cat "$log" # tells which step got slower
exit $failed
