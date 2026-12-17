# kube-viktor end-to-end tests

End-to-end tests for the kube-viktor controller, run against a local
[kind](https://kind.sigs.k8s.io/) or [minikube](https://minikube.sigs.k8s.io/)
cluster with [chainsaw](https://github.com/kyverno/chainsaw) (Kyverno).

Every scenario deploys the controller, a stub Prometheus, and RBAC inside its
own ephemeral namespace, creates target Pods, and asserts the controller's
behavior (log phrases and Pod states). No real Prometheus is needed: the stub
answers every query with a configurable memory usage ratio.

## Prerequisites

- Docker (running) — the runner builds both images locally.
- A local **kind** or **minikube** cluster. Other cluster types are rejected
  by the runner (it detects the type from `kubectl config current-context`).
- `kubectl`.
- `chainsaw` — tested with **v0.2.15**: `go install github.com/kyverno/chainsaw@v0.2.15`
  (https://github.com/kyverno/chainsaw). Newer versions are untested here.

## Kubeconfig is a hard requirement

The runner refuses to start without an explicit kubeconfig — there is
deliberately **no fallback** to `~/.kube/config`:

```sh
KUBECONFIG=/path/to/config make e2e
# or
./test/e2e/run.sh --kubeconfig /path/to/config
```

Without either, it fails with
`error: kubeconfig is not provided; pass --kubeconfig <path> or set KUBECONFIG env`.

## Running

```sh
make e2e                          # run all scenarios
make e2e E2E_FILTER=log           # run only tests matching the regex "log"
./test/e2e/run.sh --kubeconfig ~/.kube/config-kind   # direct runner invocation
```

Extra chainsaw arguments can be passed after `--`; they are appended to the
runner's own flags (`--assert-timeout 60s --exec-timeout 30s`), so a repeated
flag overrides it:

```sh
./test/e2e/run.sh --kubeconfig /path/to/config -- --assert-timeout 120s
```

Environment variables recognized by `run.sh`:

| Variable            | Meaning                                        | Default |
|---------------------|------------------------------------------------|---------|
| `KUBECONFIG`        | path to the kubeconfig (or use `--kubeconfig`) | —       |
| `E2E_FILTER`        | regex of test names to run (`--include-test-regex`) | —   |
| `KIND_CLUSTER_NAME` | kind cluster name to load images into          | `kind`  |

## Container image

`test/e2e/Dockerfile` packages the whole toolchain — chainsaw (pinned to the
tested version), docker CLI, kubectl, kind and minikube — so the suite can run
without installing anything on the host. Build it from the repository root and
mount the checkout plus the host docker socket:

```sh
docker build -f test/e2e/Dockerfile -t kube-viktor-e2e .
docker run --rm \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$PWD:/work" -w /work \
  -e KUBECONFIG=/work/kubeconfig \
  kube-viktor-e2e make e2e
```

The image carries tools only; `run.sh` still builds the controller/stub images
from the mounted checkout and loads them into the cluster.

## Scenarios

| Test                  | What it verifies |
|-----------------------|------------------|
| `log-action`          | A Pod over the threshold (stub 0.95 > default 0.8) with the default `log` action: the controller logs `Performing LOG action` and `Listed 1 Pod(s), where 1 Pod(s) were selected`; the Pod keeps running. |
| `evict-action`        | The `evict` action: the controller logs `Performing EVICT action` and the Eviction API accepts it (no PDB), so the Pod gets a `deletionTimestamp`. |
| `delete-action`       | The `delete` action: the controller logs `Performing DELETE action` and the Pod gets a `deletionTimestamp`. |
| `below-threshold`     | A Pod below the threshold (stub 0.1 < 0.8): the controller sees it (`Listed 1 Pod(s), where 0 Pod(s) were selected`) but logs no action; the Pod keeps running. |
| `annotation-override` | Per-Pod `kube-viktor.agrrh.com/metric-query` annotations: a trusted Pod (`APP_TRUSTED_QUERY_OVERRIDES='[".*/override-target"]'`) has its annotation query used (stub per-Pod 0.95 → over threshold → `Performing LOG action`); an untrusted Pod's identical annotation is ignored (`is not trusted to override metric query`); a Pod without annotations stays below threshold. All three keep running. |

Target Pods are `registry.k8s.io/pause:3.10` with a 64Mi memory limit and the
`kube-viktor.agrrh.com/enabled: "true"` label. Every scenario also sets
`APP_LABELS_SELECTOR` to that label, so the controller only ever considers the
scenario's own target Pods.

## How it works

`run.sh` (invoked by `make e2e`):

1. Requires the kubeconfig first (see above), then preflights `docker`,
   `kubectl`, `chainsaw`, and cluster reachability.
2. Detects the cluster type from the current context (`kind-*` → kind,
   `minikube` → minikube).
3. Builds `kube-viktor:e2e` (from the repository root) and
   `kube-viktor-stub:e2e` (from `stub-prometheus/`).
4. Loads both images into the cluster (`kind load docker-image` /
   `minikube image load`).
5. Runs `chainsaw test test/e2e/scenarios`.

Each chainsaw Test gets its own ephemeral namespace (created and removed by
chainsaw). The cluster-scoped `ClusterRole`/`ClusterRoleBinding` are named
`kube-viktor` and are deleted by chainsaw's cleanup. Because those names are
shared cluster-wide, every Test sets `concurrent: false` — the scenarios run
strictly sequentially; do not try to parallelize them.

## Troubleshooting

- **`ImagePullBackOff` on `kube-viktor:e2e` or `kube-viktor-stub:e2e`** — the
  image was not loaded into the cluster (or the cluster type detection picked
  the wrong tool). Re-run `run.sh`; it reloads the images every time.
- **Tests fail each other / `ClusterRoleBinding` conflicts** — someone removed
  `concurrent: false` from a scenario. The shared cluster-scoped names require
  sequential execution.
- **Debugging metrics** — the stub logs every query it receives:
  `kubectl logs -n <test-namespace> deployment/stub-prometheus` (the namespace
  is printed by chainsaw when the test starts).
- **`unsupported cluster type`** — the runner only recognizes kind and
  minikube contexts; point `KUBECONFIG` at a kind/minikube config.

## Stub Prometheus

`stub-prometheus/` is a separate Go module (stdlib only, the repository's
`go.mod` is untouched). It serves `/api/v1/query` and answers every query
with a memory usage ratio: `STUB_VALUES` (JSON `{podName: value}`) per Pod,
`STUB_DEFAULT` otherwise; an invalid configuration exits with status 1 at
startup. Run its unit tests with `go test ./...` from `stub-prometheus/`.

## Local gates

Without a cluster, the following checks catch everything except real runtime
behavior:

| Command (from the repo root)          | What it verifies |
|---------------------------------------|------------------|
| `go test ./test/e2e/`                 | every scenario yaml exists and parses |
| `(cd test/e2e/exprgate && go test ./...)` | every `(expr)` assertion-tree key in the scenarios compiles with the same jmespath parser chainsaw uses — numeric literals in comparisons (e.g. `readyReplicas == 1`) fail here instead of at runtime |
| `(cd test/e2e/stub-prometheus && go test ./...)` | stub unit tests |
| `chainsaw lint test -f test/e2e/scenarios/<name>/chainsaw-test.yaml` | scenario JSON schema (does not compile expressions) |
| `sh -n test/e2e/run.sh`               | runner syntax |