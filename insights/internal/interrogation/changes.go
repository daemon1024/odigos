package interrogation

import (
	"encoding/json"
	"slices"
	"time"

	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"

	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
)

// Why a change is refused. The model reads them in a tool's result.
const (
	RefusedKindNotAllowed      = "kind_not_allowed"
	RefusedFinalRound          = "final_round"
	RefusedRunNotOpen          = "run_not_open"
	RefusedNotAWorkload        = "source_not_a_workload"
	RefusedArgumentNotAllowed  = "argument_not_allowed"
	RefusedInvalidArguments    = "invalid_arguments"
	RefusedUnsupportedLanguage = "unsupported_language"
	RefusedNotInstrumented     = "source_not_instrumented"
	RefusedNotInCallGraph      = "not_in_call_graph"
	RefusedNotApplicationCode  = "not_application_code"
	RefusedAlreadyProbed       = "already_probed"
	RefusedAlreadyCreated      = "already_created"
	RefusedBudgetUsed          = "budget_used"
)

// Why a rule of the run stopped counting as in place while the run was open.
const (
	endedDeleted  = "deleted"
	endedDisabled = "disabled"
	// notAppliedInTime is why confirm gave up on a rule.
	notAppliedInTime = "not_applied_in_time"
)

// allowsChanges is whether the run may make a change of any kind.
func allowsChanges(st *State) bool {
	return len(st.Request.Changes.Allowed()) > 0
}

// allows is whether the run may make changes of kind k.
func allows(st *State, k rules.Kind) bool {
	return slices.Contains(st.Request.Changes.Allowed(), string(k))
}

// allowedKinds are the kinds the run may make, in rules.Kinds' order.
func allowedKinds(st *State) []rules.Kind {
	var out []rules.Kind
	for _, k := range rules.Kinds {
		if allows(st, k) {
			out = append(out, k)
		}
	}
	return out
}

// change is the run's change named name, nil when it has none.
func (st *State) change(name string) *Change {
	i := slices.IndexFunc(st.Changes, func(c Change) bool { return c.Name == name })
	if i < 0 {
		return nil
	}
	return &st.Changes[i]
}

// createdIn returns the rules the run created in round.
func (st *State) createdIn(round int) []*Change {
	var out []*Change
	for i := range st.Changes {
		if c := &st.Changes[i]; c.Round == round && c.Refused == "" {
			out = append(out, c)
		}
	}
	return out
}

// changesUsed counts the rules the run created, in the state or only in rs,
// the run's rules as the cluster has them: every one counts, also one a
// person deleted or disabled.
func changesUsed(st *State, rs []odigosv1.InstrumentationRule) int {
	names := map[string]bool{}
	for _, c := range st.Changes {
		if c.Refused == "" {
			names[c.Name] = true
		}
	}
	for i := range rs {
		names[rs[i].Name] = true
	}
	return len(names)
}

// changesLeft is how many more rules the run may create.
func changesLeft(st *State, rs []odigosv1.InstrumentationRule) int {
	return max(st.Request.Budget.MaxChanges-changesUsed(st, rs), 0)
}

// syncRules brings the state up to date with rs, the run's rules as the
// cluster has them: a rule the state does not hold is added, as created; one
// in place that a person deleted or disabled meanwhile has ended. A rule the
// run's end settled was disabled by the run, not a person.
func (st *State) syncRules(rs []odigosv1.InstrumentationRule, t time.Time) []Event {
	var evs []Event
	for i := range rs {
		r := &rs[i]
		if st.change(r.Name) != nil {
			continue
		}
		c := Change{
			Name: r.Name, Kind: rules.KindOf(r), Round: max(rules.Round(r)-1, 0),
			Reason: r.Spec.Notes, CreatedAt: r.CreationTimestamp.Time,
		}
		if targets := rules.JavaTargets(r); len(targets) > 0 {
			c.Language, c.Target = "java", targets[0]
		}
		st.Changes = append(st.Changes, c)
		evs = append(evs, changeCreated(st, &st.Changes[len(st.Changes)-1], t))
	}
	for i := range st.Changes {
		c := &st.Changes[i]
		if c.Refused != "" || !c.EndedAt.IsZero() {
			continue
		}
		j := slices.IndexFunc(rs, func(r odigosv1.InstrumentationRule) bool { return r.Name == c.Name })
		switch {
		case j < 0:
			c.EndedAt, c.EndReason = t, endedDeleted
			evs = append(evs, changeEnded(st, c, endedDeleted, t))
		case rs[j].Spec.Disabled && rules.Settled(&rs[j]) == "":
			c.EndedAt, c.EndReason = t, endedDisabled
			evs = append(evs, changeEnded(st, c, endedDisabled, t))
		}
	}
	return evs
}

