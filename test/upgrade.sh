#!/usr/bin/env bash
# upgrade.sh <commit>   installs that version, fills two environments, upgrades to this one and looks whether they noticed.
# For CI: it makes the local cluster from nothing and checks out another commit here.
set -euo pipefail
cd "$(dirname "$0")/.."
fail=0 asking=''
is() { if [ "$2" = "$3" ]; then echo "PASS $1"; else echo "FAIL $1: got '$2', want '$3'"; fail=1; fi; }
app() { # a service with data, which the demo doesn't have
  kubectl -n "$1" apply -f - >/dev/null <<'Y'
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db}
spec:
  serviceName: db
  selector: {matchLabels: {a: db}}
  template:
    metadata: {labels: {a: db}}
    spec:
      terminationGracePeriodSeconds: 0
      containers: [{name: c, image: "busybox:1.37", command: [sh, -c, "test -f /d/x || echo first > /d/x; sleep 99999"], volumeMounts: [{name: d, mountPath: /d}]}]
  volumeClaimTemplates: [{metadata: {name: d}, spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Mi}}}}]
Y
  kubectl -n "$1" rollout status sts/db --timeout=120s >/dev/null
  kubectl -n "$1" exec db-0 -- sh -c 'echo kept > /d/x'
}
# What belongs to people. The parts of Ploceus itself get a new image, so only their identity counts.
theirs() { "$tmp/snapshot.sh" | awk '/^(Deployment|StatefulSet|CronJob|Service)\//{print $1, $2; next} {print}'; }

