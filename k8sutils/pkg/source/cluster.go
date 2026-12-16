package source

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"
	k8sutils "github.com/odigos-io/odigos/k8sutils/pkg/utils"
)

// Instrumenting these namespaces restarts cluster components, so a cluster Source never applies to them.
var namespacesNeverInstrumentedByClusterSource = []string{"kube-system", "kube-public", "kube-node-lease"}

// GetSourcesForWorkload returns the workload, namespace and cluster Sources that apply to the given workload.
// The cluster Source is left out for a namespace that cluster Sources do not instrument.
func GetSourcesForWorkload(ctx context.Context, kubeClient client.Client, pw k8sconsts.PodWorkload) (*odigosv1.WorkloadSources, error) {
	sources, err := odigosv1.GetSources(ctx, kubeClient, pw)
	if err != nil {
		return nil, err
	}

	clusterSource, err := getActiveClusterSource(ctx, kubeClient)
	if err != nil {
		return nil, err
	}
	if clusterSource == nil {
		return sources, nil
	}

	namespace := pw.Namespace
	if namespace == "" && pw.Kind == k8sconsts.WorkloadKindNamespace {
		namespace = pw.Name
	}
	excluded, err := isNamespaceExcludedFromClusterSource(ctx, kubeClient, namespace)
	if err != nil {
		return nil, err
	}
	if !excluded {
		sources.Cluster = clusterSource
	}
	return sources, nil
}

// ListClusterSources returns the Sources of kind Cluster. Only the ones in the Odigos namespace count.
func ListClusterSources(ctx context.Context, kubeClient client.Client) (*odigosv1.SourceList, error) {
	clusterSources := &odigosv1.SourceList{}
	err := kubeClient.List(ctx, clusterSources,
		client.InNamespace(env.GetCurrentNamespace()),
		client.MatchingLabels{k8sconsts.WorkloadKindLabel: string(k8sconsts.WorkloadKindCluster)},
	)
	return clusterSources, err
}

// getActiveClusterSource returns a cluster Source that enables instrumentation, or nil when there is none.
// Any number of cluster Sources may exist. The first one by name is returned,
// so that the data streams of the workloads do not depend on the order of the list.
func getActiveClusterSource(ctx context.Context, kubeClient client.Client) (*odigosv1.Source, error) {
	clusterSources, err := ListClusterSources(ctx, kubeClient)
	if err != nil {
		return nil, err
	}

	var active *odigosv1.Source
	for i := range clusterSources.Items {
		clusterSource := &clusterSources.Items[i]
		if odigosv1.IsDisabledSource(clusterSource) || k8sutils.IsTerminating(clusterSource) {
			continue
		}
		if active == nil || clusterSource.Name < active.Name {
			active = clusterSource
		}
	}
	return active, nil
}

func isNamespaceExcludedFromClusterSource(ctx context.Context, kubeClient client.Client, namespace string) (bool, error) {
	// ignoreOdigosNamespace: false takes the Odigos namespace out of IgnoredNamespaces,
	// but Odigos must still not instrument its own components.
	if namespace == env.GetCurrentNamespace() || k8sutils.IsItemIgnored(namespace, namespacesNeverInstrumentedByClusterSource) {
		return true, nil
	}

	odigosConfiguration, err := k8sutils.GetCurrentOdigosConfiguration(ctx, kubeClient)
	if err != nil {
		return false, err
	}
	return k8sutils.IsItemIgnored(namespace, odigosConfiguration.IgnoredNamespaces), nil
}
