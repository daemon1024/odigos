package http

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/adk/v2/session"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"
	"github.com/odigos-io/odigos/k8sutils/pkg/workload"

	"github.com/odigos-io/odigos/insights/internal/api/http/apimap"
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/interrogation/blocks"
	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// Limits and defaults of interrogations; GET /interrogations/options serves
// them to the start form.
const (
	interrogationMaxRounds        = 5
	interrogationMaxTransactions  = 20
	interrogationDefaultChanges   = 20
	interrogationMaxChanges       = 50
	interrogationDefaultTimeLimit = 3600
	interrogationMinTimeLimit     = 300
	interrogationMaxTimeLimit     = 14400
	interrogationDefaultExtend    = 1800
	interrogationMinExtend        = 60
	interrogationMaxExtend        = 14400
	interrogationMaxTotalTime     = 28800
	interrogationMaxQuestion      = 2000
	interrogationMaxActor         = 200
	// interrogationQueueTimeout is how long a run may wait for a leader to
	// pick it up before the next start on its workload takes the workload.
	interrogationQueueTimeout     = 5 * time.Minute
	defaultInterrogationLimit     = 50
	maxInterrogationLimit         = 200
	defaultInterrogationReadLimit = 200
	maxInterrogationReadLimit     = 1000
	// maxInterrogationBody is far above the largest valid request: a 2000
	// character question, 20 transaction ids and an actor.
	maxInterrogationBody = 64 << 10
)

// Values of details.reason in an interrogation error.
const (
	reasonSourceBusy      = "source_busy"
	reasonNotEnabled      = "not_enabled"
	reasonNotReady        = "not_ready"
	reasonNoEvidence      = "no_evidence"
	reasonInvalidArgument = "invalid_argument"
	reasonNotRunning      = "not_running"
	reasonRunOpen         = "run_open"
)

var interrogationScopeBy = []repo.InterrogationScopeBy{repo.InterrogationScopeBySlowest, repo.InterrogationScopeByCallGraph}

// defaultScopeBy is the rule a run picks its transactions by when its request
// names none: a case is about the slowest, a typed question is not known to
// be.
func defaultScopeBy(withCase bool) repo.InterrogationScopeBy {
	if withCase {
		return repo.InterrogationScopeBySlowest
	}
	return repo.InterrogationScopeByCallGraph
}

// InterrogationSessions writes a run's sessions; *interrogation.Sessions in
// the process.
type InterrogationSessions interface {
	Start(ctx context.Context, id string, req repo.InterrogationRequest) error
	CloseQueued(ctx context.Context, id string, c interrogation.Closed) (bool, error)
	Stop(ctx context.Context, id string, stop interrogation.Stop) error
	Extend(ctx context.Context, id string, seconds, maxTotal int, now time.Time) error
}

// InterrogationsConfig is what the interrogation endpoints need from the
// process.
type InterrogationsConfig struct {
	// Enabled follows the interrogation feature: interrogations use its model
	// gateway and its rules.
	Enabled bool
	// ModelConfigured is whether interrogation has a model. Without one a run
	// must name a case.
	ModelConfigured bool
	// Sessions is the store of runs. Until it is set, the writes of a run
	// answer 503 not_ready.
	Sessions InterrogationSessions
	// Rules reads the InstrumentationRules the runs made: a cache of those
	// labeled with a run. Without it a run's changes are what its state
	// recorded, and the reads across runs answer 503 not_ready.
	Rules client.Reader
	// RuleWriter enables and disables the runs' rules on the API server.
	// Without it those writes answer 503 not_ready.
	RuleWriter client.Client

	now func() time.Time
}

// SetInterrogations serves the interrogation endpoints. Until it is called
// they answer 503 not_ready; with Enabled false, 503 not_enabled.
func (a *API) SetInterrogations(cfg InterrogationsConfig) {
	if cfg.now == nil {
		cfg.now = time.Now
	}
	a.interrogations.Store(&cfg)
}

// interrogationError is an error the API reports with details.reason, so a
// client can tell causes apart that share an HTTP status.
type interrogationError struct {
	status  int
	reason  string
	details map[string]any
	err     error
}

func (e *interrogationError) Error() string { return e.err.Error() }
func (e *interrogationError) Unwrap() error { return e.err }

var (
	errInterrogationNotFound       = errors.New("interrogation not found")
	errInterrogationChangeNotFound = errors.New("interrogation change not found")
	errRulesNotReady               = errors.New("the interrogations' instrumentation rules cannot be read")

	errInterrogationsNotEnabled = &interrogationError{
		status:  http.StatusServiceUnavailable,
		reason:  reasonNotEnabled,
		details: map[string]any{"requires": "insights.interrogation.enabled"},
		err:     errors.New("interrogations need insights.interrogation.enabled=true"),
	}
)

// notReady is a failure a retry is expected to get past: the store is not
// open or its tables are not migrated yet, or a write kept losing to another.
func notReady(err error) *interrogationError {
	return &interrogationError{
		status: http.StatusServiceUnavailable,
		reason: reasonNotReady,
		err:    fmt.Errorf("interrogations are not ready, try again shortly: %w", err),
	}
}

func invalidArgument(field, format string, a ...any) *interrogationError {
	return &interrogationError{
		status:  http.StatusUnprocessableEntity,
		reason:  reasonInvalidArgument,
		details: map[string]any{"field": field},
		err:     fmt.Errorf(format, a...),
	}
}

// invalidValue is invalidArgument for one element of a list.
func invalidValue(field, value, format string, a ...any) *interrogationError {
	err := invalidArgument(field, format, a...)
	err.details["value"] = value
	return err
}

