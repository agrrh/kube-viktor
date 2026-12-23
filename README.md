<!-- TODO: Add logo -->

# kube-viktor

kube-viktor is dead simple controller to run evctions before OOM gets into business.

<!-- TODO: Add shields.io -->

## Getting started

- [Installation instructions →](./docs/quickstart.md)
- [Full documentation →](./docs)

## Features

- Watches for Pods
- Filters Pods based on controller settings
- Annotation-driven behavior

## How it works

The controller watches Pods through the Kubernetes API, checks their memory usage against a threshold in Prometheus, and applies the configured action - or the one from Pod annotations - before OOM gets into business:

```mermaid
flowchart TD
    ENV["APP_* environment variables<br/>labels selector, action, Prometheus,<br/>threshold, trusted overrides"] --> LOOP

    LOOP["Controller loop<br/>every APP_LOOP_DELAY seconds, or once"] --> STREAM

    subgraph SELECTOR["PodSelector — Pod watch"]
        STREAM["Watch Pods from all namespaces<br/>with the configured label selector"]
        SUIT{"Running, has labels<br/>and memory limits?"}
        STREAM --> SUIT
    end

    SUIT -- yes --> QUERY
    SUIT -- no --> KEEP["Leave Pod alone"]

    subgraph ANALYZER["PodMetricsAnalyzer — metrics check"]
        QUERY["Query Prometheus for memory usage<br/>(default query, or annotation override —<br/>honored for trusted Pods only)"]
        HOT{"usage > threshold?<br/>(default, or annotation override)"}
        QUERY --> HOT
    end

    HOT -- yes --> HANDLE
    HOT -- "no / +inf / error" --> KEEP

    subgraph EVICTOR["PodEvictor — handle Pod"]
        HANDLE{"action: default, or<br/>annotation override"}
        LOG["log — just report to logs"]
        EVICT["evict — create an Eviction object<br/>(respects PodDisruptionBudget)"]
        DELETE["delete — delete the Pod"]
        HANDLE --> LOG
        HANDLE --> EVICT
        HANDLE --> DELETE
    end

    STREAM -. "on watch error: retry in 5s" .-> STREAM
```

## E2E tests

The repository ships end-to-end tests for the controller, run against a local kind or minikube cluster with [chainsaw](https://github.com/kyverno/chainsaw): `make e2e` (a kubeconfig must be provided explicitly — `KUBECONFIG=... make e2e` or `./test/e2e/run.sh --kubeconfig ...`). Five scenarios cover the log/evict/delete actions, below-threshold behavior, and annotation query overrides. Details: [test/e2e/README.md](./test/e2e/README.md).

## Community & support

- Create [GitHub Issues](https://github.com/agrrh/kube-viktor/issues) for bug reports and feature requests.

## Contributing

Have a look through existing [Issues](https://github.com/agrrh/kube-viktor/issues) and [Pull Requests](https://github.com/agrrh/kube-viktor/pulls) that you could help with. If you'd like to request a feature or report a bug, please [create a GitHub Issue](https://github.com/agrrh/kube-viktor/issues) using one of the templates provided.

<!-- [See contribution guide →](https://github.com/agrrh/kube-viktor/blob/master/CONTRIBUTING.md) -->

## License

[MIT](./LICENSE) © Kirill K (https://github.com/agrrh)
