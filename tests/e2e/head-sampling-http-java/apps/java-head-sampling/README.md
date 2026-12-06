# Java Head Sampling Service

Spring Boot test app used by head-sampling e2e tests. Serves health probes, sampling percentage/route endpoints, HTTP route-matching paths, and optional periodic outbound HTTP client traffic.

## Currently built & pushed manually.

```bash
# Navigate to the service directory
cd tests/e2e/head-sampling-http-java/apps/java-head-sampling

# Authenticate (if needed)
gcloud auth configure-docker us-central1-docker.pkg.dev
# If push fails with "docker-credential-gcloud: executable file not found" (Homebrew gcloud):
# ln -sf /opt/homebrew/share/google-cloud-sdk/bin/docker-credential-gcloud /opt/homebrew/bin/docker-credential-gcloud

# Build and push multi-arch (amd64 + arm64) to Artifact Registry
docker buildx build --platform linux/amd64,linux/arm64 \
  -t us-central1-docker.pkg.dev/odigos-cloud/components/java-head-sampling:v0.0.2 \
  --push .
```

Then copy the same image to Depot, which CI pulls test images from when it has a Depot pull token
(the depotPullTokenTestImages chainsaw value), as it is faster than Artifact Registry:

```bash
# Log in with the depot CLI's token
yq '.api_token' "$HOME/Library/Application Support/depot/depot.yaml" | \
  docker login p0xd21zf5r.registry.depot.dev -u x-token --password-stdin

docker buildx imagetools create \
  -t p0xd21zf5r.registry.depot.dev/test/java-head-sampling:v0.0.2 \
  us-central1-docker.pkg.dev/odigos-cloud/components/java-head-sampling:v0.0.2
```

## Testing Locally

```bash
docker build -t java-head-sampling:v0.0.2 .
docker run -p 8080:8080 java-head-sampling:v0.0.2

curl http://localhost:8080/healthz
```

## Usage in Tests

This service is used in:
- `tests/e2e/head-sampling-http-java/` (pulls `p0xd21zf5r.registry.depot.dev/test/java-head-sampling:v0.0.2` when it has a Depot pull token, `us-central1-docker.pkg.dev/odigos-cloud/components/java-head-sampling:v0.0.2` otherwise)