// refusedName is the id of a refused change, made of the run and what names
// the call, as rules.Name is.
func refusedName(interrogationID string, key ...string) string {
	return "refused-" + rules.ShortID(interrogationID) + "-" + rules.Hash(interrogationID, key...)
}

// analyzeEvents are the events of the newest analyze run of this invocation:
// its model responses, tool calls and tool results.
func analyzeEvents(sess session.Session, invocationID string) []*session.Event {
	events := sess.Events()
	var out []*session.Event
	for i := events.Len() - 1; i >= 0; i-- {
		ev := events.At(i)
		if ev.InvocationID != invocationID {
			break
		}
		if ev.Author != analyzeNode {
			if len(out) > 0 {
				break
			}
			continue
		}
		out = append(out, ev)
	}
	slices.Reverse(out)
	return out
}

// analyzeUsage is what the model calls of an analyze run cost, and how many
// there were: one per model response.
func analyzeUsage(evs []*session.Event) (usage, int) {
	var u usage
	calls := 0
	for _, ev := range evs {
		if ev.Content == nil || ev.Content.Role != genai.RoleModel {
			continue
		}
		calls++
		if ev.ModelVersion != "" {
			u.Model = ev.ModelVersion
		}
		if m := ev.UsageMetadata; m != nil {
			u.In += int64(m.PromptTokenCount)
			u.Out += int64(m.CandidatesTokenCount)
		}
	}
	return u, calls
}

// recordCalls records the change tools' results of an analyze run: each
// rule created and each call refused, unless the state has it already.
func (st *State) recordCalls(evs []*session.Event, t time.Time) []Event {
	calls := map[string]*genai.FunctionCall{}
	var out []Event
	for _, ev := range evs {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			switch {
			case p == nil:
			case p.FunctionCall != nil:
				calls[p.FunctionCall.ID] = p.FunctionCall
			case p.FunctionResponse != nil:
				call := calls[p.FunctionResponse.ID]
				if call == nil || (call.Name != toolAddCustomInstrumentation && call.Name != toolCreateRule) {
					continue
				}
				if c, ok := changeOfCall(st, call, p.FunctionResponse.Response, ev.InvocationID, t); ok && st.change(c.Name) == nil {
					st.Changes = append(st.Changes, c)
					out = append(out, changeRecorded(st, &st.Changes[len(st.Changes)-1], t))
				}
			}
		}
	}
	return out
}

// changeOfCall is the change a tool call of invocation made or was refused,
// from its result. A call that failed made neither: a rule it may have
// created is listed from the cluster.
func changeOfCall(st *State, call *genai.FunctionCall, resp map[string]any, invocation string, t time.Time) (Change, bool) {
	kind, _ := resp["kind"].(string)
	c := Change{Kind: rules.Kind(kind), Round: st.Round, CreatedAt: t}
	reason, _ := call.Args["reason"].(string)
	c.Reason = cut(reason, MaxReason)
	c.Language, _ = resp["language"].(string)
	c.Target, _ = resp["target"].(string)
	if c.Target == "" {
		c.Args = changeArgs(call.Args)
	}
	if name, ok := resp["created"].(string); ok && name != "" {
		c.Name = name
		return c, true
	}
	if refused, ok := resp["refused"].(string); ok && refused != "" {
		c.Refused = refused
		c.Detail, _ = resp["detail"].(string)
		c.Name = refusedName(st.ID, invocation, call.ID)
		return c, true
	}
	return Change{}, false
}

// maxArgsSize bounds, as JSON, the arguments a change keeps: a refused
// call's are the model's as it sent them.
const maxArgsSize = 2 << 10

// changeArgs are a call's arguments as a change keeps them: without reason,
// which the change has on its own, and the workload, which is the run's.
// Arguments past maxArgsSize are kept as their JSON, cut.
func changeArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		if k != "reason" && !slices.Contains(workloadArgs, k) {
			out[k] = v
		}
	}
	if b, err := json.Marshal(out); err != nil || len(b) > maxArgsSize {
		return map[string]any{"truncated": cut(string(b), maxArgsSize)}
	}
	return out
}

func changeRecorded(st *State, c *Change, t time.Time) Event {
	if c.Refused != "" {
		return changeRefused(st, c, t)
	}
	return changeCreated(st, c, t)
}