// storeUnavailable reports errors that a retry gets past: the tables are not
// migrated yet (42P01 undefined table, 3F000 undefined schema), or a session
// write was refused as a serialization failure on every attempt.
func storeUnavailable(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	switch pgErr.Code {
	case "42P01", "3F000", "40001":
		return true
	}
	return false
}

// writeRefused reports a session write that kept losing to another writer.
func writeRefused(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40001"
}

// writeInterrogationError maps interrogation service errors to HTTP statuses,
// with details.reason where the status alone does not say what happened.
func writeInterrogationError(c *gin.Context, err error) {
	var ie *interrogationError
	switch {
	case errors.As(err, &ie):
	case errors.Is(err, errInterrogationNotFound), errors.Is(err, errInterrogationChangeNotFound):
		writeError(c, http.StatusNotFound, err)
		return
	case storeUnavailable(err):
		ie = notReady(err)
	default:
		writeAPIError(c, err)
		return
	}
	details := map[string]any{"reason": ie.reason}
	maps.Copy(details, ie.details)
	c.JSON(ie.status, apitypes.ErrorResponse{Error: apitypes.ErrorBody{
		Code:    errorCode(ie.status),
		Message: ie.Error(),
		Details: details,
	}})
}

// interrogationsOrErr returns the configuration when interrogations are
// served.
func (a *API) interrogationsOrErr() (*InterrogationsConfig, error) {
	cfg := a.interrogations.Load()
	switch {
	case cfg == nil:
		return nil, notReady(errors.New("not configured yet"))
	case !cfg.Enabled:
		return nil, errInterrogationsNotEnabled
	}
	return cfg, nil
}

// interrogationWriterOrErr is interrogationsOrErr for the endpoints that
// write a run's sessions.
func (a *API) interrogationWriterOrErr() (*InterrogationsConfig, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return nil, err
	}
	if cfg.Sessions == nil {
		return nil, notReady(errors.New("the session store is not open"))
	}
	return cfg, nil
}

// ---------- runs ----------

// InterrogationOptions describes the start form: option sets, defaults and
// limits. It is served whether or not interrogations are enabled.
func (a *API) InterrogationOptions() apitypes.InterrogationOptions {
	intp := func(v int) *int { return &v }
	var out apitypes.InterrogationOptions
	cfg := a.interrogations.Load()
	out.Enabled = cfg != nil && cfg.Enabled
	out.ModelConfigured = cfg != nil && cfg.ModelConfigured
	out.Cases = []apitypes.InterrogationCaseOption{}
	for _, c := range blocks.Cases() {
		out.Cases = append(out.Cases, apitypes.InterrogationCaseOption{Id: c.ID, Question: c.Question})
	}
	out.ScopeBy = make([]apitypes.InterrogationScopeByOption, len(interrogationScopeBy))
	for i, rule := range interrogationScopeBy {
		out.ScopeBy[i] = apitypes.InterrogationScopeByOption{
			Value: string(rule), DefaultWithCase: rule == defaultScopeBy(true), DefaultWithQuestion: rule == defaultScopeBy(false),
		}
	}
	out.Changes.Kinds = make([]apitypes.InterrogationChangeKind, len(rules.Kinds))
	for i, k := range rules.Kinds {
		out.Changes.Kinds[i] = string(k)
	}
	out.Budget.MaxChanges = apitypes.InterrogationBudgetOption{
		Supported: true, Default: intp(interrogationDefaultChanges), Min: intp(1), Max: intp(interrogationMaxChanges), Choices: []int{},
	}
	out.Budget.TimeLimitSeconds = apitypes.InterrogationBudgetOption{
		Supported: true, Default: intp(interrogationDefaultTimeLimit),
		Min: intp(interrogationMinTimeLimit), Max: intp(interrogationMaxTimeLimit), Choices: []int{900, 3600, 14400},
	}
	out.MaxRounds = interrogationMaxRounds
	out.Extend.DefaultSeconds = interrogationDefaultExtend
	out.Extend.MaxTotalSeconds = interrogationMaxTotalTime
	out.MaxTransactionIds = interrogationMaxTransactions
	return out
}

// ListInterrogations returns a page of runs, newest first, starting after
// the run with id before when it is set.
func (a *API) ListInterrogations(ctx context.Context, before string, limit int) (apitypes.InterrogationList, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return apitypes.InterrogationList{}, err
	}
	if before != "" && checkInterrogationID(before) != nil {
		return apitypes.InterrogationList{}, fmt.Errorf("%w: before must be an interrogation id", errBadRequest)
	}
	runs, err := a.Repo.ListInterrogations(ctx, before, clampTo(limit, defaultInterrogationLimit, maxInterrogationLimit))
	if err != nil {
		return apitypes.InterrogationList{}, err
	}
	var byRun map[string][]odigosv1.InstrumentationRule
	if cfg.Rules != nil {
		all, err := rules.ListAll(ctx, cfg.Rules)
		if err != nil {
			return apitypes.InterrogationList{}, err
		}
		byRun = map[string][]odigosv1.InstrumentationRule{}
		for i := range all {
			id := rules.RunID(&all[i])
			byRun[id] = append(byRun[id], all[i])
		}
	}
	return apimap.InterrogationList(runs, byRun, cfg.now())
}

// runRules reads the rules of one run; nil, unlike an empty list, when there
// is no reader.
func runRules(ctx context.Context, cfg *InterrogationsConfig, id string) ([]odigosv1.InstrumentationRule, error) {
	if cfg.Rules == nil {
		return nil, nil
	}
	rs, err := rules.List(ctx, cfg.Rules, id)
	if rs == nil && err == nil {
		rs = []odigosv1.InstrumentationRule{}
	}
	return rs, err
}

