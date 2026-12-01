#!/usr/bin/env bash
cd /work
P=$(kubectl -n kubetty-poc-gwssh get pod -l kubetty.io/project=poc-gwssh -o jsonpath='{.items[0].metadata.name}')
printf '#!/bin/sh\nexec kubectl -n kubetty-poc-gwssh exec -i %s -c kubetty -- /usr/lib/openssh/sftp-server\n' "$P" > /work/kexec-sftp
chmod +x /work/kexec-sftp
for t in 1 2; do
  for proto in ws spdy; do
    e=""; [ $proto = spdy ] && e="KUBECTL_REMOTE_COMMAND_WEBSOCKETS=false"
    rm -f down/r.bin; s=$(date +%s%N)
    printf 'get /home/mmattox/dl/1g.bin down/r.bin\n' | timeout 60 env $e sftp -q -b - -D /work/kexec-sftp >/dev/null 2>&1
    echo "raw_kubectl_${proto}_sftp_down#$t rc=$? ms=$(( ($(date +%s%N)-s)/1000000 )) bytes=$(stat -c %s down/r.bin 2>/dev/null)"
    pkill -f '^sftp -q' ; pkill -f 'kexec-sftp'; sleep 1
  done
done
rm -f down/r.bin
kubectl -n kubetty-poc-gwssh exec $P -c kubetty -- sh -c 'echo orphans_before_cleanup: $(pgrep -xc sftp-server); pkill -x sftp-server; pkill -x rsync; true'
