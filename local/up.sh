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

kubectl apply -f platform/base.yaml >/dev/null
helm upgrade --install external-secrets external-secrets --repo https://charts.external-secrets.io --version 3.0.0 \
  -n external-secrets --create-namespace --set webhook.create=true --set concurrent=5 --wait --timeout 4m >/dev/null &
eso=$!
kubectl -n ploceus-system rollout status statefulset/buildkit --timeout=180s

go build ${PLOCEUS_COVER:+-cover} -o ploceus ./cmd/ploceus   # with coverage in CI
CGO_ENABLED=0 GOOS=linux go build -o platform/ploceus-linux ./cmd/ploceus
export BUILDX_CONFIG=$S/buildx
docker buildx inspect ploceus >/dev/null 2>&1 || docker buildx create --name ploceus --driver remote tcp://127.0.0.1:18034 >/dev/null
docker buildx --builder ploceus build platform --provenance=false --metadata-file "$S/image.json" \
  --output type=image,push=true,name=registry.local:5000/ploceus/ploceus:dev --progress=quiet
image=registry.local:5000/ploceus/ploceus@$(jq -r '."containerimage.digest"' "$S/image.json")

if [ ! -f "$S/tls.crt" ]; then
  openssl req -x509 -newkey rsa:2048 -nodes -days 365 -keyout "$S/tls.key" -out "$S/tls.crt" \
    -subj /CN=webhook.ploceus-system.svc -addext subjectAltName=DNS:webhook.ploceus-system.svc 2>/dev/null
fi
kubectl -n ploceus-system create secret tls webhook-tls --cert="$S/tls.crt" --key="$S/tls.key" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sed "s#PLOCEUS_IMAGE#$image#; s#CA_BUNDLE#$(base64 < "$S/tls.crt" | tr -d '\n')#" platform/ploceus.yaml | kubectl apply -f - >/dev/null
# The settings of the server, for the variables of new environments. It reads them when it starts.
kubectl -n ploceus-system create configmap ploceus-config --from-literal=config.yaml=$'secretStore: demo-vault\nvariables: {DEMO_TOKEN: demo-token}\n' \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sed "s#PLOCEUS_IMAGE#$image#" platform/server.yaml | kubectl apply -f - >/dev/null
sed "s#POD_CIDR#10.42.0.0/16#" platform/builds.yaml | kubectl apply -f - >/dev/null   # the pods of k3s
wait $eso
kubectl apply -f platform/vault.yaml >/dev/null
kubectl -n ploceus-system rollout status deployment/webhook --timeout=120s
kubectl -n ploceus-system rollout status deployment/waker --timeout=60s >/dev/null
kubectl -n ploceus-system rollout status statefulset/server --timeout=60s >/dev/null
./local/publish-infra.sh demo 1.4.0
echo "Ploceus is up: http://<name>-<namespace>.ploceus.localhost:18088"
