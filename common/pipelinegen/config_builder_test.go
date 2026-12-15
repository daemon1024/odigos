package pipelinegen

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/common/config"
)

func TestInsertK8sClusterMetricsResources(t *testing.T) {
	cases := []struct {
		name              string
		k8sClusterMetrics *common.K8sClusterMetricsConfiguration
		want              config.GenericMap
	}{
		{
			name: "no toggles keeps receiver defaults",
			want: config.GenericMap{"k8s_leader_elector": "k8s_leader_elector"},
		},
		{
			name:              "empty maps keep receiver defaults",
			k8sClusterMetrics: &common.K8sClusterMetricsConfiguration{Metrics: map[string]bool{}},
			want:              config.GenericMap{"k8s_leader_elector": "k8s_leader_elector"},
		},
		{
			name: "toggles are written per name",
			k8sClusterMetrics: &common.K8sClusterMetricsConfiguration{
				Metrics: map[string]bool{
					"k8s.container.status.reason": true,
					"k8s.container.cpu_limit":     false,
				},
				ResourceAttributes: map[string]bool{
					"k8s.container.status.last_terminated_reason": true,
				},
			},
			want: config.GenericMap{
				"k8s_leader_elector": "k8s_leader_elector",
				"metrics": config.GenericMap{
					"k8s.container.status.reason": config.GenericMap{"enabled": true},
					"k8s.container.cpu_limit":     config.GenericMap{"enabled": false},
				},
				"resource_attributes": config.GenericMap{
					"k8s.container.status.last_terminated_reason": config.GenericMap{"enabled": true},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rootPipeline := GetTelemetryRootPipelineName(common.MetricsObservabilitySignal)
			cfg := &config.Config{
				Receivers:  config.GenericMap{},
				Extensions: config.GenericMap{},
				Service: config.Service{
					Pipelines: map[string]config.Pipeline{rootPipeline: {}},
				},
			}

			insertK8sClusterMetricsResources(cfg, "odigos-system", tc.k8sClusterMetrics)

			assert.Equal(t, tc.want, cfg.Receivers["k8s_cluster"])
			assert.Contains(t, cfg.Service.Pipelines[rootPipeline].Receivers, "k8s_cluster")
		})
	}
}
