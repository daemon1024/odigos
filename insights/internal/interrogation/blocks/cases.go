// Package blocks holds the blocks that answer an interrogation's question in
// code, and the registry of the cases they answer.
package blocks

import (
	"slices"

	"github.com/odigos-io/odigos/insights/internal/interrogation"
)

// cases is the registry of questions code answers. An entry is all it takes
// to put a block in a run's path: gate shows the model the entries of the
// run's goal and asks which one the question is, and gather calls the chosen
// entry's block in place of the model. Order has no meaning. An ID is stored
// on runs and in their events, so it is not renamed or reused.
var cases = []interrogation.Case{
	{ID: CaseLatencyBreakdown, Goal: interrogation.GoalObservability, Question: "Where does the slowest transaction spend its time?", Block: latencyBlock{}},
	{ID: CaseErrorBreakdown, Goal: interrogation.GoalObservability, Question: "Where do the failing requests fail?", Block: errorBlock{}},
	{ID: CaseTailLatency, Goal: interrogation.GoalObservability, Question: "Why are some requests much slower than the rest?", Block: tailBlock{}},
}

// Cases is the registry, for the workflow's Deps.
func Cases() []interrogation.Case {
	return slices.Clone(cases)
}
