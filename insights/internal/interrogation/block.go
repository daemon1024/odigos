package interrogation

import "slices"

// GoalObservability is the goal of every run: a request names no goal.
const GoalObservability = "observability"

// Block answers one round of a run in code, in place of the model call. Its
// request and reply are the model's, so the nodes after it treat both alike
// and a recorded request can be put to either. The blocks package holds the
// implementations.
type Block interface {
	// Revision names the block and its version. It is stored on the run, as
	// Revision is for the model.
	Revision() string
	// Analyze answers the round. answered is false when the request gives the
	// block nothing to go on; its reply then says why.
	Analyze(req Request) (reply *Reply, answered bool, err error)
}

// Case is one question of a goal that a Block answers. A goal is a
// category; a run whose question is none of its cases calls the model.
type Case struct {
	// ID is stored on runs and in their events, so it is not renamed or
	// reused.
	ID   string
	Goal string
	// Question is the case in the user's words, which the model matches a
	// run's question against.
	Question string
	Block    Block
}

// blockFor is the block of the case with the given id, nil when there is
// none.
func blockFor(cases []Case, id string) Block {
	i := slices.IndexFunc(cases, func(c Case) bool { return c.ID == id })
	if i < 0 {
		return nil
	}
	return cases[i].Block
}
