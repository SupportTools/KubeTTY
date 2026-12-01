#!/bin/bash
# 1 GiB transfers over the port-forward stand-in, with raw transport baselines.
set -uo pipefail
export LC_ALL=C
cd "$HOME/work/kubetty/poc-sshd" || exit 1
export KUBECONFIG=${KUBECONFIG:-$HOME/.kube/mattox/a1-ops-prd}
k() { kubectl --context a1-ops-prd -n kubetty-poc-sshd "$@"; }
kx() { k exec deploy/poc-sshd -c kubetty -- bash -c "$1"; }
S=(ssh -F src/ssh_config)
R=/home/mmattox/poc
hz=$(getconf CLK_TCK)
bash src/sign-user.sh client/id_ed25519.pub alice@kubetty poc-sshd +240m
mkdir -p data
[ -f data/1g.bin ] || head -c 1G /dev/urandom > data/1g.bin
src_sum=$(sha256sum data/1g.bin | cut -d' ' -f1)
kx "mkdir -p $R && rm -f $R/*"
pf_pid=$(pgrep -f "^kubectl .*port-forward deploy/poc-sshd --address 127.0.0.1 2223:22")
cpu_pod() { kx 'awk "/usage_usec/{print \$2}" /sys/fs/cgroup/cpu.stat'; }
cpu_pf() { awk '{print $14+$15}' "/proc/$pf_pid/stat"; }

measure() {
  local label=$1 c0 p0 t0 t1 c1 p1 rc
  shift
  c0=$(cpu_pod) p0=$(cpu_pf) t0=$(date +%s.%N)
  "$@" > /dev/null 2> bench-last.err
  rc=$?
  t1=$(date +%s.%N) c1=$(cpu_pod) p1=$(cpu_pf)
  awk -v l="$label" -v rc=$rc -v t0="$t0" -v t1="$t1" -v c0="$c0" -v c1="$c1" -v p0="$p0" -v p1="$p1" -v hz="$hz" 'BEGIN {
    w = t1 - t0
    printf "%-38s rc=%d wall=%6.1fs %6.1f MiB/s  pod_cpu=%5.1fs (%.2f cores)  kubectl_pf_cpu=%5.1fs\n", l, rc, w, 1024 / w, (c1 - c0) / 1e6, (c1 - c0) / 1e6 / w, (p1 - p0) / hz }'
  [ $rc -eq 0 ] || sed 's/^/    err: /' bench-last.err | tail -3
}
pod_listen() { kx "pkill -x socat; setsid -f socat -u $1 > /dev/null 2>&1 < /dev/null"; sleep 1; }

echo "== cipher: $("${S[@]}" -v poc-sshd true 2>&1 | grep -m1 -oE 'server->client cipher: [^ ]+')"
echo "== pod disk (longhorn PVC): $(kx "dd if=/dev/zero of=$R/dd.bin bs=1M count=1024 conv=fsync 2>&1 | tail -1; rm -f $R/dd.bin")"

echo "== uploads (.68 -> pod)"
measure "ssh cat > /dev/null (no disk)" "${S[@]}" poc-sshd 'cat > /dev/null' < data/1g.bin
measure "ssh -c aes128-gcm cat > /dev/null" "${S[@]}" -c aes128-gcm@openssh.com poc-sshd 'cat > /dev/null' < data/1g.bin
measure "scp (sftp protocol, default)" scp -F src/ssh_config data/1g.bin "poc-sshd:$R/scp.bin"
measure "scp -O (legacy scp protocol)" scp -O -F src/ssh_config data/1g.bin "poc-sshd:$R/scpO.bin"
measure "sftp put" sftp -F src/ssh_config -b <(echo "put data/1g.bin $R/sftp.bin") poc-sshd
measure "rsync" rsync -e "ssh -F src/ssh_config" data/1g.bin "poc-sshd:$R/rsync.bin"
measure "kubectl exec -i cat (no ssh, baseline)" k exec -i deploy/poc-sshd -c kubetty -- sh -c 'cat > /dev/null' < data/1g.bin
k port-forward deploy/poc-sshd --address 127.0.0.1 2224:9000 > /dev/null 2>&1 &
raw_pf=$!
sleep 2
pod_listen "TCP-LISTEN:9000,reuseaddr OPEN:/dev/null"
measure "raw port-forward socat (no ssh, baseline)" socat -u FILE:data/1g.bin TCP:127.0.0.1:2224
echo "  pod-side sums match: $(kx "sha256sum $R/scp.bin $R/scpO.bin $R/sftp.bin $R/rsync.bin" | awk -v s="$src_sum" '$1 == s {n++} END {print n "/4"}')"

echo "== downloads (pod -> .68)"
measure "ssh cat (no local disk)" "${S[@]}" poc-sshd "cat $R/scp.bin"
measure "scp (sftp protocol, default)" scp -F src/ssh_config "poc-sshd:$R/scp.bin" data/down-scp.bin
measure "scp -O (legacy scp protocol)" scp -O -F src/ssh_config "poc-sshd:$R/scpO.bin" data/down-scpO.bin
measure "sftp get" sftp -F src/ssh_config -b <(echo "get $R/sftp.bin data/down-sftp.bin") poc-sshd
measure "rsync" rsync -e "ssh -F src/ssh_config" "poc-sshd:$R/rsync.bin" data/down-rsync.bin
measure "kubectl exec cat (no ssh, baseline)" k exec deploy/poc-sshd -c kubetty -- cat "$R/scp.bin"
pod_listen "FILE:$R/scp.bin TCP-LISTEN:9000,reuseaddr"
measure "raw port-forward socat (no ssh, baseline)" socat -u TCP:127.0.0.1:2224 -
pod_listen "FILE:$R/scp.bin TCP-LISTEN:9001,reuseaddr"
"${S[@]}" -f -N -o ExitOnForwardFailure=yes -L 18002:127.0.0.1:9001 poc-sshd
measure "ssh -L tunnel socat" socat -u TCP:127.0.0.1:18002 -
pkill -f "[1]8002:127.0.0.1:9001"
kill $raw_pf
echo "  local sums match: $(sha256sum data/down-*.bin | awk -v s="$src_sum" '$1 == s {n++} END {print n "/4"}')"
rm -f data/down-*.bin
kx "pkill -x socat; rm -f $R/*"
