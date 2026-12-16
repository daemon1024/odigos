package source

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/consts"
	k8sutils "github.com/odigos-io/odigos/k8sutils/pkg/utils"
)

const odigosNamespace = consts.DefaultOdigosNamespace

func newSource(namespace, name string, kind k8sconsts.WorkloadKind, workloadName string) *odigosv1.Source {
	return &odigosv1.Source{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				k8sconsts.WorkloadNameLabel:      workloadName,
				k8sconsts.WorkloadNamespaceLabel: namespace,
				k8sconsts.WorkloadKindLabel:      string(kind),
			},
		},
		Spec: odigosv1.SourceSpec{
			Workload: k8sconsts.PodWorkload{Name: workloadName, Namespace: namespace, Kind: kind},
		},
	}
}

func newClusterSource(name string) *odigosv1.Source {
	return newSource(odigosNamespace, name, k8sconsts.WorkloadKindCluster, name)
}

func newEffectiveConfig(configYaml string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: consts.OdigosEffectiveConfigName, Namespace: odigosNamespace},
		Data:       map[string]string{consts.OdigosConfigurationFileName: configYaml},
	}
}

func newFakeClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, odigosv1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}

func TestGetSourcesForWorkload(t *testing.T) {
	deployment := k8sconsts.PodWorkload{Name: "app", Namespace: "apps", Kind: k8sconsts.WorkloadKindDeployment}
	ignoredApps := newEffectiveConfig("ignoredNamespaces:\n  - apps\n")
	disabledClusterSource := newClusterSource("disabled")
	disabledClusterSource.Spec.DisableInstrumentation = true
	deletedClusterSource := newClusterSource("deleted")
	deletedClusterSource.Finalizers = []string{k8sconsts.SourceInstrumentationFinalizer}
	deletedClusterSource.DeletionTimestamp = &metav1.Time{Time: metav1.Now().Time}
	clusterSourceInOtherNamespace := newSource("apps", "misplaced", k8sconsts.WorkloadKindCluster, "misplaced")

	tests := []struct {
		name        string
		workload    k8sconsts.PodWorkload
		objects     []client.Object
		wantCluster string
	}{
		{
			name:     "no cluster Source",
			workload: deployment,
			objects:  []client.Object{newEffectiveConfig("")},
		},
		{
			name:        "cluster Source applies to a namespace that is not ignored",
			workload:    deployment,
			objects:     []client.Object{newClusterSource("prod"), newEffectiveConfig("ignoredNamespaces:\n  - other\n")},
			wantCluster: "prod",
		},
		{
			name:        "any cluster Source enables instrumentation, the first by name is used",
			workload:    deployment,
			objects:     []client.Object{newClusterSource("b"), newClusterSource("a"), disabledClusterSource, newEffectiveConfig("")},
			wantCluster: "a",
		},
		{
			name:     "namespace in ignoredNamespaces",
			workload: deployment,
			objects:  []client.Object{newClusterSource("prod"), ignoredApps},
		},
		{
			name:     "Odigos namespace, even when it is not in ignoredNamespaces",
			workload: k8sconsts.PodWorkload{Name: "app", Namespace: odigosNamespace, Kind: k8sconsts.WorkloadKindDeployment},
			objects:  []client.Object{newClusterSource("prod"), newEffectiveConfig("")},
		},
		{
			name:     "kube-system, even when it is not in ignoredNamespaces",
			workload: k8sconsts.PodWorkload{Name: "coredns", Namespace: "kube-system", Kind: k8sconsts.WorkloadKindDeployment},
			objects:  []client.Object{newClusterSource("prod"), newEffectiveConfig("")},
		},
		{
			name:     "disabled cluster Source",
			workload: deployment,
			objects:  []client.Object{disabledClusterSource, newEffectiveConfig("")},
		},
		{
			name:     "cluster Source that is being deleted",
			workload: deployment,
			objects:  []client.Object{deletedClusterSource, newEffectiveConfig("")},
		},
		{
			name:     "cluster Source outside the Odigos namespace",
			workload: deployment,
			objects:  []client.Object{clusterSourceInOtherNamespace, newEffectiveConfig("")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sources, err := GetSourcesForWorkload(context.Background(), newFakeClient(t, tt.objects...), tt.workload)
			require.NoError(t, err)
			if tt.wantCluster == "" {
				assert.Nil(t, sources.Cluster)
				return
			}
			require.NotNil(t, sources.Cluster)
			assert.Equal(t, tt.wantCluster, sources.Cluster.Name)
		})
	}
}

