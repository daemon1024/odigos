FROM --platform=$BUILDPLATFORM golang:1.27.5 AS builder
ENV GOFIPS140=v1.26.0-cd900eea

WORKDIR /workspace
# insights replaces these odigos modules with local paths.
COPY actions/ actions/
COPY api/ api/
COPY common/ common/
COPY k8sutils/ k8sutils/
COPY odigosauth/ odigosauth/
COPY insights/ insights/
WORKDIR /workspace/insights
RUN --mount=type=cache,target=/go/pkg \
    go mod download && go mod verify
ARG TARGETARCH
ARG LD_FLAGS
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg \
    CGO_ENABLED=0 GOARCH=$TARGETARCH \
    go build -ldflags="${LD_FLAGS}" -a -o /workspace/build/insights ./cmd

######### Final Image #########
FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/build/insights ./app
USER 65532:65532
ENTRYPOINT ["/app"]
