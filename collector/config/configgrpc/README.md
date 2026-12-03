# OpenTelemetry Collector gRPC Config Module

## Overview

This is a copy of the `go.opentelemetry.io/collector/config/configgrpc` module from the [OpenTelemetry Collector repository](https://github.com/open-telemetry/opentelemetry-collector/tree/main/config/configgrpc) with an additional enhancement from [PR #9673](https://github.com/open-telemetry/opentelemetry-collector/pull/9673). This enhancement enables the collector to reject incoming telemetry data during memory pressure situations before processing and decoding, preventing unnecessary memory allocation.

## Problem Statement

### Baseline Scenario

This fix addresses observations from one of our users experiencing:

- **Large cluster**: ~200 nodes
- **Heavy payload**: Large span payloads due to stack trace collection
- **Downstream issues**: Failures and delays preventing export, causing collector queue buildup
- **Memory exhaustion**: Memory limits reached
- **Continuous data flow**: New data from numerous senders continues flowing in, allocating more memory
- **System failure**: Collector pod dies with Out of Memory (OOM) error

### Root Cause Analysis

The issue occurs when the extra buffer in the memory limiter (between hard limit and OOM) cannot handle the volume of incoming telemetry, especially since each batch requires decoding into memory before rejection.

While memory thresholds are somewhat arbitrary and the process isn't fully hermetic, this appears to be the primary factor affecting collector stability under high load with slow downstream destinations.

### Impact

- Collectors become overwhelmed within seconds of startup
- System crashes with OOM errors
- No metrics reporting, preventing Horizontal Pod Autoscaler (HPA) from adding more collector replicas
- Complete service disruption

## Related Issues and PRs

- **[PR #9673](https://github.com/open-telemetry/opentelemetry-collector/pull/9673)**: Adds rejection capability to gRPC servers (temporarily applied to our fork)
- **[Issue #9591](https://github.com/open-telemetry/opentelemetry-collector/issues/9591)**: Tracking issue for this problem
- **[PR #13265](https://github.com/open-telemetry/opentelemetry-collector/pull/13265)**: Tracking issue for approach under development
- **[PR #9397](https://github.com/open-telemetry/opentelemetry-collector/pull/9397)**: Similar PR for HTTP receiver (for future data collection implementation)

## Future Plans

The OpenTelemetry Collector SIG is working on refactoring how receiver middlewares are applied. As of 06/07/2025, this is still under development with several draft PRs, including [PR #13265](https://github.com/open-telemetry/opentelemetry-collector/pull/13265).

Once the collector adopts the new "middlewares" approach, this module can be retired and removed.

## Maintenance

### How to Update

The code in this module is copied from upstream `config/configgrpc` at the version matching the collector. When upgrading the collector version, this module must also be updated accordingly.

Odigos changes on top of upstream:

- `configgrpc.go`: the memory limit `InTapHandle` (go-rtml) and its rejection counter.
- `metadata.yaml`: the `drop_on_overload` server setting, generated into `generated_config.go` and `config.schema.*`.
- `configgrpc_test.go`: server option counts are +1 for the tap handler.

To update:

1. Copy the upstream module over this directory, keeping this `README.md` and `LICENSE`.
2. Remove the `replace` statements from `go.mod` (they point inside the upstream mono-repo and confuse `go mod tidy`), then run `go get github.com/odigos-io/go-rtml` and `go mod tidy`.
3. Re-apply the Odigos changes above.
4. Regenerate. `make generate` skips this module because its schema `$ref`s (e.g. `/config/configtls.server_config`) resolve only from the upstream repo root, so run mdatagen against a temporary root built from the Go module cache:

```sh
HERE=$PWD V=v1.72.0
MC=$(go env GOMODCACHE)/go.opentelemetry.io/collector/config
ROOT=$(mktemp -d) && mkdir $ROOT/config && git -C $ROOT init -q
printf 'module go.opentelemetry.io/collector\n\ngo 1.27.0\n' > $ROOT/go.mod
for m in configauth configcompression configmiddleware confignet configtls; do ln -s $MC/$m@$V $ROOT/config/$m; done
ln -s $HERE $ROOT/config/configgrpc
(cd $ROOT/config/configgrpc && GOWORK=off GIT_DIR=$ROOT/.git GIT_WORK_TREE=$ROOT $HERE/../../.tools/mdatagen metadata.yaml)
$HERE/../../.tools/goimports -w -local go.opentelemetry.io/collector generated_config.go
```

Tests need `-ldflags=-checklinkname=0`, since go-rtml links to runtime internals.

### Current Version

- **Collector Version**: v0.166.0 (configgrpc v1.72.0)
- **Last Updated**: 03/12/2026
