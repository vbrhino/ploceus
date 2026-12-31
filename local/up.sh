#!/usr/bin/env bash
# Local stand-ins: k3s for the cluster, registry:2, External Secrets with a fake provider, local-path volumes.
# Sign-in stays off until local/sign-in.sh github sets it. PLOCEUS_STAND_IN=1, for tests, installs a stand-in for a
# provider instead, which checks nobody; a run without it removes that again.
set -euo pipefail
cd "$(dirname "$0")/.."
unset HTTPS_PROXY HTTP_PROXY ALL_PROXY
S=$PWD/.state; mkdir -p "$S"; chmod 700 "$S"
export KUBECONFIG=$S/admin.yaml
unset PLOCEUS_ADDRESS # for chart.sh, only where this script opens the address
wants_stand_in=
[ "${PLOCEUS_STAND_IN:-}" != 1 ] || wants_stand_in=1
unset PLOCEUS_STAND_IN
. local/cluster.sh

docker network inspect ploceus >/dev/null 2>&1 || docker network create --subnet 172.30.77.0/24 ploceus >/dev/null
docker inspect ploceus-registry >/dev/null 2>&1 ||
  docker run -d --name ploceus-registry --network ploceus --ip 172.30.77.10 --network-alias registry.local --memory 256m registry:2 >/dev/null
# PLOCEUS_K3S is the version of a new cluster; an existing one keeps its own.
docker inspect ploceus-k3s >/dev/null 2>&1 ||
  docker run -d --name ploceus-k3s --hostname ploceus-k3s --network ploceus --privileged --memory "${PLOCEUS_K3S_MEMORY:-3g}" \
    -p 127.0.0.1:16443:6443 -p 127.0.0.1:18088:80 -p 127.0.0.1:18034:31234 \
    -v "$PWD/local/registries.yaml:/etc/rancher/k3s/registries.yaml:ro" \
    "${PLOCEUS_K3S:-rancher/k3s:v1.34.1-k3s1}" server --tls-san 127.0.0.1 --tls-san ploceus-k3s >/dev/null
docker start ploceus-registry ploceus-k3s >/dev/null

for _ in $(seq 60); do docker exec ploceus-k3s kubectl get sa default >/dev/null 2>&1 && break; sleep 1; done
docker exec ploceus-k3s cat /etc/rancher/k3s/k3s.yaml | sed 's#127.0.0.1:6443#127.0.0.1:16443#; s/: default$/: ploceus/' > "$KUBECONFIG"
sed 's#https://127.0.0.1:16443#https://ploceus-k3s:6443#' "$KUBECONFIG" > "$S/admin.toolbox.yaml"
chmod 600 "$KUBECONFIG" "$S/admin.toolbox.yaml"
kubectl get nodes
# The stand-in never goes over what somebody set up: settings of another provider, or a secret without its settings.
may_stand_in() { # <pointing> <client_secret>
  [ -n "$wants_stand_in" ] || return 0
  local over=
  [ "$1" != elsewhere ] || over="the sign-in settings of another provider"
  if [ "$1" = off ] && { [ "$2" = other ] || [ "$2" = old ]; }; then over="a client secret that isn't the stand-in's"; fi
  [ -n "$over" ] || return 0
  echo "the cluster has $over, so the stand-in of PLOCEUS_STAND_IN=1 is not installed and sign-in is not changed. Run local/up.sh without the variable to keep what is there, or local/sign-in.sh stand-in first, which says how to remove a client secret" >&2
  exit 1
}
# What an admin set for sign-in stays. When it can't be read, the run stops here, before it changes anything.
points=$(pointing)
has=$(client_secret)
may_stand_in "$points" "$has"
address_parts >/dev/null

# A pod reaches what this machine publishes, the page included, by the name that Docker Desktop has for it, and then
# looks like a browser. PLOCEUS_MACHINE is network.machine of the chart, which closes that. Looked up in the node, as
# pods would. What a command says there is told from a command that couldn't be run by the line "status".
looked() { docker exec ploceus-k3s sh -c "$1"' 2>&1; echo "status $?"'; }
unknown() { # <what was said>
  echo "$1" >&2
  echo "can't tell whether pods reach this machine; nothing is changed; run local/up.sh again" >&2
  exit 1
}
answer=$(looked 'nslookup host.docker.internal') || unknown "${answer:-docker could not run a command in the node}"
# The first Address lines are those of the DNS server; those of the name follow its Name line.
at=$(awk '/^Name:/ {named = 1} named && /^Address/ {for (i = 2; i <= NF; i++) if ($i ~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/) {print $i; exit}}' <<<"$answer")
# Without an address: no nslookup, or no DNS server that answers, says nothing about the name.
if [ -z "$at" ] && grep -qE 'status 12[67]$|timed out|no servers|SERVFAIL|REFUSED' <<<"$answer"; then unknown "$answer"; fi
PLOCEUS_MACHINE=
way_round= # why the address can't be open, when no rule can close the way by this machine
if [ -n "$at" ]; then
  PLOCEUS_MACHINE=$at:18088
