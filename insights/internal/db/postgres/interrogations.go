package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

// ---------- interrogations ----------
//
// A run is two ADK sessions: the run's, app 'interrogation', and its control
// session, app 'interrogation.ctl', both with the run's id as user and session
// id. Their rows in adk.sessions and adk.events are written through ADK's
// session service by the session store and the run's workflow in
// internal/interrogation; this file only reads them, apart from retention.
// Every statement of ours that reads ADK's tables, apart from the session
// store's writes, is in this file. Statements
// that compare with the clock take now from the caller.

// interrogationHeadCols reads a run from its session r and its control
// session c, either of which may be missing in a LEFT JOIN.
const interrogationHeadCols = `
	coalesce(r.id, ''), coalesce(r.create_time, 'epoch'), coalesce(r.state->>'open', '') = 'true',
	r.state->'request', coalesce(r.state ? 'run', false),
	coalesce(r.state->'run'->>'status', ''), coalesce(r.state->'run'->>'end_reason', ''),
	coalesce(r.state->'run'->>'error', ''), coalesce((r.state->'run'->>'seq')::bigint, 0),
	coalesce((r.state->'run'->>'round')::int, 0), r.state->'closed', c.state,
	coalesce((r.state->'run'->>'ended_at')::timestamptz, '0001-01-01T00:00:00Z')`

// interrogationSelect reads a run from its session r and its control session
// c.
const interrogationSelect = `SELECT` + interrogationHeadCols + `, r.state->'run'
FROM adk.sessions r
LEFT JOIN adk.sessions c ON c.app_name = 'interrogation.ctl' AND c.user_id = r.user_id AND c.id = r.id`

// interrogationHead holds what interrogationHeadCols reads before decoding.
type interrogationHead struct {
	in                       repo.Interrogation
	request, closed, control []byte
}

func (h *interrogationHead) dest() []any {
	return []any{&h.in.ID, &h.in.CreatedAt, &h.in.Open, &h.request, &h.in.Started,
		&h.in.RunStatus, &h.in.RunEndReason, &h.in.RunError, &h.in.Seq, &h.in.Round, &h.closed, &h.control, &h.in.RunEndedAt}
}

func (h *interrogationHead) decode() (repo.Interrogation, error) {
	in := h.in
	if len(h.request) > 0 {
		if err := json.Unmarshal(h.request, &in.Request); err != nil {
			return repo.Interrogation{}, fmt.Errorf("decode interrogation %s request: %w", in.ID, err)
		}
	}
	if len(h.closed) > 0 && string(h.closed) != "null" {
		in.Closed = &repo.InterrogationClosed{}
		if err := json.Unmarshal(h.closed, in.Closed); err != nil {
			return repo.Interrogation{}, fmt.Errorf("decode interrogation %s closed: %w", in.ID, err)
		}
	}
	if len(h.control) > 0 {
		if err := json.Unmarshal(h.control, &in.Control); err != nil {
			return repo.Interrogation{}, fmt.Errorf("decode interrogation %s control: %w", in.ID, err)
		}
	}
	return in, nil
}

func scanInterrogation(s rowScanner) (repo.Interrogation, error) {
	var (
		h   interrogationHead
		run []byte
	)
	if err := s.Scan(append(h.dest(), &run)...); err != nil {
		return repo.Interrogation{}, err
	}
	in, err := h.decode()
	if err != nil {
		return repo.Interrogation{}, err
	}
	in.Run = run
	return in, nil
}

// GetInterrogation returns one run; ok=false when unknown.
func (r *Repo) GetInterrogation(ctx context.Context, id string) (repo.Interrogation, bool, error) {
	return queryRow(ctx, r.pool, "get interrogation",
		interrogationSelect+`
WHERE r.app_name = 'interrogation' AND r.user_id = $1 AND r.id = $1`,
		scanInterrogation, id)
}

// ListInterrogations returns runs newest first. before is the id of the last
// run of the previous page; an id that does not exist gives an empty page.
func (r *Repo) ListInterrogations(ctx context.Context, before string, limit int) ([]repo.Interrogation, error) {
	q, a := listInterrogationsQuery(before, limit)
	return queryRows(ctx, r.pool, "list interrogations", q, scanInterrogation, a...)
}

func listInterrogationsQuery(before string, limit int) (string, []any) {
	var a args
	q := interrogationSelect + `
WHERE r.app_name = 'interrogation'`
	if before != "" {
		// The row comparison matches the order and interrogation_created_idx,
		// so runs that share a create_time are neither skipped nor repeated.
		ph := a.add(before)
		q += ` AND (r.create_time, r.id) < (
	SELECT create_time, id FROM adk.sessions WHERE app_name = 'interrogation' AND user_id = ` + ph + ` AND id = ` + ph + `)`
	}
	q += `
ORDER BY r.create_time DESC, r.id DESC LIMIT ` + a.add(limit)
	return q, a
}