// GetInterrogation returns one run with its rounds, answer and changes.
func (a *API) GetInterrogation(ctx context.Context, id string) (apitypes.Interrogation, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return apitypes.Interrogation{}, err
	}
	if err := checkInterrogationID(id); err != nil {
		return apitypes.Interrogation{}, err
	}
	return a.readInterrogation(ctx, cfg, id)
}

// checkInterrogationID answers an id that is not a UUID as not found: no run
// has one, and Postgres refuses some such strings with an error.
func checkInterrogationID(id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return errInterrogationNotFound
	}
	return nil
}

func (a *API) readInterrogation(ctx context.Context, cfg *InterrogationsConfig, id string) (apitypes.Interrogation, error) {
	in, err := a.loadInterrogation(ctx, id)
	if err != nil {
		return apitypes.Interrogation{}, err
	}
	return a.interrogationDetail(ctx, cfg, in)
}

// interrogationDetail maps a run for the detail read, with its changes.
func (a *API) interrogationDetail(ctx context.Context, cfg *InterrogationsConfig, in repo.Interrogation) (apitypes.Interrogation, error) {
	rs, err := runRules(ctx, cfg, in.ID)
	if err != nil {
		return apitypes.Interrogation{}, err
	}
	return apimap.FromInterrogation(in, rs, true, cfg.now())
}

func (a *API) loadInterrogation(ctx context.Context, id string) (repo.Interrogation, error) {
	in, ok, err := a.Repo.GetInterrogation(ctx, id)
	if err != nil {
		return repo.Interrogation{}, err
	}
	if !ok {
		return repo.Interrogation{}, errInterrogationNotFound
	}
	return in, nil
}

// StartInterrogation validates a start request, applies its defaults and
// stores the run, queued for the leader to pick up.
func (a *API) StartInterrogation(ctx context.Context, body apitypes.InterrogationStart) (apitypes.Interrogation, error) {
	cfg, err := a.interrogationWriterOrErr()
	if err != nil {
		return apitypes.Interrogation{}, err
	}
	req, err := interrogationRequest(body)
	if err != nil {
		return apitypes.Interrogation{}, err
	}
	if !cfg.ModelConfigured && req.Case == "" {
		return apitypes.Interrogation{}, invalidArgument("case", "no model is configured, so a typed question cannot be answered: start the run with a case")
	}
	if err := a.checkInterrogationEvidence(ctx, req); err != nil {
		return apitypes.Interrogation{}, err
	}
	id := uuid.NewString()
	if err := a.createInterrogation(ctx, cfg, id, req); err != nil {
		return apitypes.Interrogation{}, err
	}
	return a.readInterrogation(ctx, cfg, id)
}

// createInterrogation stores the run. A workload held by a run that has
// waited longer than interrogationQueueTimeout for a leader is taken from
// it: that run is closed as interrupted and the start is tried once more.
// This is how such runs end when there is no leader.
func (a *API) createInterrogation(ctx context.Context, cfg *InterrogationsConfig, id string, req repo.InterrogationRequest) error {
	workload := req.Source.Workload()
	for retried := false; ; retried = true {
		err := cfg.Sessions.Start(ctx, id, req)
		if !errors.Is(err, interrogation.ErrSourceBusy) {
			return err
		}
		holder, ok, stale, err := a.workloadHolder(ctx, cfg, workload)
		if err != nil {
			return err
		}
		switch {
		case ok && (!stale || retried):
			return &interrogationError{
				status:  http.StatusConflict,
				reason:  reasonSourceBusy,
				details: map[string]any{"interrogation_id": holder.ID, "display_id": apimap.DisplayID(holder.ID)},
				err:     fmt.Errorf("%s already has an open interrogation (%s)", workload, apimap.DisplayID(holder.ID)),
			}
		case retried:
			// The run that held the workload ended between the two reads.
			return notReady(fmt.Errorf("%s changed hands while starting", workload))
		case stale:
			// Not closed means the leader picked the run up meanwhile; the next
			// start then finds it running.
			_, err := cfg.Sessions.CloseQueued(ctx, holder.ID, interrogation.Closed{
				Reason: repo.InterrogationInterrupted,
				Error:  fmt.Sprintf("was not started within %s", interrogationQueueTimeout),
				At:     cfg.now(),
			})
			if err != nil && !writeRefused(err) {
				return err
			}
		}
	}
}

// workloadHolder reads the run that holds workload. It is stale when it has
// waited longer than interrogationQueueTimeout for a leader.
func (a *API) workloadHolder(ctx context.Context, cfg *InterrogationsConfig, workload string) (repo.Interrogation, bool, bool, error) {
	holder, ok, err := a.Repo.InterrogationWorkloadHolder(ctx, workload)
	if err != nil {
		return repo.Interrogation{}, false, false, err
	}
	stale := ok && !holder.Started && cfg.now().Sub(holder.CreatedAt) >= interrogationQueueTimeout
	return holder, ok, stale, nil
}