else
  system=$(docker info --format '{{.OperatingSystem}}') || unknown "docker info failed"
  case $system in *'Docker Desktop'*) unknown "$answer
Docker Desktop has a name for this machine, and the node got no address for it" ;; esac
  # Without it the only way is the gateway of the network ploceus, which the node goes out by.
  answer=$(looked 'gw=$(ip route | awk "/^default/ {print \$3; exit}"); [ -n "$gw" ] || exit; echo "gateway $gw"; wget -T 5 -O /dev/null "http://$gw:18088/"') ||
    unknown "${answer:-docker could not run a command in the node}"
  # Without a gateway, or without wget, nothing was asked.
  if ! grep -q '^status ' <<<"$answer" || grep -qE 'status 12[67]$' <<<"$answer"; then unknown "$answer"; fi
  if grep -qE '^status 0$|server returned error' <<<"$answer"; then
    way_round="pods of this cluster may reach port 18088 of this machine at $(sed -n 's/^gateway //p' <<<"$answer"), and nothing keeps them from it"
    echo "$way_round"
  fi
fi
export PLOCEUS_MACHINE
# Traefik passes on who really asks only with externalTrafficPolicy Local on its Service. local/traefik.yaml sets it
# for k3s, which makes that Service; one that was set otherwise by hand isn't undone by that, so it is patched.
traefik_policy() { kubectl -n kube-system get service traefik --ignore-not-found -o 'jsonpath={.spec.externalTrafficPolicy}'; }
traefik_is_local() {
  local policy='' _
  # A new cluster installs Traefik a while after it starts.
  for _ in $(seq 180); do policy=$(traefik_policy); [ -z "$policy" ] || break; sleep 1; done
  [ -n "$policy" ] || { echo "there is no Service traefik in kube-system" >&2; return 1; }
  for _ in $(seq 30); do [ "$policy" = Local ] && return; sleep 1; policy=$(traefik_policy); done
  kubectl -n kube-system patch service traefik -p '{"spec":{"externalTrafficPolicy":"Local"}}' >/dev/null
  [ "$(traefik_policy)" = Local ] || { echo "the Service traefik of kube-system doesn't keep externalTrafficPolicy Local" >&2; return 1; }
}
traefik_settings() {
  local has='' wanted read='' _
  wanted=$(sed -n 's/^  valuesContent: "\(.*\)"$/\1/p' local/traefik.yaml)
  # A new cluster learns this kind a while after it starts.
  for _ in $(seq 120); do
    # Not its warnings: with them it would look like another one.
    if has=$(kubectl -n kube-system get helmchartconfigs.helm.cattle.io traefik --ignore-not-found -o json 2>/dev/null); then read=1; break; fi
    sleep 1
  done
  [ -n "$read" ] || { echo "can't read the HelmChartConfig traefik of kube-system; run local/up.sh again" >&2; return 1; }
  if [ -n "$has" ] && ! jq -e --arg values "$wanted" '.spec == {valuesContent: $values}' >/dev/null 2>&1 <<<"$has"; then
    echo "the HelmChartConfig traefik of kube-system is another one than local/traefik.yaml, and is left as it is"
  else
    kubectl apply -f local/traefik.yaml >/dev/null
  fi
}

# The builder answers only who has a certificate of its authority. A checkout takes the ones that the cluster has, so that
# all can build. Others are made when there are none, or a month before they end: the authority ends first.
B=$S/builder
usable() { # <folder>
  local f
  for f in ca.pem daemon.pem daemon-key.pem cert.pem key.pem; do [ -s "$1/$f" ] || return 1; done
  for f in daemon.pem cert.pem; do openssl verify -CAfile "$1/ca.pem" "$1/$f" >/dev/null 2>&1 || return 1; done
  openssl x509 -checkend 2592000 -noout -in "$1/ca.pem" >/dev/null
}
# signed <days> <certificate> <key> <name> <extensions>: by the authority ca.pem and ca.key of this folder.
signed() {
  openssl req -new -newkey rsa:2048 -nodes -keyout "$3" -out request.csr -subj "/CN=$4" 2>/dev/null
  printf '%s\n' basicConstraints=CA:FALSE "$5" > extensions
  openssl x509 -req -in request.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days "$1" -extfile extensions -out "$2" 2>/dev/null
}
kept() { # <namespace> <Secret> <key in it> <file>; empty when there is none
  kubectl -n "$1" get secret "$2" --ignore-not-found -o json | jq -j --arg key "$3" '.data[$key] // "" | @base64d' > "$4"
}
rm -rf "$B.new"
( # not inside an "if": a cluster that can't be asked has to stop this, or everybody gets new certificates
  umask 077; mkdir "$B.new"; cd "$B.new"
  kept ploceus-system buildkit-tls ca.pem ca.pem
  kept ploceus-system buildkit-tls cert.pem daemon.pem
  kept ploceus-system buildkit-tls key.pem daemon-key.pem
  kept ploceus-builds builder-client cert.pem cert.pem
  kept ploceus-builds builder-client key.pem key.pem
)
if ! usable "$B.new" && ! usable "$B"; then
  rm -rf "$B.new"
  (
    umask 077; mkdir "$B.new"; cd "$B.new"
    openssl req -x509 -newkey rsa:2048 -nodes -days 365 -keyout ca.key -out ca.pem -subj "/CN=ploceus builder authority" 2>/dev/null
    signed 365 daemon.pem daemon-key.pem buildkit $'subjectAltName=DNS:buildkit.ploceus-system,IP:127.0.0.1\nextendedKeyUsage=serverAuth'
    signed 365 cert.pem key.pem client extendedKeyUsage=clientAuth
    rm -f ca.key ca.srl request.csr extensions # without the key of the authority nobody can make more
  )
