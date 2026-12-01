#!/usr/bin/env bash
cd /work
P=$(kubectl -n kubetty-poc-gwssh get pod -l kubetty.io/project=poc-gwssh -o jsonpath='{.items[0].metadata.name}')
kubectl -n kubetty-poc-gwssh exec $P -c kubetty -- sh -c 'pkill -x sftp-server; pkill -x rsync; true'
./poc-gwssh -host-key /work/gwssh_host_ed25519 -authorized-keys /work/authorized_keys > srv-matrix.log 2>&1 &
sp=$!; sleep 1
one() {
  local label=$1; shift
  rm -f down/m.bin; local s=$(date +%s%N)
  printf 'get /home/mmattox/dl/1g.bin down/m.bin\n' | timeout 60 "$@" >/dev/null 2>&1
  local rc=$?
  echo "$label rc=$rc ms=$(( ($(date +%s%N)-s)/1000000 )) bytes=$(stat -c %s down/m.bin 2>/dev/null)"
  pkill -f '^sftp ' ; pkill -f '^ssh -F'; sleep 1
}
for t in 1 2; do
  one "gwssh_sftp_R64#$t" sftp -F ssh_config -q -b - poc
  one "gwssh_sftp_R16#$t" sftp -F ssh_config -R 16 -q -b - poc
  one "gwssh_sftp_R4#$t"  sftp -F ssh_config -R 4 -q -b - poc
  one "gwssh_sftp_R1#$t"  sftp -F ssh_config -R 1 -q -b - poc
  one "raw_kubectl_ws_sftp#$t" sftp -q -b - -D "kubectl -n kubetty-poc-gwssh exec -i $P -c kubetty -- /usr/lib/openssh/sftp-server"
  one "raw_kubectl_spdy_sftp#$t" env KUBECTL_REMOTE_COMMAND_WEBSOCKETS=false sftp -q -b - -D "kubectl -n kubetty-poc-gwssh exec -i $P -c kubetty -- /usr/lib/openssh/sftp-server"
done
kill $sp
rm -f down/m.bin
kubectl -n kubetty-poc-gwssh exec $P -c kubetty -- sh -c 'echo orphans: $(pgrep -xc sftp-server)'