// interrogationRequest validates a start request in field order and applies
// the defaults.
func interrogationRequest(body apitypes.InterrogationStart) (repo.InterrogationRequest, error) {
	src, err := interrogationSource(body.Source)
	if err != nil {
		return repo.InterrogationRequest{}, err
	}
	if body.Case != "" && !slices.ContainsFunc(blocks.Cases(), func(c interrogation.Case) bool { return c.ID == body.Case }) {
		return repo.InterrogationRequest{}, invalidArgument("case", "unknown case %q", body.Case)
	}
	scopeBy := cmp.Or(repo.InterrogationScopeBy(body.ScopeBy), defaultScopeBy(body.Case != ""))
	if !slices.Contains(interrogationScopeBy, scopeBy) {
		return repo.InterrogationRequest{}, invalidArgument("scope_by", "unknown scope_by %q", scopeBy)
	}
	if body.Case != "" && body.Question != "" {
		return repo.InterrogationRequest{}, invalidArgument("question", "a run started with a case has no question")
	}
	if utf8.RuneCountInString(body.Question) > interrogationMaxQuestion {
		return repo.InterrogationRequest{}, invalidArgument("question", "question must be at most %d characters", interrogationMaxQuestion)
	}
	if err := checkNoNUL("question", body.Question); err != nil {
		return repo.InterrogationRequest{}, err
	}
	if len(body.TransactionIds) > interrogationMaxTransactions {
		return repo.InterrogationRequest{}, invalidArgument("transaction_ids", "transaction_ids may name at most %d transactions", interrogationMaxTransactions)
	}
	for i, id := range body.TransactionIds {
		if slices.Contains(body.TransactionIds[:i], id) {
			return repo.InterrogationRequest{}, invalidValue("transaction_ids", strconv.FormatInt(id, 10), "transaction %d is named more than once", id)
		}
	}
	maxChanges := cmp.Or(body.Budget.MaxChanges, interrogationDefaultChanges)
	if maxChanges < 1 || maxChanges > interrogationMaxChanges {
		return repo.InterrogationRequest{}, invalidArgument("budget.max_changes", "budget.max_changes must be between 1 and %d", interrogationMaxChanges)
	}
	timeLimit := cmp.Or(body.Budget.TimeLimitSeconds, interrogationDefaultTimeLimit)
	if timeLimit < interrogationMinTimeLimit || timeLimit > interrogationMaxTimeLimit {
		return repo.InterrogationRequest{}, invalidArgument("budget.time_limit_seconds", "budget.time_limit_seconds must be between %d and %d",
			interrogationMinTimeLimit, interrogationMaxTimeLimit)
	}
	if err := checkActor(body.Actor); err != nil {
		return repo.InterrogationRequest{}, err
	}

	req := repo.InterrogationRequest{
		Source:         src,
		Case:           body.Case,
		Question:       body.Question,
		TransactionIDs: body.TransactionIds,
		ScopeBy:        scopeBy,
		Changes:        interrogationChanges(body.Changes),
		Budget:         repo.InterrogationBudget{TimeLimitSeconds: timeLimit, MaxRounds: interrogationMaxRounds, MaxChanges: maxChanges},
		Trigger:        repo.InterrogationTrigger{Kind: repo.InterrogationTriggerManual, Actor: body.Actor},
	}
	// Stored as [] rather than null: the request is read back as it is.
	if req.TransactionIDs == nil {
		req.TransactionIDs = []int64{}
	}
	return req, nil
}

// interrogationChanges are the kinds a start request allows.
func interrogationChanges(c apitypes.InterrogationChanges) repo.InterrogationChanges {
	allowed := func(k *apitypes.InterrogationChangeAllowed) *repo.InterrogationChangeKind {
		if k == nil {
			return nil
		}
		return &repo.InterrogationChangeKind{}
	}
	return repo.InterrogationChanges{
		CustomInstrumentation: allowed(c.CustomInstrumentation),
		KernelSpans:           allowed(c.KernelSpans),
		PayloadCollection:     allowed(c.PayloadCollection),
		HeadersCollection:     allowed(c.HeadersCollection),
		CodeAttributes:        allowed(c.CodeAttributes),
		TraceVerbosity:        allowed(c.TraceVerbosity),
	}
}

// interrogationSource validates a run's source: a k8s workload, the only
// platform that can be interrogated.
func interrogationSource(src apitypes.InterrogationSource) (repo.InterrogationSource, error) {
	if src.Platform != string(repo.SourcePlatformK8s) {
		return repo.InterrogationSource{}, invalidArgument("source.platform", "source.platform must be %q", repo.SourcePlatformK8s)
	}
	if src.K8s == nil {
		return repo.InterrogationSource{}, invalidArgument("source.k8s", "source.k8s is required")
	}
	k := src.K8s
	for _, f := range []struct{ field, value string }{
		{"source.k8s.namespace", k.Namespace}, {"source.k8s.kind", k.Kind}, {"source.k8s.name", k.Name},
	} {
		if strings.TrimSpace(f.value) == "" {
			return repo.InterrogationSource{}, invalidArgument(f.field, "%s is required", f.field)
		}
		if err := checkNoNUL(f.field, f.value); err != nil {
			return repo.InterrogationSource{}, err
		}
	}
	return repo.InterrogationSource{
		Platform: repo.SourcePlatformK8s,
		K8s:      &repo.InterrogationK8sSource{Namespace: k.Namespace, Kind: k.Kind, Name: k.Name},
	}, nil
}

func checkActor(actor string) error {
	if utf8.RuneCountInString(actor) > interrogationMaxActor {
		return invalidArgument("actor", "actor must be at most %d characters", interrogationMaxActor)
	}
	return checkNoNUL("actor", actor)
}

// checkNoNUL refuses a NUL character, which Postgres text and jsonb cannot
// store.
func checkNoNUL(field, value string) error {
	if strings.ContainsRune(value, 0) {
		return invalidArgument(field, "%s must not contain a NUL character", field)
	}
	return nil
}

