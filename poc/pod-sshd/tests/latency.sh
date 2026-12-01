#!/bin/bash
# Connect latency: persistent port-forward vs a new kubectl exec stream per connection.
set -uo pipefail
export LC_ALL=C
cd "$HOME/work/kubetty/poc-sshd" || exit 1
export KUBECONFIG=${KUBECONFIG:-$HOME/.kube/mattox/a1-ops-prd}
n=${N:-10}
S=(ssh -F src/ssh_config)
X=(-o "ProxyCommand=kubectl --context a1-ops-prd -n kubetty-poc-sshd exec -i deploy/poc-sshd -c kubetty -- socat - TCP:127.0.0.1:22")
bash src/sign-user.sh client/id_ed25519.pub alice@kubetty poc-sshd +60m
stats() { sort -n | awk '{a[NR] = $1} END {printf "min=%.3fs median=%.3fs max=%.3fs n=%d", a[1], (NR % 2 ? a[(NR + 1) / 2] : (a[NR / 2] + a[NR / 2 + 1]) / 2), a[NR], NR}'; }
timeit() { local t0=$EPOCHREALTIME; "$@" > /dev/null 2>&1 || echo "FAIL $*" >&2; awk -v a="$t0" -v b="$EPOCHREALTIME" 'BEGIN {print b - a}'; }

echo "ssh true, port-forward:         $(for _ in $(seq "$n"); do timeit "${S[@]}" poc-sshd true; done | stats)"
echo "ssh true, exec+socat per conn:  $(for _ in $(seq "$n"); do timeit "${S[@]}" "${X[@]}" poc-sshd true; done | stats)"
echo "first prompt, port-forward:     $(for _ in $(seq 5); do python3 src/tests/pty-test.py "${S[@]}" -tt poc-sshd | grep -oE 'first_prompt_s=[0-9.]+' | cut -d= -f2; done | stats)"
echo "first prompt, exec+socat:       $(for _ in $(seq 5); do python3 src/tests/pty-test.py "${S[@]}" "${X[@]}" -tt poc-sshd | grep -oE 'first_prompt_s=[0-9.]+' | cut -d= -f2; done | stats)"
