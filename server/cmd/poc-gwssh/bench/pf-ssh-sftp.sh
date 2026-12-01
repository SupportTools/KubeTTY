#!/usr/bin/env bash
cd /work
NS="-n kubetty-poc-gwssh"
label=$1 mode=$2
P=$(kubectl $NS get pod -l kubetty.io/project=poc-gwssh -o jsonpath='{.items[0].metadata.name}')
kubectl $NS port-forward -v=6 pod/$P 12022:2022 12200:18200 > pf-$label.log 2>&1 & kp=$!
sleep 4
grep -oE 'fallback to secondary dialer|"Response" verb="(GET|POST)"[^"]*"[^"]*portforward" status="[^"]*"' pf-$label.log | sed "s/^/$label transport: /" | head -3
printf '#!/bin/sh\nexec socat - TCP:127.0.0.1:12200\n' > /work/pfraw; chmod +x /work/pfraw
SSHO="-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -i /work/k -P 12022"
for t in 1 2; do
  kubectl $NS exec $P -c kubetty -- sh -c 'pkill -x sftp-server; pkill -f "^socat TCP-LISTEN:18200"; (setsid nohup socat TCP-LISTEN:18200,bind=127.0.0.1,reuseaddr,fork EXEC:/usr/lib/openssh/sftp-server >/dev/null 2>&1 &); true'
  rm -f down/s.bin; s=$(date +%s%N)
  if [ "$mode" = ssh ]; then
    printf 'get /home/mmattox/dl/1g.bin down/s.bin\n' | timeout 90 sftp -q -b - $SSHO mmattox@127.0.0.1 >/dev/null 2>&1
    echo "$label sftp_inside_ssh_over_pf#$t rc=$? ms=$(( ($(date +%s%N)-s)/1000000 )) bytes=$(stat -c %s down/s.bin 2>/dev/null)"
  else
    printf 'get /home/mmattox/dl/1g.bin down/s.bin\n' | timeout 60 sftp -q -b - -D /work/pfraw >/dev/null 2>&1
    echo "$label raw_sftp_over_pf#$t rc=$? ms=$(( ($(date +%s%N)-s)/1000000 )) bytes=$(stat -c %s down/s.bin 2>/dev/null)"
  fi
done
grep -iE "lost connection|error" pf-$label.log | head -2 | cut -c1-200
kill $kp; rm -f down/s.bin down/r.bin