fi
# What the cluster has, or what was just made; else this checkout keeps what it had.
if usable "$B.new"; then rm -rf "$B"; mv "$B.new" "$B"; else rm -rf "$B.new"; fi
builder_secret() { # <namespace> <name> <certificate> <key>
  kubectl -n "$1" create secret generic "$2" --from-file=ca.pem="$B/ca.pem" --from-file=cert.pem="$B/$3" \
    --from-file=key.pem="$B/$4" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}
kubectl get namespace ploceus-system >/dev/null 2>&1 || kubectl create namespace ploceus-system >/dev/null
# The registry asks for a login, which the nodes, the builds and the admin have. .state/registry.json holds it, in the
# form of Docker's config.json. It goes by files and stdin, never as an argument of a command.
L=$S/registry.json
toolbox=alpine/k8s:1.34.1
( umask 077; kept ploceus-builds registry-login .dockerconfigjson "$L.new" ) # all checkouts take that of the cluster
if [ -s "$L.new" ]; then mv "$L.new" "$L"; else rm -f "$L.new"; fi
if [ ! -s "$L" ]; then
  ( umask 077; openssl rand -hex 24 | jq -R '{auths: {"registry.local:5000": {auth: ("ploceus:" + . | @base64)}}}' > "$L.new" )
  mv "$L.new" "$L"
fi
login() { jq -er ".auths[\"registry.local:5000\"].auth | $1" "$L"; }
# Built before the registry changes: deploys of what runs can fail from then until the chart is upgraded.
go build ${PLOCEUS_COVER:+-cover} -o ploceus ./cmd/ploceus   # with coverage in CI
CGO_ENABLED=0 GOOS=linux go build -o platform/ploceus-linux ./cmd/ploceus
# The stand-in for a provider of sign-in, which local/login.yaml runs. It checks nobody.
mkdir -p "$S/login"
CGO_ENABLED=0 GOOS=linux go build -o "$S/login/login" ./local/login/fakegithub

# The registry speaks TLS, with an authority of its own that the nodes, the builder and deploys check. Its key and
# certificate are in its container, in a folder that its config.yml names; the key of the authority is kept nowhere.
registry=registry.local:5000
config=/etc/docker/registry/config.yml
k3s=/etc/rancher/k3s
hosts=/var/lib/rancher/k3s/agent/etc/containerd/certs.d/$registry/hosts.toml
node() { docker exec -i ploceus-k3s sh -c "umask 077; $1"; }
replace() { node "mkdir -p ${1%/*} && cat > $1.new && mv $1.new $1"; }
header() { login '"Authorization = \"Basic \(.)\""'; }
# What the registry answers to who asks with these settings of curl, from stdin: 000 when it doesn't answer. The login
# goes over https only.
status() { # <http|https> [<file of the authority>]
  docker run --rm -i --network ploceus ${2:+-v "$2:/registry-ca.pem:ro"} "$toolbox" curl -s -m 5 ${2:+--cacert /registry-ca.pem} \
    -o /dev/null -w '%{http_code}' -K - "$1://$registry/v2/" || true
}
over_http() { status http </dev/null; }
without_login() { status https "$ca" </dev/null; }
# 404 when an open registry has no image yet. Without these types it says that of an OCI image that it has, too.
image_over_http() {
  docker run --rm --network ploceus "$toolbox" curl -s -m 5 -I -o /dev/null -w '%{http_code}' \
    -H "Accept: application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json" \
    "http://$registry/v2/ploceus/ploceus/manifests/dev" </dev/null || true
}
with_login() { login '"header = \"Authorization: Basic \(.)\""' | status https "$ca"; }
# No answer is asked again: a busy machine isn't a registry that says no.
asked() { # <over_http|image_over_http|without_login|with_login>
  local code
  for _ in 1 2 3 4 5; do code=$("$1"); [ "$code" = 000 ] || break; sleep 1; done
  echo "$code"
}
write_htpasswd() {
  login '@base64d | split(":")[1]' | docker run --rm -i "$toolbox" python3 -W ignore -c \
    'import crypt,sys; print("ploceus:"+crypt.crypt(sys.stdin.readline().strip(), crypt.mksalt(crypt.METHOD_BLOWFISH)))' > "$S/htpasswd"
  docker cp "$S/htpasswd" ploceus-registry:/etc/docker/registry/htpasswd
}
restart_with() { # <settings of the registry>
  docker cp "$1" ploceus-registry:$config
  docker restart ploceus-registry >/dev/null
  for _ in $(seq 30); do [ "$(over_http)" != 000 ] && return; sleep 1; done # over TLS it answers 400 to this
}
# "both" goes on to plain http, for as long as the registry may still speak that. The running containerd reads hosts.toml
# at each pull.
hosts_toml() { # <tls|both> <header over plain http, or empty>
  local auth; auth=$(header)
  printf 'server = "https://%s"\nca = "%s"\n' $registry $k3s/registry-ca.pem
  printf '[host."https://%s/v2"]\n  capabilities = ["pull", "resolve"]\n  ca = "%s"\n' $registry $k3s/registry-ca.pem
  printf '[host."https://%s/v2".header]\n  %s\n' $registry "$auth"
  [ "$1" = both ] || return 0
  printf '[host."http://%s/v2"]\n  capabilities = ["pull", "resolve"]\n' $registry
  [ -z "$2" ] || printf '[host."http://%s/v2".header]\n  %s\n' $registry "$2"
}
# k3s reads this one when it starts, instead of its registries.yaml. It gives an authority to every address with the
# host of its entry, so the way over plain http goes by the address of the registry.
registry_yaml() { # <tls|both>
  login '@base64d | split(":") as [$user, $password] | {username: $user, password: $password} as $auth |
    {mirrors: {"registry.local:5000": {endpoint: ["https://registry.local:5000"]}},
      configs: {"registry.local:5000": {auth: $auth, tls: {ca_file: "/etc/rancher/k3s/registry-ca.pem"}}}} |
    if "'"$1"'" == "both" then .mirrors["registry.local:5000"].endpoint += ["http://172.30.77.10:5000"] |
      .configs["172.30.77.10:5000"] = {auth: $auth} else . end'
}
# Never restart k3s here: that restarts every environment.
tell_node() { # <tls|both> <file of the authorities> <header over plain http, or empty>
  replace $k3s/registry-ca.pem < "$2"
  hosts_toml "$1" "$3" | replace $hosts
  registry_yaml "$1" | replace $k3s/registry.yaml
  echo "private-registry: $k3s/registry.yaml" | replace $k3s/config.yaml
}
# "not found" says that the registry answered: a new one has no image yet.
pulls() {
  said=$(docker exec ploceus-k3s crictl pull $registry/ploceus/ploceus:dev 2>&1 >/dev/null) && return
  grep -qE 'code = NotFound|: not found' <<<"$said"
}
without_tls() { awk '/^  tls:$/ {skip=1; next} skip && /^    / {next} {skip=0; print}' "$1"; }
lasts() { [ -s "$1" ] && openssl x509 -checkend 2592000 -noout -in "$1" >/dev/null 2>&1; }

