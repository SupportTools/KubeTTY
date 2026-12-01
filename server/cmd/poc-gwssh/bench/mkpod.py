import json, sys, uuid
d = json.load(sys.stdin)
t = d["spec"]["template"]
labels = {
    "app.kubernetes.io/component": "project",
    "app.kubernetes.io/instance": "poc-gwssh",
    "app.kubernetes.io/name": "kubetty",
    "kubetty.io/environment": "poc",
    "kubetty.io/project": "poc-gwssh",
}
t["metadata"] = {"labels": labels}
spec = t["spec"]
spec.pop("serviceAccount", None)
spec.pop("serviceAccountName", None)
spec["hostname"] = "poc-gwssh"
spec["volumes"][0]["persistentVolumeClaim"]["claimName"] = "poc-gwssh-data"
spec["topologySpreadConstraints"][0]["labelSelector"]["matchLabels"]["kubetty.io/environment"] = "poc"
for c in spec["containers"]:
    if c["name"] == "kubetty":
        c.pop("envFrom", None)
        for e in c["env"]:
            if e["name"] == "SESSION_ID": e["value"] = str(uuid.uuid4())
            if e["name"] in ("DEPLOYMENT_ID", "KUBETTY_PROJECT"): e["value"] = "poc-gwssh"
ns = "kubetty-poc-gwssh"
out = {"apiVersion": "v1", "kind": "List", "items": [
    {"apiVersion": "v1", "kind": "PersistentVolumeClaim",
     "metadata": {"name": "poc-gwssh-data", "namespace": ns, "labels": labels},
     "spec": {"accessModes": ["ReadWriteOnce"], "storageClassName": "longhorn",
              "resources": {"requests": {"storage": "20Gi"}}}},
    {"apiVersion": "apps/v1", "kind": "Deployment",
     "metadata": {"name": "poc-gwssh", "namespace": ns, "labels": labels},
     "spec": {"replicas": 1, "strategy": {"type": "Recreate"},
              "selector": {"matchLabels": {k: labels[k] for k in ("app.kubernetes.io/instance", "app.kubernetes.io/name", "kubetty.io/project")}},
              "template": t}},
]}
json.dump(out, sys.stdout, indent=1)
