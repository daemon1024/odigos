package ebpf

import (
	"context"
	"fmt"

	"github.com/odigos-io/odigos/api/k8sconsts"
	"github.com/odigos-io/odigos/distros"
	"github.com/odigos-io/odigos/instrumentation"
	"github.com/odigos-io/odigos/instrumentation/detector"
	"github.com/odigos-io/odigos/k8sutils/pkg/workload"
	"github.com/odigos-io/odigos/odiglet/pkg/process"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// k8sDetailsResolver is responsible for resolving K8sProcessDetails from a ProcessEvent
// It fetches the associated Pod object and extracts relevant information such as
// container name, distribution details, and workload information.
type k8sDetailsResolver struct {
	client             client.Client
	distributionGetter *distros.Getter
}

var _ instrumentation.ProcessDetailsResolver[K8sProcessGroup, K8sConfigGroup, *K8sProcessDetails] = &k8sDetailsResolver{}

func (dr *k8sDetailsResolver) Resolve(ctx context.Context, event detector.ProcessEvent) (*K8sProcessDetails, error) {
	envs := event.ExecDetails.Environments
	_, hasOdigosEnvVars := envs[k8sconsts.OdigosEnvVarPodName]

	// without the webhook's env vars, get the pod UID and container name from the process mounts. This happens
	// for processes that overwrite them (e.g. PHP-FPM, Ruby) and for forks in pods instrumented without a restart.
	var (
		pod           *corev1.Pod
		containerName string
		distroName    string
		err           error
	)
	if hasOdigosEnvVars {
		pod, err = dr.podFromEnvVars(ctx, event)
		containerName = envs[k8sconsts.OdigosEnvVarContainerName]
	} else {
		pod, containerName, err = dr.podFromProcFS(ctx, event.PID)
	}
	if err != nil {
		return nil, err
	}
	if containerName == "" {
		return nil, errContainerNameNotReported
	}

	podWorkload, err := workload.PodWorkloadObjectOrError(pod)
	if err != nil {
		return nil, fmt.Errorf("failed to find workload object from pod manifest owners references: %w", err)
	}

	// without the env vars, use the distro from the InstrumentationConfig, if the agent is enabled for the container
	if hasOdigosEnvVars {
		distroName = envs[k8sconsts.OdigosEnvVarDistroName]
	} else {
		containerConfig, _, err := instrumentationContainerConfig(ctx, dr.client, podWorkload, containerName)
		if err != nil {
			return nil, err
		}
		if !containerConfig.AgentEnabled || containerConfig.OtelDistroName == "" {
			return nil, fmt.Errorf("agent is not enabled for container %s", containerName)
		}
		distroName = containerConfig.OtelDistroName
	}

	distro := dr.distributionGetter.GetDistroByName(distroName)

	return &K8sProcessDetails{
		Pod:           pod,
		ContainerName: containerName,
		Distro:        distro,
		Pw:            podWorkload,
		ProcEvent:     event,
	}, nil
}

func (dr *k8sDetailsResolver) podFromEnvVars(ctx context.Context, e detector.ProcessEvent) (*corev1.Pod, error) {
	eventEnvs := e.ExecDetails.Environments

	podName, ok := eventEnvs[k8sconsts.OdigosEnvVarPodName]
	if !ok {
		return nil, errPodNameNotReported
	}

	podNamespace, ok := eventEnvs[k8sconsts.OdigosEnvVarNamespace]
	if !ok {
		return nil, errPodNameSpaceNotReported
	}

	pod := corev1.Pod{}
	err := dr.client.Get(ctx, client.ObjectKey{Namespace: podNamespace, Name: podName}, &pod)
	if err != nil {
		return nil, fmt.Errorf("error fetching pod object: %w", err)
	}

	return &pod, nil
}

// podUIDIndex indexes the cached pods by workload.PodUID, which for static pods is the UID the kubelet assigns
// rather than the UID of the pod object.
const podUIDIndex = "podUID"

// IndexPodsByUID lets the resolver find the pods of processes reported without the Odigos env vars.
// It must be called before the manager starts.
func IndexPodsByUID(ctx context.Context, indexer client.FieldIndexer) error {
	return indexer.IndexField(ctx, &corev1.Pod{}, podUIDIndex, func(obj client.Object) []string {
		return []string{workload.PodUID(obj.(*corev1.Pod))}
	})
}

func (dr *k8sDetailsResolver) podFromProcFS(ctx context.Context, pid int) (*corev1.Pod, string, error) {
	podContainer, err := process.PodContainerOfPID(pid)
	if err != nil {
		return nil, "", fmt.Errorf("error reading the mounts of process %d: %w", pid, err)
	}
	if podContainer.PodUID == "" {
		return nil, "", errPodNameNotReported
	}

	var pods corev1.PodList
	if err := dr.client.List(ctx, &pods, client.MatchingFields{podUIDIndex: podContainer.PodUID}); err != nil {
		return nil, "", fmt.Errorf("error listing pods: %w", err)
	}
	if len(pods.Items) == 0 {
		return nil, "", fmt.Errorf("pod with UID %s not found", podContainer.PodUID)
	}

	return &pods.Items[0], podContainer.ContainerName, nil
}
