#!/bin/bash
# AuthorizedKeysCommand mode: registered plain key, unregistered key, latency, logs.
set -uo pipefail
export LC_ALL=C
cd "$HOME/work/kubetty/poc-sshd" || exit 1
export KUBECONFIG=${KUBECONFIG:-$HOME/.kube/mattox/a1-ops-prd}
k() { kubectl --context a1-ops-prd -n kubetty-poc-sshd "$@"; }
KUBETTY_SSH_AUTH=akc bash src/up.sh > /dev/null 2>&1
bash src/pf.sh > /dev/null 2>&1
rm -f client/id_ed25519-cert.pub client/pc_key-cert.pub
S=(ssh -F src/ssh_config)
one() { local out rc; out=$("$@" 2>&1); rc=$?; echo "rc=$rc ${out##*$'\n'}"; }
echo "mode: $(k exec deploy/poc-sshd -c kubetty -- grep -c AuthorizedKeysCommand /tmp/kubetty-sshd/sshd_config) AuthorizedKeysCommand lines"
echo "registered plain key: $(one "${S[@]}" poc-sshd true)"
echo "unregistered plain key: $(one ssh -F src/ssh_config -o IdentityFile=none -i client/pc_key poc-sshd true)"
stats() { sort -n | awk '{a[NR] = $1} END {printf "min=%.3fs median=%.3fs max=%.3fs n=%d", a[1], (NR % 2 ? a[(NR + 1) / 2] : (a[NR / 2] + a[NR / 2 + 1]) / 2), a[NR], NR}'; }
timeit() { local t0=$EPOCHREALTIME; "$@" > /dev/null 2>&1 || echo "FAIL $*" >&2; awk -v a="$t0" -v b="$EPOCHREALTIME" 'BEGIN {print b - a}'; }
echo "ssh true latency (akc): $(for _ in $(seq 10); do timeit "${S[@]}" poc-sshd true; done | stats)"
echo "--- akc.log (last 3):"
k exec deploy/poc-sshd -c kubetty -- tail -3 /tmp/kubetty-sshd/akc.log
echo "--- sshd log for one login:"
k logs deploy/poc-sshd -c kubetty | grep -E "Accepted publickey|Failed publickey|AuthorizedKeysCommand" | tail -3
