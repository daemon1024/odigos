package interrogation

import (
	"testing"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// TestAnswerReasonsMeasuredFromTraces checks that a reason the model calls
// measured keeps that basis when it cites no function but a transaction with
// timings this round, as one read off a trace's attribute values does, and that
// one citing nothing it can check, or a transaction with no timings, is
// inferred.
func TestAnswerReasonsMeasuredFromTraces(t *testing.T) {
	const timed, untimed = repo.TransactionID(8841), repo.TransactionID(17)
	st := &State{
		Scope:  []ScopeTransaction{{TransactionID: timed}, {TransactionID: untimed}},
		Rounds: []Round{{Timings: []TxTiming{{TransactionID: timed}}}},
	}
	text := "2 of 2 calls to pricing opened a new connection."
	for _, tc := range []struct {
		name string
		ids  []string
		want apitypes.InterrogationAnswerReasonBasis
	}{
		{"cites the transaction whose traces it read", []string{"8841"}, apitypes.Measured},
		{"cites nothing", nil, apitypes.Inferred},
		{"cites a transaction with no timings", []string{"17"}, apitypes.Inferred},
	} {
		got := st.answerReasons([]ReplyReason{{Text: text, Basis: string(apitypes.Measured), Targets: []string{}, TransactionIDs: tc.ids}})
		if len(got) != 1 || got[0].Basis != tc.want {
			t.Errorf("%s: reasons %+v, want basis %s", tc.name, got, tc.want)
		}
	}
}
