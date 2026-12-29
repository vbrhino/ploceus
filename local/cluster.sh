# shellcheck shell=bash
# What the cluster has of sign-in, of network.machine and of the address of the server, for up.sh, chart.sh and
# sign-in.sh: sourced from the root of the checkout, with S set to its .state. Nothing here prints a secret or the word of the stand-in.
# Errexit doesn't reach into "$(...)": call these as a command or as x=$(...), never inside "if" or "||".

# A folder with a record can hold the key of a cluster elsewhere, by "ploceus cluster use", and these scripts would change that one.
if [ -e "$S/cluster.json" ] || [ -L "$S/cluster.json" ]; then
  echo "$S belongs to the cluster that ./ploceus cluster names, and this script is for the local one: run ./ploceus cluster forget first" >&2
  exit 1
fi

cluster() { KUBECONFIG=$S/admin.yaml kubectl "$@"; }

# pointing says where the sign-in settings of the cluster point: "stand-in", "elsewhere", or "off" when there are none.
# Those of elsewhere, or none, are left in .state/login-values.yaml, or in the file that is given, as values of the chart.
pointing() {
  local json yaml line value host named=0 all=0 at=0
  unreadable() { echo "can't read the sign-in settings of the cluster$1; nothing is changed" >&2; }
  json=$(cluster -n ploceus-system get configmap ploceus-login --ignore-not-found -o json) || { unreadable ""; return 1; }
  [ -n "$json" ] || { echo 'login: {}' > "${1:-$S/login-values.yaml}" && echo off; return; }
  yaml=$(jq -er '.data["login.yaml"] | select(length > 0)' <<<"$json") || { unreadable ": the ConfigMap ploceus-login has no login.yaml"; return 1; }
  # Only the flat form that the chart writes: one that is read halfway could be taken for the stand-in's.
  while IFS= read -r line; do
    case $line in
    '' | '#'* | '{}' | '- '* | '  - '*) continue ;;
    [A-Za-z]*:*) ;;
    *) unreadable ": write login.yaml as one \"name: value\" on a line"; return 1 ;;
    esac
    named=$((named + 1))
    case ${line%%:*} in authorize | token | api | issuer) ;; *) continue ;; esac
    value=$(sed -e 's/^[^:]*:[[:space:]]*//' -e 's/[[:space:]]#.*$//' -e 's/[[:space:]]*$//' <<<"$line" | tr -d "\"'")
    [ -n "$value" ] || continue
    host=$(sed -e 's|^[A-Za-z]*://||' -e 's|[/?#].*||' -e 's|:[0-9]*$||' <<<"$value" | tr '[:upper:]' '[:lower:]')
    all=$((all + 1))
    case $host in login.ploceus.localhost | login.ploceus-login.svc) at=$((at + 1)) ;; esac
  done <<<"$yaml"
  if [ $named = 0 ]; then
    echo 'login: {}' > "${1:-$S/login-values.yaml}" || return 1
    echo off
  elif [ $at = 0 ]; then
    { echo 'login:'; sed 's/^/  /' <<<"$yaml"; } > "${1:-$S/login-values.yaml}" || return 1
    echo elsewhere
  elif [ $at = $all ]; then
    echo stand-in
  else
    echo "the sign-in settings of the cluster point only partly at the stand-in: set every address of the provider to it, or none, with kubectl -n ploceus-system edit configmap ploceus-login; nothing is changed" >&2
    return 1
  fi
}

# machine_address says what network.machine the cluster has, which every upgrade keeps: empty for none.
machine_address() {
  local json
  json=$(cluster -n ploceus-system get configmap server-deploys --ignore-not-found -o json) ||
    { echo "can't read the ConfigMap server-deploys of the cluster; nothing is changed" >&2; return 1; }
  [ -z "$json" ] || jq -r '.data.PLOCEUS_MACHINE // ""' <<<"$json"
}

# The address that local/address.yaml opens, and the one that the stand-in's settings have while it is closed: that of
# a port-forward.
page_address=http://ui.ploceus.localhost:18088
closed_address=http://127.0.0.1:18091

# address_parts names what the cluster has of local/address.yaml: nothing, or one line for each of the two objects.
address_parts() {
  cluster -n ploceus-system get ingress/server networkpolicy/address --ignore-not-found -o name ||
    { echo "can't read whether the address of the server is open; nothing is changed" >&2; return 1; }
}
# The address is open with both of them. Call it as x=$(address_is_open), which says "yes" or "no".
address_is_open() {
  local parts
  parts=$(address_parts) || return 1
  if [ "$(grep -c . <<<"$parts")" = 2 ]; then echo yes; else echo no; fi
}
# Ingress first: without its policy the chart lets nobody in, and without the Ingress nobody is sent there.
close_address() {
  cluster -n ploceus-system delete ingress server --ignore-not-found >/dev/null || return 1
  cluster -n ploceus-system delete networkpolicy address --ignore-not-found >/dev/null
}
# A running pod sees a change of its mounted settings a minute or more later, a new one at once. No pod is fine: one is
# just being replaced, and the next one starts after the change.
# The delete waits, and without a limit it can wait for ever: a pod that won't go stands the whole start still. It keeps
# waiting to the end: with --wait=false the rollout after it can still see the old pod as ready.
restart_server() {
  cluster -n ploceus-system delete pod server-0 --ignore-not-found --timeout=60s >/dev/null || {
    echo "the pod server-0 didn't go within 60 seconds; see kubectl --kubeconfig .state/admin.yaml -n ploceus-system describe pod server-0" >&2
    return 1
  }
  cluster -n ploceus-system rollout status statefulset/server --timeout=120s >/dev/null
}
# setting_back "$(pointing)": the stand-in's settings go back to the closed address; those of elsewhere never change here.
setting_back() {
  [ "$1" = stand-in ] || return 0
  PLOCEUS_ADDRESS=$closed_address ./local/chart.sh upgrade >/dev/null || return 1 # given: it isn't read then
  restart_server
}
# stand_in_address is login.address of the stand-in, which follows whether the address is open.
stand_in_address() {
  local open
  open=$(address_is_open) || return 1
  if [ "$open" = yes ]; then echo $page_address; else echo $closed_address; fi
}
# address_said <command that opens it> is what sign-in.sh ends with.
address_said() {
  local open
  open=$(address_is_open) || return 1
  if [ "$open" = yes ]; then
    echo "The address $page_address is open."
  else
    echo "The address $page_address is closed; $1 opens it when nothing is in the way."
  fi
}