// InterrogationSummary counts the runs open now and sums up every run the
// server keeps.
func (r *Repo) InterrogationSummary(ctx context.Context) (repo.InterrogationSummary, error) {
	var (
		s       repo.InterrogationSummary
		sources []byte
	)
	err := r.pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE open AND NOT started),
	count(*) FILTER (WHERE open AND started),
	coalesce(jsonb_agg(source ORDER BY create_time) FILTER (WHERE open AND started), '[]'),
	count(*),
	count(*) FILTER (WHERE NOT open),
	count(*) FILTER (WHERE NOT open AND started_at > 'epoch'),
	coalesce(avg(round) FILTER (WHERE NOT open AND started_at > 'epoch'), 0),
	coalesce(avg(extract(epoch FROM ended_at - started_at)) FILTER (WHERE NOT open AND started_at > 'epoch'), 0),
	coalesce(sum(model_calls), 0)::bigint, coalesce(sum(input_tokens), 0)::bigint, coalesce(sum(output_tokens), 0)::bigint,
	coalesce((
		SELECT state->'run'->>'model' FROM adk.sessions
		WHERE app_name = 'interrogation' AND coalesce(state->'run'->>'model', '') <> ''
		ORDER BY update_time DESC LIMIT 1), '')
FROM (
	SELECT create_time,
		coalesce(state->>'open', '') = 'true' AS open,
		state ? 'run' AS started,
		state->'request'->'source' AS source,
		(state->'run'->>'started_at')::timestamptz AS started_at,
		coalesce((state->'closed'->>'at')::timestamptz, (state->'run'->>'ended_at')::timestamptz) AS ended_at,
		coalesce((state->'run'->>'round')::int, 0) AS round,
		coalesce((state->'run'->>'model_calls')::bigint, 0) AS model_calls,
		coalesce((state->'run'->>'input_tokens')::bigint, 0) AS input_tokens,
		coalesce((state->'run'->>'output_tokens')::bigint, 0) AS output_tokens
	FROM adk.sessions WHERE app_name = 'interrogation'
) s`).Scan(&s.Queued, &s.Running, &sources, &s.Total, &s.Ended, &s.Averaged, &s.AvgRounds, &s.AvgDurationSeconds,
		&s.ModelCalls, &s.InputTokens, &s.OutputTokens, &s.Model)
	if err != nil {
		return repo.InterrogationSummary{}, fmt.Errorf("interrogation summary: %w", err)
	}
	if err := json.Unmarshal(sources, &s.RunningSources); err != nil {
		return repo.InterrogationSummary{}, fmt.Errorf("decode running sources: %w", err)
	}
	return s, nil
}

// InterrogationWorkloadHolder returns the open run of a workload
// (namespace/Kind/name); ok=false when it has none.
func (r *Repo) InterrogationWorkloadHolder(ctx context.Context, workload string) (repo.Interrogation, bool, error) {
	return queryRow(ctx, r.pool, "interrogation workload holder", `
SELECT id, create_time, state ? 'run' FROM adk.sessions
WHERE app_name = 'interrogation' AND state->>'open' = 'true' AND state->>'workload' = $1`,
		func(s rowScanner) (repo.Interrogation, error) {
			var h repo.Interrogation
			err := s.Scan(&h.ID, &h.CreatedAt, &h.Started)
			return h, err
		}, workload)
}

const openInterrogationsQuery = `
SELECT r.id, r.state, r.update_time, c.state
FROM adk.sessions r
LEFT JOIN adk.sessions c ON c.app_name = 'interrogation.ctl' AND c.user_id = r.user_id AND c.id = r.id
WHERE r.app_name = 'interrogation' AND r.state->>'open' = 'true'
ORDER BY r.create_time, r.id`

// ListOpenInterrogations returns every open run with its control session,
// oldest first, for the leader's poll.
func (r *Repo) ListOpenInterrogations(ctx context.Context) ([]repo.OpenInterrogation, error) {
	return queryRows(ctx, r.pool, "list open interrogations", openInterrogationsQuery,
		func(s rowScanner) (repo.OpenInterrogation, error) {
			var (
				o              repo.OpenInterrogation
				state, control []byte
			)
			err := s.Scan(&o.ID, &state, &o.UpdateTime, &control)
			o.State, o.Control = state, control
			return o, err
		})
}

// ListInterrogationEvents returns up to limit items of a run's event log with
// a sequence after after; ok=false when the run is unknown. One ADK event
// carries a list of items, so the page can end inside one: the next page
// reads that event again and drops the items it already returned.
func (r *Repo) ListInterrogationEvents(ctx context.Context, id string, after int64, limit int) (repo.InterrogationEvents, bool, error) {
	// The run is read before its events: an event read after the run closed
	// is the run's last, so complete never counts one that is still to come.
	type runSeq struct {
		open bool
		seq  int64
	}
	run, ok, err := queryRow(ctx, r.pool, "get interrogation sequence", `
