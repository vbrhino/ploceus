#!/usr/bin/env bash
# Local stand-ins: k3s for the cluster, registry:2, External Secrets with a fake provider, local-path volumes.
set -euo pipefail
cd "$(dirname "$0")/.."
unset HTTPS_PROXY HTTP_PROXY ALL_PROXY
S=$PWD/.state; mkdir -p "$S"; chmod 700 "$S"
export KUBECONFIG=$S/admin.yaml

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

# The builder answers only who has a certificate of its authority. A checkout takes the ones that the cluster has, so that
# all can build. Others are made when there are none, or a month before they end: the authority ends first.
B=$S/builder
usable() { # <folder>
  local f
  for f in ca.pem daemon.pem daemon-key.pem cert.pem key.pem; do [ -s "$1/$f" ] || return 1; done
  for f in daemon.pem cert.pem; do openssl verify -CAfile "$1/ca.pem" "$1/$f" >/dev/null 2>&1 || return 1; done
  openssl x509 -checkend 2592000 -noout -in "$1/ca.pem" >/dev/null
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
    signed() { # <certificate> <key> <name> <extensions>
      openssl req -new -newkey rsa:2048 -nodes -keyout "$2" -out request.csr -subj "/CN=$3" 2>/dev/null
      printf '%s\n' basicConstraints=CA:FALSE "$4" > extensions
      openssl x509 -req -in request.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 365 -extfile extensions -out "$1" 2>/dev/null
    }
    signed daemon.pem daemon-key.pem buildkit $'subjectAltName=DNS:buildkit.ploceus-system,IP:127.0.0.1\nextendedKeyUsage=serverAuth'
    signed cert.pem key.pem client extendedKeyUsage=clientAuth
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
# The node first, or every pull fails as soon as the registry asks. A running k3s sends the header of hosts.toml with
# each pull and reads its own file only when it starts. Never restart it here: that restarts every environment.
node() { docker exec -i ploceus-k3s sh -c "umask 077; $1"; }
replace() { node "cat > $1.new && mv $1.new $1"; }
login '@base64d | split(":") as [$user, $password] | {mirrors: {"registry.local:5000": {endpoint: ["http://registry.local:5000"]}},
  configs: {"registry.local:5000": {auth: {username: $user, password: $password}}}}' | replace /etc/rancher/k3s/login.yaml
echo 'private-registry: /etc/rancher/k3s/login.yaml' | replace /etc/rancher/k3s/config.yaml
hosts=/var/lib/rancher/k3s/agent/etc/containerd/certs.d/registry.local:5000/hosts.toml
for _ in $(seq 60); do docker exec ploceus-k3s test -f "$hosts" && break; sleep 1; done # a new k3s writes it late
login '"[host.\"http://registry.local:5000/v2\".header]\n  Authorization = \"Basic \(.)\""' |
  node 'f=/var/lib/rancher/k3s/agent/etc/containerd/certs.d/registry.local:5000/hosts.toml
    { sed "/^\[host\.\"http:\/\/registry\.local:5000\/v2\"\.header\]/,\$d" "$f" && cat; } > "$f.new" && mv "$f.new" "$f"'