new=$S/registry-tls.new # the only place on this machine that ever has the key
old_ca=$S/registry-ca.held.pem old_cert=$S/registry-ca.held-cert.pem new_ca=$S/registry-ca.new.pem both_ca=$S/registry-ca.both.pem
node_ca=$S/registry-ca.node.pem # what the node trusts now
rm -rf "$new" "$old_ca" "$old_cert"
said='' why='' absent='' stage='' # stage says what a run that fails has to put back
fail() { why=$1; exit 1; }
cleanup() {
  set +e
  rm -rf "$new"
  case $stage in
  node) # the running node reads the one, k3s at its next start the other
    node "for f in $hosts $k3s/config.yaml; do if [ -f \$f.before ]; then mv \$f.before \$f; else rm -f \$f; fi; done" </dev/null ;;
  switched) # first the node, which then pulls from the registry before and after
    tell_node "$ways" "$both_ca" "$plain_header"
    restart_with "$S/registry.before.yml" ;;
  esac
  if [ -n "$stage" ]; then
    [ -z "$said" ] || echo "$said" >&2
    echo "${why:-stopped on the way to TLS}: the registry is as before; run local/up.sh again" >&2
    exit 1
  fi
}
trap cleanup EXIT

# What is there is read, not remembered. Over plain http, without a login, a registry that speaks TLS answers 400.
docker exec ploceus-registry cat $config > "$S/registry.yml"
folder=$(awk '$1 == "certificate:" {sub("/[^/]*$", "", $2); print $2}' "$S/registry.yml")
if [ -n "$folder" ]; then
  docker exec ploceus-registry cat "$folder/ca.pem" > "$old_ca" || true
  docker exec ploceus-registry cat "$folder/cert.pem" > "$old_cert" || true
fi
plain=$(asked over_http)
serves=plain
if [ "$plain" = 400 ] || { [ "$plain" = 000 ] && [ -n "$folder" ]; }; then serves=tls; fi
ca=$old_ca switched=
if [ $serves = tls ] && lasts "$old_ca" && lasts "$old_cert" && [ "$(asked without_login)" != 000 ]; then switched=1; fi
# A starting k3s writes its own hosts.toml, or none, before its containerd answers. Written earlier, ours would be lost.
for _ in $(seq 60); do docker exec ploceus-k3s crictl info >/dev/null 2>&1 && break; sleep 1; done

if [ -n "$switched" ]; then
  tell_node tls "$old_ca" ""
