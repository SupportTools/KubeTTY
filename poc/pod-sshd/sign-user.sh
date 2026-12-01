#!/bin/bash
# Stand-in for the gateway issuing a short-lived user cert after KubeTTY login.
# usage: sign-user.sh <pubkey> <kubetty-user> <project> [validity, default +5m]
set -euo pipefail
work=${WORK:-$HOME/work/kubetty/poc-sshd}
pub=$1 user=$2 project=$3 validity=${4:-+5m}
serial=$(date +%s%N | cut -c1-15)
ssh-keygen -q -s "$work/ca/user_ca" -I "$user" -z "$serial" -n "kubetty-project:$project" \
  -V "-1m:$validity" -O clear -O permit-pty -O permit-port-forwarding "$pub"
