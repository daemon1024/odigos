package common

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsK8sClusterMetricsEnabled(t *testing.T) {
	t.Parallel()

	on, off := true, false
	tests := []struct {
		name string
		gw   *CollectorGatewayConfiguration
		want bool
	}{
		{name: "nil config", gw: nil, want: false},
		{name: "nothing set", gw: &CollectorGatewayConfiguration{}, want: false},
		{name: "enabled", gw: &CollectorGatewayConfiguration{K8sClusterMetrics: &K8sClusterMetricsConfiguration{Enabled: &on}}, want: true},
		{name: "deprecated field only", gw: &CollectorGatewayConfiguration{ClusterMetricsEnabled: &on}, want: true},
		{name: "toggles without enabled fall back to deprecated field", gw: &CollectorGatewayConfiguration{
			ClusterMetricsEnabled: &on,
			K8sClusterMetrics:     &K8sClusterMetricsConfiguration{Metrics: map[string]bool{"k8s.container.status.reason": true}},
		}, want: true},
		{name: "enabled wins over deprecated field", gw: &CollectorGatewayConfiguration{
			ClusterMetricsEnabled: &on,
			K8sClusterMetrics:     &K8sClusterMetricsConfiguration{Enabled: &off},
		}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.gw.IsK8sClusterMetricsEnabled())
		})
	}
}
