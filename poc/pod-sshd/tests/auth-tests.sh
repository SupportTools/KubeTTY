#!/bin/bash
# Auth edge cases and the "cert written by the ProxyCommand" race. N runs per ProxyCommand case.
set -uo pipefail
cd "$HOME/work/kubetty/poc-sshd" || exit 1
n=${N:-20}
key=client/pc_key
[ -f $key ] || ssh-keygen -q -t ed25519 -N '' -C pc-client -f $key
S=(ssh -F src/ssh_config)
P=(ssh -F src/tests/ssh_config.proxy)
one() { local out rc; out=$("$@" 2>&1); rc=$?; echo "rc=$rc ${out##*$'\n'}"; }

bash src/sign-user.sh client/id_ed25519.pub alice@kubetty other-project +5m
echo "wrong-project-principal: $(one "${S[@]}" poc-sshd true)"
ssh-keygen -q -s ca/user_ca -I alice@kubetty -z 2 -n kubetty-project:poc-sshd -V -10m:-5m client/id_ed25519.pub
echo "expired-cert: $(one "${S[@]}" poc-sshd true)"
bash src/sign-user.sh client/id_ed25519.pub alice@kubetty poc-sshd +5m
echo "valid-cert: $(one "${S[@]}" poc-sshd true)"
rm -f client/pc_key-cert.pub
echo "plain-key-no-cert: $(one ssh -F /dev/null -p 2223 -o HostKeyAlias=poc-sshd.kubetty -o UserKnownHostsFile=known_hosts -o IdentitiesOnly=yes -o IdentityAgent=none -o BatchMode=yes -i client/pc_key mmattox@127.0.0.1 true)"

pkill -f "ssh-agent -a $PWD/agent.sock" 2> /dev/null
rm -f agent.sock
eval "$(ssh-agent -a "$PWD/agent.sock")" > /dev/null

run_case() {
  local label=$1 host=$2 prep=$3 ok=0
  for _ in $(seq "$n"); do
    case $prep in
      none) rm -f $key-cert.pub ;;
      expired) ssh-keygen -q -s ca/user_ca -I alice@kubetty -z 3 -n kubetty-project:poc-sshd -V -10m:-5m $key.pub ;;
    esac
    SSH_AUTH_SOCK=$PWD/agent.sock ssh-add -q -D 2> /dev/null
    "${P[@]}" "$host" true > /dev/null 2>&1 && ok=$((ok + 1))
  done
  echo "$label: $ok/$n ok"
}
run_case "proxy writes cert, no cert on disk before" poc-proxy-sign none
run_case "proxy writes cert, expired cert on disk before" poc-proxy-sign expired
run_case "proxy writes cert after 0.5s, no cert before" poc-proxy-sign-slow none
run_case "proxy writes cert and ssh-adds it to agent (IdentitiesOnly yes)" poc-proxy-agent none
run_case "proxy writes cert and ssh-adds it to agent (IdentitiesOnly no)" poc-proxy-agent-noidonly none
run_case "Match exec writes cert before connect" poc-proxy-matchexec none

rm -f $key-cert.pub
echo "--- what ssh offered (proxy writes cert, none before):"
"${P[@]}" -v poc-proxy-sign true 2>&1 | grep -E "Will attempt key|Offering public key|Server accepts|Authenticated|Permission denied" | sed 's/SHA256:[^ ]*/SHA256:.../'
ssh-keygen -q -s ca/user_ca -I alice@kubetty -z 3 -n kubetty-project:poc-sshd -V -10m:-5m $key.pub
echo "--- what ssh offered (proxy writes cert, expired before):"
"${P[@]}" -v poc-proxy-sign true 2>&1 | grep -E "Will attempt key|Offering public key|Server accepts|Authenticated|Permission denied|expired" | sed 's/SHA256:[^ ]*/SHA256:.../'
kill "$SSH_AGENT_PID"
