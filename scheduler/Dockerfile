# Compatibility image for odigos-scheduler.
#
# Scheduler controllers now run inside the instrumentor. This is a pause
# container with no Odigos logic. It is still published so that if someone
# scales the odigos-scheduler Deployment above zero, the pod starts and does
# nothing instead of competing with the instrumentor.
# The helm chart keeps that Deployment at replicas: 0 so Kubernetes GC does
# not delete CollectorsGroups still owned by it. Users should not pull or
# mirror this image.

FROM registry.k8s.io/pause:3.10