else
  # The way over, so that every step pulls work: the node learns the authority, the registry changes, the node drops the
  # old way. A certificate that the registry doesn't use yet is kept.
  if [ $serves = tls ] || ! lasts "$old_ca" || ! lasts "$old_cert"; then
    ( umask 077; mkdir "$new"; cd "$new"
      openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -keyout ca.key -out ca.pem \
        -subj "/CN=ploceus registry authority $(openssl rand -hex 4)" 2>/dev/null
      signed 3650 cert.pem key.pem registry.local $'subjectAltName=DNS:registry.local\nextendedKeyUsage=serverAuth'
      rm -f ca.key ca.srl request.csr extensions
    )
    folder=/etc/docker/registry/tls-$(openssl x509 -noout -fingerprint -sha256 -in "$new/cert.pem" | cut -d= -f2 | tr -d : | cut -c1-16)
    docker cp "$new" "ploceus-registry:$folder"
    cp "$new/ca.pem" "$new_ca"
    rm -rf "$new"
  else
    cp "$old_ca" "$new_ca"
  fi
  ways=both plain_header=
  if [ $serves = tls ]; then # a renewal: the node trusts both authorities until the registry has the new certificate
    ways=tls
    # Of the node, not of config.yml: a run that was stopped can have left there one that isn't served yet.
    node "cat $k3s/registry-ca.pem 2>/dev/null" </dev/null > "$node_ca" || cp "$old_ca" "$node_ca"
    cat "$new_ca" "$node_ca" > "$both_ca"
    cp "$S/registry.yml" "$S/registry.before.yml"
  else
    cp "$new_ca" "$both_ca"
    without_tls "$S/registry.yml" > "$S/registry.before.yml"
    if [ "$plain" = 401 ]; then plain_header=$(header); fi
    # While the node knows both ways, containerd tells what went wrong on the other one instead of "not found". So a
    # registry without the image is asked itself, and the node pulls only when it knows one way.
    if [ "$(asked image_over_http)" = 404 ]; then absent=1; fi
  fi
  without_tls "$S/registry.yml" | awk -v d="$folder" '{print} /^http:$/ {printf "  tls:\n    certificate: %s/cert.pem\n    key: %s/key.pem\n", d, d}' > "$S/registry.tls.yml"

  node "for f in $hosts $k3s/config.yaml; do rm -f \$f.before; [ ! -f \$f ] || cp -p \$f \$f.before; done" </dev/null
  stage=node
  tell_node $ways "$both_ca" "$plain_header"
  [ -z "$plain_header" ] || write_htpasswd # it asks already: it takes this login without being asked over plain http
  # A registry that answers no way now, as with a certificate that has ended, leaves nothing to keep.
  if [ $serves = plain ] || [ "$(ca=$node_ca asked without_login)" != 000 ]; then
    [ -n "$absent" ] || pulls || fail "the node can't pull from the registry"
  fi
  stage=switched
  restart_with "$S/registry.tls.yml"
  ca=$new_ca
  [ "$(asked without_login)" != 000 ] || fail "the registry doesn't answer over TLS, see docker logs ploceus-registry"
  [ -z "$plain_header" ] || [ "$(asked with_login)" = 200 ] || fail "the registry doesn't take the login over TLS"
  [ -n "$absent" ] || pulls || fail "the node can't pull over TLS"
  tell_node tls "$new_ca" ""
  pulls || fail "the node can't pull over TLS only"
  stage=
fi
# An up.sh that knows plain http only writes login.yaml.new first: a folder there stops it before it changes anything.
node "rm -f $k3s/login.yaml $hosts.before $k3s/config.yaml.before
  [ -d $k3s/login.yaml.new ] || { rm -f $k3s/login.yaml.new && mkdir $k3s/login.yaml.new; }" </dev/null
cp "$ca" "$S/registry-ca.pem" # for deploys from this checkout, the chart and Helm
ca=$S/registry-ca.pem
# A registry that asks already has to take this login, or the build can't push. A new htpasswd counts at once.
if [ "$(asked without_login)" = 401 ] && [ "$(asked with_login)" != 200 ]; then write_htpasswd; fi
# The builder needs its Secret before it starts, and the chart is rendered with the certificate of the webhook.
builder_secret ploceus-system buildkit-tls daemon.pem daemon-key.pem
if [ ! -f "$S/tls.crt" ]; then
  openssl req -x509 -newkey rsa:2048 -nodes -days 365 -keyout "$S/tls.key" -out "$S/tls.crt" \
    -subj /CN=webhook.ploceus-system.svc -addext subjectAltName=DNS:webhook.ploceus-system.svc 2>/dev/null
fi
helm upgrade --install external-secrets external-secrets --repo https://charts.external-secrets.io --version 3.0.0 \
  -n external-secrets --create-namespace --set webhook.create=true --set concurrent=5 --wait --timeout 4m >/dev/null &
eso=$!
# The builder first: it builds the image that the rest of the chart needs.
./local/chart.sh template --show-only templates/storage.yaml --show-only templates/builder.yaml | kubectl apply -f - >/dev/null
kubectl -n ploceus-system rollout status statefulset/buildkit --timeout=180s

