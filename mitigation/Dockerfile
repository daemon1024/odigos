# syntax=docker/dockerfile:1
# The mitigation node agent, the lego objects it links rules from, and the
# Mitigations it applies when started without a cluster. Build from the
# repository root:
#
#   docker build -f mitigation/Dockerfile --secret id=github_token,env=GITHUB_TOKEN -t mitigation .
#
# go.mod must require a published github.com/odigos-io/lego-ebpf version: a
# local-development replace (../../lego-ebpf) points outside the build context.
#
# The agent loads eBPF programs, attaches uprobes and ptraces the processes it
# enforces on: run it privileged, with hostPID, as root.

######### Agent builder #########
FROM --platform=$BUILDPLATFORM golang:1.27.5 AS builder
# runtime-detector's `make generate` compiles its eBPF programs with bpf2go.
RUN apt-get update && \
    apt-get install -y --no-install-recommends clang llvm libbpf-dev && \
    rm -rf /var/lib/apt/lists/*
# lego-ebpf, ebpf-core and runtime-detector are private.
ENV GOPRIVATE=github.com/odigos-io/*

WORKDIR /workspace
# mitigation replaces these odigos modules with local paths.
COPY common/ common/
COPY procdiscovery/ procdiscovery/
COPY mitigation/go.mod mitigation/go.sum mitigation/Makefile mitigation/
WORKDIR /workspace/mitigation
# required=true only catches a missing secret; a secret declared from an unset variable arrives
# empty, hence the test. git gets the token only as per-command config, so it is never written
# into a layer.
RUN --mount=type=secret,id=github_token,env=GITHUB_TOKEN,required=true \
    --mount=type=cache,target=/go/pkg \
    test -n "$GITHUB_TOKEN" || { echo "The github_token secret is empty; set GITHUB_TOKEN." >&2; exit 1; } && \
    GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0="url.https://x-access-token:${GITHUB_TOKEN}@github.com/.insteadOf" \
    GIT_CONFIG_VALUE_0="https://github.com/" \
    go mod download

COPY mitigation/cmd/ cmd/
COPY mitigation/pkg/ pkg/
ARG TARGETARCH
ARG LD_FLAGS
# The lego-ebpf and ebpf-core sources go to the legos stage: their versions are the ones the agent links.
# Every command gets the token: with the layer above cached and the /go/pkg cache gone, they download the modules.
RUN --mount=type=secret,id=github_token,env=GITHUB_TOKEN,required=true \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg \
    test -n "$GITHUB_TOKEN" || { echo "The github_token secret is empty; set GITHUB_TOKEN." >&2; exit 1; } && \
    export GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0="url.https://x-access-token:${GITHUB_TOKEN}@github.com/.insteadOf" \
    GIT_CONFIG_VALUE_0="https://github.com/" && \
    make generate && \
    CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="${LD_FLAGS}" -o /out/mitigation ./cmd/mitigation && \
    rm -rf /lego-ebpf-src /ebpf-core-src && \
    cp -r "$(go list -m -f '{{.Dir}}' github.com/odigos-io/lego-ebpf)" /lego-ebpf-src && \
    cp -r "$(go list -m -f '{{.Dir}}' github.com/odigos-io/ebpf-core)" /ebpf-core-src && \
    chmod -R u+w /lego-ebpf-src /ebpf-core-src

######### Lego objects #########
# The legos are compiled for the image's own architecture, by lego-ebpf's Makefile, so this stage
# runs on the target platform.
FROM debian:trixie-slim AS legos
RUN apt-get update && \
    apt-get install -y --no-install-recommends clang llvm libbpf-dev linux-libc-dev make && \
    rm -rf /var/lib/apt/lists/*
COPY --from=builder /lego-ebpf-src /lego-ebpf-src
COPY --from=builder /ebpf-core-src /ebpf-core-src
RUN make -C /lego-ebpf-src legos BUILD=/out EBPF_CORE=/ebpf-core-src

######### Final Image #########
FROM gcr.io/distroless/static-debian12
COPY --from=builder /out/mitigation /usr/local/bin/mitigation
COPY --from=legos /out/legos /legos
COPY mitigation/mitigations/ /mitigations/
ENTRYPOINT ["/usr/local/bin/mitigation"]
# Without arguments: enforce what /mitigations says, on this host's processes.
# In a cluster the DaemonSet passes -in-cluster instead of the directory.
CMD ["-legos=/legos", "/mitigations"]
