#!/bin/bash
set -euo pipefail
for u in $(systemctl --user list-units --plain --no-legend 'poc-sshd-*' | awk '{print $1}'); do
  systemctl --user stop "$u" || true
done
kubectl --context "${CTX:-a1-ops-prd}" delete namespace kubetty-poc-sshd --ignore-not-found --wait=true --timeout=300s