// checkInterrogationEvidence refuses a source with no call graph, and a
// requested transaction that has none in the source.
func (a *API) checkInterrogationEvidence(ctx context.Context, req repo.InterrogationRequest) error {
	txs, err := a.Repo.ListInterrogationSourceTransactions(ctx, req.Source, maxInterrogationReadLimit)
	if err != nil {
		return err
	}
	if len(txs) == 0 {
		return &interrogationError{
			status: http.StatusUnprocessableEntity,
			reason: reasonNoEvidence,
			err: fmt.Errorf("no call-graph evidence for %s; only Java sources with profiled traffic can be interrogated",
				req.Source.Workload()),
		}
	}
	for _, id := range req.TransactionIDs {
		if !slices.ContainsFunc(txs, func(tx repo.InterrogationTransaction) bool { return tx.TransactionID == id }) {
			return invalidValue("transaction_ids", strconv.FormatInt(id, 10), "transaction %d has no call graph in %s", id, req.Source.Workload())
		}
	}
	return nil
}

// StopInterrogation stops a run. A queued run is closed here, as stopped; a
// running one has the stop recorded for the leader, which ends it within
// seconds (202); a run that has ended keeps how it ended (200).
func (a *API) StopInterrogation(ctx context.Context, id string, body apitypes.InterrogationStop) (apitypes.Interrogation, int, error) {
	cfg, err := a.interrogationWriterOrErr()
	if err != nil {
		return apitypes.Interrogation{}, 0, err
	}
	if err := checkInterrogationID(id); err != nil {
		return apitypes.Interrogation{}, 0, err
	}
	changes := cmp.Or(string(body.Changes), interrogation.ChangesDisable)
	if changes != interrogation.ChangesKeep && changes != interrogation.ChangesDisable {
		return apitypes.Interrogation{}, 0, invalidArgument("changes", "changes must be %q or %q", interrogation.ChangesKeep, interrogation.ChangesDisable)
	}
	if err := checkActor(body.Actor); err != nil {
		return apitypes.Interrogation{}, 0, err
	}
	now := cfg.now()
	in, err := a.loadInterrogation(ctx, id)
	if err != nil {
		return apitypes.Interrogation{}, 0, err
	}

	if in.Open && !in.Started {
		closed, err := cfg.Sessions.CloseQueued(ctx, id, interrogation.Closed{
			Reason: repo.InterrogationStoppedByUser, Actor: body.Actor, Changes: changes, At: now,
		})
		if err != nil && !writeRefused(err) {
			return apitypes.Interrogation{}, 0, err
		}
		if closed {
			out, err := a.readInterrogation(ctx, cfg, id)
			return out, http.StatusOK, err
		}
		if in, err = a.loadInterrogation(ctx, id); err != nil {
			return apitypes.Interrogation{}, 0, err
		}
	}

	// A run stopped while queued holds its first stop in closed, which a stop
	// recorded now would replace on the wire.
	if in.Closed == nil || in.Closed.Reason != repo.InterrogationStoppedByUser {
		if err := cfg.Sessions.Stop(ctx, id, interrogation.Stop{Changes: changes, Actor: body.Actor, At: now}); err != nil {
			if errors.Is(err, session.ErrNotFound) {
				return apitypes.Interrogation{}, 0, errInterrogationNotFound
			}
			if !writeRefused(err) {
				return apitypes.Interrogation{}, 0, err
			}
			// A stop that kept losing to other writes has done its job when a
			// stop is recorded or the run has ended anyway.
			in, rerr := a.loadInterrogation(ctx, id)
			if rerr != nil {
				return apitypes.Interrogation{}, 0, rerr
			}
			if in.Open && in.Control.Stop == nil {
				return apitypes.Interrogation{}, 0, notReady(err)
			}
		}
	}

	in, err = a.loadInterrogation(ctx, id)
	if err != nil {
		return apitypes.Interrogation{}, 0, err
	}
	if in.Open && !in.Started {
		// Its close lost to other writes and no leader has picked it up, so
		// nothing acts on the stop yet.
		return apitypes.Interrogation{}, 0, notReady(fmt.Errorf("interrogation %s is still queued", id))
	}
	status := http.StatusOK
	if in.Open {
		// The run settles its rules itself when it ends.
		status = http.StatusAccepted
	}
	out, err := a.interrogationDetail(ctx, cfg, in)
	return out, status, err
}

// ExtendInterrogation moves an open run's deadline later.
func (a *API) ExtendInterrogation(ctx context.Context, id string, body apitypes.InterrogationExtend) (apitypes.Interrogation, error) {
	cfg, err := a.interrogationWriterOrErr()
	if err != nil {
		return apitypes.Interrogation{}, err
	}
	if err := checkInterrogationID(id); err != nil {
		return apitypes.Interrogation{}, err
	}
	if body.Seconds < interrogationMinExtend || body.Seconds > interrogationMaxExtend {
		return apitypes.Interrogation{}, invalidArgument("seconds", "seconds must be between %d and %d", interrogationMinExtend, interrogationMaxExtend)
	}
	if err := checkActor(body.Actor); err != nil {
		return apitypes.Interrogation{}, err
	}
	err = cfg.Sessions.Extend(ctx, id, body.Seconds, interrogationMaxTotalTime, cfg.now())
	switch {
	case errors.Is(err, session.ErrNotFound):
		return apitypes.Interrogation{}, errInterrogationNotFound
	case errors.Is(err, interrogation.ErrNotRunning):
		return apitypes.Interrogation{}, notRunning(id)
	case errors.Is(err, interrogation.ErrOverTotal):
		return apitypes.Interrogation{}, invalidArgument("seconds", "the time limit with every extension cannot pass %ds", interrogationMaxTotalTime)
	case writeRefused(err):
		in, rerr := a.loadInterrogation(ctx, id)
		if rerr != nil {
			return apitypes.Interrogation{}, rerr
		}
		if !in.Open || in.Control.Stop != nil {
			return apitypes.Interrogation{}, notRunning(id)
		}
		return apitypes.Interrogation{}, notReady(err)
	case err != nil:
		return apitypes.Interrogation{}, err
	}
	return a.readInterrogation(ctx, cfg, id)
}

