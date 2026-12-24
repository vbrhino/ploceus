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
docker inspect ploceus-k3s >/dev/null 2>&1 ||
  docker run -d --name ploceus-k3s --hostname ploceus-k3s --network ploceus --privileged --memory "${PLOCEUS_K3S_MEMORY:-3g}" \
    -p 127.0.0.1:16443:6443 -p 127.0.0.1:18088:80 -p 127.0.0.1:18034:31234 \
    -v "$PWD/local/registries.yaml:/etc/rancher/k3s/registries.yaml:ro" \
    rancher/k3s:v1.34.1-k3s1 server --tls-san 127.0.0.1 --tls-san ploceus-k3s >/dev/null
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
kubectl create namespace ploceus-system --dry-run=client -o yaml | kubectl apply -f - >/dev/null
builder_secret ploceus-system buildkit-tls daemon.pem daemon-key.pem
# The builder reads its certificates when it starts: other ones give a new pod.
sed "s#BUILDER_CERTIFICATE#$(openssl x509 -noout -fingerprint -sha256 -in "$B/daemon.pem" | cut -d= -f2)#" platform/base.yaml |
  kubectl apply -f - >/dev/null
helm upgrade --install external-secrets external-secrets --repo https://charts.external-secrets.io --version 3.0.0 \
  -n external-secrets --create-namespace --set webhook.create=true --set concurrent=5 --wait --timeout 4m >/dev/null &
eso=$!
kubectl -n ploceus-system rollout status statefulset/buildkit --timeout=180s

go build ${PLOCEUS_COVER:+-cover} -o ploceus ./cmd/ploceus   # with coverage in CI
CGO_ENABLED=0 GOOS=linux go build -o platform/ploceus-linux ./cmd/ploceus
export BUILDX_CONFIG=$S/buildx
# Made again each time: it holds where the certificates are, and a checkout can move.
docker buildx rm ploceus-tls >/dev/null 2>&1 || true
docker buildx create --name ploceus-tls --driver remote --driver-opt "cacert=$B/ca.pem" --driver-opt "cert=$B/cert.pem" \
  --driver-opt "key=$B/key.pem" tcp://127.0.0.1:18034 >/dev/null
docker buildx --builder ploceus-tls build platform --provenance=false --metadata-file "$S/image.json" \
  --output type=image,push=true,name=registry.local:5000/ploceus/ploceus:dev --progress=quiet
image=registry.local:5000/ploceus/ploceus@$(jq -r '."containerimage.digest"' "$S/image.json")

if [ ! -f "$S/tls.crt" ]; then
  openssl req -x509 -newkey rsa:2048 -nodes -days 365 -keyout "$S/tls.key" -out "$S/tls.crt" \
    -subj /CN=webhook.ploceus-system.svc -addext subjectAltName=DNS:webhook.ploceus-system.svc 2>/dev/null
fi
kubectl -n ploceus-system create secret tls webhook-tls --cert="$S/tls.crt" --key="$S/tls.key" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sed "s#PLOCEUS_IMAGE#$image#; s#CA_BUNDLE#$(base64 < "$S/tls.crt" | tr -d '\n')#" platform/ploceus.yaml | kubectl apply -f - >/dev/null
# The settings of the server, for the variables of new environments. It reads them when it starts.
config() { # <namespace>
  kubectl -n "$1" create configmap ploceus-config --from-literal=config.yaml=$'secretStore: demo-vault\nvariables: {DEMO_TOKEN: demo-token}\n' \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}
config ploceus-system
# What its deploys need: buildctl comes with the image of the builder, and their pods have to be told the registry's name.
kubectl -n ploceus-system create configmap server-deploys --from-literal=PLOCEUS_BUILDCTL_IMAGE="$(grep -oE 'moby/buildkit:v[0-9.]+' platform/base.yaml)" \
  --from-literal=PLOCEUS_HOST_ALIASES='[{"ip":"172.30.77.10","hostnames":["registry.local"]}]' --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sed "s#PLOCEUS_IMAGE#$image#" platform/server.yaml | kubectl apply -f - >/dev/null
sed "s#POD_CIDR#10.42.0.0/16#" platform/builds.yaml | kubectl apply -f - >/dev/null   # the pods of k3s
builder_secret ploceus-builds builder-client cert.pem key.pem
config ploceus-builds   # for the pods of its deploys
wait $eso
kubectl apply -f platform/vault.yaml >/dev/null
kubectl -n ploceus-system rollout status deployment/webhook --timeout=120s
kubectl -n ploceus-system rollout status deployment/waker --timeout=60s >/dev/null
kubectl -n ploceus-system rollout status statefulset/server --timeout=60s >/dev/null
./local/publish-infra.sh demo 1.4.0
echo "Ploceus is up: http://<name>-<namespace>.ploceus.localhost:18088"
