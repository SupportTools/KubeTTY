#!/bin/bash
# Long-run status from the client pod. With WAIT=<seconds>, polls every 5 min and returns early
# when the run ends or one transport reaches FAIL_LIMIT failures.
set -uo pipefail
k() { kubectl --context "${CTX:-a1-ops-prd}" -n kubetty-poc-sshd "$@"; }
summary() {
  k exec poc-client -- bash -c '
    for t in ws pf; do
      ok=$(grep -cE "^\S+ $t (sftp-get|rsync-down) .*rc=0 .*sha256=ok" /work/longrun.log)
      bad=$(grep -E "^\S+ $t (sftp-get|rsync-down) " /work/longrun.log | grep -cvE "rc=0 .*sha256=ok")
      lost=$(grep -c "ENDED" /work/hold-$t.log)
      slow=$(grep -cE "TIMEOUT|EOF" /work/hold-$t.log)
      echo "$t transfers_ok=$ok transfers_failed=$bad sessions_lost=$lost tick_timeouts=$slow"
    done
    tail -1 /work/longrun.log'
}
end=$((SECONDS + ${WAIT:-0}))
while :; do
  s=$(summary)
  if [ "$SECONDS" -ge "$end" ] || grep -q " done rounds=" <<< "$s" ||
    awk -v lim="${FAIL_LIMIT:-3}" '/^(ws|pf) / {split($3, a, "="); split($4, b, "="); if (a[2] + b[2] >= lim) f = 1} END {exit !f}' <<< "$s"; then
    echo "$s"
    exit 0
  fi
  sleep 300
done