# client_secret says which the cluster has: none, empty (a Secret that holds nothing under any key), stand-in, old (as
# an older local/up.sh made it) or other, also for a Secret with a value under another key than client-secret: that can
# be a real secret, which GitHub shows only once.
client_secret() {
  local json
  json=$(secret_object) || return 1
  secret_class "$json"
}
# The Secret itself, for who has to delete just what secret_class judged; empty when there is none.
secret_object() {
  cluster -n ploceus-system get secret ploceus-login --ignore-not-found -o json ||
    { echo "can't read the Secret ploceus-login of the cluster; nothing is changed" >&2; return 1; }
}
secret_class() { # <what secret_object gave>
  [ -n "$1" ] || { echo none; return; }
  # Not a here-string: bash 3.2 writes those to a file, and this has the secret.
  printf '%s\n' "$1" | jq -r 'def text: @base64d | gsub("^\\s+|\\s+$"; ""); (.data // {}) as $data | $data["client-secret"] // "" | text |
    if . == "" then (if any($data[]; text != "") then "other" else "empty" end)
    elif startswith("stand-in-") then "stand-in" elif test("^[0-9a-f]{48}$") then "old" else "other" end'
}

# The command, as a person types it, that removes a client secret that isn't the stand-in's. Of the scripts, only
# sign-in.sh github does that, after a person gave a new one.
remove_secret() { echo "  kubectl --kubeconfig .state/admin.yaml -n ploceus-system delete secret ploceus-login"; }

# Only for settings that point at the stand-in. Made straight into the cluster, and with "create": one that somebody else
# just made stays.
stand_in_secret() {
  local has
  has=$(client_secret) || return 1
  case $has in
  none) ;;
  old | empty) cluster -n ploceus-system delete secret ploceus-login >/dev/null || return 1 ;;
  *) return 0 ;;
  esac
  openssl rand -hex 24 | jq -R '{apiVersion: "v1", kind: "Secret", metadata: {name: "ploceus-login", namespace: "ploceus-system"},
    immutable: true, stringData: {"client-secret": ("stand-in-" + .)}}' | cluster create -f - >/dev/null
}

# keep_secret makes the Secret immutable: an up.sh from before, which applies its own over it, then stops.
keep_secret() {
  local has
  has=$(client_secret) || return 1
  [ "$has" = none ] || [ "$has" = empty ] || cluster -n ploceus-system patch secret ploceus-login --type=merge -p '{"immutable":true}' >/dev/null
}

# has_admin <issuer> says whether the list of people has a global admin of that provider: "yes", "no", or "unknown" when
# the list can't be read.
has_admin() {
  local people
  if ! people=$(PLOCEUS_HOME=$S ./ploceus people 2>/dev/null); then
    echo unknown
  elif [ -n "$(awk -v i="  $1  " 'index($0, i) && / global admin$/' <<<"$people")" ]; then
    echo yes
  else
    echo no
  fi
}

# An immutable Secret is mounted once: a server from before it was made starts again.
server_reads_secret() {
  local made started
  made=$(cluster -n ploceus-system get secret ploceus-login --ignore-not-found -o 'jsonpath={.metadata.creationTimestamp}') || return 1
  started=$(cluster -n ploceus-system get pod server-0 --ignore-not-found -o 'jsonpath={.metadata.creationTimestamp}') || return 1
  [ -z "$made" ] || [ -z "$started" ] || [[ $started > $made ]] || cluster -n ploceus-system delete pod server-0 --ignore-not-found --wait=false >/dev/null
}

# stand_in installs local/login.yaml with its word, which every checkout takes from the cluster.
stand_in() {
  local there
  cluster apply -f local/login.yaml >/dev/null
  there=$(cluster -n ploceus-login get secret stand-in-word --ignore-not-found -o name)
  [ -n "$there" ] || openssl rand -hex 16 | jq -R '{apiVersion: "v1", kind: "Secret",
    metadata: {name: "stand-in-word", namespace: "ploceus-login"}, stringData: {word: .}}' | cluster create -f - >/dev/null
  (umask 077; cluster -n ploceus-login get secret stand-in-word -o json | jq -j '.data.word // "" | @base64d' > "$S/stand-in-word")
  cluster -n ploceus-login rollout restart deployment/login >/dev/null # the tag stays, the image doesn't
  cluster -n ploceus-login rollout status deployment/login --timeout=120s >/dev/null
}
