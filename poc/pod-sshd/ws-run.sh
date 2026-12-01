#!/bin/bash
# Starts a script detached in the client pod, waits for it, and saves its log on the test host.
# usage: ws-run.sh <script in /work> <name>
set -uo pipefail
k() { kubectl --context "${CTX:-a1-ops-prd}" -n kubetty-poc-sshd "$@"; }
script=$1 name=$2
out=$HOME/work/kubetty/poc-sshd/evidence-$name.txt
k exec poc-client -- bash -c "rm -f /work/$name.log; setsid -f bash -c 'bash /work/$script > /work/$name.log 2>&1; echo EXIT=\$? >> /work/$name.log' < /dev/null > /dev/null 2>&1"
until k exec poc-client -- grep -q '^EXIT=' "/work/$name.log" 2> /dev/null; do sleep 30; done
k exec poc-client -- cat "/work/$name.log" > "$out"
echo "saved $out"
