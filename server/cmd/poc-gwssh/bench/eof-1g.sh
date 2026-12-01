#!/usr/bin/env bash
cd /work
P=$(kubectl -n kubetty-poc-gwssh get pod -l kubetty.io/project=poc-gwssh -o jsonpath='{.items[0].metadata.name}')
clean() { kubectl -n kubetty-poc-gwssh exec $P -c kubetty -- sh -c 'pkill -x cat; rm -f /home/mmattox/up/*' 2>/dev/null; }
run() {
  local label=$1; shift
  clean; local s=$(date +%s%N)
  timeout 90 "$@" < data/1g.bin
  local rc=$?
  local size=$(kubectl -n kubetty-poc-gwssh exec $P -c kubetty -- sh -c 'stat -c %s /home/mmattox/up/t.bin' 2>/dev/null)
  echo "$label rc=$rc ms=$(( ($(date +%s%N)-s)/1000000 )) size=$size"
}
for trial in 1 2; do
  for proto in ws spdy; do
    env=""; [ $proto = spdy ] && env="KUBECTL_REMOTE_COMMAND_WEBSOCKETS=false"
    run "kubectl_$proto#$trial" env $env kubectl -n kubetty-poc-gwssh exec -i $P -c kubetty -- sh -c 'cat > /home/mmattox/up/t.bin'
  done
  for proto in ws spdy auto; do
    ./poc-gwssh -host-key /work/gwssh_host_ed25519 -authorized-keys /work/authorized_keys -protocol $proto -debug > srv1g-$proto-$trial.log 2>&1 &
    sp=$!; sleep 1
    run "gwssh_$proto#$trial" ssh -F ssh_config poc 'cat > up/t.bin'
    kill $sp; wait $sp 2>/dev/null
  done
done
clean
