#!/usr/bin/env bash
set -euo pipefail

chart="deploy/helm-gateway"

for values in values.yaml values.dev.yaml values.prd.yaml; do
  if helm template kubetty-gateway "$chart" -f "$chart/$values" | grep -q '^kind: CiliumNetworkPolicy'; then
    echo "ERROR: $values renders a CiliumNetworkPolicy; the CI deployer cannot manage that kind yet"
    exit 1
  fi
done

policy=$(helm template kubetty-gateway "$chart" --set networkPolicy.enabled=true --show-only templates/networkpolicy.yaml)
deployment=$(helm template kubetty-gateway "$chart" --show-only templates/deployment.yaml)

pod_labels=$(sed -n '/^  selector:/,/^  template:/p' <<<"$deployment" | grep 'app.kubernetes.io/' | sed 's/^ *//' | sort)
policy_labels=$(sed -n '/endpointSelector:/,/ingress:/p' <<<"$policy" | grep 'app.kubernetes.io/' | sed 's/^ *//' | sort)
if [[ -z "$pod_labels" || "$pod_labels" != "$policy_labels" ]]; then
  echo "ERROR: the policy endpointSelector does not match the gateway Deployment selector"
  diff <(echo "$pod_labels") <(echo "$policy_labels") || true
  exit 1
fi

for want in '- host' '- remote-node' 'k8s:io.kubernetes.pod.namespace: "monitoring"'; do
  if ! grep -Fq -- "$want" <<<"$policy"; then
    echo "ERROR: the gateway policy does not admit: $want"
    exit 1
  fi
done

echo "Gateway network policy tests passed"
