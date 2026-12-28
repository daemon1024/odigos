# Bake target for the mitigation agent image. Run from the repo root:
#
#   GITHUB_TOKEN=... depot bake -f mitigation.docker-bake.hcl                    # linux/amd64
#   GITHUB_TOKEN=... PLATFORMS=linux/amd64,linux/arm64 depot bake -f mitigation.docker-bake.hcl
#
# The image downloads the private lego-ebpf, ebpf-core and runtime-detector modules with the GITHUB_TOKEN
# environment variable, passed as the github_token secret.
#
# BUILDKIT_CACHE_MOUNT_NS isolates the Dockerfile's --mount=type=cache volumes on Depot's shared builders.

variable "ORG" {
  default = "registry.odigos.io"
}

variable "TAG" {
  default = "dev"
}

# Comma-separated, e.g. linux/amd64,linux/arm64.
variable "PLATFORMS" {
  default = "linux/amd64"
}

group "default" {
  targets = ["mitigation"]
}

target "mitigation" {
  platforms  = split(",", PLATFORMS)
  provenance = false
  context    = "."
  dockerfile = "mitigation/Dockerfile"
  args = {
    BUILDKIT_CACHE_MOUNT_NS = "mitigation"
  }
  secret = [
    {
      type = "env"
      id   = "github_token"
      env  = "GITHUB_TOKEN"
    }
  ]
  tags = ["${ORG}/odigos-enterprise-mitigation:${TAG}"]
}
