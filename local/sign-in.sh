#!/usr/bin/env bash
# sign-in.sh github <client ID> [organisation]   sign-in of the local cluster with a GitHub App
# sign-in.sh stand-in                            back to the stand-in of local/login.yaml
set -euo pipefail
cd "$(dirname "$0")/.."
unset HTTPS_PROXY HTTP_PROXY ALL_PROXY
S=$PWD/.state
export KUBECONFIG=$S/admin.yaml
. local/cluster.sh
usage() { echo "usage: sign-in.sh github <client ID> [organisation] | sign-in.sh stand-in" >&2; exit 2; }
kubectl="kubectl --kubeconfig .state/admin.yaml -n ploceus-system" # as a person types it
ready() { [ -f "$KUBECONFIG" ] || { echo "no .state/admin.yaml: run local/up.sh" >&2; exit 1; }; }

case ${1:-} in
github)
  [ $# = 2 ] || [ $# = 3 ] || usage
  [[ $2 =~ ^[A-Za-z0-9._-]+$ ]] || { echo "that is no client ID" >&2; exit 2; }
  [ $# = 2 ] || [[ $3 =~ ^[A-Za-z0-9-]{1,39}$ ]] || { echo "that is not the name of an organisation" >&2; exit 2; }
  ready
  pointing >/dev/null
  has=$(client_secret)
  {
    # insecure: the page is over http, on a name of this machine.
    printf 'login:\n  clientID: "%s"\n  address: http://ui.ploceus.localhost:18088\n  insecure: true\n' "$2"
    [ $# = 2 ] || printf '  organisations: ["%s"]\n' "$3"
  } > "$S/sign-in.yaml"
  ./local/chart.sh upgrade --login .state/sign-in.yaml >/dev/null
  keep_secret
  cluster delete -f local/login.yaml --ignore-not-found >/dev/null
  rm -f "$S/stand-in-word"
  echo "The sign-in settings are GitHub's."
  if [ "$has" = other ]; then
    echo "The cluster has a client secret already. It has to be the one of this app; if it isn't, replace it from a file that isn't in a repository:"
  else
    echo "Now give the client secret of the app, from a file that isn't in a repository:"
  fi
  [ "$has" = none ] || remove_secret
  echo "  $kubectl create secret generic ploceus-login --from-file=client-secret=<file>"
  echo "  $kubectl delete pod server-0"
  echo "Then make the first global admin with ./ploceus people add <name> --admin, and run local/up.sh."
  address_said
  ;;
stand-in)
  [ $# = 1 ] || usage
  ready
  points=$(pointing)
  has=$(client_secret)
  if [ "$has" = other ] || { [ "$has" = old ] && [ "$points" != stand-in ]; }; then
    echo "there is a client secret that isn't the stand-in's, and it is never removed for you; if it may go, run
$(remove_secret)
and this again" >&2
    exit 1
  fi
  ./local/chart.sh upgrade --login local/stand-in.yaml >/dev/null
  stand_in_secret
  keep_secret
  server_reads_secret
  stand_in
  echo "The sign-in settings are the stand-in's. Its word is in .state/stand-in-word."
  address_said
  ;;
*) usage ;;
esac