func notRunning(id string) *interrogationError {
	return &interrogationError{
		status: http.StatusConflict,
		reason: reasonNotRunning,
		err:    fmt.Errorf("interrogation %s has ended, is stopping, or is past its deadline", id),
	}
}

// InterrogationEvents returns a page of a run's event log after the given
// sequence.
func (a *API) InterrogationEvents(ctx context.Context, id string, after int64, limit int) (apitypes.InterrogationEventList, error) {
	if _, err := a.interrogationsOrErr(); err != nil {
		return apitypes.InterrogationEventList{}, err
	}
	if err := checkInterrogationID(id); err != nil {
		return apitypes.InterrogationEventList{}, err
	}
	page, ok, err := a.Repo.ListInterrogationEvents(ctx, id, after, clampTo(limit, defaultInterrogationReadLimit, maxInterrogationReadLimit))
	if err != nil {
		return apitypes.InterrogationEventList{}, err
	}
	if !ok {
		return apitypes.InterrogationEventList{}, errInterrogationNotFound
	}
	return apimap.InterrogationEventList(page)
}

// InterrogationSummary returns the list page's counters.
func (a *API) InterrogationSummary(ctx context.Context) (apitypes.InterrogationSummary, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return apitypes.InterrogationSummary{}, err
	}
	s, err := a.Repo.InterrogationSummary(ctx)
	if err != nil {
		return apitypes.InterrogationSummary{}, err
	}
	var all []odigosv1.InstrumentationRule
	if cfg.Rules != nil {
		if all, err = rules.ListAll(ctx, cfg.Rules); err != nil {
			return apitypes.InterrogationSummary{}, err
		}
	}
	return apimap.FromInterrogationSummary(s, apimap.FromInterrogationChangesSummary(all)), nil
}

// InterrogationSources lists the workloads that can be interrogated.
func (a *API) InterrogationSources(ctx context.Context, limit int) (apitypes.InterrogationSourceList, error) {
	if _, err := a.interrogationsOrErr(); err != nil {
		return apitypes.InterrogationSourceList{}, err
	}
	sources, err := a.Repo.ListInterrogationSources(ctx, clampTo(limit, defaultInterrogationReadLimit, maxInterrogationReadLimit))
	if err != nil {
		return apitypes.InterrogationSourceList{}, err
	}
	return apimap.InterrogationSourceList(sources), nil
}

// InterrogationSourceTransactions lists a workload's transactions with a call
// graph.
func (a *API) InterrogationSourceTransactions(ctx context.Context, params apitypes.ListInterrogationSourceTransactionsParams) (apitypes.InterrogationSourceTransactionList, error) {
	if _, err := a.interrogationsOrErr(); err != nil {
		return apitypes.InterrogationSourceTransactionList{}, err
	}
	if params.Namespace == "" || params.Kind == "" || params.Name == "" {
		return apitypes.InterrogationSourceTransactionList{}, fmt.Errorf("%w: namespace, kind and name are required", errBadRequest)
	}
	if strings.ContainsRune(params.Namespace+params.Kind+params.Name, 0) {
		return apitypes.InterrogationSourceTransactionList{}, fmt.Errorf("%w: namespace, kind and name must not contain a NUL character", errBadRequest)
	}
	src := repo.InterrogationSource{
		Platform: repo.SourcePlatformK8s,
		K8s:      &repo.InterrogationK8sSource{Namespace: params.Namespace, Kind: params.Kind, Name: params.Name},
	}
	txs, err := a.Repo.ListInterrogationSourceTransactions(ctx, src, clampTo(params.Limit, defaultInterrogationReadLimit, maxInterrogationReadLimit))
	if err != nil {
		return apitypes.InterrogationSourceTransactionList{}, err
	}
	return apimap.InterrogationSourceTransactionList(txs), nil
}

// ---------- changes ----------

// InterrogationRunChanges returns every change of one run, the ones it
// refused included.
func (a *API) InterrogationRunChanges(ctx context.Context, id string) (apitypes.InterrogationChangeList, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return apitypes.InterrogationChangeList{}, err
	}
	if err := checkInterrogationID(id); err != nil {
		return apitypes.InterrogationChangeList{}, err
	}
	in, err := a.loadInterrogation(ctx, id)
	if err != nil {
		return apitypes.InterrogationChangeList{}, err
	}
	rs, err := runRules(ctx, cfg, id)
	if err != nil {
		return apitypes.InterrogationChangeList{}, err
	}
	return apimap.InterrogationRunChanges(in, rs)
}

// clusterRules reads the rules of every run. These reads answer from the
// cluster alone, so without a reader they are not ready.
func clusterRules(ctx context.Context, cfg *InterrogationsConfig) ([]odigosv1.InstrumentationRule, error) {
	if cfg.Rules == nil {
		return nil, notReady(errRulesNotReady)
	}
	return rules.ListAll(ctx, cfg.Rules)
}

// ListInterrogationChanges returns the rules every run made that are in the
// cluster now, each with its run while the server still has it.
func (a *API) ListInterrogationChanges(ctx context.Context, limit int) (apitypes.InterrogationChangeList, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return apitypes.InterrogationChangeList{}, err
	}
	all, err := clusterRules(ctx, cfg)
	if err != nil {
		return apitypes.InterrogationChangeList{}, err
	}
	runs := map[string]repo.Interrogation{}
	read := map[string]bool{}
	for i := range all {
		id := rules.RunID(&all[i])
		if read[id] || checkInterrogationID(id) != nil {
			continue
		}
		read[id] = true
		// A run that cannot be read does not fail the page: its rules are
		// listed from the cluster alone.
		in, ok, err := a.Repo.GetInterrogation(ctx, id)
		if err == nil && ok {
			runs[id] = in
		}
	}
	// The newest are kept: the list is sorted by when each change was made,
	// which the run's state records.
	list := apimap.ClusterChangeList(all, runs)
	list.Items = list.Items[max(len(list.Items)-clampTo(limit, defaultInterrogationReadLimit, maxInterrogationReadLimit), 0):]
	list.Count = len(list.Items)
	return list, nil
}

