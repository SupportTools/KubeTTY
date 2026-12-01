#!/bin/bash
# Runs in the client pod: one held interactive session per transport, plus 1 GiB sftp get and rsync every 15 min on each.
set -uo pipefail
export LC_ALL=C
cd /work || exit 1
dur=${DUR:-21600} every=${EVERY:-900}
R=/home/mmattox/poc
src_sum=$(sha256sum data/1g.bin | cut -d' ' -f1)
log() { echo "$(date -u +%FT%TZ) $*" >> /work/longrun.log; }
holds=()
for t in ws pf; do
  python3 /work/hold.py "$t" >> "/work/hold-$t.log" 2>&1 &
  holds+=($!)
done
trap 'kill "${holds[@]}" 2> /dev/null' EXIT
one() {
  local t=$1 op=$2 round=$3 t0 rc ok
  shift 3
  t0=$EPOCHREALTIME
  timeout 900 "$@" > /dev/null 2> "/work/lr-$t-$op.err"
  rc=$?
  ok=$([ -f data/lr.bin ] && [ "$(sha256sum data/lr.bin | cut -d' ' -f1)" = "$src_sum" ] && echo ok || echo BAD)
  rm -f data/lr.bin
  log "$(awk -v t="$t" -v op="$op" -v r="$round" -v rc="$rc" -v ok="$ok" -v a="$t0" -v b="$EPOCHREALTIME" 'BEGIN {printf "%s %s round=%d rc=%d %.1fs %.1f MiB/s sha256=%s", t, op, r, rc, b - a, 1024 / (b - a), ok}')"
  [ "$rc" -eq 0 ] || log "  $t $op err: $(tail -2 "/work/lr-$t-$op.err" | tr '\n' ' ')"
}
log "start dur=${dur}s every=${every}s"
start=$SECONDS round=0
while [ $((SECONDS - start)) -lt "$dur" ]; do
  t0=$SECONDS
  round=$((round + 1))
  for t in ws pf; do
    one "$t" sftp-get "$round" sftp -F /work/ssh_config -b <(echo "get $R/src.bin data/lr.bin") "$t"
    one "$t" rsync-down "$round" rsync -e "ssh -F /work/ssh_config" "$t:$R/src.bin" data/lr.bin
  done
  left=$((every - (SECONDS - t0)))
  [ "$left" -gt 0 ] && sleep "$left"
done
log "done rounds=$round"
