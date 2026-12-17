# syntax=docker/dockerfile:1
#
# Tooling image for the kube-viktor e2e suite: chainsaw (pinned to the
# version the local gates are tested against) plus everything
# test/e2e/run.sh needs — docker CLI, kubectl, kind, minikube.
#
# Build from the repository root:
#   docker build -f test/e2e/Dockerfile -t kube-viktor-e2e .
#
# Run the suite inside the container against the host docker daemon:
#   docker run --rm \
#     -v /var/run/docker.sock:/var/run/docker.sock \
#     -v "$PWD:/work" -w /work \
#     -e KUBECONFIG=/work/kubeconfig \
#     kube-viktor-e2e make e2e
#
# The image carries tools only: the repository is expected to be mounted at
# /work (run.sh builds the e2e images from the checkout and loads them into
# the cluster). kind nodes are created by the host docker daemon through the
# mounted socket; minikube is included for completeness but prefers a real
# machine/VM.

# Build chainsaw from source: v0.2.15 requires go >= 1.26 (its go.mod), so
# the base must be newer than the repository's own go 1.22.
FROM golang:1.26-alpine AS chainsaw-build
ARG CHAINSAW_VERSION=v0.2.15
RUN go install github.com/kyverno/chainsaw@${CHAINSAW_VERSION}

FROM alpine:3.20

# Pinned tool versions (kubectl stable, latest kind/minikube, docker CLI as
# of 2026-12-18; every URL verified reachable at pin time).
ARG KUBECTL_VERSION=v1.38.0
ARG KIND_VERSION=v0.33.0
ARG MINIKUBE_VERSION=v1.39.0
ARG DOCKER_VERSION=29.9.3
# Injected by BuildKit; the case below fails loudly on other platforms.
ARG TARGETARCH

RUN apk add --no-cache ca-certificates curl make

# docker CLI (client only — the daemon comes from the host via socket mount)
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) docker_arch=x86_64 ;; \
      arm64) docker_arch=aarch64 ;; \
      *) echo "unsupported TARGETARCH: '${TARGETARCH}'" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://download.docker.com/linux/static/stable/${docker_arch}/docker-${DOCKER_VERSION}.tgz" | tar -xz -C /tmp; \
    install -m 0755 /tmp/docker/docker /usr/local/bin/docker; \
    rm -rf /tmp/docker; \
    docker --version

# kubectl
RUN set -eux; \
    curl -fsSL -o /usr/local/bin/kubectl "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl"; \
    chmod 0755 /usr/local/bin/kubectl; \
    kubectl version --client

# kind
RUN set -eux; \
    curl -fsSL -o /usr/local/bin/kind "https://github.com/kubernetes-sigs/kind/releases/download/${KIND_VERSION}/kind-linux-${TARGETARCH}"; \
    chmod 0755 /usr/local/bin/kind; \
    kind --version

# minikube
RUN set -eux; \
    curl -fsSL -o /usr/local/bin/minikube "https://github.com/kubernetes/minikube/releases/download/${MINIKUBE_VERSION}/minikube-linux-${TARGETARCH}"; \
    chmod 0755 /usr/local/bin/minikube; \
    minikube version

COPY --from=chainsaw-build /go/bin/chainsaw /usr/local/bin/chainsaw
RUN chainsaw version

WORKDIR /work
CMD ["sh"]
