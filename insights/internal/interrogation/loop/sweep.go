package loop

import (
	"context"
	"time"

	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// disabledRuleTTL is how long the disabled rules of an ended run stay in the
// cluster. The run's state keeps their history.
const disabledRuleTTL = 7 * 24 * time.Hour

// Runs reads the runs whose rules the sweep looks at.
type Runs interface {
	GetInterrogation(ctx context.Context, id string) (repo.Interrogation, bool, error)
}

// sweep settles the rules of runs that ended without settling them, a leader
// lost before the run concluded, or a rule created as its run ended: as the
// run's stop or close says, and disabled when the run is gone. It deletes the
// disabled rules of runs that ended more than disabledRuleTTL ago or are gone,
// which retention deleted; an enabled one, kept or enabled again by a person,
// stays. An open run's rules are its own. A run that cannot be read is
// skipped until a later pass, so it is never taken for gone by mistake; a
// failed list skips the pass.
func (m *Manager) sweep(ctx context.Context) {
	if m.Runs == nil || m.Direct == nil {
		return
	}
	all, err := rules.ListAll(ctx, m.Direct)
	if err != nil {
		m.logWarn("skipping interrogation rule sweep", "error", err)
		return
	}
	var ids []string
	byRun := map[string][]string{}
	disabled := map[string]bool{}
	settled := map[string]bool{}
	for i := range all {
		r := &all[i]
		id := rules.RunID(r)
		if _, ok := byRun[id]; !ok {
			ids = append(ids, id)
		}
		byRun[id] = append(byRun[id], r.Name)
		disabled[r.Name] = r.Spec.Disabled
		settled[r.Name] = rules.Settled(r) != ""
	}
	for _, id := range ids {
		in, found, err := m.Runs.GetInterrogation(ctx, id)
		if err != nil {
			m.logWarn("skipping the rules of an interrogation in the sweep", "interrogation", id, "error", err)
			continue
		}
		if found && in.Open {
			continue
		}
		how := rules.Disable
		expired := !found
		if found {
			how = in.ChangesOnEnd()
			ended := in.EndedAt()
			expired = !ended.IsZero() && time.Since(ended) > disabledRuleTTL
		}
		var unsettled []string
		for _, name := range byRun[id] {
			switch {
			case !settled[name]:
				unsettled = append(unsettled, name)
			case expired && disabled[name]:
				if err := rules.Delete(ctx, m.Direct, name); err != nil {
					m.logWarn("failed to delete interrogation rule", "interrogation", id, "rule", name, "error", err)
				}
			}
		}
		if len(unsettled) == 0 {
			continue
		}
		if n, err := rules.Settle(ctx, m.Direct, unsettled, how); err != nil {
			m.logWarn("failed to settle interrogation rules", "interrogation", id, "error", err)
		} else if n > 0 {
			m.logInfo("settled the rules of an ended interrogation", "interrogation", id, "rules", n, "changes", how)
		}
	}
}
