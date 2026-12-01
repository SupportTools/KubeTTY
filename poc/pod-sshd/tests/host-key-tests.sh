#!/bin/bash
# Host key persistence: Secret-mounted key plus host cert, across restart and rotation.
set -uo pipefail
cd "$HOME/work/kubetty/poc-sshd" || exit 1
export KUBECONFIG=${KUBECONFIG:-$HOME/.kube/mattox/a1-ops-prd}
k() { kubectl --context a1-ops-prd -n kubetty-poc-sshd "$@"; }
bash src/sign-user.sh client/id_ed25519.pub alice@kubetty poc-sshd +60m
echo "@cert-authority poc-sshd.kubetty $(cat ca/host_ca.pub)" > kh-ca
try() { ssh -F src/ssh_config -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$1" poc-sshd true > /dev/null 2>"$1.err" && echo ok || echo "FAIL ($(grep -m1 -oE 'HOST IDENTIFICATION HAS CHANGED|verification failed|Permission denied' "$1.err"))"; }
restart() {
  local t0=$SECONDS
  k rollout restart deploy/poc-sshd > /dev/null
  k rollout status deploy/poc-sshd --timeout=600s > /dev/null
  bash src/pf.sh > /dev/null 2>&1
  until ssh -F src/ssh_config -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null poc-sshd true 2> /dev/null; do sleep 0.5; done
  echo "  restart to ssh ready: $((SECONDS - t0))s, pod key: $(k logs deploy/poc-sshd -c kubetty | grep -m1 -oE 'host key: [a-z]+ SHA256:[^ ]+')"
}
step() { echo "$1"; echo "  known_hosts @cert-authority: $(try kh-ca)   pinned key: $(try kh-pin)"; }

bash src/host-key-secret.sh > /dev/null
restart
ssh-keyscan -p 2223 -t ed25519 127.0.0.1 2> /dev/null | sed 's/^\[127.0.0.1\]:2223/poc-sshd.kubetty/' > kh-pin
step "secret key, first start (pin taken now)"
restart
step "secret key, after pod restart"
bash src/host-key-secret.sh > /dev/null
restart
step "secret key rotated (new key + new host cert), after restart"
