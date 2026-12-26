#!/usr/bin/env bash
# Removes only what up.sh created.
set -euo pipefail
cd "$(dirname "$0")/.."
docker rm -f -v ploceus-k3s ploceus-registry >/dev/null
docker network rm ploceus >/dev/null
rm -f .state/*.yaml .state/*.yml .state/*.json .state/htpasswd .state/stand-in-word .state/tls.key .state/tls.crt .state/registry-ca*.pem
rm -rf .state/builder .state/builder.new .state/registry-tls.new