# What the registry answers to who asks with these settings of curl, from stdin: 000 when it doesn't answer.
status() { docker run --rm -i --network ploceus "$toolbox" curl -s -m 5 -o /dev/null -w '%{http_code}' -K - http://registry.local:5000/v2/ || true; }
without_login() { status </dev/null; }
with_login() { login '"header = \"Authorization: Basic \(.)\""' | status; }
# No answer is asked again: a busy machine isn't a registry that says no.
asked() { # <without_login|with_login>
  local code
  for _ in 1 2 3 4 5; do code=$("$1"); [ "$code" = 000 ] || break; sleep 1; done
  echo "$code"
}
write_htpasswd() {
  login '@base64d | split(":")[1]' | docker run --rm -i "$toolbox" python3 -W ignore -c \
    'import crypt,sys; print("ploceus:"+crypt.crypt(sys.stdin.readline().strip(), crypt.mksalt(crypt.METHOD_BLOWFISH)))' > "$S/htpasswd"
  docker cp "$S/htpasswd" ploceus-registry:/etc/docker/registry/htpasswd
}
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

go build ${PLOCEUS_COVER:+-cover} -o ploceus ./cmd/ploceus   # with coverage in CI
CGO_ENABLED=0 GOOS=linux go build -o platform/ploceus-linux ./cmd/ploceus
export BUILDX_CONFIG=$S/buildx
# Made again each time: it holds where the certificates are, and a checkout can move.
docker buildx rm ploceus-tls >/dev/null 2>&1 || true
docker buildx create --name ploceus-tls --driver remote --driver-opt "cacert=$B/ca.pem" --driver-opt "cert=$B/cert.pem" \
  --driver-opt "key=$B/key.pem" tcp://127.0.0.1:18034 >/dev/null
# A registry that asks already has to take this login, or the build can't push. A new htpasswd counts at once.
if [ "$(asked without_login)" = 401 ] && [ "$(asked with_login)" != 200 ]; then write_htpasswd; fi
DOCKER_AUTH_CONFIG=$(cat "$L") docker buildx --builder ploceus-tls build platform --provenance=false --metadata-file "$S/image.json" \
  --output type=image,push=true,name=registry.local:5000/ploceus/ploceus:dev --progress=quiet

# The stand-in for a provider of sign-in, which local/login.yaml runs. It checks nobody.
mkdir -p "$S/login"
CGO_ENABLED=0 GOOS=linux go build -o "$S/login/login" ./local/login/fakegithub
DOCKER_AUTH_CONFIG=$(cat "$L") docker buildx --builder ploceus-tls build "$S/login" -f local/login/Dockerfile --provenance=false \
  --output type=image,push=true,name=registry.local:5000/ploceus/login:dev --progress=quiet

# Killed halfway, Helm refuses every next run. This removes only its note, no object.
kubectl -n ploceus-system delete secret -l 'owner=helm,name=ploceus,status in (pending-install,pending-upgrade,pending-rollback)' >/dev/null
# With the caBundle, not before the build: a run that stops there leaves the webhook as it is.
kubectl -n ploceus-system create secret tls webhook-tls --cert="$S/tls.crt" --key="$S/tls.key" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# The client secret of the sign-in, before the server starts. The stand-in takes any.
[ -s "$S/login-secret" ] || ( umask 077; openssl rand -hex 24 > "$S/login-secret" )
kubectl -n ploceus-system create secret generic ploceus-login --from-file=client-secret="$S/login-secret" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
./local/chart.sh upgrade >/dev/null
# The first admin of the stand-in: sign in there as alice, number 1001. The chart made the namespace of the people.
if ! said=$(PLOCEUS_HOME=$S ./ploceus people add alice --id 1001 --issuer http://login.ploceus.localhost:18088 --admin --yes 2>&1 >/dev/null); then
  echo "$said" >&2
  grep -q ' is blocked since ' <<<"$said" || exit 1
  echo "going on: alice stays blocked" >&2
fi
kubectl apply -f local/login.yaml >/dev/null
kubectl -n ploceus-login rollout restart deployment/login >/dev/null # the tag stays, the image doesn't
kubectl -n ploceus-login rollout status deployment/login --timeout=120s >/dev/null
# A StatefulSet doesn't replace a pod that never got ready, not even with a good image. Only that pod is deleted.
server() { kubectl -n ploceus-system get "$1" -o jsonpath="$2"; }
for _ in $(seq 30); do # until the revision is that of this upgrade
  [ "$(server sts/server '{.status.observedGeneration}')" = "$(server sts/server '{.metadata.generation}')" ] && break
  sleep 1
done
if [ "$(server pod/server-0 '{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = False ] &&
  [ "$(server pod/server-0 '{.metadata.labels.controller-revision-hash}')" != "$(server sts/server '{.status.updateRevision}')" ]; then
  kubectl -n ploceus-system delete pod server-0 --wait=false >/dev/null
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
config=/etc/docker/registry/config.yml
docker exec ploceus-registry cat $config > "$S/registry.yml"
sed '/^auth:/,$d' "$S/registry.yml" > "$S/registry.open.yml"
{ cat "$S/registry.open.yml"; printf 'auth:\n  htpasswd: {realm: ploceus, path: /etc/docker/registry/htpasswd}\n'; } > "$S/registry.login.yml"
restart_with() { # <settings of the registry>
  docker cp "$1" ploceus-registry:$config
  docker restart ploceus-registry >/dev/null
  for _ in $(seq 30); do [ "$(without_login)" != 000 ] && return; sleep 1; done
}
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
echo "Ploceus is up: http://<name>-<namespace>.ploceus.localhost:18088"
