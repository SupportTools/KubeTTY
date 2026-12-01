#!/usr/bin/env bash
set -uo pipefail
cd "$HOME/work/kubetty/poc-gwssh"
export PATH="$HOME/bin:/usr/local/bin:/usr/bin:/bin" KUBECONFIG="$HOME/.kube/mattox/a1-ops-prd"
F="-F $PWD/ssh_config"
VER=1.109.5
URL="https://github.com/gitpod-io/openvscode-server/releases/download/openvscode-server-v$VER/openvscode-server-v$VER-linux-x64.tar.gz"

./poc-gwssh -kubeconfig "$KUBECONFIG" -context a1-ops-prd -host-key "$PWD/gwssh_host_ed25519" \
  -authorized-keys "$PWD/authorized_keys" -as "${AS:-}" >> "$PWD/vscode-server.log" 2>&1 &
SPID=$!
trap 'kill $SPID 2>/dev/null; pkill -f "^ssh -F .* -N -[DL] 127.0.0.1:181" ; true' EXIT
for _ in $(seq 1 50); do ss -ltn | grep -q '127.0.0.1:2222 ' && break; sleep 0.1; done
ts() { date +%s.%N; }
el() { echo "$(ts) - $1" | bc; }

echo "== install over exec (ssh -T poc bash, script on stdin, like Remote-SSH)"
t0=$(ts)
out=$(ssh $F -T poc bash <<SCRIPT
set -e
D=\$HOME/.openvscode-server/$VER
if [ ! -x \$D/bin/openvscode-server ]; then
  rm -rf \$D; mkdir -p \$D
  curl -fsSL "$URL" | tar -xz -C \$D --strip-components=1
  echo "downloaded"
fi
pkill -f "openvscode-server/$VER/node" || true
head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n' > \$HOME/.openvscode-server/token
setsid nohup \$D/bin/openvscode-server --host 127.0.0.1 --port 0 --connection-token-file \$HOME/.openvscode-server/token \
  > \$HOME/.openvscode-server/log 2>&1 < /dev/null &
for i in \$(seq 1 100); do
  p=\$(grep -oE 'listening on [0-9]+' \$HOME/.openvscode-server/log | grep -oE '[0-9]+' | head -1)
  [ -n "\$p" ] && { echo "PORT=\$p"; echo "TOKEN=\$(cat \$HOME/.openvscode-server/token)"; exit 0; }
  sleep 0.2
done
echo "server did not start"; tail -5 \$HOME/.openvscode-server/log; exit 1
SCRIPT
)
rc=$?
echo "$out" | grep -v TOKEN
echo "install+start rc=$rc wall=$(el $t0)s"
PORT=$(echo "$out" | sed -n 's/^PORT=//p'); TOKEN=$(echo "$out" | sed -n 's/^TOKEN=//p')
[ -n "$PORT" ] || exit 1

echo "== SOCKS (-D), the Remote-SSH default"
ssh $F -o ExitOnForwardFailure=yes -f -N -D 127.0.0.1:18100 poc
curl -s -o /dev/null -w "socks http=%{http_code} t=%{time_total}s\n" --socks5-hostname 127.0.0.1:18100 "http://127.0.0.1:$PORT/?tkn=$TOKEN"
curl -s -o /dev/null -w "socks localhost http=%{http_code} t=%{time_total}s\n" --socks5-hostname 127.0.0.1:18100 "http://localhost:$PORT/?tkn=$TOKEN"

echo "== local forward (-L)"
ssh $F -o ExitOnForwardFailure=yes -f -N -L 127.0.0.1:18101:127.0.0.1:$PORT poc
curl -s -o /tmp/ovs.html -w "-L http=%{http_code} bytes=%{size_download} t=%{time_total}s\n" "http://127.0.0.1:18101/?tkn=$TOKEN"
asset=$(grep -oE '(src|href)="[^"]*workbench[^"]*\.js"' /tmp/ovs.html | head -1 | sed -E 's/^(src|href)="//; s/"$//')
[ -n "$asset" ] && curl -s -o /dev/null -b "vscode-tkn=$TOKEN" -w "-L asset http=%{http_code} bytes=%{size_download} t=%{time_total}s\n" "http://127.0.0.1:18101$asset"
rm -f /tmp/ovs.html
echo "== websocket upgrade through -L (VS Code remote protocol endpoint)"
curl -s -i -N --http1.1 --max-time 3 -b "vscode-tkn=$TOKEN" \
  -H "Connection: Upgrade" -H "Upgrade: websocket" -H "Sec-WebSocket-Version: 13" -H "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==" \
  "http://127.0.0.1:18101/?reconnectionToken=$(cat /proc/sys/kernel/random/uuid)&reconnection=false&skipWebSocketFrames=false" | head -1

echo "== stop server"
ssh $F poc "pkill -f 'openvscode-server/$VER/node'; echo stopped"