func TestGetSourcesForWorkload_KeepsWorkloadAndNamespaceSources(t *testing.T) {
	deployment := k8sconsts.PodWorkload{Name: "app", Namespace: "apps", Kind: k8sconsts.WorkloadKindDeployment}
	c := newFakeClient(t,
		newClusterSource("prod"),
		newSource("apps", "ns", k8sconsts.WorkloadKindNamespace, "apps"),
		newSource("apps", "wl", k8sconsts.WorkloadKindDeployment, "app"),
		newEffectiveConfig(""),
	)

	sources, err := GetSourcesForWorkload(context.Background(), c, deployment)
	require.NoError(t, err)
	require.NotNil(t, sources.Workload)
	require.NotNil(t, sources.Namespace)
	require.NotNil(t, sources.Cluster)
}

func TestGetSourcesForWorkload_EffectiveConfigIsOnlyNeededWithAClusterSource(t *testing.T) {
	deployment := k8sconsts.PodWorkload{Name: "app", Namespace: "apps", Kind: k8sconsts.WorkloadKindDeployment}

	_, err := GetSourcesForWorkload(context.Background(), newFakeClient(t), deployment)
	require.NoError(t, err)

	_, err = GetSourcesForWorkload(context.Background(), newFakeClient(t, newClusterSource("prod")), deployment)
	require.ErrorIs(t, err, k8sutils.ErrOdigosEffectiveConfigNotFound)
}

func TestIsObjectInstrumentedBySource_ClusterSource(t *testing.T) {
	disabled := func(s *odigosv1.Source) *odigosv1.Source {
		s.Spec.DisableInstrumentation = true
		return s
	}
	workloadSource := func() *odigosv1.Source { return newSource("apps", "wl", k8sconsts.WorkloadKindDeployment, "app") }
	namespaceSource := func() *odigosv1.Source { return newSource("apps", "ns", k8sconsts.WorkloadKindNamespace, "apps") }

	tests := []struct {
		name        string
		sources     *odigosv1.WorkloadSources
		wantEnabled bool
		wantReason  odigosv1.MarkedForInstrumentationReason
	}{
		{
			name:        "cluster Source alone",
			sources:     &odigosv1.WorkloadSources{Cluster: newClusterSource("prod")},
			wantEnabled: true,
			wantReason:  odigosv1.MarkedForInstrumentationReasonClusterSource,
		},
		{
			name:        "disabled namespace Source opts the namespace out of the cluster Source",
			sources:     &odigosv1.WorkloadSources{Namespace: disabled(namespaceSource()), Cluster: newClusterSource("prod")},
			wantEnabled: false,
			wantReason:  odigosv1.MarkedForInstrumentationReasonNamespaceSourceDisabled,
		},
		{
			name:        "disabled workload Source opts the workload out of the cluster Source",
			sources:     &odigosv1.WorkloadSources{Workload: disabled(workloadSource()), Cluster: newClusterSource("prod")},
			wantEnabled: false,
			wantReason:  odigosv1.MarkedForInstrumentationReasonWorkloadSourceDisabled,
		},
		{
			name: "workload Source overrides a disabled namespace Source under a cluster Source",
			sources: &odigosv1.WorkloadSources{
				Workload: workloadSource(), Namespace: disabled(namespaceSource()), Cluster: newClusterSource("prod"),
			},
			wantEnabled: true,
			wantReason:  odigosv1.MarkedForInstrumentationReasonWorkloadSource,
		},
		{
			name:        "enabled namespace Source is reported before the cluster Source",
			sources:     &odigosv1.WorkloadSources{Namespace: namespaceSource(), Cluster: newClusterSource("prod")},
			wantEnabled: true,
			wantReason:  odigosv1.MarkedForInstrumentationReasonNamespaceSource,
		},
		{
			name:        "disabled namespace Source without a cluster Source keeps reporting no source",
			sources:     &odigosv1.WorkloadSources{Namespace: disabled(namespaceSource())},
			wantEnabled: false,
			wantReason:  odigosv1.MarkedForInstrumentationReasonNoSource,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enabled, condition, err := IsObjectInstrumentedBySource(context.Background(), tt.sources, nil)
			require.NoError(t, err)
			assert.Equal(t, tt.wantEnabled, enabled)
			assert.Equal(t, string(tt.wantReason), condition.Reason)
		})
	}
}

func TestCalculateDataStreamsLabels_IncludesClusterSource(t *testing.T) {
	clusterSource := newClusterSource("prod")
	clusterSource.Labels[k8sconsts.SourceDataStreamLabelPrefix+"cluster-stream"] = "true"
	namespaceSource := newSource("apps", "ns", k8sconsts.WorkloadKindNamespace, "apps")
	namespaceSource.Labels[k8sconsts.SourceDataStreamLabelPrefix+"namespace-stream"] = "true"

	labels := CalculateDataStreamsLabels(&odigosv1.WorkloadSources{Namespace: namespaceSource, Cluster: clusterSource})

	assert.Equal(t, map[string]string{
		k8sconsts.SourceDataStreamLabelPrefix + "cluster-stream":   "true",
		k8sconsts.SourceDataStreamLabelPrefix + "namespace-stream": "true",
	}, labels)
}
