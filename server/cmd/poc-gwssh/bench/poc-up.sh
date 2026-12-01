#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
export KUBECONFIG="$HOME/.kube/mattox/a1-ops-prd"
K="kubectl --context a1-ops-prd"
NS=kubetty-poc-gwssh

$K get ns $NS >/dev/null 2>&1 || $K create ns $NS
$K -n kubetty-projects-dev get secret harbor-supporttools -o json | python3 -c '
import json, sys
s = json.load(sys.stdin)
s["metadata"] = {"name": s["metadata"]["name"], "namespace": "kubetty-poc-gwssh"}
json.dump(s, sys.stdout)' | $K apply -f - >/dev/null
[ -f pod.json ] || $K -n kubetty-projects-dev get deploy kubetty-project-test-project -o json | python3 mkpod.py > pod.json
$K apply -f pod.json
$K -n $NS rollout status deploy/poc-gwssh --timeout=300s

unit=poc-gwssh-server-$(date +%s)
MEM=2G CPU=400% ~/work/kubetty/project-management/run-capped.sh poc-gwssh "$unit" "$PWD/poc-gwssh" \
  -kubeconfig "$KUBECONFIG" -context a1-ops-prd \
  -host-key "$PWD/gwssh_host_ed25519" -authorized-keys "$PWD/authorized_keys" ${AS:+-as "$AS"}
echo "server unit: $unit (127.0.0.1:2222)"
