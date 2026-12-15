package interrogation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

// ActiveReloadInterval is how often every replica reloads the open runs. The
// query reads the few open runs through interrogation_open_workload_idx.
const ActiveReloadInterval = 2 * time.Second

// ActiveInterrogation is an open run, as every replica keeps it in memory.
type ActiveInterrogation struct {
	ID     string
	Source repo.InterrogationSource
	// Round is the run's current round, 0 while it is queued.
	Round int
	// DeadlineAt is zero while the run is queued.
	DeadlineAt time.Time
	// TransactionIDs are the transactions the run covers: its scope once the
	// run has chosen it, the ones its request named until then, and none when
	// the request named none and the run has not chosen yet.
	TransactionIDs []int64
}

// ActiveInterrogations holds the open runs, whichever replica started them,
// reloaded from the session store on every replica so the trace path can look
// one up without a query. The zero value has no runs.
type ActiveInterrogations struct {
	snap atomic.Pointer[activeSnapshot]
}

type activeSnapshot struct {
	// byWorkload has at most one open run per workload. Its key is a struct so
	// a lookup on the trace path allocates nothing.
	byWorkload map[repo.InterrogationK8sSource]ActiveInterrogation
	// ids are the runs' ids, sorted.
	ids []string
}

// Lookup returns the open run on the workload, if there is one.
func (a *ActiveInterrogations) Lookup(namespace, kind, name string) (ActiveInterrogation, bool) {
	snap := a.snap.Load()
	if snap == nil || len(snap.byWorkload) == 0 {
		return ActiveInterrogation{}, false
	}
	run, ok := snap.byWorkload[repo.InterrogationK8sSource{Namespace: namespace, Kind: kind, Name: name}]
	return run, ok
}

// IDs returns the ids of the open runs, sorted.
func (a *ActiveInterrogations) IDs() []string {
	if snap := a.snap.Load(); snap != nil {
		return slices.Clone(snap.ids)
	}
	return nil
}

// Reload replaces the snapshot with the open runs in the session store. On an
// error the previous snapshot stays.
func (a *ActiveInterrogations) Reload(ctx context.Context, s *Sessions) error {
	runs, err := s.listActive(ctx)
	if err != nil {
		return err
	}
	snap := &activeSnapshot{byWorkload: make(map[repo.InterrogationK8sSource]ActiveInterrogation, len(runs))}
	for _, run := range runs {
		if run.Source.K8s != nil {
			snap.byWorkload[*run.Source.K8s] = run
		}
		snap.ids = append(snap.ids, run.ID)
	}
	slices.Sort(snap.ids)
	a.snap.Store(snap)
	return nil
}

// listActive reads the open runs. The filter is the predicate of
// interrogation_open_workload_idx, so Postgres reads only the open runs.
func (s *Sessions) listActive(ctx context.Context) ([]ActiveInterrogation, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id,
	state->'request'->'source',
	coalesce((state->'run'->>'round')::int, 0),
	(state->'run'->>'deadline_at')::timestamptz,
	state->'run'->'scope',
	state->'request'->'transaction_ids'
FROM adk.sessions
WHERE app_name = $1 AND state->>'open' = 'true'`, AppName)
	if err != nil {
		return nil, fmt.Errorf("list open interrogations: %w", err)
	}
	defer rows.Close()
	var out []ActiveInterrogation
	for rows.Next() {
		var (
			run                      ActiveInterrogation
			deadline                 *time.Time
			source, scope, requested []byte
		)
		if err := rows.Scan(&run.ID, &source, &run.Round, &deadline, &scope, &requested); err != nil {
			return nil, fmt.Errorf("scan open interrogation: %w", err)
		}
		if len(source) > 0 {
			if err := json.Unmarshal(source, &run.Source); err != nil {
				return nil, fmt.Errorf("open interrogation %s source: %w", run.ID, err)
			}
		}
		if deadline != nil {
			run.DeadlineAt = *deadline
		}
		if run.TransactionIDs, err = activeTransactionIDs(scope, requested); err != nil {
			return nil, fmt.Errorf("open interrogation %s: %w", run.ID, err)
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list open interrogations: %w", err)
	}
	return out, nil
}

// activeTransactionIDs reads a run's transactions from its scope, the run
// state's "scope", or, while the run has none, its request's
// "transaction_ids". Either is NULL when absent.
func activeTransactionIDs(scope, requested []byte) ([]int64, error) {
	if len(scope) > 0 {
		var txs []ScopeTransaction
		if err := json.Unmarshal(scope, &txs); err != nil {
			return nil, fmt.Errorf("decode scope: %w", err)
		}
		if len(txs) > 0 {
			ids := make([]int64, 0, len(txs))
			for _, tx := range txs {
				ids = append(ids, int64(tx.TransactionID))
			}
			return ids, nil
		}
	}
	if len(requested) == 0 {
		return nil, nil
	}
	var ids repo.TransactionIDs
	if err := json.Unmarshal(requested, &ids); err != nil {
		return nil, fmt.Errorf("decode requested transaction ids: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return ids, nil
}
