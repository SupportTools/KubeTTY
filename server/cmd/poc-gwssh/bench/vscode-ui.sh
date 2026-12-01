#!/usr/bin/env bash
set -uo pipefail
cd "$HOME/work/kubetty/poc-gwssh"
export PATH="$HOME/bin:/usr/local/bin:/usr/bin:/bin" KUBECONFIG="$HOME/.kube/mattox/a1-ops-prd"
F="-F $PWD/ssh_config"
VER=1.109.5
./poc-gwssh -kubeconfig "$KUBECONFIG" -context a1-ops-prd -host-key "$PWD/gwssh_host_ed25519" \
  -authorized-keys "$PWD/authorized_keys" -as "${AS:-}" >> "$PWD/vscode-ui-server.log" 2>&1 &
SPID=$!
stop_remote() { ssh $F poc "pkill -f '[o]penvscode-server/$VER/node'; true"; }
trap 'stop_remote; kill $SPID 2>/dev/null' EXIT
for _ in $(seq 1 50); do ss -ltn | grep -q '127.0.0.1:2222 ' && break; sleep 0.1; done
ssh $F -T poc bash <<SCRIPT
pkill -f '[o]penvscode-server/$VER/node'
setsid nohup \$HOME/.openvscode-server/$VER/bin/openvscode-server --host 127.0.0.1 --port 3000 --without-connection-token \
  > \$HOME/.openvscode-server/ui.log 2>&1 < /dev/null &
for i in \$(seq 1 50); do grep -q 'listening on' \$HOME/.openvscode-server/ui.log && { echo ready; exit 0; }; sleep 0.2; done
echo not-ready; exit 1
SCRIPT
timeout "${HOLD:-1200}" ssh $F -o ExitOnForwardFailure=yes -N -L 127.0.0.1:18101:127.0.0.1:3000 poc
