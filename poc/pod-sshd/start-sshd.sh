#!/bin/bash
set -euo pipefail

run=/tmp/kubetty-sshd
cfg_src=/etc/kubetty/ssh
host_src=/etc/kubetty/ssh-host

log() { echo "[sshd-start] $(date '+%F %T.%3N') $*" >&2; }
log begin

umask 077
mkdir -p "$run"
cfg="$run/sshd_config"
cp "$cfg_src/sshd_config" "$cfg"

if [ -f "$host_src/ssh_host_ed25519_key" ]; then
  cp "$host_src/ssh_host_ed25519_key" "$host_src/ssh_host_ed25519_key-cert.pub" "$run/"
  printf 'HostKey %s\nHostCertificate %s\n' "$run/ssh_host_ed25519_key" "$run/ssh_host_ed25519_key-cert.pub" >> "$cfg"
  log "host key: secret $(ssh-keygen -lf "$run/ssh_host_ed25519_key" | awk '{print $2}')"
else
  rm -f "$run/ssh_host_ed25519_key"*
  ssh-keygen -q -t ed25519 -N '' -C "$HOSTNAME" -f "$run/ssh_host_ed25519_key"
  printf 'HostKey %s\n' "$run/ssh_host_ed25519_key" >> "$cfg"
  log "host key: generated $(ssh-keygen -lf "$run/ssh_host_ed25519_key" | awk '{print $2}')"
fi

# sshd StrictModes rejects files under the 0777 ConfigMap mount, so the principal comes from a root-owned binary.
printf 'AuthorizedPrincipalsCommand /bin/echo kubetty-project:%s\nAuthorizedPrincipalsCommandUser mmattox\n' "$KUBETTY_PROJECT" >> "$cfg"
if [ "${KUBETTY_SSH_AUTH:-ca}" = akc ]; then
  printf 'AuthorizedKeysCommand /usr/local/sbin/kubetty-authorized-keys %%u %%f %%t %%k\nAuthorizedKeysCommandUser mmattox\n' >> "$cfg"
fi

# sshd gives sessions a clean environment; SetEnv copies the container env so ssh matches the browser shell.
setenv=()
while IFS= read -r -d '' kv; do
  name=${kv%%=*} val=${kv#*=}
  case $name in HOME | PWD | OLDPWD | SHLVL | HOSTNAME | TERM | _ | KUBETTY_SSH_*) continue ;; esac
  [[ $name =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || continue
  if [[ $val == *[\"\\$'\n']* ]]; then
    log "SetEnv skips $name: value has a quote, backslash or newline"
    continue
  fi
  setenv+=("\"$name=$val\"")
done < <(env -0)
echo "SetEnv ${setenv[*]}" >> "$cfg"

/usr/sbin/sshd -t -f "$cfg"
(
  while :; do
    rc=0
    /usr/sbin/sshd -D -e -f "$cfg" || rc=$?
    log "sshd exited rc=$rc, restarting in 1s"
    sleep 1
  done
) &
log "sshd supervisor started (pid $!)"

# Pod-network POC: WebSocket /ssh bridge to sshd, started once the binary is copied onto the PVC.
bridge=/home/mmattox/.poc-sshws/poc-sshws
(
  while :; do
    if [ -x "$bridge" ]; then
      "$bridge" bridge -listen :8022 -target 127.0.0.1:22 || log "bridge exited rc=$?"
    fi
    sleep 2
  done
) &

exec /usr/local/bin/kubetty-entrypoint "$@"
