#!/usr/bin/env bash
set -uo pipefail
export KUBECONFIG="$HOME/.kube/mattox/a1-ops-prd"
for u in $(systemctl --user list-units --plain --no-legend 'poc-gwssh-server-*' | awk '{print $1}'); do
  systemctl --user stop "$u"
done
kubectl --context a1-ops-prd delete ns kubetty-poc-gwssh --ignore-not-found --wait=true