SELECT coalesce(state->>'open', '') = 'true', coalesce((state->'run'->>'seq')::bigint, 0)
FROM adk.sessions WHERE app_name = 'interrogation' AND user_id = $1 AND id = $1`,
		func(s rowScanner) (runSeq, error) {
			var v runSeq
			err := s.Scan(&v.open, &v.seq)
			return v, err
		}, id)
	if err != nil || !ok {
		return repo.InterrogationEvents{}, ok, err
	}

	lists, err := queryRows(ctx, r.pool, "list interrogation events", `
SELECT custom_metadata->'interrogation'
FROM adk.events
WHERE app_name = 'interrogation' AND user_id = $1 AND session_id = $1
	AND (custom_metadata->>'interrogation_seq')::bigint > $2
ORDER BY (custom_metadata->>'interrogation_seq')::bigint
LIMIT $3`, func(s rowScanner) ([]byte, error) {
		var b []byte
		err := s.Scan(&b)
		return b, err
	}, id, after, limit)
	if err != nil {
		return repo.InterrogationEvents{}, false, err
	}

	page := repo.InterrogationEvents{Items: []repo.InterrogationEvent{}, LastSequence: after}
	for _, list := range lists {
		var items []json.RawMessage
		if err := json.Unmarshal(list, &items); err != nil {
			return repo.InterrogationEvents{}, false, fmt.Errorf("decode interrogation %s events: %w", id, err)
		}
		for _, item := range items {
			var head struct {
				Seq int64 `json:"seq"`
			}
			if err := json.Unmarshal(item, &head); err != nil {
				return repo.InterrogationEvents{}, false, fmt.Errorf("decode interrogation %s event: %w", id, err)
			}
			if head.Seq <= page.LastSequence || len(page.Items) == limit {
				continue
			}
			page.Items = append(page.Items, repo.InterrogationEvent{Seq: head.Seq, JSON: item})
			page.LastSequence = head.Seq
		}
	}
	page.Complete = !run.open && len(page.Items) < limit && page.LastSequence >= run.seq
	return page, true, nil
}

// ListInterrogationSources returns the workloads with call-graph evidence,
// with the open run of each.
func (r *Repo) ListInterrogationSources(ctx context.Context, limit int) ([]repo.InterrogationSourceStat, error) {
	return queryRows(ctx, r.pool, "list interrogation sources", `
WITH t AS (
	SELECT DISTINCT k.namespace, k.workload_kind, k.workload_name, n.transaction_id
	FROM interrogation_call_tree_nodes n
	JOIN k8s_source_identity k USING (source_id)
)
SELECT t.namespace, t.workload_kind, t.workload_name,
	count(DISTINCT t.transaction_id), coalesce(max(a.last_seen), 'epoch'), coalesce(o.id, '')
FROM t
LEFT JOIN transaction_activity a ON a.transaction_id = t.transaction_id
LEFT JOIN adk.sessions o ON o.app_name = 'interrogation' AND o.state->>'open' = 'true'
	AND o.state->>'workload' = t.namespace || '/' || t.workload_kind || '/' || t.workload_name
GROUP BY t.namespace, t.workload_kind, t.workload_name, o.id
ORDER BY t.namespace, t.workload_name, t.workload_kind
LIMIT $1`,
		func(s rowScanner) (repo.InterrogationSourceStat, error) {
			var v repo.InterrogationSourceStat
			err := s.Scan(append(k8sSourceDest(&v.Source),
				&v.Transactions, &v.LastSeen, &v.OpenID)...)
			v.LastSeen = normalizeEpoch(v.LastSeen)
			return v, err
		}, limit)
}

// ListInterrogationSourceTransactions returns a workload's transactions that
// have a call graph, busiest first.
func (r *Repo) ListInterrogationSourceTransactions(ctx context.Context, source repo.InterrogationSource, limit int) ([]repo.InterrogationTransaction, error) {
	w, err := k8sWorkload(source)
	if err != nil {
		return nil, err
	}
	return queryRows(ctx, r.pool, "list interrogation source transactions", `