// InterrogationChangesSummary returns the totals of the rules in the cluster.
func (a *API) InterrogationChangesSummary(ctx context.Context) (apitypes.InterrogationChangesSummary, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return apitypes.InterrogationChangesSummary{}, err
	}
	all, err := clusterRules(ctx, cfg)
	if err != nil {
		return apitypes.InterrogationChangesSummary{}, err
	}
	return apimap.FromInterrogationChangesSummary(all), nil
}

// SetInterrogationChangeEnabled enables or disables a rule of an ended run
// for a person. The run owns its rules while it is open: 409 run_open. A
// rule outlives its run when it was kept, so one whose run retention deleted
// can be enabled or disabled too.
func (a *API) SetInterrogationChangeEnabled(ctx context.Context, id, ruleName string, enabled bool, actor string) (apitypes.InterrogationChange, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return apitypes.InterrogationChange{}, err
	}
	if cfg.RuleWriter == nil {
		return apitypes.InterrogationChange{}, notReady(errRulesNotReady)
	}
	if err := checkInterrogationID(id); err != nil {
		return apitypes.InterrogationChange{}, err
	}
	if err := checkActor(actor); err != nil {
		return apitypes.InterrogationChange{}, err
	}
	in, runFound, err := a.Repo.GetInterrogation(ctx, id)
	if err != nil {
		return apitypes.InterrogationChange{}, err
	}
	if _, err := runRule(ctx, cfg.RuleWriter, id, ruleName); err != nil {
		return apitypes.InterrogationChange{}, err
	}
	if in.Open {
		return apitypes.InterrogationChange{}, &interrogationError{
			status: http.StatusConflict,
			reason: reasonRunOpen,
			err:    fmt.Errorf("interrogation %s is still open; its rules can be enabled or disabled once it ends", id),
		}
	}
	// The sweep settles the rules of a gone run as disabled.
	settle := rules.Disable
	if runFound {
		settle = in.ChangesOnEnd()
	}
	found, err := rules.SetEnabled(ctx, cfg.RuleWriter, ruleName, enabled, settle, actor, cfg.now())
	if err != nil {
		return apitypes.InterrogationChange{}, err
	}
	if !found {
		return apitypes.InterrogationChange{}, errInterrogationChangeNotFound
	}
	r, err := runRule(ctx, cfg.RuleWriter, id, ruleName)
	if err != nil {
		return apitypes.InterrogationChange{}, err
	}
	if !runFound {
		return apimap.RunlessRuleChange(r), nil
	}
	return apimap.RuleChange(in, r)
}

// runRule reads the rule name of the run id from the API server. A rule
// that is not labeled with the run is not found.
func runRule(ctx context.Context, c client.Reader, id, name string) (*odigosv1.InstrumentationRule, error) {
	var r odigosv1.InstrumentationRule
	err := c.Get(ctx, client.ObjectKey{Namespace: env.GetCurrentNamespace(), Name: name}, &r)
	switch {
	case apierrors.IsNotFound(err), err == nil && rules.RunID(&r) != id:
		return nil, errInterrogationChangeNotFound
	case err != nil:
		return nil, err
	}
	return &r, nil
}

// DisableAllInterrogationChanges disables every enabled rule of the runs
// that have ended or are gone, of one source when it is given. The rules of
// an open run are left to it.
func (a *API) DisableAllInterrogationChanges(ctx context.Context, body apitypes.InterrogationChangesDisableAll) (apitypes.InterrogationChangesDisabled, error) {
	cfg, err := a.interrogationsOrErr()
	if err != nil {
		return apitypes.InterrogationChangesDisabled{}, err
	}
	if cfg.RuleWriter == nil {
		return apitypes.InterrogationChangesDisabled{}, notReady(errRulesNotReady)
	}
	var src repo.InterrogationSource
	if body.Source != (apitypes.InterrogationSource{}) {
		if src, err = interrogationSource(body.Source); err != nil {
			return apitypes.InterrogationChangesDisabled{}, err
		}
	}
	if err := checkActor(body.Actor); err != nil {
		return apitypes.InterrogationChangesDisabled{}, err
	}
	all, err := rules.ListAll(ctx, cfg.RuleWriter)
	if err != nil {
		return apitypes.InterrogationChangesDisabled{}, err
	}
	now := cfg.now()
	n := 0
	// settle is how each run settles its rules when it ends, by id; empty
	// while it is open.
	settle := map[string]string{}
	for i := range all {
		r := &all[i]
		if r.Spec.Disabled || !onSource(r, src) {
			continue
		}
		id := rules.RunID(r)
		how, read := settle[id]
		if !read {
			how = rules.Disable
			if checkInterrogationID(id) == nil {
				in, found, err := a.Repo.GetInterrogation(ctx, id)
				switch {
				case err != nil:
					return apitypes.InterrogationChangesDisabled{}, err
				case found && in.Open:
					how = ""
				case found:
					how = in.ChangesOnEnd()
				}
			}
			settle[id] = how
		}
		if how == "" {
			continue
		}
		found, err := rules.SetEnabled(ctx, cfg.RuleWriter, r.Name, false, how, body.Actor, now)
		if err != nil {
			return apitypes.InterrogationChangesDisabled{}, err
		}
		if found {
			n++
		}
	}
	return apitypes.InterrogationChangesDisabled{Count: n}, nil
}

