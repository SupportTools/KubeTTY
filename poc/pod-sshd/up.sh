#!/bin/bash
# Creates kubetty-poc-sshd with a copy of one kubetty-projects-dev project Deployment plus sshd.
# Run on the test host. Secrets stay in $WORK and in the cluster; nothing is printed.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
work=${WORK:-$HOME/work/kubetty/poc-sshd}
ns=kubetty-poc-sshd
src_ns=kubetty-projects-dev
src_deploy=${SRC_DEPLOY:-kubetty-project-test-project}
ctx=${CTX:-a1-ops-prd}
k() { kubectl --context "$ctx" "$@"; }

mkdir -p "$work/ca" "$work/client"
chmod 700 "$work" "$work/ca" "$work/client"
[ -f "$work/ca/user_ca" ] || ssh-keygen -q -t ed25519 -N '' -C kubetty-poc-user-ca -f "$work/ca/user_ca"
[ -f "$work/ca/host_ca" ] || ssh-keygen -q -t ed25519 -N '' -C kubetty-poc-host-ca -f "$work/ca/host_ca"
[ -f "$work/client/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -C poc-client -f "$work/client/id_ed25519"
awk '{print $1, $2, "alice@kubetty"}' "$work/client/id_ed25519.pub" > "$work/registered_keys"

k create namespace "$ns" --dry-run=client -o yaml | k apply -f -
k get secret harbor-supporttools -n "$src_ns" -o json |
  jq --arg ns "$ns" '{apiVersion, kind, type, data, metadata: {name: .metadata.name, namespace: $ns}}' |
  k apply -f - > /dev/null
k -n "$ns" create secret generic poc-sshd-env --from-literal=POC_FAKE_TOKEN=not-a-real-secret \
  --dry-run=client -o yaml | k apply -f -
k -n "$ns" create serviceaccount poc-sshd --dry-run=client -o yaml | k apply -f -
k -n "$ns" create configmap poc-sshd-config \
  --from-file=sshd_config="$here/sshd_config" \
  --from-file=start.sh="$here/start-sshd.sh" \
  --from-file=authorized-keys="$here/authorized-keys-command.sh" \
  --from-file=user_ca.pub="$work/ca/user_ca.pub" \
  --from-file=registered_keys="$work/registered_keys" \
  --dry-run=client -o yaml | k apply -f -

k apply -f - << EOF
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: poc-sshd-data, namespace: $ns}
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: longhorn
  resources: {requests: {storage: 20Gi}}
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: poc-sshd, namespace: $ns}
spec:
  podSelector: {matchLabels: {app: poc-sshd}}
  policyTypes: [Ingress]
  ingress:
  - from:
    - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kubetty-gateway-dev}}
    ports:
    - {port: 8080, protocol: TCP}
    - {port: 5901, protocol: TCP}
EOF

k get deploy "$src_deploy" -n "$src_ns" -o json | jq --arg ns "$ns" --arg sid "$(uuidgen)" --arg auth "${KUBETTY_SSH_AUTH:-ca}" '
  .spec.template.spec as $s
  | {apiVersion: "apps/v1", kind: "Deployment",
     metadata: {name: "poc-sshd", namespace: $ns, labels: {app: "poc-sshd"}},
     spec: {replicas: 1, strategy: {type: "Recreate"},
       selector: {matchLabels: {app: "poc-sshd"}},
       template: {metadata: {labels: {app: "poc-sshd", "kubetty.io/poc": "sshd"}},
         spec: ($s
           | .hostname = "poc-sshd" | .serviceAccountName = "poc-sshd"
           | .affinity = {podAntiAffinity: {preferredDuringSchedulingIgnoredDuringExecution: [{weight: 100,
               podAffinityTerm: {topologyKey: "kubernetes.io/hostname", labelSelector: {matchLabels: {"kubetty.io/poc": "sshd"}}}}]}}
           | del(.serviceAccount, .topologySpreadConstraints)
           | .volumes = [(.volumes[] | if .name == "data" then .persistentVolumeClaim.claimName = "poc-sshd-data" else . end),
               {name: "ssh-config", configMap: {name: "poc-sshd-config", defaultMode: 493}},
               {name: "ssh-host", secret: {secretName: "poc-sshd-host-key", optional: true, defaultMode: 288}}]
           | .containers |= map(if .name == "kubetty" then
               .command = ["/etc/kubetty/ssh/start.sh"]
               | .env |= map(
                   if .name == "DEPLOYMENT_ID" or .name == "KUBETTY_PROJECT" then .value = "poc-sshd"
                   elif .name == "SESSION_ID" then .value = $sid else . end)
               | .env += [{name: "KUBETTY_SSH_AUTH", value: $auth}]
               | .envFrom = [{secretRef: {name: "poc-sshd-env", optional: true}}]
               | .volumeMounts += [
                   {name: "ssh-config", mountPath: "/etc/kubetty/ssh", readOnly: true},
                   {name: "ssh-host", mountPath: "/etc/kubetty/ssh-host", readOnly: true},
                   {name: "ssh-config", mountPath: "/usr/local/sbin/kubetty-authorized-keys", subPath: "authorized-keys", readOnly: true}]
             else . end))}}}' | k apply -f -

k -n "$ns" rollout status deploy/poc-sshd --timeout=600s
