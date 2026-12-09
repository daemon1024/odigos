FROM --platform=$BUILDPLATFORM golang:1.27.5 AS builder
ENV GOFIPS140=v1.26.0-cd900eea

WORKDIR /workspace
# instrumentor/enterprise replaces these odigos modules with local paths.
COPY actions/ actions/
COPY api/ api/
COPY common/ common/
COPY destinations/ destinations/
COPY distros/ distros/
COPY k8sutils/ k8sutils/
COPY odigosauth/ odigosauth/
COPY profiles/ profiles/
COPY recommendations/ recommendations/
COPY status/ status/
COPY instrumentor/ instrumentor/
WORKDIR /workspace/instrumentor/enterprise
RUN --mount=type=cache,target=/go/pkg \
    go mod download && go mod verify
ARG TARGETARCH
ARG LD_FLAGS
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg \
    CGO_ENABLED=0 GOARCH=$TARGETARCH \
    go build -ldflags="${LD_FLAGS}" -a -o /workspace/build/instrumentor ./cmd

######### RHEL-certified image (rhel target) #########
# Wraps the published odigos-enterprise-instrumentor image of the same tag instead of recompiling it. Build with
# --target rhel --build-context source=docker-image://<registry>/odigos-enterprise-instrumentor:<tag>
FROM registry.access.redhat.com/ubi9/ubi-micro:latest AS rhel
ARG VERSION
ARG RELEASE
LABEL "name"="instrumentor"
LABEL "vendor"="Odigos"
LABEL "maintainer"="Odigos"
LABEL "version"=$VERSION
LABEL "release"=$RELEASE
LABEL "summary"="Instrumentor for Odigos"
LABEL "description"="Instrumentor manages auto-instrumentation for workloads with Odigos."
WORKDIR /
COPY --from=source /app /app
COPY instrumentor/enterprise/LICENSE /licenses/LICENSE
USER 65532:65532
ENTRYPOINT ["/app"]

######### Final Image #########
FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/build/instrumentor ./app
USER 65532:65532
ENTRYPOINT ["/app"]
