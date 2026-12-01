#!/bin/sh
set -e
mkdir -p /tmp/sshd && cd /tmp/sshd
[ -f hk ] || ssh-keygen -q -t ed25519 -N "" -f hk
cat > cfg <<CFG
Port 2022
ListenAddress 127.0.0.1
HostKey /tmp/sshd/hk
PidFile /tmp/sshd/pid
AuthorizedKeysFile /tmp/sshd/ak
UsePAM no
PasswordAuthentication no
StrictModes no
Subsystem sftp internal-sftp
CFG
cat > ak
pkill -f "sshd -f /tmp/sshd/cfg" || true
/usr/sbin/sshd -f /tmp/sshd/cfg -E /tmp/sshd/log
sleep 1; pgrep -fa "sshd -f /tmp/sshd/cfg" | head -1
mkdir -p /home/mmattox/dl; [ -f /home/mmattox/dl/1g.bin ] || head -c 1G /dev/urandom > /home/mmattox/dl/1g.bin; ls -l /home/mmattox/dl
