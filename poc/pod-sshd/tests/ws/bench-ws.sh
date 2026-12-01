#!/bin/bash
# Runs in the client pod. 1 GiB transfers per transport: ws = relay -> bridge over the pod network, pf = relay -> SPDY pods/portforward.
set -uo pipefail
export LC_ALL=C
cd /work || exit 1
S=(ssh -F /work/ssh_config)
R=/home/mmattox/poc
mkdir -p data
[ -f data/1g.bin ] || head -c 1G /dev/urandom > data/1g.bin
src_sum=$(sha256sum data/1g.bin | cut -d' ' -f1)
cpu() { curl -s --max-time 5 http://poc-relay:8080/stats | jq -r '"\(.cpu_s) \(.bridge.cpu_s // 0)"'; }
pod_cpu() { "${S[@]}" -n "$1" 'awk "/usage_usec/{print \$2}" /sys/fs/cgroup/cpu.stat'; }
remote_sum() { "${S[@]}" -n "$1" "sha256sum $2 | cut -d' ' -f1; rm -f $2"; }

# measure <transport> <op> <sum-mode> <cmd...>; sum-mode: none | file:<local path> | remote:<path> | pipe
measure() {
  local t=$1 op=$2 mode=$3 c0 c1 p0 p1 t0 t1 rc sum ok
  shift 3
  read -r c0 b0 <<< "$(cpu)"
  p0=$(pod_cpu "$t")
  t0=$EPOCHREALTIME
  if [ "$mode" = pipe ]; then
    "$@" 2> bench-last.err | sha256sum > pipe.sum
    rc=${PIPESTATUS[0]}
    sum=$(cut -d' ' -f1 pipe.sum)
  else
    "$@" > /dev/null 2> bench-last.err
    rc=$?
  fi
  t1=$EPOCHREALTIME
  read -r c1 b1 <<< "$(cpu)"
  p1=$(pod_cpu "$t")
  case $mode in
    none) ok=n/a ;;
    pipe) ok=$([ "$sum" = "$src_sum" ] && echo ok || echo BAD) ;;
    file:*) ok=$([ "$(sha256sum "${mode#file:}" | cut -d' ' -f1)" = "$src_sum" ] && echo ok || echo BAD); rm -f "${mode#file:}" ;;
    remote:*) ok=$([ "$(remote_sum "$t" "${mode#remote:}")" = "$src_sum" ] && echo ok || echo BAD) ;;
  esac
  awk -v t="$t" -v op="$op" -v rc="$rc" -v ok="$ok" -v t0="$t0" -v t1="$t1" -v c0="$c0" -v c1="$c1" -v b0="$b0" -v b1="$b1" -v p0="$p0" -v p1="$p1" 'BEGIN {
    w = t1 - t0
    printf "%s\t%-12s\trc=%d\t%6.1fs\t%6.1f MiB/s\tsha256=%s\trelay_cpu=%.1fs\tbridge_cpu=%.1fs\tpod_cpu=%.1fs\n", t, op, rc, w, 1024 / w, ok, c1 - c0, b1 - b0, (p1 - p0) / 1e6 }'
  [ "$rc" -eq 0 ] || sed 's/^/    err: /' bench-last.err | tail -3
}

tunnel() {
  local t=$1 lport=$2 rport=$3
  "${S[@]}" -n -N -o ExitOnForwardFailure=yes -L "$lport:127.0.0.1:$rport" "$t" &
  tun=$!
  timeout 15 bash -c "until ss -ltn | grep -q '127.0.0.1:$lport '; do sleep 0.2; done"
}

for t in ${TRANSPORTS:-ws pf}; do
  echo "== $t"
  for c in true false 'exit 42'; do "${S[@]}" "$t" "$c"; echo "  ssh '$c' -> $?"; done
  ok=0
  for _ in $(seq 20); do "${S[@]}" "$t" 'exit 42'; [ $? -eq 42 ] && ok=$((ok + 1)); done
  echo "  exit 42 kept: $ok/20"
  for _ in 1 2 3 4 5; do python3 /work/pty-test.py "${S[@]}" -tt "$t"; done
  "${S[@]}" "$t" "mkdir -p $R && rm -f $R/up-*"

  measure "$t" ssh-cat-up none "${S[@]}" "$t" 'cat > /dev/null' < data/1g.bin
  measure "$t" scp-up "remote:$R/up-scp.bin" scp -F /work/ssh_config data/1g.bin "$t:$R/up-scp.bin"
  measure "$t" scp-O-up "remote:$R/up-scpO.bin" scp -O -F /work/ssh_config data/1g.bin "$t:$R/up-scpO.bin"
  measure "$t" sftp-put "remote:$R/up-sftp.bin" sftp -F /work/ssh_config -b <(echo "put data/1g.bin $R/up-sftp.bin") "$t"
  measure "$t" rsync-up "remote:$R/up-rsync.bin" rsync -e "ssh -F /work/ssh_config" data/1g.bin "$t:$R/up-rsync.bin"
  "${S[@]}" "$t" "pkill -x socat; setsid -f socat -u TCP-LISTEN:9001,bind=127.0.0.1,reuseaddr OPEN:$R/up-L.bin,creat,trunc < /dev/null > /dev/null 2>&1"
  tunnel "$t" 18001 9001
  measure "$t" L-up none socat -u FILE:data/1g.bin TCP:127.0.0.1:18001
  "${S[@]}" -n "$t" 'for i in $(seq 120); do pgrep -x socat > /dev/null || break; sleep 0.5; done'
  kill $tun 2> /dev/null
  echo "  L-up remote sha256: $([ "$(remote_sum "$t" "$R/up-L.bin")" = "$src_sum" ] && echo ok || echo BAD)"

  "${S[@]}" -n "$t" "test -f $R/src.bin" || scp -q -F /work/ssh_config data/1g.bin "$t:$R/src.bin"
  measure "$t" ssh-cat-down pipe "${S[@]}" "$t" "cat $R/src.bin"
  measure "$t" scp-down file:data/down.bin scp -F /work/ssh_config "$t:$R/src.bin" data/down.bin
  measure "$t" scp-O-down file:data/down.bin scp -O -F /work/ssh_config "$t:$R/src.bin" data/down.bin
  for i in 1 2 3 4 5; do
    measure "$t" "sftp-get-$i" file:data/down.bin sftp -F /work/ssh_config -b <(echo "get $R/src.bin data/down.bin") "$t"
  done
  measure "$t" rsync-down file:data/down.bin rsync -e "ssh -F /work/ssh_config" "$t:$R/src.bin" data/down.bin
  "${S[@]}" "$t" "pkill -x socat; setsid -f socat -u FILE:$R/src.bin TCP-LISTEN:9002,bind=127.0.0.1,reuseaddr < /dev/null > /dev/null 2>&1"
  tunnel "$t" 18002 9002
  measure "$t" L-down pipe socat -u TCP:127.0.0.1:18002 -
  kill $tun 2> /dev/null
done
echo "== relay stats"
curl -s --max-time 5 http://poc-relay:8080/stats | jq -c .
