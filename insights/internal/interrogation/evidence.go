package interrogation

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/odigos-io/odigos/common/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/measure"
	apschema "github.com/odigos-io/odigos/insights/internal/interrogation/schema"
	apstore "github.com/odigos-io/odigos/insights/internal/interrogation/store"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

const (
	// maxTransactions bounds the scope of a run whose request names no
	// transaction: the first ones by the request's rule.
	maxTransactions = 5
	// maxEdgesPerTransaction bounds what one transaction adds to the model's
	// request.
	maxEdgesPerTransaction = 600
	// maxRouteTransactions bounds the transactions the routing call is shown.
	maxRouteTransactions = 200
)

// How a transaction came into a run's scope.
const (
	selectedByUser = "user"
	selectedByAuto = "auto"
)

// txEvidence is one transaction's call graph as a node read it.
type txEvidence struct {
	// Source is the workload and the container the trie was recorded in.
	Source apstore.SourceKey
	Tx     apstore.Transaction
	// Graph is the transaction's application call graph, sorted.
	Graph []apschema.RequestCallEdge
	// Truncated is whether the request gets only the first
	// maxEdgesPerTransaction edges of Graph.
	Truncated bool
}

// focus is the ids of the transactions the run is about: the one its question
// names, else the ones the request selected.
func (st *State) focus() []string {
	if st.Asked != "" {
		return []string{st.Asked}
	}
	ids := make([]string, 0, len(st.Request.TransactionIDs))
	for _, id := range st.Request.TransactionIDs {
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	return ids
}

// routeTransactions lists the transactions the run's question can name: the
// workload's, or of those the ones the request selected. The first
// maxRouteTransactions are all the question can name.
func routeTransactions(ctx context.Context, store Evidence, st *State) ([]routeTransaction, error) {
	workload := workloadSource(st)
	sources, err := store.ListSourcesWithTransactions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sources: %w", err)
	}
	selected := st.focus()
	out := []routeTransaction{}
	for _, source := range sources {
		if source.Namespace != workload.Namespace || source.WorkloadKind != workload.WorkloadKind || source.WorkloadName != workload.WorkloadName {
			continue
		}
		txs, err := store.ListTransactions(ctx, source)
		if err != nil {
			return nil, fmt.Errorf("list transactions: %w", err)
		}
		for _, tx := range txs {
			if len(selected) > 0 && !slices.Contains(selected, tx.ID) {
				continue
			}
			// A transaction of two containers is listed once.
			if !slices.ContainsFunc(out, func(r routeTransaction) bool { return r.ID == tx.ID }) {
				out = append(out, routeTransaction{ID: tx.ID, Name: tx.RootSpanName})
			}
		}
	}
	slices.SortFunc(out, func(a, b routeTransaction) int { return compareIDs(a.ID, b.ID) })
	return out[:min(len(out), maxRouteTransactions)], nil
}

// scopeIDs is the ids of the run's scope, or of its request while it has
// none, as ingest reads them to store its traces (activeTransactionIDs).
func (st *State) scopeIDs() []int64 {
	if len(st.Scope) == 0 {
		return slices.Clone(st.Request.TransactionIDs)
	}
	ids := make([]int64, 0, len(st.Scope))
	for _, s := range st.Scope {
		ids = append(ids, int64(s.TransactionID))
	}
	return ids
}

// scopeHasTraces is whether every transaction of the scope has at least n
// requests in tm.
func (st *State) scopeHasTraces(tm measure.Timings, n int) bool {
	for _, id := range st.scopeIDs() {
		tx := tm[strconv.FormatInt(id, 10)]
		if tx == nil || tx.Entry.N < int64(n) {
			return false
		}
	}
	return true
}

// evidenceRound is the round whose stored traces ran with the changes in
// effect, and when those applied. A rule labels the spans with the round
// after the one that created it, so the newest round with a change in effect
// is the evidence; with none, round 1's traces before any change are.
func (st *State) evidenceRound() (int, time.Time) {
	round, since := 1, st.StartedAt
	for _, p := range st.Changes {
		if p.Refused != "" || p.AppliedAt.IsZero() || !p.EndedAt.IsZero() {
			continue
		}
		switch {
		case p.Round+1 > round:
			round, since = p.Round+1, p.AppliedAt
		case p.Round+1 == round && p.AppliedAt.After(since):
			since = p.AppliedAt
		}
	}
	return round, since
}

