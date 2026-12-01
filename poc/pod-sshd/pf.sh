#!/bin/bash
# (Re)starts kubectl port-forward 127.0.0.1:2223 -> pod :22, the stand-in for the gateway's pods/portforward relay.
set -euo pipefail
runs=$HOME/work/kubetty/project-management/runs
for u in $(systemctl --user list-units --plain --no-legend 'poc-sshd-pf-*' | awk '{print $1}'); do
  systemctl --user stop "$u"
done
n=$(($(find "$runs" -name 'poc-sshd-pf-*.log' | wc -l) + 1))
MEM=512M CPU=200% "$HOME/work/kubetty/project-management/run-capped.sh" poc-sshd-pf "poc-sshd-pf-$n" \
  kubectl --kubeconfig "${KUBECONFIG:-$HOME/.kube/mattox/a1-ops-prd}" --context "${CTX:-a1-ops-prd}" \
  -n kubetty-poc-sshd port-forward deploy/poc-sshd --address 127.0.0.1 2223:22 > /dev/null
timeout 30 bash -c 'until ss -ltn | grep -q "127.0.0.1:2223 "; do sleep 0.3; done'
