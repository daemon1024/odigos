package ebpf

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"
	"github.com/odigos-io/odigos/common/consts"
	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/distros/distro"
	"github.com/odigos-io/odigos/instrumentation"
	k8scontainer "github.com/odigos-io/odigos/k8sutils/pkg/container"
	k8sutils "github.com/odigos-io/odigos/k8sutils/pkg/utils"
	workload "github.com/odigos-io/odigos/k8sutils/pkg/workload"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type k8sSettingsGetter struct {
	client client.Client
}

var _ instrumentation.SettingsGetter[K8sProcessGroup, K8sConfigGroup, *K8sProcessDetails] = &k8sSettingsGetter{}

func (ksg *k8sSettingsGetter) Settings(ctx context.Context, logger logr.Logger, kd *K8sProcessDetails, dist *distro.OtelDistro) (instrumentation.Settings, error) {
	containerConfig, serviceName, err := instrumentationContainerConfig(ctx, ksg.client, kd.Pw, kd.ContainerName)
	if err != nil {
		return instrumentation.Settings{}, err
	}

	OtelServiceName := serviceName
	if serviceName == "" {
		OtelServiceName = kd.Pw.Name
	}

	resourceAttributes, err := getResourceAttributes(kd)
	if err != nil {
		commonlogger.LoggerCompat().With("subsystem", "settingsgetter").Warn("error getting resource attributes", "err", err)
	}

	odigosConfig, err := k8sutils.GetCurrentOdigosConfiguration(ctx, ksg.client)
	if err != nil {
		commonlogger.LoggerCompat().With("subsystem", "settingsgetter").Warn("error getting odigos configuration", "err", err)
	} else if odigosConfig.AddInstrumentationStartTime {
		resourceAttributes = append(resourceAttributes, attribute.Int64(consts.OdigosInstrumentationStartTimeAttribute, time.Now().UnixNano()))
	}

	return instrumentation.Settings{
		ServiceName:        OtelServiceName,
		ResourceAttributes: resourceAttributes,
		InitialConfig:      containerConfig,
	}, nil
}

func instrumentationContainerConfig(ctx context.Context, kubeClient client.Client, pw *k8sconsts.PodWorkload, containerName string) (*odigosv1.ContainerAgentConfig, string, error) {
	instrumentationConfig := odigosv1.InstrumentationConfig{}
	instrumentationConfigKey := client.ObjectKey{
		Namespace: pw.Namespace,
		Name:      workload.CalculateWorkloadRuntimeObjectName(pw.Name, pw.Kind),
	}
	if err := kubeClient.Get(ctx, instrumentationConfigKey, &instrumentationConfig); err != nil {
		return nil, "", err
	}
	for idx := range instrumentationConfig.Spec.Containers {
		if instrumentationConfig.Spec.Containers[idx].ContainerName == containerName {
			containerConfig := &instrumentationConfig.Spec.Containers[idx]
			containerConfig.Generation = instrumentationConfig.Generation
			return containerConfig, instrumentationConfig.Spec.ServiceName, nil
		}
	}
	return nil, "", fmt.Errorf("no container config found for container %s", containerName)
}

// parseOtelResourceAttributes parses the OTEL_RESOURCE_ATTRIBUTES environment variable
// which is in the format "key1=value1,key2=value2" and returns a slice of attribute.KeyValue
func parseOtelResourceAttributes(envValue string) ([]attribute.KeyValue, error) {
	if envValue == "" {
		return nil, nil
	}

	var errs []error

	var attrs []attribute.KeyValue
	pairs := strings.Split(envValue, ",")

	for _, pair := range pairs {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}

		parts := strings.SplitN(pair, "=", 2)
		if len(parts) != 2 {
			// Skip malformed pairs
			errs = append(errs, fmt.Errorf("malformed otel resource attribute pair: %s", pair))
			continue
		}

		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		if key != "" && value != "" {
			attrs = append(attrs, attribute.String(key, value))
		} else {
			errs = append(errs, fmt.Errorf("empty key or value in otel resource attribute pair: %s", pair))
		}
	}

	return attrs, errors.Join(errs...)
}

// appendUniqueAttributes appends new attributes to the existing slice, skipping any that already exist
func appendUniqueAttributes(existing []attribute.KeyValue, new []attribute.KeyValue) []attribute.KeyValue {
	// Create a map to track existing keys for quick lookup
	existingKeys := make(map[attribute.Key]bool)
	for _, attr := range existing {
		existingKeys[attr.Key] = true
	}

	// Append only attributes with keys that don't already exist
	for _, attr := range new {
		if !existingKeys[attr.Key] {
			existing = append(existing, attr)
		}
	}

	return existing
}

