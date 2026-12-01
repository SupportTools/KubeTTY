#!/bin/bash
work=$HOME/work/kubetty/poc-sshd
bash "$work/src/sign-user.sh" "$work/client/pc_key.pub" alice@kubetty poc-sshd +5m
