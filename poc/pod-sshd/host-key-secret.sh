#!/bin/bash
# Stand-in for the controller: a fresh host key signed by the host CA, stored as a Secret.
set -euo pipefail
work=${WORK:-$HOME/work/kubetty/poc-sshd}
ns=kubetty-poc-sshd
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
ssh-keygen -q -t ed25519 -N '' -C poc-sshd -f "$tmp/ssh_host_ed25519_key"
ssh-keygen -q -s "$work/ca/host_ca" -h -I poc-sshd-host -n poc-sshd.kubetty -V -1m:+52w "$tmp/ssh_host_ed25519_key.pub"
kubectl --context "${CTX:-a1-ops-prd}" -n "$ns" create secret generic poc-sshd-host-key \
  --from-file=ssh_host_ed25519_key="$tmp/ssh_host_ed25519_key" \
  --from-file=ssh_host_ed25519_key-cert.pub="$tmp/ssh_host_ed25519_key-cert.pub" \
  --dry-run=client -o yaml | kubectl --context "${CTX:-a1-ops-prd}" apply -f -
ssh-keygen -lf "$tmp/ssh_host_ed25519_key.pub"