// collectEvidence reads the call graph of each transaction in the run's
// scope. The first reading chooses the scope: the
// transactions the run is about (focus), else the maxTransactions the
// request's rule ranks first. It returns the rule it ranked by, which is
// call_graph for a slowest request when ranking has no entry
// timings of the workload. Later readings read the same transactions, so
// rounds compare, and return no rule. A transaction with no application edges
// is left out.
func collectEvidence(ctx context.Context, store Evidence, st *State, ranking measure.Timings) ([]txEvidence, repo.InterrogationScopeBy, error) {
	workload := workloadSource(st)
	if len(st.Transactions) > 0 {
		var out []txEvidence
		for _, s := range st.Transactions {
			source := workload
			source.ContainerName = s.Container
			e, ok, err := readTransaction(ctx, store, source, apstore.Transaction{ID: s.ID, RootSpanName: s.Name, RootSpanKind: s.Kind})
			if err != nil {
				return nil, "", err
			}
			if ok {
				out = append(out, e)
			}
		}
		return out, "", nil
	}

	requested := map[string]bool{}
	for _, id := range st.focus() {
		requested[id] = true
	}
	sources, err := store.ListSourcesWithTransactions(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("list sources: %w", err)
	}
	var all []txEvidence
	for _, source := range sources {
		if source.Namespace != workload.Namespace || source.WorkloadKind != workload.WorkloadKind || source.WorkloadName != workload.WorkloadName {
			continue
		}
		txs, err := store.ListTransactions(ctx, source)
		if err != nil {
			return nil, "", fmt.Errorf("list transactions: %w", err)
		}
		for _, tx := range txs {
			if len(requested) > 0 && !requested[tx.ID] {
				continue
			}
			e, ok, err := readTransaction(ctx, store, source, tx)
			if err != nil {
				return nil, "", err
			}
			if ok {
				all = append(all, e)
			}
		}
	}
	if len(requested) > 0 {
		slices.SortFunc(all, compareScope)
		return all, "", nil
	}
	avgMs := func(e txEvidence) float64 {
		if tx := ranking[e.Tx.ID]; tx != nil {
			return tx.Entry.AvgMs()
		}
		return 0
	}
	by := repo.InterrogationScopeByCallGraph
	if st.Request.ScopeBy == repo.InterrogationScopeBySlowest && slices.ContainsFunc(all, func(e txEvidence) bool { return avgMs(e) > 0 }) {
		by = repo.InterrogationScopeBySlowest
	}
	slices.SortFunc(all, func(a, b txEvidence) int {
		if by == repo.InterrogationScopeBySlowest {
			if c := cmp.Compare(avgMs(b), avgMs(a)); c != 0 {
				return c
			}
		}
		return cmp.Or(cmp.Compare(len(b.Graph), len(a.Graph)), compareScope(a, b))
	})
	return all[:min(len(all), maxTransactions)], by, nil
}

// compareScope orders a scope's transactions by id, then container.
func compareScope(a, b txEvidence) int {
	return cmp.Or(compareIDs(a.Tx.ID, b.Tx.ID), cmp.Compare(a.Source.ContainerName, b.Source.ContainerName))
}

func readTransaction(ctx context.Context, store Evidence, source apstore.SourceKey, tx apstore.Transaction) (txEvidence, bool, error) {
	nodes, err := store.GetCallTree(ctx, source, tx.ID)
	if err != nil {
		return txEvidence{}, false, fmt.Errorf("get call tree for %s: %w", tx.ID, err)
	}
	graph := buildCallGraph(nodes)
	if len(graph) == 0 {
		return txEvidence{}, false, nil
	}
	return txEvidence{
		Source:    source,
		Tx:        tx,
		Graph:     graph,
		Truncated: len(graph) > maxEdgesPerTransaction,
	}, true, nil
}

// requestGraph is the part of e's graph the model is sent.
func (e txEvidence) requestGraph() []apschema.RequestCallEdge {
	return e.Graph[:min(len(e.Graph), maxEdgesPerTransaction)]
}

// compareIDs orders transaction ids as the numbers they are.
func compareIDs(a, b string) int {
	x, errA := strconv.ParseInt(a, 10, 64)
	y, errB := strconv.ParseInt(b, 10, 64)
	if errA != nil || errB != nil {
		return cmp.Compare(a, b)
	}
	return cmp.Compare(x, y)
}

