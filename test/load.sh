#!/usr/bin/env bash
# Wakes many tiny environments of the local cluster at once: ./test/load.sh [how many, default 50]
# Most have one small pod; a few have two replicas, one has a large init container, and one has a pod that no node can take.
set -uo pipefail
cd "$(dirname "$0")/.." || exit
S=$PWD/.state; export KUBECONFIG=$S/admin.yaml
. local/cluster.sh
N=${1:-50}; R=$RANDOM; PREFIX=load-$R-
LIMIT=900 SPARE=30 # seconds until all are awake; pods that stay free for other environments
NOWHERE=1 TWICE="2 3 4" LARGE_INIT=5 # which environments differ; the first is woken first, and must hold up nobody

die() { echo "error: $*" >&2; exit 1; }
name() { printf '%s%02d' "$PREFIX" "$1"; }
higher() { if [ -n "$2" ] && { [ -z "$1" ] || [ "$2" -gt "$1" ]; }; then echo "$2"; else echo "$1"; fi; }
node_memory() { kubectl top node --no-headers 2>/dev/null | awk '{sum+=$4+0} END{if (NR) print sum}'; }
waker_memory() { kubectl -n ploceus-system top pod -l app=waker --no-headers 2>/dev/null | awk '{sum+=$3+0} END{if (NR) print sum}'; }
# Every pod of the waker with its restarts: a replaced pod counts from 0 again.
waker_restarts() {
  kubectl -n ploceus-system get pods -l app=waker -o json |
    jq -r '[.items[]|"\(.metadata.uid):\([.status.containerStatuses[]?.restartCount]|add // 0)"]|sort|join(" ")'
}

[[ $N =~ ^[1-9][0-9]*$ ]] && [ "$N" -ge 6 ] || die "how many environments? '$N' is no number of 6 or more"
AWAKE=$((N - 1))
[ -x ./ploceus ] || die "./ploceus isn't built; run ./local/up.sh"
namespaces=$(kubectl get ns -o name) || die "the local cluster doesn't answer; run ./local/up.sh"
leftover=$(sed -n 's#^namespace/\(load-[0-9]\{1,\}-[0-9]\{2,\}\)$#\1#p' <<<"$namespaces")
if [ -n "$leftover" ]; then
  # shellcheck disable=SC2086
  printf './ploceus env delete %s --yes\n' $leftover >&2
  die "environments of another run are still there; if that run has ended, remove them with the commands above"
fi
available=$(kubectl -n ploceus-system get deploy waker -o jsonpath='{.status.availableReplicas}') || die "can't read the waker"
[ "${available:-0}" -ge 1 ] || die "the waker doesn't run, so nothing would wake"
slots=$(kubectl -n ploceus-system get deploy waker -o json |
  jq -r '[.spec.template.spec.containers[].env[]?|select(.name=="PLOCEUS_WAKE_SLOTS").value][0] // 4') || die "can't read the waker"
room=$(kubectl get nodes -o json | jq '[.items[].status.allocatable.pods|tonumber]|add') || die "can't read the nodes"
running=$(kubectl get pods -A --field-selector=status.phase!=Succeeded,status.phase!=Failed -o json | jq '.items|length') || die "can't count the pods"
pods=$((AWAKE + $(wc -w <<<"$TWICE")))
[ $((room - running)) -ge $((pods + SPARE)) ] || die "$((room - running)) pods are free; $N environments need $pods, and $SPARE stay free for others"
[ -n "$(node_memory)" ] || die "the cluster gives no metrics yet; without them the waker can't tell what fits nowhere"

mkdir -p .state
export PLOCEUS_CONFIG=$PWD/.state/load-config-$R.yaml
echo '{}' > "$PLOCEUS_CONFIG"

# Deletes the environments with the names of this run, and no other.
cleanup() {
  local rc=$? i ns existing
  trap '' INT TERM
  wait # a create that still runs must not finish after the delete
  echo "deleting the environments of this run"
  existing=$(kubectl get ns -o name) || existing=
  for i in $(seq "$N"); do
    ns=$(name "$i")
    if [ -z "$existing" ] || grep -qx "namespace/$ns" <<<"$existing"; then
      ./ploceus env delete "$ns" --yes >/dev/null || echo "left behind: ./ploceus env delete $ns --yes" >&2 &
    fi
    [ $((i % 10)) != 0 ] || wait
  done
  wait
  if ! existing=$(kubectl get ns -o name) || grep -q "^namespace/$PREFIX" <<<"$existing"; then
    echo "error: not every environment of this run is gone" >&2; rc=1
  fi
  rm -f .state/"$PREFIX"*.yaml "$PLOCEUS_CONFIG"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# One environment with one deployment that does nothing, asleep from the start: create <number>.
create() {
  local ns replicas=1 memory=8Mi limit=32Mi init=
  ns=$(name "$1")
  case " $TWICE " in *" $1 "*) replicas=2 ;; esac
  [ "$1" != "$NOWHERE" ] || { memory=1Ti; limit=1Ti; }
  [ "$1" != "$LARGE_INIT" ] || init='initContainers: [{name: init, image: "busybox:1.37", command: ["true"], resources: {requests: {cpu: 1m, memory: 256Mi}, limits: {memory: 256Mi}}}], '
  ./ploceus env create "$ns" --owner load >/dev/null && kubectl -n "$ns" apply -f - >/dev/null <<Y
apiVersion: apps/v1
kind: Deployment
metadata: {name: pause, annotations: {ploceus.dev/replicas: "$replicas"}}
spec: {replicas: 0, selector: {matchLabels: {app: pause}}, template: {metadata: {labels: {app: pause}}, spec: {terminationGracePeriodSeconds: 0, ${init}containers: [{name: pause, image: "registry.k8s.io/pause:3.10", resources: {requests: {cpu: 1m, memory: $memory}, limits: {memory: $limit}}}]}}}
Y
}
wake() { ./ploceus wake -n "$1" --no-wait >/dev/null || echo "error: wake $1 failed" >&2; }
wake_all() {
  local i
  wake "$(name "$NOWHERE")"
  for i in $(seq "$N"); do
    [ "$i" = "$NOWHERE" ] || wake "$(name "$i")" &
    [ $((i % 10)) != 0 ] || wait
  done
  wait
}

