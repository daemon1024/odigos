package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/odigos-io/odigos/api/k8sconsts"
	"github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/consts"
)

func newClusterSourceForWebhook(namespace, name string) *v1alpha1.Source {
	return &v1alpha1.Source{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: v1alpha1.SourceSpec{
			Workload: k8sconsts.PodWorkload{Name: name, Namespace: namespace, Kind: k8sconsts.WorkloadKindCluster},
		},
	}
}

func TestSourcesWebhooks_ClusterSource(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))

	otherCluster := newClusterSourceForWebhook(consts.DefaultOdigosNamespace, "other-cluster")
	require.NoError(t, (&SourcesDefaulter{}).Default(context.Background(), otherCluster))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(otherCluster).Build()

	tests := []struct {
		name    string
		source  *v1alpha1.Source
		wantErr string
	}{
		{
			name:   "in the Odigos namespace, next to another cluster Source",
			source: newClusterSourceForWebhook(consts.DefaultOdigosNamespace, "my-cluster"),
		},
		{
			name:    "outside the Odigos namespace",
			source:  newClusterSourceForWebhook("default", "my-cluster"),
			wantErr: "cluster Source must be created in the Odigos namespace",
		},
		{
			name: "with a service name",
			source: func() *v1alpha1.Source {
				s := newClusterSourceForWebhook(consts.DefaultOdigosNamespace, "my-cluster")
				s.Spec.OtelServiceName = "service"
				return s
			}(),
			wantErr: "Service name is not valid for Namespace and Cluster sources",
		},
		{
			name: "with a regex name",
			source: func() *v1alpha1.Source {
				s := newClusterSourceForWebhook(consts.DefaultOdigosNamespace, "my-.*")
				s.Spec.MatchWorkloadNameAsRegex = true
				return s
			}(),
			wantErr: "MatchWorkloadNameAsRegex is not valid for Namespace and Cluster sources",
		},
		{
			name: "with container overrides",
			source: func() *v1alpha1.Source {
				s := newClusterSourceForWebhook(consts.DefaultOdigosNamespace, "my-cluster")
				s.Spec.ContainerOverrides = []v1alpha1.ContainerOverride{{ContainerName: "app"}}
				return s
			}(),
			wantErr: "Container overrides are not valid for Cluster sources",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, (&SourcesDefaulter{}).Default(context.Background(), tt.source))
			assert.Equal(t, string(k8sconsts.WorkloadKindCluster), tt.source.Labels[k8sconsts.WorkloadKindLabel])

			_, err := (&SourcesValidator{Client: c}).ValidateCreate(context.Background(), tt.source)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