// observed records gather's reading: the scope on the run's first, each
// transaction's summary and the round's counts. It returns the request's
// transactions, each marked changed when its graph differs from the previous
// round's, and the evidence event.
func (st *State) observed(read []txEvidence, timings measure.Timings, window time.Duration, t time.Time) ([]RequestTransaction, Event) {
	counts := evidenceCounts(read, st.edgeCount())
	prev := map[string]string{}
	for _, s := range st.Previous {
		prev[s.Container+"/"+s.ID] = s.Hash
	}
	firstReading := len(st.Scope) == 0
	txs := make([]RequestTransaction, 0, len(read))
	st.Transactions = make([]TransactionSummary, 0, len(read))
	for _, e := range read {
		hash := hashCallGraph(e.Graph)
		before, seen := prev[e.Source.ContainerName+"/"+e.Tx.ID]
		txs = append(txs, RequestTransaction{
			Transaction:     apschema.RequestTxn{ID: e.Tx.ID, RootSpanName: e.Tx.RootSpanName, RootSpanKind: e.Tx.RootSpanKind},
			Container:       e.Source.ContainerName,
			CallGraph:       e.requestGraph(),
			EvidenceChanged: seen && before != hash,
			Timings:         requestTimings(timings[e.Tx.ID], window),
			Traces:          requestTraces(timings[e.Tx.ID]),
		})
		st.Transactions = append(st.Transactions, TransactionSummary{
			ID: e.Tx.ID, Container: e.Source.ContainerName, Name: e.Tx.RootSpanName, Kind: e.Tx.RootSpanKind,
			Edges: len(e.Graph), Functions: evidenceCounts([]txEvidence{e}, 0).Functions, Hash: hash, Truncated: e.Truncated,
		})
		if firstReading {
			id, _ := strconv.ParseInt(e.Tx.ID, 10, 64)
			by := selectedByAuto
			if len(st.focus()) > 0 {
				by = selectedByUser
			}
			st.Scope = append(st.Scope, ScopeTransaction{TransactionID: repo.TransactionID(id), Operation: e.Tx.RootSpanName, Kind: e.Tx.RootSpanKind, SelectedBy: by})
		}
	}
	st.currentRound().Observed = &counts
	st.currentRound().Timings = st.entryTimings(timings, window)
	return txs, evidenceCollected(st, counts, sampleEdges(read), truncated(read), t)
}

// entryTimings is the entry timings of the transactions in scope that had
// requests in the window.
func (st *State) entryTimings(timings measure.Timings, window time.Duration) []TxTiming {
	var out []TxTiming
	for _, s := range st.Transactions {
		id, _ := strconv.ParseInt(s.ID, 10, 64)
		if e, ok := entryTimings(timings[s.ID], window); ok {
			out = append(out, TxTiming{TransactionID: repo.TransactionID(id), EntryTimings: e})
		}
	}
	return out
}

// measuredProbe is what the spans of target in the scope's transactions
// showed.
func (st *State) measuredProbe(timings measure.Timings, target string, window time.Duration, t time.Time) Measured {
	var sum measure.Measure
	for _, s := range st.Transactions {
		if tx := timings[s.ID]; tx != nil && tx.Sites[target] != nil {
			sum.Merge(tx.Sites[target])
		}
	}
	sum.SortErrors()
	errs := make([]ErrorCount, len(sum.Errors))
	for i, e := range sum.Errors {
		errs[i] = ErrorCount{Message: e.Message, Count: e.Count}
	}
	return Measured{
		WindowSeconds: int(window.Seconds()), MeasuredAt: t, Spans: sum.N, Errors: sum.Err,
		AvgMs: RoundMs(sum.AvgMs()), P95Ms: RoundMs(sum.P95Ms()), MaxMs: RoundMs(maxMs(&sum)), SelfAvgMs: RoundMs(sum.SelfAvgMs()),
		TopErrors: errs,
	}
}

func entryTimings(tx *measure.Transaction, window time.Duration) (EntryTimings, bool) {
	if tx == nil || tx.Entry.N == 0 {
		return EntryTimings{}, false
	}
	e := &tx.Entry
	return EntryTimings{
		WindowSeconds: int(window.Seconds()), Requests: e.N, Errors: e.Err,
		AvgMs: RoundMs(e.AvgMs()), P95Ms: RoundMs(e.P95Ms()), MaxMs: RoundMs(maxMs(e)),
		AvgSpans: RoundMs(float64(e.Spans) / float64(e.N)), UncoveredAvgMs: RoundMs(e.SelfAvgMs()),
	}, true
}

