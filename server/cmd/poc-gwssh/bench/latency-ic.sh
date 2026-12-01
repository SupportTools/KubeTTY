#!/usr/bin/env bash
cd /work
./poc-gwssh -host-key /work/gwssh_host_ed25519 -authorized-keys /work/authorized_keys > srv-lat.log 2>&1 &
sp=$!; sleep 1
P=$(kubectl -n kubetty-poc-gwssh get pod -l kubetty.io/project=poc-gwssh -o jsonpath='{.items[0].metadata.name}')
stat3() { sort -n | awk '{a[NR]=$1} END{printf "min=%.3f p50=%.3f max=%.3f n=%d\n", a[1], a[int(NR/2)+1], a[NR], NR}'; }
t() { local s=$(date +%s%N); "$@" >/dev/null 2>&1; awk -v a=$s -v b=$(date +%s%N) 'BEGIN{printf "%.3f\n",(b-a)/1e9}'; }
echo -n "ssh_true: "; for i in $(seq 1 15); do t ssh -F ssh_config poc true; done | stat3
echo -n "kubectl_exec_true: "; for i in $(seq 1 15); do t kubectl -n kubetty-poc-gwssh exec $P -c kubetty -- true; done | stat3
grep -o '"handshake_ms":[0-9]*' srv-lat.log | cut -d: -f2 | sort -n | awk '{a[NR]=$1} END{print "handshake_ms p50=" a[int(NR/2)+1] " n=" NR}'
kill $sp