main() { # bash reads a function as a whole, so the checkout can replace this file
  local new url=http://demo-api-runs.ploceus.localhost:18088/
  if docker inspect ploceus-k3s >/dev/null 2>&1; then echo "there is a local cluster already; this test is for CI" >&2; exit 1; fi
  if [ -n "$(git status --porcelain)" ]; then echo "there are changed files here" >&2; exit 1; fi
  new=$(git rev-parse HEAD); tmp=$(mktemp -d); export KUBECONFIG=$PWD/.state/admin.yaml
  export PLOCEUS_STAND_IN=1 # for both versions, so that somebody can sign in and the address opens
  sed "s#^cd .*#cd '$PWD'#" test/snapshot.sh > "$tmp/snapshot.sh"; chmod +x "$tmp/snapshot.sh"
  trap '[ -z "$asking" ] || kill "$asking" 2>/dev/null || true' EXIT

  echo "== from $(git log -1 --format='%h %s' "$1")"
  git checkout -q --detach "$1"; ./local/up.sh
  for ns in runs sleeps; do ./ploceus env create "$ns" --owner alice; ./ploceus deploy local/demo/demo-api -n "$ns"; app "$ns"; done
  ./ploceus policy set --delete-after 30d
  # A team with a choice of repositories: an entry that the version before passes over.
  kubectl -n ploceus-people create configmap team-chose --from-literal=catalog='ploceus-upgrade-test, ploceus-upgrade-other/shop' >/dev/null
  kubectl -n ploceus-people label configmap team-chose ploceus.dev/people=team >/dev/null
  # Somebody who is blocked, and a team with an admin and limits: what people decided, for the snapshot.
  local alice blocked
  ./ploceus people add pat --id 1002 --issuer http://login.ploceus.localhost:18088 --yes >/dev/null
  blocked=$(kubectl -n ploceus-people get configmaps -o json | jq -r '.items[]|select(.data.login=="pat").metadata.name')
  kubectl -n ploceus-people patch configmap "$blocked" --type=merge -p '{"data":{"state":"blocked"}}' >/dev/null
  alice=$(kubectl -n ploceus-people get configmaps -o json | jq -r '.items[]|select(.data.login=="alice").metadata.name')
  kubectl -n ploceus-people create configmap team-kept --from-literal="${alice#person-}={\"role\":\"admin\"}" \
    --from-literal=limits='{"environments":5}' --from-literal=no-limit=memoryGi >/dev/null
  kubectl -n ploceus-people label configmap team-kept ploceus.dev/people=team >/dev/null
  ./ploceus sleep -n sleeps
  for _ in $(seq 60); do [ -z "$(kubectl -n sleeps get pods -o name)" ] && break; sleep 1; done
  # A route that isn't there yet is not an interruption by the upgrade.
  curl -sf -o /dev/null -m 5 --retry 60 --retry-delay 1 --retry-all-errors "$url" || { echo "$url doesn't answer before the upgrade" >&2; exit 1; }
  theirs > "$tmp/before"
  (while :; do curl -s -m 5 -o /dev/null -w '%{http_code}\n' "$url" || true; sleep 0.5; done) > "$tmp/answers" & asking=$!

  echo "== to $new"
  git checkout -q --detach "$new"; ./local/up.sh | tee "$tmp/up"
  kill "$asking"; wait "$asking" 2>/dev/null || true; asking=''
  theirs > "$tmp/after"
  # Another builder only for other settings.
  if [ "$(awk '/^builder /{print $3}' "$tmp/before")" != "$(awk '/^builder /{print $3}' "$tmp/after")" ]; then
    sed -i.bak '/^builder /d' "$tmp/before" "$tmp/after"
  fi
  is "environments and policy are untouched, and the builder unless its settings changed" "$(diff "$tmp/before" "$tmp/after" | grep '^<' || true)" ""
  is "a running service answered all the time" "$(grep -c '^200$' "$tmp/answers" | sed 's/^[1-9][0-9]*$/yes/') $(grep -vc '^200$' "$tmp/answers" || true)" "yes 0"
  is "the policy still counts" "$(./ploceus policy | grep -c 30d)" 1
  is "the choice of a team stays" "$(kubectl -n ploceus-people get configmap team-chose -o jsonpath='{.data.catalog}')" "ploceus-upgrade-test, ploceus-upgrade-other/shop"
  ./ploceus wake -n sleeps >/dev/null; kubectl -n sleeps rollout status sts/db --timeout=120s >/dev/null
  is "a sleeping environment wakes with its data" "$(kubectl -n sleeps exec db-0 -- cat /d/x)" kept
  is "an environment of before takes a deploy" "$(./ploceus deploy local/demo/demo-api -n runs >/dev/null 2>&1; echo $?)" 0

  echo "== the address of the server"
  # Pods of before may keep NET_RAW. The address stays closed then, up.sh ends well and names them, and an admin starts
  # them again.
  local address=http://ui.ploceus.localhost:18088/
  if grep -q 'stays closed' "$tmp/up"; then
    is "up.sh names the pods that keep the address closed" "$(grep -c '^Pod ' "$tmp/up" | sed 's/^[1-9][0-9]*$/yes/')" yes
    for ns in $(sed -n 's#^Pod \([^/]*\)/.*#\1#p' "$tmp/up" | sort -u); do
      kubectl -n "$ns" rollout restart deploy,sts
      for one in $(kubectl -n "$ns" get deploy,sts -o name); do kubectl -n "$ns" rollout status "$one" --timeout=180s >/dev/null; done
    done
    ./local/up.sh
  fi
  is "the address answers" "$(curl -s -o /dev/null -w '%{http_code}' -m 5 "$address")" 200

  echo "== an upgrade that is killed halfway"
  # --set-string, as chart.sh gives the image: a --set would lose against it.
  ./local/chart.sh upgrade --wait --set-string "image=registry.local:5000/ploceus/ploceus@sha256:$(printf '0%.0s' $(seq 64))" >/dev/null 2>&1 & asking=$!
  # Not at the first sign of the release: Helm notes that before it changes anything. The server is the hardest to repair.
  for _ in $(seq 60); do [[ $(kubectl -n ploceus-system get sts server -o jsonpath='{..image}') == *@sha256:00000000* ]] && break; sleep 1; done
  docker kill "$(docker ps -q --filter ancestor=alpine/k8s:1.34.1)" >/dev/null; wait "$asking" || true; asking=''
  is "it leaves the release halfway" "$(kubectl -n ploceus-system get secret -l owner=helm,name=ploceus,status=pending-upgrade -o name | wc -l | tr -d ' ')" 1
  local rc=0; ./local/up.sh > "$tmp/again" 2>&1 || { rc=$?; tail -20 "$tmp/again"; }
  is "and the next run finishes it" "$rc $(kubectl -n ploceus-system get secret -l owner=helm,name=ploceus,status=deployed -o name | wc -l | tr -d ' ')" "0 1"

  echo "== a run without PLOCEUS_STAND_IN"
  rc=0; env -u PLOCEUS_STAND_IN ./local/up.sh > "$tmp/without" 2>&1 || { rc=$?; tail -20 "$tmp/without"; }
  is "it ends well" $rc 0
  is "and removes the stand-in" "$(kubectl get namespace ploceus-login --ignore-not-found -o name)" ""
  is "sign-in is off" "$(kubectl -n ploceus-system get configmap ploceus-login -o 'jsonpath={.data.login\.yaml}')" "{}"
  local said='' why='sign-in is off: there are no settings' # a loop of the server writes it shortly after its start
  for _ in $(seq 30); do said=$(kubectl -n ploceus-system logs server-0 2>/dev/null || true); [[ $said == *"$why"* ]] && break; sleep 1; done
  is "the server says why" "$([[ $said == *"$why"* ]] && echo yes)" yes
  is "the address is closed" "$(kubectl -n ploceus-system get ingress --ignore-not-found -o name)" ""
  is "with its client secret" "$(kubectl -n ploceus-system get secret ploceus-login --ignore-not-found -o name)" ""
  is "the environments stay" "$(kubectl get namespace runs sleeps -o name | wc -l | tr -d ' ')" 2
  is "who was in the list of people stays in it" "$(./ploceus people | grep -c '^alice ')" 1

  echo "== k3s starts again"
  # Only here, in a cluster of its own. It then reads what local/up.sh left it, and writes its hosts.toml from that.
  local pulled=no
  docker restart ploceus-k3s >/dev/null
  for _ in $(seq 120); do docker exec ploceus-k3s crictl pull registry.local:5000/ploceus/ploceus:dev >/dev/null 2>&1 && { pulled=yes; break; }; sleep 1; done
  is "after that the node pulls, and only over TLS" "$pulled $(docker exec ploceus-k3s grep -c 'http://' /var/lib/rancher/k3s/agent/etc/containerd/certs.d/registry.local:5000/hosts.toml)" "yes 0"
  exit $fail
}
main "$@"
