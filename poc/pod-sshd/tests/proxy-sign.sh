#!/bin/bash
# Simulates `kubetty ssh-proxy`: refresh the cert, then pipe bytes to the port-forward.
set -euo pipefail
work=$HOME/work/kubetty/poc-sshd
sleep "${1:-0}"
bash "$work/src/sign-user.sh" "$work/client/pc_key.pub" alice@kubetty poc-sshd +5m
[ "${2:-}" = agent ] && SSH_AUTH_SOCK=$work/agent.sock ssh-add -q -t 300 "$work/client/pc_key" 2> /dev/null
exec socat - TCP:127.0.0.1:2223
