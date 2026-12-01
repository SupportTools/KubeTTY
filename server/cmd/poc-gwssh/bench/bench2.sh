#!/usr/bin/env bash
set -uo pipefail
cd "${W:-$HOME/work/kubetty/poc-gwssh}"
export PATH="$HOME/bin:$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin"
if [ -n "${INCLUSTER:-}" ]; then
  KARGS=""; SARGS=()
else
  export KUBECONFIG="$HOME/.kube/mattox/a1-ops-prd"
  KARGS="--context a1-ops-prd"; SARGS=(-kubeconfig "$KUBECONFIG" -context a1-ops-prd)
fi
K="kubectl $KARGS -n kubetty-poc-gwssh"
F="-F $PWD/ssh_config"
RES="$PWD/results-${1:-run}.tsv"
: > "$RES"

./poc-gwssh "${SARGS[@]}" -host-key "$PWD/gwssh_host_ed25519" \
  -authorized-keys "$PWD/authorized_keys" -protocol "${PROTO:-auto}" -as "${AS:-}" >> "$PWD/bench-server.log" 2>&1 &
SPID=$!
trap 'kill $SPID 2>/dev/null' EXIT
for _ in $(seq 1 50); do ss -ltn | grep -q '127.0.0.1:2222 ' && break; sleep 0.1; done
P=$($K get pod -l kubetty.io/project=poc-gwssh -o jsonpath='{.items[0].metadata.name}')
TCK=$(getconf CLK_TCK)
cpu() { awk '{print $14+$15}' /proc/$SPID/stat; }
rss() { awk '/VmRSS/{print $2}' /proc/$SPID/status; }

