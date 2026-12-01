#!/usr/bin/env bash
cd /work
NS="-n kubetty-poc-gwssh"
P=$(kubectl $NS get pod -l kubetty.io/project=poc-gwssh -o jsonpath='{.items[0].metadata.name}')
kubectl $NS exec $P -c kubetty -- sh -c 'pkill -x sftp-server; pkill -x rsync; pkill -x scp; rm -f /home/mmattox/up/*; true'
printf '#!/bin/sh\nshift\nexec kubectl -n kubetty-poc-gwssh exec -i %s -c kubetty -- "$@"\n' "$P" > /work/krsh; chmod +x /work/krsh
for t in 1 2; do
  for proto in ws spdy; do
    e=""; [ $proto = spdy ] && e="KUBECTL_REMOTE_COMMAND_WEBSOCKETS=false"
    rm -f down/k.bin; s=$(date +%s%N)
    timeout 60 env $e rsync -e /work/krsh pod:/home/mmattox/dl/1g.bin down/k.bin
    rc=$?; echo "raw_kubectl_${proto}_rsync_down#$t rc=$rc ms=$(( ($(date +%s%N)-s)/1000000 )) bytes=$(stat -c %s down/k.bin 2>/dev/null)"
    kubectl $NS exec $P -c kubetty -- sh -c 'echo "  remote rsync left: $(pgrep -xc rsync)"; pkill -x rsync; true'
  done
done
rm -f down/k.bin