echo "$N environments, run $R. Until they are awake, another wake in this cluster can wait a few minutes in line behind them."
for i in $(seq "$N"); do
  create "$i" &
  [ $((i % 4)) != 0 ] || wait
done
wait
made=$(kubectl get deploy -A -o json | jq --arg p "$PREFIX" \
  '[.items[]|select((.metadata.namespace|startswith($p)) and .spec.replicas == 0 and .metadata.annotations["ploceus.dev/replicas"] != null)]|length') || die "can't read what was created"
[ "$made" = "$N" ] || die "only $made of $N environments were created"

# Of this run: how many are ready, queued and starting, then the namespaces that aren't ready.
# Asleep is 0 replicas and never ready. Starting ends with ready, also while the waker hasn't removed its note yet.
SAMPLE='def note($k): .metadata.annotations[$k] != null;
def ready: .spec.replicas >= 1 and (.status.observedGeneration // 0) >= .metadata.generation and (.status.readyReplicas // 0) >= .spec.replicas;
[.items[]|select(.metadata.namespace|startswith($p))]
| "\(map(select(ready))|length) \(map(select(note("ploceus.dev/wake-requested")))|length) \(map(select(note("ploceus.dev/waking") and (ready|not)))|length) \(map(select(ready|not).metadata.namespace)|join(" "))"'

restarts=$(waker_restarts) || die "can't read the pods of the waker"
before=$(node_memory); peak=$before; waker_peak=$(waker_memory)
ready=0 most=0 asleep="not read" said='' nowhere=''
start=$SECONDS
wake_all &
while :; do
  if json=$(kubectl get deploy -A -o json) && line=$(jq -r --arg p "$PREFIX" "$SAMPLE" <<<"$json"); then
    read -r ready queued starting asleep <<<"$line"
    most=$(higher "$most" "$starting")
    now="$ready ready, $starting starting, $queued queued"
    [ "$now" = "$said" ] || { echo "$((SECONDS - start)) s: $now"; said=$now; }
  fi
  nowhere=$(kubectl -n "$(name "$NOWHERE")" get deploy pause -o jsonpath='{.metadata.annotations.ploceus\.dev/wake-message}')
  peak=$(higher "$peak" "$(node_memory)")
  waker_peak=$(higher "$waker_peak" "$(waker_memory)")
  if { [ "$ready" = "$AWAKE" ] && [[ $nowhere == *"more than any node can give"* ]]; } || [ $((SECONDS - start)) -ge $LIMIT ]; then break; fi
  sleep 2
done
took=$((SECONDS - start))
wait

if log=$(kubectl -n ploceus-system logs deploy/waker --since="$((SECONDS - start + 1))s"); then
  errors=$(grep -c '^error:' <<<"$log")
else
  errors=unknown
fi
now_restarts=$(waker_restarts) || now_restarts=unknown
[ "$ready" = "$AWAKE" ] && awake="$took" || awake="not all: $ready of $AWAKE after $took"

printf '\n| | |\n|---|---:|\n'
printf '| %s | %s |\n' "environments" "$N" "seconds until all that fit are ready" "$awake" "most starting at once (slots: $slots)" "$most" \
  "node memory before, MiB" "${before:-unknown}" "node memory peak, MiB" "${peak:-unknown}" \
  "waker memory peak, MiB" "${waker_peak:-unknown}" "error lines in the waker log" "$errors"

failed=0
fail() { echo "FAIL: $*" >&2; failed=1; }
[ "$ready" = "$AWAKE" ] || fail "not all environments that fit are awake after $LIMIT s; not ready: $asleep"
[[ $nowhere == *"more than any node can give"* ]] || fail "$(name "$NOWHERE") fits no node, but its message is: ${nowhere:-none}"
[ "$most" -le "$slots" ] || fail "$most started at once, the waker has $slots slots"
[ "$now_restarts" = "$restarts" ] || fail "the waker restarted, or its pods can't be read; see: kubectl -n ploceus-system describe pod -l app=waker"
exit $failed