measure() {
  local label=$1 cmd=$2 c0 t0 maxrss r rc t1 c1 cp
  if [ -n "${TESTS:-}" ] && ! [[ " $TESTS " == *" $label "* ]]; then return; fi
  $K exec $P -c kubetty -- sh -c 'rm -f /home/mmattox/up/*' 2>/dev/null; rm -f down/*
  c0=$(cpu); t0=$(date +%s.%N); maxrss=$(rss)
  timeout "${TMO:-240}" bash -c "$cmd" &
  cp=$!
  while kill -0 $cp 2>/dev/null; do r=$(rss); [ "$r" -gt "$maxrss" ] && maxrss=$r; sleep 0.5; done
  wait $cp; rc=$?
  t1=$(date +%s.%N); c1=$(cpu)
  if [ "$rc" != 0 ]; then
    { echo "## $label rc=$rc remote:"; $K exec $P -c kubetty -- sh -c 'ls -l /home/mmattox/up; ps -eo pid,stat,wchan:22,etime,args | grep -E "cat|sftp|scp|rsync|bash -c" | grep -v grep'; echo "## local:"; ls -l down; } >> "$RES.diag" 2>&1
    pkill -f '^ssh -F' ; pkill -f '^scp -F'; pkill -f '^sftp -F'; pkill -f '^rsync -e'
  fi
  SIZE=$( { $K exec $P -c kubetty -- sh -c 'cd /home/mmattox/up && for f in *; do [ -f "$f" ] && echo "$(stat -c %s "$f"):$(sha256sum "$f" | cut -c1-8)"; done' 2>/dev/null; for f in down/*; do [ -f "$f" ] && echo "$(stat -c %s "$f"):$(sha256sum "$f" | cut -c1-8)"; done; } | tr '\n' ' ')
  python3 -c 'import sys
l,t0,t1,c0,c1,tck,rss,rc=sys.argv[1:9]
w=float(t1)-float(t0)
print(f"{l}\t{w:.1f}\t{1024/w:.1f}\t{(int(c1)-int(c0))/int(tck)/w*100:.0f}\t{int(rss)/1024:.0f}\t{rc}\t{sys.argv[9]}")' \
    "$label" "$t0" "$t1" "$c0" "$c1" "$TCK" "$maxrss" "$rc" "$SIZE" | tee -a "$RES"
}

echo "pod=$P idle_rss_kib=$(rss)" | tee -a "$RES"
mkdir -p data down
[ -f data/1g.bin ] || head -c 1G /dev/urandom > data/1g.bin
ssh $F poc 'mkdir -p up dl; rm -f up/*; [ -f dl/1g.bin ] || head -c 1G /dev/urandom > dl/1g.bin'
echo "expect up=$(sha256sum data/1g.bin | cut -c1-8) down=$(ssh $F poc 'sha256sum dl/1g.bin' | cut -c1-8) size=1073741824" | tee -a "$RES"
echo -e "label\twall_s\tMiB_s\tserver_cpu_pct\tserver_rss_max_MiB\trc\tbytes" | tee -a "$RES"

measure pod_disk_write "ssh $F poc 'dd if=/dev/zero of=up/dd.bin bs=1M count=1024 conv=fdatasync status=none; rm -f up/dd.bin'"
measure kubectl_exec_up "$K exec -i $P -c kubetty -- sh -c 'cat > /home/mmattox/up/kubectl.bin' < data/1g.bin"
measure kubectl_exec_down "$K exec $P -c kubetty -- cat /home/mmattox/dl/1g.bin > down/kubectl.bin"
measure kubectl_spdy_up "KUBECTL_REMOTE_COMMAND_WEBSOCKETS=false $K exec -i $P -c kubetty -- sh -c 'cat > /home/mmattox/up/kubectlspdy.bin' < data/1g.bin"
measure kubectl_spdy_down "KUBECTL_REMOTE_COMMAND_WEBSOCKETS=false $K exec $P -c kubetty -- cat /home/mmattox/dl/1g.bin > down/kubectlspdy.bin"
measure ssh_cat_up "ssh $F poc 'cat > up/raw.bin' < data/1g.bin"
measure ssh_cat_down "ssh $F poc 'cat dl/1g.bin' > down/raw.bin"
measure scp_up "scp $F -q data/1g.bin poc:up/scp.bin"
measure scp_down "scp $F -q poc:dl/1g.bin down/scp.bin"
measure scp_legacy_up "scp $F -O -q data/1g.bin poc:up/scpO.bin"
measure scp_legacy_down "scp $F -O -q poc:dl/1g.bin down/scpO.bin"
measure sftp_up "printf 'put data/1g.bin up/sftp.bin\n' | sftp $F -q -b - poc"
measure sftp_down "printf 'get dl/1g.bin down/sftp.bin\n' | sftp $F -q -b - poc"
measure rsync_up "rsync -e 'ssh $F' data/1g.bin poc:up/rsync.bin"
measure rsync_down "rsync -e 'ssh $F' poc:dl/1g.bin down/rsync.bin"
measure scp_aesgcm_up "scp $F -c aes128-gcm@openssh.com -q data/1g.bin poc:up/scpgcm.bin"
measure scp_aesgcm_down "scp $F -c aes128-gcm@openssh.com -q poc:dl/1g.bin down/scpgcm.bin"

ssh $F poc '(setsid nohup python3 -m http.server 18090 --bind 127.0.0.1 --directory ~/dl >/dev/null 2>&1 &); sleep 1'
measure pod_local_http "ssh $F poc 'curl -s -o /dev/null http://127.0.0.1:18090/1g.bin'"
ssh $F -o ExitOnForwardFailure=yes -f -N -L 127.0.0.1:18091:127.0.0.1:18090 poc
measure ssh_L_http_down "curl -s -o down/http.bin http://127.0.0.1:18091/1g.bin"
pkill -f '^ssh -F .* -L 127.0.0.1:18091' || true
ssh $F poc 'pkill -f "http.server 18090"' || true

$K exec $P -c kubetty -- sh -c 'rm -f /home/mmattox/up/*'; rm -f down/*
echo "end_rss_kib=$(rss)" | tee -a "$RES"