// requestTimings is the model's view of a transaction's timings, nil when it
// had no requests in the window.
func requestTimings(tx *measure.Transaction, window time.Duration) *RequestTimings {
	e, ok := entryTimings(tx, window)
	if !ok {
		return nil
	}
	out := &RequestTimings{requestEntry: requestEntry(e), Probes: []ProbeTiming{}}
	for _, site := range slices.Sorted(maps.Keys(tx.Sites)) {
		m := tx.Sites[site]
		out.Probes = append(out.Probes, ProbeTiming{
			Target: site, Spans: m.N, Errors: m.Err,
			AvgMs: RoundMs(m.AvgMs()), P95Ms: RoundMs(m.P95Ms()), MaxMs: RoundMs(maxMs(m)), SelfAvgMs: RoundMs(m.SelfAvgMs()),
		})
	}
	return out
}

// requestTraces is the requests of a transaction shown whole.
func requestTraces(tx *measure.Transaction) []RequestTrace {
	if tx == nil {
		return nil
	}
	out := make([]RequestTrace, len(tx.Traces))
	for i, t := range tx.Traces {
		out[i] = RequestTrace(t)
	}
	return out
}

func maxMs(m *measure.Measure) float64 {
	return float64(m.MaxUs) / float64(time.Millisecond/time.Microsecond)
}

// RoundMs rounds milliseconds to the two decimals a request carries.
func RoundMs(v float64) float64 {
	return math.Round(v*100) / 100
}

// edgeCount is how many edges the previous round's reading had.
func (st *State) edgeCount() int {
	n := 0
	for _, s := range st.Previous {
		n += s.Edges
	}
	return n
}

// evidenceCounts sums up a reading. Trie rows are only ever added, so the
// growth over the reading before is the number of new edges.
func evidenceCounts(read []txEvidence, before int) EvidenceCounts {
	c := EvidenceCounts{Transactions: len(read)}
	functions := map[string]bool{}
	for _, e := range read {
		c.Edges += len(e.Graph)
		for _, edge := range e.Graph {
			functions[edge.Caller], functions[edge.Callee] = true, true
		}
	}
	c.Functions = len(functions)
	c.NewEdges = max(c.Edges-before, 0)
	return c
}

func sampleEdges(read []txEvidence) []apschema.RequestCallEdge {
	var out []apschema.RequestCallEdge
	for _, e := range read {
		for _, edge := range e.Graph {
			if len(out) == maxSamples {
				return out
			}
			out = append(out, edge)
		}
	}
	return out
}

func truncated(read []txEvidence) bool {
	return slices.ContainsFunc(read, func(e txEvidence) bool { return e.Truncated })
}

// buildCallGraph rolls a transaction's call tree nodes into its application
// call graph, sorted by caller then callee. Non-application nodes (runtime,
// Odigos agent) are skipped: an edge's caller is the nearest application
// ancestor, so app → runtime → app paths give the same edge as app → app.
func buildCallGraph(nodes []apstore.CallTreeNode) []apschema.RequestCallEdge {
	byID := make(map[string]apstore.CallTreeNode, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	edges := map[apschema.RequestCallEdge]bool{}
	for _, n := range nodes {
		if interrogation.ClassifyFrame(n.Name) != interrogation.FrameKindApp || n.ParentID == "" {
			continue
		}
		if caller, ok := nearestAppAncestor(byID, n); ok {
			edges[apschema.RequestCallEdge{Caller: caller, Callee: n.Name}] = true
		}
	}
	return slices.SortedFunc(maps.Keys(edges), compareEdges)
}

// nearestAppAncestor walks ParentID through non-app nodes. It stops on a
// missing parent or a cycle.
func nearestAppAncestor(byID map[string]apstore.CallTreeNode, n apstore.CallTreeNode) (string, bool) {
	seen := map[string]bool{n.ID: true}
	for id := n.ParentID; id != ""; {
		if seen[id] {
			return "", false
		}
		seen[id] = true
		p, ok := byID[id]
		if !ok {
			return "", false
		}
		if interrogation.ClassifyFrame(p.Name) == interrogation.FrameKindApp {
			return p.Name, true
		}
		id = p.ParentID
	}
	return "", false
}

// hashCallGraph fingerprints a sorted call graph.
func hashCallGraph(edges []apschema.RequestCallEdge) string {
	h := sha256.New()
	for _, e := range edges {
		_, _ = fmt.Fprintf(h, "E\x00%s\x00%s\n", e.Caller, e.Callee) // a hash.Hash never fails a write
	}
	return hex.EncodeToString(h.Sum(nil))
}

func compareEdges(a, b apschema.RequestCallEdge) int {
	return cmp.Or(cmp.Compare(a.Caller, b.Caller), cmp.Compare(a.Callee, b.Callee))
}
