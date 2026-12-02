package traces

import (
	"testing"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1alpha1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func ruleWithLabels(name string, labels map[string]string) odigosv1alpha1.InstrumentationRule {
	return odigosv1alpha1.InstrumentationRule{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

func interrogationLabels(id, round string) map[string]string {
	return map[string]string{
		k8sconsts.OdigosInterrogationIDLabel:    id,
		k8sconsts.OdigosInterrogationRoundLabel: round,
	}
}

func interrogationAttributes(ids []string, rounds []int64) []agentsignalconfig.SpanAttribute {
	return []agentsignalconfig.SpanAttribute{
		{Key: InterrogationIDsAttribute, StringArrayValue: ids},
		{Key: InterrogationRoundsAttribute, IntArrayValue: rounds},
	}
}

func TestCalculateInterrogationSpanAttributes(t *testing.T) {
	tests := []struct {
		name  string
		rules []odigosv1alpha1.InstrumentationRule
		want  []agentsignalconfig.SpanAttribute
	}{
		{
			name: "no rules",
			want: nil,
		},
		{
			name:  "rule without interrogation labels",
			rules: []odigosv1alpha1.InstrumentationRule{ruleWithLabels("a", nil)},
			want:  nil,
		},
		{
			name: "sorted by id then round, duplicates removed",
			rules: []odigosv1alpha1.InstrumentationRule{
				ruleWithLabels("a", interrogationLabels("b-id", "1")),
				ruleWithLabels("b", interrogationLabels("a-id", "2")),
				ruleWithLabels("c", interrogationLabels("a-id", "1")),
				ruleWithLabels("d", interrogationLabels("a-id", "2")),
			},
			want: interrogationAttributes([]string{"a-id", "a-id", "b-id"}, []int64{1, 2, 1}),
		},
		{
			name: "missing id or invalid round is skipped",
			rules: []odigosv1alpha1.InstrumentationRule{
				ruleWithLabels("a", map[string]string{k8sconsts.OdigosInterrogationRoundLabel: "1"}),
				ruleWithLabels("b", map[string]string{k8sconsts.OdigosInterrogationIDLabel: "a-id"}),
				ruleWithLabels("c", interrogationLabels("a-id", "x")),
				ruleWithLabels("d", interrogationLabels("a-id", "0")),
				ruleWithLabels("e", interrogationLabels("a-id", "3")),
			},
			want: interrogationAttributes([]string{"a-id"}, []int64{3}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, CalculateInterrogationSpanAttributes(&tt.rules))
		})
	}
}