SELECT tr.transaction_id, tr.operation, tr.entry_kind, coalesce(a.volume, 0), coalesce(a.last_seen, 'epoch'), f.functions
FROM (
	SELECT n.transaction_id, count(DISTINCT n.function_name) AS functions
	FROM interrogation_call_tree_nodes n
	JOIN k8s_source_identity k USING (source_id)
	WHERE k.namespace = $1 AND k.workload_kind = $2 AND k.workload_name = $3
	GROUP BY 1
) f
JOIN transactions tr ON tr.transaction_id = f.transaction_id
LEFT JOIN transaction_activity a ON a.transaction_id = tr.transaction_id
ORDER BY a.volume DESC NULLS LAST, tr.operation, tr.transaction_id
LIMIT $4`,
		func(s rowScanner) (repo.InterrogationTransaction, error) {
			var v repo.InterrogationTransaction
			err := s.Scan(&v.TransactionID, &v.Operation, &v.Kind, &v.Volume, &v.LastSeen, &v.Functions)
			v.LastSeen = normalizeEpoch(v.LastSeen)
			return v, err
		}, w.Namespace, w.Kind, w.Name, limit)
}

// k8sSourceDest sets s to a k8s source and returns the scan destinations of
// its namespace, workload_kind and workload_name columns.
func k8sSourceDest(s *repo.InterrogationSource) []any {
	k := &repo.InterrogationK8sSource{}
	*s = repo.InterrogationSource{Platform: repo.SourcePlatformK8s, K8s: k}
	return []any{&k.Namespace, &k.Kind, &k.Name}
}

// k8sWorkload returns the k8s workload of s, which the statements match on.
func k8sWorkload(s repo.InterrogationSource) (repo.InterrogationK8sSource, error) {
	switch {
	case s.Platform != repo.SourcePlatformK8s:
		return repo.InterrogationK8sSource{}, fmt.Errorf("interrogation source platform %q is not supported", s.Platform)
	case s.K8s == nil || s.K8s.Namespace == "" || s.K8s.Kind == "" || s.K8s.Name == "":
		return repo.InterrogationK8sSource{}, errors.New("interrogation k8s source needs a namespace, kind and name")
	}
	return *s.K8s, nil
}

// ---------- retention ----------

// endedRuns selects the run sessions that ended before $1, or before $2 when
// no leader picked them up. Open runs are never selected, so retention does
// not race the workflow; nothing appends to a closed run, so its update_time
// is the time it ended.
const endedRuns = `SELECT user_id, id FROM adk.sessions
	WHERE app_name = 'interrogation' AND state->>'open' = 'false' AND (update_time < $1 OR NOT state ? 'run' AND update_time < $2)`

// orphanControls selects the control sessions created before $1 whose run is
// gone. A control session is created with its run, in one transaction, so one
// without its run is one whose run retention deleted.
const orphanControls = `SELECT c.user_id, c.id FROM adk.sessions c
	WHERE c.app_name = 'interrogation.ctl' AND c.create_time < $1 AND NOT EXISTS (SELECT 1 FROM adk.sessions r
		WHERE r.app_name = 'interrogation' AND r.user_id = c.user_id AND r.id = c.id)`

// pruneInterrogations deletes the ended runs (see endedRuns) with their events
// and control sessions. The leader's sweep deletes their disabled rules once
// they are gone. Events are deleted before their sessions so that the
// cascade, which has no limit, has nothing left to delete.
func (r *Repo) pruneInterrogations(ctx context.Context, cutoff, unstartedCutoff time.Time, deleted map[string]int64) error {
	steps := []struct {
		key, table, where string
		args              []any
	}{
		{"interrogation_events", "adk.events",
			`app_name = 'interrogation' AND (user_id, session_id) IN (` + endedRuns + `)`, []any{cutoff, unstartedCutoff}},
		{"interrogation_sessions", "adk.sessions",
			`app_name = 'interrogation' AND (user_id, id) IN (` + endedRuns + `)`, []any{cutoff, unstartedCutoff}},
		{"interrogation_control_events", "adk.events",
			`app_name = 'interrogation.ctl' AND (user_id, session_id) IN (` + orphanControls + `)`, []any{unstartedCutoff}},
		{"interrogation_control_sessions", "adk.sessions",
			`app_name = 'interrogation.ctl' AND (user_id, id) IN (` + orphanControls + `)`, []any{unstartedCutoff}},
	}
	for _, s := range steps {
		n, err := r.deleteInChunks(ctx, s.table, s.where, s.args...)
		if err != nil {
			return fmt.Errorf("prune %s: %w", s.key, err)
		}
		deleted[s.key] = n
	}
	return nil
}
