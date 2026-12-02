package traces

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"
)

const (
	// InterrogationIDsAttribute lists the interrogation ids of the rules that apply
	// to the span, matched by index with InterrogationRoundsAttribute.
	InterrogationIDsAttribute = "odigos.interrogation.ids"
	// InterrogationRoundsAttribute lists the round of each id in InterrogationIDsAttribute.
	InterrogationRoundsAttribute = "odigos.interrogation.rounds"
)

type interrogationRound struct {
	id    string
	round int64
}

// CalculateInterrogationSpanAttributes returns the span attributes listing the
// interrogation rounds recorded on the rules by the interrogation labels, sorted
// by id then round and without duplicates. A rule without an interrogation id, or
// whose round is not a positive integer, is skipped. nil when no rule has one.
func CalculateInterrogationSpanAttributes(irls *[]odigosv1.InstrumentationRule) []agentsignalconfig.SpanAttribute {
	var rounds []interrogationRound
	for i := range *irls {
		labels := (*irls)[i].Labels
		id := labels[k8sconsts.OdigosInterrogationIDLabel]
		if id == "" {
			continue
		}
		round, err := strconv.ParseInt(labels[k8sconsts.OdigosInterrogationRoundLabel], 10, 64)
		if err != nil || round < 1 {
			continue
		}
		rounds = append(rounds, interrogationRound{id: id, round: round})
	}
	if len(rounds) == 0 {
		return nil
	}
	slices.SortFunc(rounds, func(a, b interrogationRound) int {
		return cmp.Or(cmp.Compare(a.id, b.id), cmp.Compare(a.round, b.round))
	})
	rounds = slices.Compact(rounds)

	ids := make([]string, len(rounds))
	roundNumbers := make([]int64, len(rounds))
	for i, r := range rounds {
		ids[i] = r.id
		roundNumbers[i] = r.round
	}
	return []agentsignalconfig.SpanAttribute{
		{Key: InterrogationIDsAttribute, StringArrayValue: ids},
		{Key: InterrogationRoundsAttribute, IntArrayValue: roundNumbers},
	}
}
