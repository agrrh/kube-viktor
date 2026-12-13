# Quickstart

### Running locally

```
APP_KUBECONFIG_FILE=~/.kube/my-config.yml \
APP_PROM_ADDRESS=http://localhost:12345/api/v1/query \
APP_RUN_ONCE=yes \
APP_HANDLE_ACTION=log \
  python3 kube-viktor/main.py
```

### Running inside cluster

```
${EDITOR} deployment/kubernetes/deployment.yml
kubectl apply -f deployment/kubernetes
```

### Preparing payload

In this case, you run handle action `evict` when Pod reach `0.8` of memory limit:

```
metadata:
  labels:
    ...
    kube-viktor.agrrh.com/enabled: "true"
  annotations:
    ...
    kube-viktor.agrrh.com/handle-action: evict
    kube-viktor.agrrh.com/metric-threshold: "0.8"
```

In case you're dealing with Deployment, modify `spec.template.metadata` instead.

### Overriding metrics query

By default, the controller uses the query from `APP_PROM_QUERY` (or the built-in one) to analyze Pod metrics. A Pod can override it with the `kube-viktor.agrrh.com/metric-query` annotation:

```
metadata:
  annotations:
    kube-viktor.agrrh.com/metric-query: >-
      sum(container_memory_usage_bytes{{namespace="{namespace}",pod="{name}",container!="POD"}}) by (namespace, pod)
```

The query is formatted the same way as `APP_PROM_QUERY`: `{name}` and `{namespace}` are replaced with Pod values, so PromQL curly braces must be escaped as `{{` and `}}`.

For security reasons, the annotation is honored only for Pods listed as trusted on the controller side via `APP_TRUSTED_QUERY_OVERRIDES`. It should be a json list of `namespace/pod` patterns, where both parts are regular expressions matched as full matches:

- `namespace/pod` — exact match
- `namespace/(pod-.+)` — regex for the Pod name
- `(namespace-0[1-9])/(pod-.+)` — regexes for both namespace and Pod name

```
APP_TRUSTED_QUERY_OVERRIDES='["my-namespace/my-pod", "(my-namespace-0[1-9])/(pod-.+)"]'
```

The default is an empty list, so no Pod can override the query; annotations on untrusted Pods are ignored with a warning in logs.

Also, read more about possible [handle actions](./handle-actions.md).