// onSource is whether r is scoped to src; every rule is when src is zero.
func onSource(r *odigosv1.InstrumentationRule, src repo.InterrogationSource) bool {
	if src.K8s == nil {
		return true
	}
	w, ok := rules.Workload(r)
	return ok && w.Namespace == src.K8s.Namespace && w.Name == src.K8s.Name &&
		w.Kind == workload.WorkloadKindFromString(src.K8s.Kind)
}

func clampTo(limit, def, maxLimit int) int {
	switch {
	case limit <= 0:
		return def
	case limit > maxLimit:
		return maxLimit
	}
	return limit
}

// limitInterrogationBody bounds the body of an interrogation write, which
// gin would otherwise decode in full before any check.
func limitInterrogationBody(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxInterrogationBody)
}

// bindJSON reads a request body, answering 413 when it is over the limit.
func bindJSON(c *gin.Context, body any) bool {
	err := c.ShouldBindJSON(body)
	if err == nil {
		return true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(c, http.StatusRequestEntityTooLarge, fmt.Errorf("request body is over %d bytes", tooLarge.Limit))
	} else {
		writeError(c, http.StatusBadRequest, err)
	}
	return false
}

// bindOptionalJSON reads a request body the operation does not require.
func bindOptionalJSON(c *gin.Context, body any) bool {
	return c.Request.ContentLength == 0 || bindJSON(c, body)
}

// ---------- gin handlers ----------

func (a *API) getInterrogationOptions(c *gin.Context) {
	c.JSON(http.StatusOK, a.InterrogationOptions())
}

func (a *API) listInterrogations(c *gin.Context) {
	var params apitypes.ListInterrogationsParams
	if err := c.ShouldBindQuery(&params); err != nil {
		writeBindError(c, err)
		return
	}
	out, err := a.ListInterrogations(c.Request.Context(), params.Before, params.Limit)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) startInterrogation(c *gin.Context) {
	var body apitypes.InterrogationStart
	if !bindJSON(c, &body) {
		return
	}
	out, err := a.StartInterrogation(c.Request.Context(), body)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusCreated, out)
}

func (a *API) getInterrogationSummary(c *gin.Context) {
	out, err := a.InterrogationSummary(c.Request.Context())
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) listInterrogationSources(c *gin.Context) {
	var params apitypes.ListInterrogationSourcesParams
	if err := c.ShouldBindQuery(&params); err != nil {
		writeBindError(c, err)
		return
	}
	out, err := a.InterrogationSources(c.Request.Context(), params.Limit)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) listInterrogationSourceTransactions(c *gin.Context) {
	var params apitypes.ListInterrogationSourceTransactionsParams
	if err := c.ShouldBindQuery(&params); err != nil {
		writeBindError(c, err)
		return
	}
	out, err := a.InterrogationSourceTransactions(c.Request.Context(), params)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) getInterrogation(c *gin.Context) {
	out, err := a.GetInterrogation(c.Request.Context(), c.Param("interrogation_id"))
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) listInterrogationEvents(c *gin.Context) {
	var params apitypes.ListInterrogationEventsParams
	if err := c.ShouldBindQuery(&params); err != nil {
		writeBindError(c, err)
		return
	}
	if params.After < 0 {
		writeError(c, http.StatusBadRequest, errors.New("invalid query: after must not be negative"))
		return
	}
	out, err := a.InterrogationEvents(c.Request.Context(), c.Param("interrogation_id"), params.After, params.Limit)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) stopInterrogation(c *gin.Context) {
	var body apitypes.InterrogationStop
	if !bindOptionalJSON(c, &body) {
		return
	}
	out, status, err := a.StopInterrogation(c.Request.Context(), c.Param("interrogation_id"), body)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(status, out)
}

func (a *API) extendInterrogation(c *gin.Context) {
	var body apitypes.InterrogationExtend
	if !bindJSON(c, &body) {
		return
	}
	out, err := a.ExtendInterrogation(c.Request.Context(), c.Param("interrogation_id"), body)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) listInterrogationRunChanges(c *gin.Context) {
	out, err := a.InterrogationRunChanges(c.Request.Context(), c.Param("interrogation_id"))
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) listInterrogationChanges(c *gin.Context) {
	var params apitypes.ListInterrogationChangesParams
	if err := c.ShouldBindQuery(&params); err != nil {
		writeBindError(c, err)
		return
	}
	out, err := a.ListInterrogationChanges(c.Request.Context(), params.Limit)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) getInterrogationChangesSummary(c *gin.Context) {
	out, err := a.InterrogationChangesSummary(c.Request.Context())
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *API) disableAllInterrogationChanges(c *gin.Context) {
	var body apitypes.InterrogationChangesDisableAll
	if !bindOptionalJSON(c, &body) {
		return
	}
	out, err := a.DisableAllInterrogationChanges(c.Request.Context(), body)
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// setInterrogationChangeEnabled serves POST
// /interrogations/{id}/changes/{rule_name}/enable and /disable.
func (a *API) setInterrogationChangeEnabled(enabled bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body apitypes.InterrogationChangeAction
		if !bindOptionalJSON(c, &body) {
			return
		}
		out, err := a.SetInterrogationChangeEnabled(c.Request.Context(), c.Param("interrogation_id"), c.Param("rule_name"), enabled, body.Actor)
		if err != nil {
			writeInterrogationError(c, err)
			return
		}
		c.JSON(http.StatusOK, out)
	}
}