export BUILDX_CONFIG=$S/buildx
# Made again each time: it holds where the certificates are, and a checkout can move.
docker buildx rm ploceus-tls >/dev/null 2>&1 || true
docker buildx create --name ploceus-tls --driver remote --driver-opt "cacert=$B/ca.pem" --driver-opt "cert=$B/cert.pem" \
  --driver-opt "key=$B/key.pem" tcp://127.0.0.1:18034 >/dev/null
DOCKER_AUTH_CONFIG=$(cat "$L") docker buildx --builder ploceus-tls build platform --provenance=false --metadata-file "$S/image.json" \
  --output type=image,push=true,name=registry.local:5000/ploceus/ploceus:dev --progress=quiet

DOCKER_AUTH_CONFIG=$(cat "$L") docker buildx --builder ploceus-tls build "$S/login" -f local/login/Dockerfile --provenance=false \
  --output type=image,push=true,name=registry.local:5000/ploceus/login:dev --progress=quiet

# Right before an upgrade of the chart, and only then: the certificate of the webhook goes with its caBundle, or the
# cluster refuses every new pod. So a run that stops earlier leaves the webhook as it is.
ready_for_chart() {
  # Killed halfway, Helm refuses every next run. This removes only its note, no object.
  kubectl -n ploceus-system delete secret -l 'owner=helm,name=ploceus,status in (pending-install,pending-upgrade,pending-rollback)' >/dev/null
  kubectl -n ploceus-system create secret tls webhook-tls --cert="$S/tls.crt" --key="$S/tls.key" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}
# An address that is open stays so only while Traefik says who asks.
says_who() {
  local parts
  traefik_is_local && return
  parts=$(address_parts) || parts=unknown # then it may be open
  if [ -n "$parts" ]; then
    close_address
    echo "The address of the server is closed now, as Traefik doesn't say who asks." >&2
    points=$(pointing)
    if [ "$points" = stand-in ]; then # only then setting_back upgrades the chart
      ready_for_chart
      setting_back "$points"
    fi
  fi
  exit 1
}
traefik_settings
says_who

# A setting of the sign-in settings of elsewhere, which pointing left in .state/login-values.yaml.
setting() { sed -n "s/^  $1:[[:space:]]*//p" "$S/login-values.yaml" | tr -d "\"'" | sed 's|/*$||'; }
# Without PLOCEUS_STAND_IN the stand-in goes. Its settings go last: a run that is stopped before reads "stand-in" again,
# and the next one does all of this again. sign-in.sh can run meanwhile, so both are read right before they go.
remove_stand_in() {
  local secret back
  close_address
  # The Secret first: sign-in.sh sets the settings before it, so a new one is never judged by the settings of before.
  secret=$(secret_object)
  points=$(pointing)
  if [ "$points" = stand-in ]; then
    has=$(secret_class "$secret")
    case $has in stand-in | old)
      # Only the one that was judged: the API server refuses to delete one that was made or changed since.
      printf '%s\n' "$secret" | jq '{apiVersion: "v1", kind: "DeleteOptions", preconditions: (.metadata | {uid, resourceVersion})}' |
        kubectl delete --raw /api/v1/namespaces/ploceus-system/secrets/ploceus-login -f - >/dev/null ||
        { echo "the client secret of the cluster changed while this ran, or can't be deleted: run local/up.sh again" >&2; exit 1; }
      ;;
    esac
    kubectl delete -f local/login.yaml --ignore-not-found >/dev/null
    rm -f "$S/stand-in-word"
  fi
  ready_for_chart
  [ "$points" != stand-in ] || points=$(pointing)
  if [ "$points" != stand-in ]; then
    echo "The sign-in settings were changed while this ran, and stay as they are."
    keep_secret
    ./local/chart.sh upgrade >/dev/null
    has=$(client_secret)
    return
  fi
  echo 'login: {}' > "$S/no-sign-in.yaml"
  ./local/chart.sh upgrade --login .state/no-sign-in.yaml >/dev/null
  restart_server
  points=off
  keep_secret
  has=$(client_secret)
  back="PLOCEUS_STAND_IN=1 local/up.sh brings it back."
  [ "$has" != other ] || back="To bring it back, run local/sign-in.sh stand-in, which first says how to remove the client secret that stays."
  echo "Sign-in through the stand-in is off and the stand-in is removed; who was in the list of people stays in it. $back"
}
# Sign-in: the settings that another provider has stay. Read again, as the builds took a while. The stand-in's client
# secret is made when the cluster has none, before the server starts.
points=$(pointing)
has=$(client_secret)
may_stand_in "$points" "$has"
if [ "$points" != stand-in ] || [ -n "$wants_stand_in" ]; then
  [ -z "$wants_stand_in" ] || stand_in_secret
  keep_secret
  # Read again right before the settings are written: sign-in.sh can have set others, also those of the stand-in.
  points=$(pointing)
  has=$(client_secret)
  may_stand_in "$points" "$has"
fi
if [ "$points" = stand-in ] && [ -z "$wants_stand_in" ]; then
  remove_stand_in
