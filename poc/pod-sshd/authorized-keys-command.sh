#!/bin/bash
# Stand-in for a gateway lookup: prints the key if it is registered for this project.
# Args from sshd: %u user, %f fingerprint, %t key type, %k base64 key.
set -euo pipefail
user=$1 fp=$2 type=$3 key=$4
[ "$user" = mmattox ] || exit 0
while read -r rtype rkey kubetty_user; do
  if [ "$rtype" = "$type" ] && [ "$rkey" = "$key" ]; then
    echo "[akc] $(date '+%F %T') accept $fp for kubetty_user=$kubetty_user" >> /tmp/kubetty-sshd/akc.log
    echo "$rtype $rkey $kubetty_user"
    exit 0
  fi
done < /etc/kubetty/ssh/registered_keys
echo "[akc] $(date '+%F %T') reject $fp" >> /tmp/kubetty-sshd/akc.log
