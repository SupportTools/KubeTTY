#!/usr/bin/env bash
cd /work
NS="-n kubetty-poc-gwssh"
P=$(kubectl $NS get pod -l kubetty.io/project=poc-gwssh -o jsonpath='{.items[0].metadata.name}')
kubectl $NS exec $P -c kubetty -- sh -c 'pkill -x sftp-server; pkill -f "^socat TCP-LISTEN:18200"; (setsid nohup socat TCP-LISTEN:18200,bind=127.0.0.1,reuseaddr,fork EXEC:/usr/lib/openssh/sftp-server >/dev/null 2>&1 &); sleep 1'
./poc-gwssh -host-key /work/gwssh_host_ed25519 -authorized-keys /work/authorized_keys > srv-pf.log 2>&1 &
sp=$!; sleep 1
ssh -F ssh_config -o ExitOnForwardFailure=yes -f -N -L 127.0.0.1:18201:127.0.0.1:18200 poc
kubectl $NS port-forward pod/$P 18202:18200 >/dev/null 2>&1 & kp=$!
sleep 2
for port in 18201 18202; do printf '#!/bin/sh\nexec socat - TCP:127.0.0.1:%s\n' $port > /work/pf-$port; chmod +x /work/pf-$port; done
one() {
  local label=$1 port=$2 dir=$3 cmd
  rm -f down/pf.bin; kubectl $NS exec $P -c kubetty -- sh -c 'rm -f /home/mmattox/up/*'
  [ $dir = down ] && cmd='get /home/mmattox/dl/1g.bin down/pf.bin' || cmd='put data/1g.bin /home/mmattox/up/pf.bin'
  local s=$(date +%s%N)
  printf '%s\n' "$cmd" | timeout 60 sftp -q -b - -D /work/pf-$port >/dev/null 2>&1
  local rc=$? ms=$(( ($(date +%s%N)-s)/1000000 ))
  local bytes=$( [ $dir = down ] && stat -c %s down/pf.bin 2>/dev/null || kubectl $NS exec $P -c kubetty -- stat -c %s /home/mmattox/up/pf.bin 2>/dev/null)
  echo "$label rc=$rc ms=$ms bytes=$bytes"
}
for t in 1 2; do
  one "sftp_over_gwssh_L_down#$t" 18201 down
  one "sftp_over_kubectl_pf_down#$t" 18202 down
done
one "sftp_over_gwssh_L_up#1" 18201 up
one "sftp_over_kubectl_pf_up#1" 18202 up
pkill -f '^ssh -F ssh_config -o ExitOnForwardFailure'; kill $kp $sp
rm -f down/pf.bin
kubectl $NS exec $P -c kubetty -- sh -c 'pkill -f "^socat TCP-LISTEN:18200"; pkill -x sftp-server; rm -f /home/mmattox/up/*; true'
