# Node.js Head Sampling Service

Express test app used by head-sampling e2e tests. Serves health probes, sampling percentage/route endpoints, HTTP route-matching paths, and optional periodic outbound HTTP client traffic.

## Currently built & pushed manually.

```bash
# Navigate to the service directory
cd tests/e2e/head-sampling-http-nodejs/apps/nodejs-head-sampling

# Log in with the depot CLI's token
yq '.api_token' "$HOME/Library/Application Support/depot/depot.yaml" | \
  docker login p0xd21zf5r.registry.depot.dev -u x-token --password-stdin

# Build and push multi-arch (amd64 + arm64) to the Depot test registry the e2e tests pull from
docker buildx build --platform linux/amd64,linux/arm64 \
  -t p0xd21zf5r.registry.depot.dev/test/nodejs-head-sampling:v0.0.2 \
  --push .
```

## Testing Locally

```bash
docker build -t nodejs-head-sampling:v0.0.2 .
docker run -p 8080:8080 nodejs-head-sampling:v0.0.2

curl http://localhost:8080/healthz
```

## Usage in Tests

This service is used in:
- `tests/e2e/head-sampling-http-nodejs/` (pulls `p0xd21zf5r.registry.depot.dev/test/nodejs-head-sampling:v0.0.2`)
