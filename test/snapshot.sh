#!/usr/bin/env bash
# snapshot.sh   prints what an upgrade of Ploceus must leave alone. Compare before and after. It only reads.
set -euo pipefail
cd "$(dirname "$0")/.."
export KUBECONFIG=$PWD/.state/admin.yaml
environments=$(kubectl get ns -l ploceus.dev/env=true -o jsonpath='{.items[*].metadata.name}')
for ns in $environments ploceus-shared; do
  # A Deployment gets a new generation from an annotation too, such as the memory that the waker measured; a new revision
  # only from a change of its pods.
  kubectl -n "$ns" get deploy,sts,svc,ingress,pvc,cm,secret,sa,rolebinding,quota,limits,netpol -o json |
    jq -r '.items[]|(if .kind == "Deployment" then .metadata.annotations["deployment.kubernetes.io/revision"] else .metadata.generation end) as $version |
      "\(.metadata.namespace) \(.kind)/\(.metadata.name) \(.metadata.uid) \($version // "") \(.spec.replicas // "")"'
  kubectl -n "$ns" get pods -o json | jq -r '.items[]|"\(.metadata.namespace) Pod/\(.metadata.name) \(.metadata.uid) restarts=\([.status.containerStatuses[]?.restartCount]|add)"'
done | sort
kubectl get ns,sc -o json | jq -r '.items[]|"\(.kind)/\(.metadata.name) \(.metadata.uid)"'
kubectl -n ploceus-system get deploy,sts,cronjob,svc,pvc -o json | jq -r '.items[]|"\(.kind)/\(.metadata.name) \(.metadata.uid) \(.metadata.generation // "")"'
kubectl -n ploceus-system get pod buildkit-0 -o jsonpath='builder {.metadata.uid} {.metadata.annotations.ploceus\.dev/settings}{"\n"}'
kubectl -n ploceus-system get cm -o json | jq -r '.items[]|select(.metadata.name|test("^ploceus-(policy|catalog|audit)"))|"\(.metadata.name) \(.data // {}|keys|length) \(if .metadata.name|test("audit") then "" else .data end)"'
# Who may what, as it is kept: sessions come and go.
kubectl -n ploceus-people get cm -o json | jq -r '.items[]|"ploceus-people \(.metadata.name) \(.data // {}|del(.sessions)|to_entries|sort_by(.key))"' | sort
