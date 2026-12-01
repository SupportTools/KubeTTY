#!/bin/bash
# Exit codes, interactive resize, env parity with the browser shell, forwarding, sshd restart.
set -uo pipefail
export LC_ALL=C
cd "$HOME/work/kubetty/poc-sshd" || exit 1
export KUBECONFIG=${KUBECONFIG:-$HOME/.kube/mattox/a1-ops-prd}
k() { kubectl --context a1-ops-prd -n kubetty-poc-sshd "$@"; }
kx() { k exec deploy/poc-sshd -c kubetty -- bash -c "$1"; }
S=(ssh -F src/ssh_config)
bash src/sign-user.sh client/id_ed25519.pub alice@kubetty poc-sshd +60m

echo "== exit codes"
for c in true false "exit 42"; do "${S[@]}" poc-sshd "$c"; echo "  ssh host '$c' -> $?"; done

echo "== interactive pty (3 runs)"
for _ in 1 2 3; do python3 src/tests/pty-test.py "${S[@]}" -tt poc-sshd; done

echo "== env parity (variable names only)"
kx 'tr "\0" "\n" < /proc/$(pgrep -x kubetty-project)/environ | cut -d= -f1; printf "KUBETTY_USER\nKUBETTY_PROJECT\n"' | sort -u > env-browser.txt
"${S[@]}" poc-sshd 'env | cut -d= -f1' | sort -u > env-ssh.txt
echo "  browser-shell vars: $(wc -l < env-browser.txt), ssh vars: $(wc -l < env-ssh.txt)"
echo "  only in browser shell: $(comm -23 env-browser.txt env-ssh.txt | tr '\n' ' ')"
echo "  only in ssh: $(comm -13 env-browser.txt env-ssh.txt | tr '\n' ' ')"
echo "  envFrom secret var present in ssh: $("${S[@]}" poc-sshd 'env | grep -c ^POC_FAKE_TOKEN=')"
echo "  docker via DOCKER_HOST in ssh: $("${S[@]}" poc-sshd 'docker version --format {{.Server.Version}}' 2>&1)"
echo "  sudo in ssh: $("${S[@]}" poc-sshd 'sudo -n true && echo ok' 2>&1)"
echo "  login shell PATH same: $([ "$(kx 'tr "\0" "\n" < /proc/$(pgrep -x kubetty-project)/environ | grep ^PATH=')" = "$("${S[@]}" poc-sshd 'echo PATH=$PATH')" ] && echo yes || echo no)"

echo "== port forwarding"
"${S[@]}" poc-sshd 'cd /tmp; nohup python3 -m http.server 8000 --bind 127.0.0.1 > /dev/null 2>&1 < /dev/null &'
sleep 1
"${S[@]}" -f -N -o ExitOnForwardFailure=yes -L 18000:127.0.0.1:8000 poc-sshd
echo "  ssh -L: $(curl -s -o /dev/null -w 'http=%{http_code} time=%{time_total}s' http://127.0.0.1:18000/)"
"${S[@]}" -f -N -o ExitOnForwardFailure=yes -D 11080 poc-sshd
echo "  ssh -D (socks, VS Code style): $(curl -s -o /dev/null -w 'http=%{http_code} time=%{time_total}s' --socks5-hostname 127.0.0.1:11080 http://127.0.0.1:8000/)"
pkill -f "18000:127.0.0.1:8000"; pkill -f "D 11080"
echo "  ssh -R (should be refused): $(timeout 15 "${S[@]}" -N -o ExitOnForwardFailure=yes -R 18001:127.0.0.1:22 poc-sshd 2>&1 | tail -1)"
"${S[@]}" poc-sshd 'pkill -f "http.server 8000"'

echo "== resources: idle listener and one interactive session"
kx 'p=$(pgrep -f "^sshd: /usr/sbin/sshd"); echo "  listener pid=$p rss_kb=$(awk "/VmRSS/{print \$2}" /proc/$p/status) pss_kb=$(awk "/^Pss:/{print \$2}" /proc/$p/smaps_rollup) cpu_ticks_since_start=$(awk "{print \$14+\$15}" /proc/$p/stat) age_s=$(ps -o etimes= -p $p)"'
HOLD=8 python3 src/tests/pty-test.py "${S[@]}" -tt poc-sshd > /dev/null &
sleep 5
kx 'ps -eo pid,ppid,user,rss,args | grep -E "[s]shd"; t=0; for p in $(pgrep -f "^sshd: mmattox"); do t=$((t + $(awk "/^Pss:/{print \$2}" /proc/$p/smaps_rollup))); done; echo "  per-session sshd processes pss_kb_total=$t"'
wait

echo "== sshd listener killed: restart and existing session"
"${S[@]}" poc-sshd 'sleep 6; echo session-survived' &
sleep 2
kx 'kill $(pgrep -f "^sshd: /usr/sbin/sshd")'
sleep 2
echo "  new connection after kill: $("${S[@]}" poc-sshd 'echo ok' 2>&1)"
wait
k logs deploy/poc-sshd -c kubetty | grep -E "sshd exited" | tail -1
