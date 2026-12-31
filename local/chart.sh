#!/usr/bin/env bash
# chart.sh template|upgrade|test [flags]   Helm on the chart of Ploceus, with the settings of the local cluster.
# upgrade keeps the sign-in settings that the cluster has, also none; "upgrade --login <values file>" sets others.
# template, which installs nothing, takes those of the stand-in.
# It keeps network.machine of the cluster too; PLOCEUS_MACHINE, also when empty, sets it instead.
# The address of the stand-in's settings follows whether the address of the server is open; PLOCEUS_ADDRESS, as
# local/up.sh gives it while it opens that, sets it instead.
# Never --atomic or uninstall: they delete what the chart took over.
set -euo pipefail
cd "$(dirname "$0")/.."
S=$PWD/.state verb=${1:-}
case $verb in template | upgrade | test) shift ;; *) echo "usage: chart.sh template|upgrade|test [flags]" >&2; exit 2 ;; esac
login=
if [ "$verb" = upgrade ] && [ "${1:-}" = --login ]; then login=${2:?--login needs a file}; shift 2; fi
. local/cluster.sh
# Docker makes a folder of a file that isn't there.
for f in tls.crt builder/daemon.pem registry-ca.pem admin.toolbox.yaml; do
  [ -f "$S/$f" ] || { echo "no .state/$f: run local/up.sh" >&2; exit 1; }
done
if [ -f "$S/image.json" ]; then
  digest=$(jq -er '."containerimage.digest"' "$S/image.json")
elif [ "$verb" = upgrade ]; then
  echo "nothing is built yet: run local/up.sh" >&2; exit 1
else
  digest=sha256:$(printf '0%.0s' $(seq 64)) # the builder part comes before the first image
fi
fingerprint=$(openssl x509 -noout -fingerprint -sha256 -in "$S/builder/daemon.pem" | cut -d= -f2)
# Read before anything changes. "template" runs before there is anything to read.
if [ "$verb" = upgrade ] && [ -z "$login" ]; then
  points=$(pointing)
  [ "$points" = stand-in ] || login=.state/login-values.yaml
fi
login=${login:-local/stand-in.yaml}
machine=${PLOCEUS_MACHINE-}
if [ "$verb" = upgrade ] && [ -z "${PLOCEUS_MACHINE+given}" ]; then machine=$(machine_address); fi
settings=(-f /values.yaml -f /login.yaml --set-file certificates.webhook.ca=/webhook.pem --set-string "certificates.builder.fingerprint=$fingerprint"
  --set-string "image=registry.local:5000/ploceus/ploceus@$digest" --set-file registry.ca=/registry-ca.pem)
[ -z "$machine" ] || settings+=(--set-string "network.machine=$machine")
if [ "$verb" = upgrade ] && [ "$login" = local/stand-in.yaml ]; then
  address=${PLOCEUS_ADDRESS:-}
  [ -n "$address" ] || address=$(stand_in_address)
  settings+=(--set-string "login.address=$address")
fi
case $verb in
  template) set -- template ploceus /chart --no-hooks "${settings[@]}" "$@" ;;
  upgrade) set -- upgrade --install ploceus /chart --take-ownership --history-max 3 "${settings[@]}" "$@" ;;
  test) # a server that isn't there looks as closed as one behind a policy
    KUBECONFIG=$S/admin.yaml kubectl -n ploceus-system rollout status statefulset/server --timeout=120s >/dev/null
    set -- test ploceus "$@" ;;
esac
# From the toolbox: one version everywhere. Helm 4 refuses objects that kubectl made.
toolbox=(docker run --rm --network ploceus -v "$PWD/platform/chart:/chart:ro" -v "$PWD/local/values.yaml:/values.yaml:ro" -v "$PWD/$login:/login.yaml:ro"
  -v "$S/tls.crt:/webhook.pem:ro" -v "$S/registry-ca.pem:/registry-ca.pem:ro" -v "$S/admin.toolbox.yaml:/kubeconfig:ro" -e KUBECONFIG=/kubeconfig
  alpine/k8s:1.34.1)
if [ "$verb" = test ]; then
  # A run for each pod: Helm stops at the first test that fails, and the other pod would keep its log of an earlier run.
  # No "--logs": it reads the namespace of the release only, and the builds check runs in ploceus-builds.
  code=0
  for pod in ploceus-system/network-check ploceus-builds/builds-check; do
    "${toolbox[@]}" helm -n ploceus-system "$@" --filter "name=${pod#*/}" || { got=$?; [ "$code" != 0 ] || code=$got; }
    KUBECONFIG=$S/admin.yaml kubectl -n "${pod%/*}" logs "pod/${pod#*/}" || :
  done
  exit $code
fi
exec "${toolbox[@]}" helm -n ploceus-system "$@"
