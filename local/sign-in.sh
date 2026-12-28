#!/usr/bin/env bash
# sign-in.sh github <client ID> [organisation]   sign-in of the local cluster with a GitHub App: asks for its client
#                                                secret, or reads it from stdin, and for the first global admin
# sign-in.sh stand-in                            to the stand-in of local/login.yaml, which checks nobody, until a run of
#                                                local/up.sh without PLOCEUS_STAND_IN=1 removes it
set -euo pipefail
cd "$(dirname "$0")/.."
unset HTTPS_PROXY HTTP_PROXY ALL_PROXY
S=$PWD/.state
export KUBECONFIG=$S/admin.yaml
. local/cluster.sh
usage() { echo "usage: sign-in.sh github <client ID> [organisation] | sign-in.sh stand-in" >&2; exit 2; }
ready() { [ -f "$KUBECONFIG" ] || { echo "no .state/admin.yaml: run local/up.sh" >&2; exit 1; }; }

# read_secret sets "secret" to one line of stdin, without the blanks around it. The question only goes to a person.
# <what the question says after "of the app">
read_secret() {
  local was
  unset secret # one of the environment would stay exported
  if [ -t 0 ]; then
    was=$(stty -g)
    # bash 3.2 leaves the terminal without echo when Ctrl-C ends a "read -s".
    trap 'stty "$was"; echo >&2; exit 130' INT TERM HUP
    printf 'Client secret of the app%s (not shown): ' "$1" >&2
  fi
  IFS= read -rs secret || true # the last line may have no newline
  if [ -t 0 ]; then
    trap - INT TERM HUP
    echo >&2
  fi
  secret=${secret#"${secret%%[![:space:]]*}"}
  secret=${secret%"${secret##*[![:space:]]}"}
}

# add_admin <name> shows the account of a GitHub login, and lets it in as global admin after a yes.
add_admin() {
  local shown answer
  shown=$(PLOCEUS_HOME=$S ./ploceus people add "$1" --admin 2>&1) || true
  case $shown in
  *"nothing is written"*) grep -v "nothing is written" <<<"$shown" >&2 || true ;; # without --yes it only shows
  *) echo "$shown" >&2; return 1 ;;
  esac
  printf 'Make this account a global admin? [y/N] ' >&2
  IFS= read -r answer || return 1
  case $answer in y | Y | yes) ;; *) return 1 ;; esac
  PLOCEUS_HOME=$S ./ploceus people add "$1" --admin --yes
}

# Sign-in is set by now, so nothing here fails the script.
first_admin() {
  local has name command="./ploceus people add <name> --admin"
  if [ ! -x ./ploceus ]; then
    echo "Make the first global admin with $command, once local/up.sh built ./ploceus."
    return 0
  fi
  has=$(has_admin https://github.com)
  case $has in
  yes) return 0 ;;
  unknown)
    echo "The list of people can't be read, so whether there is a global admin isn't known: ./ploceus people. Without one: $command"
    return 0
    ;;
  esac
  if [ -t 0 ]; then
    printf 'GitHub login of the first global admin (Enter skips): ' >&2
    IFS= read -r name || name=
    name=${name#"${name%%[![:space:]]*}"}
    name=${name%"${name##*[![:space:]]}"}
    if [ -n "$name" ]; then
      if ! [[ $name =~ ^[A-Za-z0-9-]{1,39}$ ]] || [[ $name == -* ]]; then
        echo "that is no GitHub login" >&2
      elif add_admin "$name"; then
        return 0
      fi
    fi
  fi
  echo "No global admin yet; make the first one with: $command"
}

case ${1:-} in
github)
  [ $# = 2 ] || [ $# = 3 ] || usage
  [[ $2 =~ ^[A-Za-z0-9._-]+$ ]] || { echo "that is no client ID" >&2; exit 2; }
  [ $# = 2 ] || [[ $3 =~ ^[A-Za-z0-9-]{1,39}$ ]] || { echo "that is not the name of an organisation" >&2; exit 2; }
  ready
  # Until the secret is read and good, nothing in the cluster or .state changes.
  pointing /dev/null >/dev/null
  has=$(client_secret)
  case $has in
  none | empty) read_secret "" ;;
  *) read_secret ", which replaces the one that the cluster has" ;;
  esac
  case $secret in
  '') echo "the client secret is empty; nothing is changed. Generate one in the GitHub App, and run this again" >&2; exit 1 ;;
  stand-in-*) echo "that is the client secret of the stand-in; nothing is changed. Run this again with the one of the GitHub App" >&2; exit 1 ;;
  esac
  {
    # insecure: the page is over http, on a name of this machine.
    printf 'login:\n  clientID: "%s"\n  address: http://ui.ploceus.localhost:18088\n  insecure: true\n' "$2"
    [ $# = 2 ] || printf '  organisations: ["%s"]\n' "$3"
  } > "$S/sign-in.yaml"
  # The settings first: a real secret is never in the cluster with the settings of the stand-in.
  ./local/chart.sh upgrade --login .state/sign-in.yaml >/dev/null
  again="the sign-in settings are GitHub's already; run the same command again"
  cluster -n ploceus-system delete secret ploceus-login --ignore-not-found >/dev/null || { echo "$again" >&2; exit 1; }
  # printf is a builtin, and jq gets the secret on stdin: it is in no argument and no file.
  printf %s "$secret" | jq -Rs '{apiVersion: "v1", kind: "Secret", metadata: {name: "ploceus-login", namespace: "ploceus-system"},
    immutable: true, stringData: {"client-secret": .}}' | cluster create -f - >/dev/null ||
    { echo "the cluster has no client secret now; run the same command again" >&2; exit 1; }
  unset secret
  cluster delete -f local/login.yaml --ignore-not-found >/dev/null || { echo "$again" >&2; exit 1; }
  rm -f "$S/stand-in-word"
  echo "The sign-in settings are GitHub's, and the cluster has the client secret."
  restart_server || { echo "the server didn't start again; see kubectl --kubeconfig .state/admin.yaml -n ploceus-system logs server-0, and run the same command again" >&2; exit 1; }
  first_admin
  address_said local/up.sh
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
  echo "local/up.sh removes the stand-in again; PLOCEUS_STAND_IN=1 local/up.sh keeps it."
  address_said "PLOCEUS_STAND_IN=1 local/up.sh"
  ;;
*) usage ;;
esac
