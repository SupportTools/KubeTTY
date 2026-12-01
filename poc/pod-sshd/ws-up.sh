#!/bin/bash
# Pod-network transport POC: relay pod (gateway stand-in), client pod, bridge Service and NetworkPolicies.
# Run after up.sh and host-key-secret.sh. BIN is the linux/amd64 poc-sshws binary.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
work=${WORK:-$HOME/work/kubetty/poc-sshd}
bin=${BIN:-$work/poc-sshws}
ns=kubetty-poc-sshd
ctx=${CTX:-a1-ops-prd}
image=$(kubectl --context "$ctx" -n "$ns" get deploy poc-sshd -o jsonpath='{.spec.template.spec.containers[?(@.name=="kubetty")].image}')
k() { kubectl --context "$ctx" -n "$ns" "$@"; }

if ! k get secret poc-relay-token > /dev/null 2>&1; then
  tmp=$(mktemp)
  head -c 32 /dev/urandom | base64 | tr -d '/+=\n' > "$tmp"
  k create secret generic poc-relay-token --from-file=token="$tmp" > /dev/null
  rm -f "$tmp"
fi

k apply -f - << EOF
apiVersion: v1
kind: ServiceAccount
metadata: {name: poc-relay}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: poc-relay}
rules:
- {apiGroups: [""], resources: [pods], verbs: [get, list]}
- {apiGroups: [""], resources: [pods/portforward], verbs: [create]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: poc-relay}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: poc-relay}
subjects: [{kind: ServiceAccount, name: poc-relay, namespace: $ns}]
---
apiVersion: v1
kind: Service
metadata: {name: poc-sshd-bridge}
spec:
  selector: {app: poc-sshd}
  ports: [{name: ssh-ws, port: 8022, targetPort: 8022}]
---
apiVersion: v1
kind: Service
metadata: {name: poc-relay}
spec:
  selector: {app: poc-relay}
  ports: [{name: http, port: 8080, targetPort: 8080}]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: poc-sshd-bridge}
spec:
  podSelector: {matchLabels: {app: poc-sshd}}
  policyTypes: [Ingress]
  ingress:
  - from: [{podSelector: {matchLabels: {app: poc-relay}}}]
    ports: [{port: 8022, protocol: TCP}]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: poc-relay}
spec:
  podSelector: {matchLabels: {app: poc-relay}}
  policyTypes: [Ingress]
  ingress:
  - from: [{podSelector: {matchLabels: {app: poc-client}}}]
    ports: [{port: 8080, protocol: TCP}]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: poc-client}
spec:
  podSelector: {matchLabels: {app: poc-client}}
  policyTypes: [Ingress]
---
apiVersion: v1
kind: Pod
metadata:
  name: poc-relay
  labels: {app: poc-relay, kubetty.io/poc: sshd}
spec:
  serviceAccountName: poc-relay
  imagePullSecrets: [{name: harbor-supporttools}]
  affinity:
    podAntiAffinity:
      preferredDuringSchedulingIgnoredDuringExecution:
      - weight: 100
        podAffinityTerm: {topologyKey: kubernetes.io/hostname, labelSelector: {matchLabels: {kubetty.io/poc: sshd}}}
  containers:
  - name: relay
    image: $image
    command: [bash, -c, 'until [ -x /work/poc-sshws ]; do sleep 1; done; exec /work/poc-sshws relay -listen :8080 -token-file /etc/relay/token -ws-target ws://poc-sshd-bridge.$ns.svc:8022/ssh -bridge-stats http://poc-sshd-bridge.$ns.svc:8022/stats -namespace $ns -selector app=poc-sshd -port 22']
    ports: [{containerPort: 8080}]
    resources:
      requests: {cpu: 100m, memory: 128Mi}
      limits: {cpu: "2", memory: 1Gi}
    volumeMounts:
    - {name: work, mountPath: /work}
    - {name: token, mountPath: /etc/relay, readOnly: true}
  volumes:
  - {name: work, emptyDir: {}}
  - {name: token, secret: {secretName: poc-relay-token}}
---
apiVersion: v1
kind: Pod
metadata:
  name: poc-client
  labels: {app: poc-client, kubetty.io/poc: sshd}
spec:
  automountServiceAccountToken: false
  imagePullSecrets: [{name: harbor-supporttools}]
  affinity:
    podAntiAffinity:
      preferredDuringSchedulingIgnoredDuringExecution:
      - weight: 100
        podAffinityTerm: {topologyKey: kubernetes.io/hostname, labelSelector: {matchLabels: {kubetty.io/poc: sshd}}}
  containers:
  - name: client
    image: $image
    command: [sleep, infinity]
    resources:
      requests: {cpu: 500m, memory: 1Gi}
      limits: {cpu: "2", memory: 4Gi}
    volumeMounts:
    - {name: work, mountPath: /work}
    - {name: token, mountPath: /etc/relay, readOnly: true}
  volumes:
  - {name: work, emptyDir: {sizeLimit: 8Gi}}
  - {name: token, secret: {secretName: poc-relay-token}}
EOF

k wait --for=condition=Ready pod/poc-client --timeout=600s
k wait --for=jsonpath='{.status.phase}'=Running pod/poc-relay --timeout=600s

put() {
  local target=$1 container=$2 dir=$3
  k exec "$target" -c "$container" -- mkdir -p "$dir"
  k cp -c "$container" "$bin" "$target:$dir/poc-sshws.tmp"
  k exec "$target" -c "$container" -- bash -c "chmod 755 $dir/poc-sshws.tmp && mv $dir/poc-sshws.tmp $dir/poc-sshws"
}
project=$(k get pod -l app=poc-sshd -o jsonpath='{.items[0].metadata.name}')
put "$project" kubetty /home/mmattox/.poc-sshws
put poc-relay relay /work
put poc-client client /work

bash "$work/src/sign-user.sh" "$work/client/id_ed25519.pub" alice@kubetty poc-sshd "${CERT_TTL:-+10h}"
k exec poc-client -c client -- mkdir -p /work/client /work/data
k cp -c client "$work/client/id_ed25519" poc-client:/work/client/id_ed25519
k cp -c client "$work/client/id_ed25519-cert.pub" poc-client:/work/client/id_ed25519-cert.pub
echo "@cert-authority poc-sshd.kubetty $(cat "$work/ca/host_ca.pub")" > "$work/kh-ca"
k cp -c client "$work/kh-ca" poc-client:/work/known_hosts
for f in "$here"/tests/ws/* "$here/tests/pty-test.py"; do k cp -c client "$f" "poc-client:/work/$(basename "$f")"; done
k exec poc-client -c client -- bash -c 'chmod 600 /work/client/id_ed25519 && chmod +x /work/*.sh /work/*.py'
k get pods -o wide
