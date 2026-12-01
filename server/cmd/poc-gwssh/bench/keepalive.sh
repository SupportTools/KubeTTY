#!/usr/bin/env bash
set -uo pipefail
cd "$HOME/work/kubetty/poc-gwssh"
export PATH="$HOME/bin:/usr/local/bin:/usr/bin:/bin" KUBECONFIG="$HOME/.kube/mattox/a1-ops-prd"
K="kubectl --context a1-ops-prd -n kubetty-poc-gwssh"
F="-F $PWD/ssh_config"
LOG="$PWD/keepalive-server.log"; : > "$LOG"
./poc-gwssh -kubeconfig "$KUBECONFIG" -context a1-ops-prd -host-key "$PWD/gwssh_host_ed25519" \
  -authorized-keys "$PWD/authorized_keys" -keepalive 5s >> "$LOG" 2>&1 &
SPID=$!
trap 'kill $SPID 2>/dev/null' EXIT
for _ in $(seq 1 50); do ss -ltn | grep -q '127.0.0.1:2222 ' && break; sleep 0.1; done
remote() { $K exec deploy/poc-gwssh -c kubetty -- sh -c "$1"; }

echo "== 1. server keepalives reach the client (interval 5s, 12s session)"
ssh $F -v poc 'sleep 12' 2>&1 | grep -c 'rtype keepalive@openssh.com' | sed 's/^/keepalive requests seen by client: /'

echo "== 2. client keepalives answered (ServerAliveInterval=2 CountMax=2, 10s session)"
ssh $F -o ServerAliveInterval=2 -o ServerAliveCountMax=2 poc 'sleep 10'; echo "rc=$?"

echo "== 3. frozen client is dropped by the server"
ssh $F -o ServerAliveInterval=0 poc 'sleep 301' & c=$!
sleep 3; kill -STOP $c; s=$(date +%s)
for i in $(seq 1 60); do grep -q 'keepalive timeout' "$LOG" && break; sleep 1; done
echo "server closed after $(( $(date +%s) - s ))s frozen: $(grep -c 'keepalive timeout' "$LOG") timeout log lines"
kill -9 $c 2>/dev/null
echo "remote 'sleep 301' still running after drop: $(remote 'pgrep -fc "^sleep 301" || true')"

echo "== 4. killed client, TTY and non-TTY: are remote processes cleaned up?"
ssh $F poc 'sleep 302' & c1=$!
ssh $F -tt poc 'sleep 303' </dev/null >/dev/null & c2=$!
sleep 4; kill -9 $c1 $c2; sleep 5
echo "non-tty 'sleep 302' left: $(remote 'pgrep -fc "^sleep 302" || true')"
echo "tty 'sleep 303' left: $(remote 'pgrep -fc "^sleep 303" || true')"
remote 'pkill -f "^sleep 30[123]"; true'