// SpanAttributeKeyValues converts the agent config's additional span attributes to OpenTelemetry attributes.
func SpanAttributeKeyValues(attrs []agentsignalconfig.SpanAttribute) []attribute.KeyValue {
	var out []attribute.KeyValue
	for _, a := range attrs {
		switch {
		case a.StringValue != nil:
			out = append(out, attribute.String(a.Key, *a.StringValue))
		case a.IntValue != nil:
			out = append(out, attribute.Int64(a.Key, *a.IntValue))
		case a.DoubleValue != nil:
			out = append(out, attribute.Float64(a.Key, *a.DoubleValue))
		case a.BoolValue != nil:
			out = append(out, attribute.Bool(a.Key, *a.BoolValue))
		case a.StringArrayValue != nil:
			out = append(out, attribute.StringSlice(a.Key, a.StringArrayValue))
		case a.IntArrayValue != nil:
			out = append(out, attribute.Int64Slice(a.Key, a.IntArrayValue))
		}
	}
	return out
}

func getResourceAttributes(kd *K8sProcessDetails) ([]attribute.KeyValue, error) {
	var errs []error
	podWorkload := kd.Pw
	pod := kd.Pod
	pe := kd.ProcEvent
	// we should add all the resource attributes we want regardless of the OTEL_RESOURCE_ATTRIBUTE
	// which might be added to the target pod by our webhook or present by the user.
	// some pods might be instrumented without restart, so we can't fully rely on the webhook to put all the values
	// in the environment variable.
	attrs := []attribute.KeyValue{
		semconv.K8SNamespaceName(podWorkload.Namespace),
		semconv.K8SPodName(pod.Name),
		attribute.String(consts.OdigosWorkloadKindAttribute, string(podWorkload.Kind)),
		attribute.String(consts.OdigosWorkloadNameAttribute, podWorkload.Name),
	}

	switch podWorkload.Kind {
	case k8sconsts.WorkloadKindDeployment:
		attrs = append(attrs, semconv.K8SDeploymentName(podWorkload.Name))
	case k8sconsts.WorkloadKindStatefulSet:
		attrs = append(attrs, semconv.K8SStatefulSetName(podWorkload.Name))
	case k8sconsts.WorkloadKindDaemonSet:
		attrs = append(attrs, semconv.K8SDaemonSetName(podWorkload.Name))
	case k8sconsts.WorkloadKindCronJob:
		attrs = append(attrs, semconv.K8SCronJobName(podWorkload.Name))
	case k8sconsts.WorkloadKindJob:
		attrs = append(attrs, semconv.K8SJobName(podWorkload.Name))
		// pods and static pods workload already have the k8s.pod.name attribute
	}

	if kd.ContainerName != "" {
		attrs = append(attrs, semconv.K8SContainerName(kd.ContainerName))
		attrs = appendContainerImageTag(attrs, pod, kd.ContainerName)
	}

	if pe.ExecDetails != nil {
		envs := pe.ExecDetails.Environments

		// if the process details didn't include container name,
		// try to get it from the environment variables (injected by our webhook) as a fallback.
		containerName, ok := envs[k8sconsts.OdigosEnvVarContainerName]
		if ok && containerName != "" && kd.ContainerName == "" {
			attrs = append(attrs, semconv.K8SContainerName(containerName))
			attrs = appendContainerImageTag(attrs, pod, containerName)
		}

		// Parse OTEL_RESOURCE_ATTRIBUTES environment variable
		if otelResourceAttrs, ok := envs[k8sconsts.OtelResourceAttributesEnvVar]; ok {
			parsedAttrs, err := parseOtelResourceAttributes(otelResourceAttrs)
			if err != nil {
				errs = append(errs, err)
			}
			attrs = appendUniqueAttributes(attrs, parsedAttrs)
		}

		if pe.ExecDetails.ExePath != "" {
			attrs = append(attrs, semconv.ProcessExecutablePath(pe.ExecDetails.ExePath))
		}

		// /proc/<pid>/cmdline separates arguments with NUL bytes. Prefer that
		// delimiter so an argv[0] containing spaces is preserved and arguments
		// never become part of process.command. Some detectors supply a
		// space-separated command line instead; retain the existing fallback.
		command, _, nulDelimited := strings.Cut(pe.ExecDetails.CmdLine, "\x00")
		if !nulDelimited {
			command, _, _ = strings.Cut(command, " ")
		}
		if command != "" {
			attrs = append(attrs, semconv.ProcessCommand(command))
		}
	}

	if pe.PID != 0 {
		attrs = append(attrs, semconv.ProcessPID(pe.PID))
	}

	if pe.ExecDetails.ContainerProcessID != 0 {
		attrs = append(attrs, semconv.ProcessVpid(pe.ExecDetails.ContainerProcessID))
	}

	return attrs, errors.Join(errs...)
}

// appendContainerImageTag adds the image tag of the pod's container, so every eBPF
// agent reports the version of the code it instruments.
func appendContainerImageTag(attrs []attribute.KeyValue, pod *corev1.Pod, containerName string) []attribute.KeyValue {
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name != containerName {
			continue
		}
		if tag := k8scontainer.ImageTag(pod.Spec.Containers[i].Image); tag != "" {
			attrs = append(attrs, semconv.ContainerImageTags(tag))
		}
		break
	}
	return attrs
}