else
  ready_for_chart
  if [ "$points" = off ] && [ -n "$wants_stand_in" ]; then
    ./local/chart.sh upgrade --login local/stand-in.yaml >/dev/null
    points=stand-in
  else
    ./local/chart.sh upgrade >/dev/null
  fi
fi
# Of an older up.sh, which kept the secret in a file.
! grep -qxE '[0-9a-f]{48}' "$S/login-secret" 2>/dev/null || rm -f "$S/login-secret"
server_reads_secret
# An account there that isn't a person's opens nothing: it goes, and with it the keys in the files that hold its token.
accounts=$(kubectl -n ploceus-people get serviceaccounts -o name)
for account in $accounts; do
  case ${account#serviceaccount/} in
  default | person-*) ;;
  *) kubectl -n ploceus-people delete "$account" >/dev/null
    echo "removed the account ${account#serviceaccount/} of an invitation" ;;
  esac
done
if [ "$points" = stand-in ]; then
  # The first admin of the stand-in: sign in there as alice, number 1001. The chart made the namespace of the people.
  if ! said=$(PLOCEUS_HOME=$S ./ploceus people add alice --id 1001 --issuer http://login.ploceus.localhost:18088 --admin --yes 2>&1 >/dev/null); then
    echo "$said" >&2
    grep -q ' is blocked since ' <<<"$said" || exit 1
    echo "going on: alice stays blocked" >&2
  fi
  stand_in
  if [ "$has" = other ]; then
    echo "sign-in is off: the settings are the stand-in's and the client secret of the cluster isn't, which is never removed for you; if it may go, run
$(remove_secret)
and PLOCEUS_STAND_IN=1 local/up.sh again" >&2
  fi
elif [ "$points" = off ]; then
  if [ "$has" = other ] || [ "$has" = old ]; then
    echo "The cluster has a client secret and no sign-in settings for it. It stays."
  fi
else
  # The provider of the settings, as the list of people writes it, and the command that makes its first admin.
  issuer=$(setting issuer)
  [ -n "$issuer" ] || issuer=$(setting authorize | sed 's|^\([a-z]*://[^/]*\).*|\1|')
  issuer=${issuer:-https://github.com}
  admin=$(has_admin "$issuer")
  if [ "$admin" = unknown ]; then
    echo "the list of people can't be read, so whether there is a global admin isn't known: ./ploceus people" >&2
  elif [ "$admin" = no ]; then
    add="./ploceus people add <name> --admin"
    [ "$issuer" = https://github.com ] || add="./ploceus people add <name> --id <number or sub> --issuer '$issuer' --admin"
    echo "No global admin yet; make the first one with: $add"
  fi
fi
# A StatefulSet doesn't replace a pod that never got ready, not even with a good image. Only that pod is deleted.
server() { kubectl -n ploceus-system get "$1" -o jsonpath="$2"; }
for _ in $(seq 30); do # until the revision is that of this upgrade
  [ "$(server sts/server '{.status.observedGeneration}')" = "$(server sts/server '{.metadata.generation}')" ] && break
  sleep 1
done
if [ "$(server pod/server-0 '{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = False ] &&
  [ "$(server pod/server-0 '{.metadata.labels.controller-revision-hash}')" != "$(server sts/server '{.status.updateRevision}')" ]; then
  kubectl -n ploceus-system delete pod server-0 --ignore-not-found --wait=false >/dev/null
fi
builder_secret ploceus-builds builder-client cert.pem key.pem
kubectl -n ploceus-builds create secret generic registry-login --type=kubernetes.io/dockerconfigjson \
  --from-file=.dockerconfigjson="$L" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
wait $eso
kubectl apply -f local/vault.yaml >/dev/null
kubectl -n ploceus-system rollout status deployment/webhook --timeout=120s
kubectl -n ploceus-system rollout status deployment/waker --timeout=60s >/dev/null
kubectl -n ploceus-system rollout status statefulset/server --timeout=120s >/dev/null

# Last: from here on the registry asks. Its images are in a volume of its container, which is never made again.
docker exec ploceus-registry cat $config > "$S/registry.yml"
sed '/^auth:/,$d' "$S/registry.yml" > "$S/registry.open.yml"
{ cat "$S/registry.open.yml"; printf 'auth:\n  htpasswd: {realm: ploceus, path: /etc/docker/registry/htpasswd}\n'; } > "$S/registry.login.yml"
mine= # set once this run locked the registry, or the node refused its login: only then is it opened again
give_up() { # <why>
  trap - EXIT
  [ -z "$mine" ] || restart_with "$S/registry.open.yml"
  case $(asked without_login) in
  401) state="the registry asks for a login" ;;
  200) state="the registry is open, without a login" ;;
  *) state="the registry doesn't answer, see docker logs ploceus-registry" ;;
  esac
  echo "$1: $state; run local/up.sh again" >&2
  exit 1
}
trap 'give_up "stopped before the node was seen to take the login"' EXIT
if [ "$(asked without_login)" = 200 ]; then mine=1; write_htpasswd; restart_with "$S/registry.login.yml"; fi
[ "$(asked without_login) $(asked with_login)" = "401 200" ] || give_up "the registry doesn't ask for the login and take it"
if ! said=$(docker exec ploceus-k3s crictl pull registry.local:5000/ploceus/ploceus:dev 2>&1 >/dev/null); then
  echo "$said" >&2
  if grep -qiE 'unauthorized|authorization failed|no basic auth' <<<"$said"; then
    mine=1
    give_up "the running node doesn't take the login of the registry"
  fi
  give_up "the node can't pull from the registry"
fi
trap - EXIT
./local/publish-infra.sh demo 1.4.0 # pushes with the login
says_who
echo "Ploceus is up: http://<name>-<namespace>.ploceus.localhost:18088"

# The address of the server: http://ui.ploceus.localhost:18088/, open only while nothing is in the way. The server is
# ready by now, so every policy refused what it was asked to, and Traefik says who asks.
in_the_way() { # prints why the address can't be open, or nothing
  local said address secret
  if [ "$points" = off ]; then
    echo "sign-in is off"
  elif [ "$points" != stand-in ]; then
    address=$(setting address)
    [ "$address" = "$page_address" ] || echo "the settings of sign-in give the page the address ${address:-none}, and local/address.yaml opens only $page_address"
    secret=$(client_secret 2>/dev/null) || echo "can't read the Secret ploceus-login of the cluster, so whether the server signs anybody in isn't known"
    case $secret in
    none | stand-in) echo "the server signs nobody in: the cluster has no client secret of the provider" ;;
    empty) echo "the server signs nobody in: the client secret of the cluster is empty; for a GitHub App: local/sign-in.sh github <client ID> [organisation]" ;;
    esac
  elif [ "$has" = other ]; then
    echo "the server signs nobody in: the client secret of the cluster isn't the stand-in's"
  fi
  [ -z "$way_round" ] || echo "$way_round"
  if [ -n "$PLOCEUS_MACHINE" ]; then
    if ! said=$(machine_address 2>/dev/null); then
      echo "can't read the ConfigMap server-deploys of the cluster, so whether network.machine is in force isn't known"
    elif [ "$said" != "$PLOCEUS_MACHINE" ]; then
      echo "network.machine of the chart isn't $PLOCEUS_MACHINE, so pods may reach the page by way of this machine"
    fi
  fi
  # The server that just started writes its policy into the environments that lack it: that takes a round of its loop.
  local end=$((SECONDS + 60))
  until said=$(PLOCEUS_HOME=$S ./ploceus server check "$page_address" 2>&1); do
    [[ $said == *"NetworkPolicy ploceus-machine"* ]] && [ $SECONDS -lt $end ] || { echo "${said:-ploceus server check failed}"; break; }
    sleep 3
  done
}
# The settings are mounted in the server, which sees a change a while after it was made.
answers() {
  local code end=$((SECONDS + 60)) _
  for _ in $(seq 60); do
    code=$(curl -s -o /dev/null -w '%{http_code}' -m 2 -H "Host: ${page_address#http://}" http://127.0.0.1:18088/ || true)
    [ "$code" != 200 ] || return 0
    [ $SECONDS -lt $end ] || break
    sleep 1
  done
  return 1
}
was=$(address_is_open 2>/dev/null) || was=unknown
way=$(in_the_way)
[ "$was" != unknown ] || way="can't read whether the address of the server is open${way:+
$way}"
if [ -n "$way" ]; then
  parts=$(address_parts 2>/dev/null) || parts=unknown # then it may be open
  [ -z "$parts" ] || close_address
  if [ "$was" != no ]; then
    state="was open and is closed now"
    [ "$was" = yes ] || state="is closed now"
    echo "The address $page_address $state, as this is in the way of it:
$way" >&2
    [ -z "$parts" ] || setting_back "$points"
    exit 1
  fi
  again=local/up.sh
  [ "$points" != stand-in ] || again="PLOCEUS_STAND_IN=1 local/up.sh"
  echo "The address $page_address stays closed until this is solved and $again ran again:
$way"
  if [ "$points" = off ]; then
    echo "To sign in with GitHub, make an app as in \"A GitHub App of your own\" in docs/guide.md, then run:
  local/sign-in.sh github <client ID>
  local/up.sh
Until then ./ploceus ui shows the environments."
  elif [ "$points" = stand-in ] && [ "$has" = other ]; then
    echo "Until then nobody gets in, as sign-in is off with that client secret."
  elif [ "$points" = stand-in ]; then
    echo "Until then who has the key of a cluster admin gets in, with: ./ploceus ui --cluster"
  else
    echo "Until then nobody gets in, as the page answers only at its own address."
  fi
  [ -z "$parts" ] || setting_back "$points"
else
  if [ "$was" = no ] && [ "$points" = stand-in ]; then
    PLOCEUS_ADDRESS=$page_address ./local/chart.sh upgrade >/dev/null
    restart_server
  fi
  kubectl apply -f local/address.yaml >/dev/null
  if ! answers; then
    close_address
    echo "The address $page_address didn't answer within a minute and is closed again; see kubectl --kubeconfig .state/admin.yaml -n ploceus-system logs server-0" >&2
    setting_back "$points"
    exit 1
  fi
  echo "The page of the server is at $page_address/ and ploceus login signs in there."
fi
