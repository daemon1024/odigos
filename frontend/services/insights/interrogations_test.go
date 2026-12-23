package insights

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/odigos-io/odigos/frontend/graph/model"
)

// TestInterrogationEndpointContract pins the verb, path, query and body of every
// interrogations client call, as insights/api/openapi.yaml defines them.
func TestInterrogationEndpointContract(t *testing.T) {
	ctx := context.Background()
	const run = `{"id":"run-1","display_id":"INT-RUN1","status":"queued"}`
	const change = `{"rule_name":"interrogation-run1-a1","interrogation_id":"run-1","kind":"custom_instrumentation","state":"enabled_by_user"}`

	tests := []struct {
		name       string
		call       func(*Client) (any, error)
		wantMethod string
		wantPath   string
		wantQuery  url.Values
		wantBody   string
		response   string
	}{
		{
			name:       "list interrogations",
			call:       func(c *Client) (any, error) { return c.ListInterrogations(ctx, nil, nil) },
			wantMethod: http.MethodGet,
			wantPath:   "/api/v1/interrogations",
			wantQuery:  url.Values{},
			response:   `{"count":1,"items":[` + run + `]}`,
		},
		{
			name:       "list interrogations, next page",
			call:       func(c *Client) (any, error) { return c.ListInterrogations(ctx, intPtr(20), strPtr("run-9")) },
			wantMethod: http.MethodGet,
			wantPath:   "/api/v1/interrogations",
			wantQuery:  url.Values{"limit": {"20"}, "before": {"run-9"}},
			response:   `{"count":0,"items":[]}`,
		},
		{
			name:       "get interrogation",
			call:       func(c *Client) (any, error) { return c.GetInterrogation(ctx, "run-1") },
			wantMethod: http.MethodGet,
			wantPath:   "/api/v1/interrogations/run-1",
			wantQuery:  url.Values{},
			response:   run,
		},
		{
			name:       "list a run's changes",
			call:       func(c *Client) (any, error) { return c.ListInterrogationRunChanges(ctx, "run-1") },
			wantMethod: http.MethodGet,
			wantPath:   "/api/v1/interrogations/run-1/changes",
			wantQuery:  url.Values{},
			response:   `{"count":1,"items":[` + change + `]}`,
		},
		{
			name:       "get summary",
			call:       func(c *Client) (any, error) { return c.GetInterrogationSummary(ctx) },
			wantMethod: http.MethodGet,
			wantPath:   "/api/v1/interrogations/summary",
			wantQuery:  url.Values{},
			response:   `{"queued":1,"running":2}`,
		},
		{
			name:       "get options",
			call:       func(c *Client) (any, error) { return c.GetInterrogationOptions(ctx) },
			wantMethod: http.MethodGet,
			wantPath:   "/api/v1/interrogations/options",
			wantQuery:  url.Values{},
			response:   `{"enabled":true}`,
		},
		{
			name: "start",
			call: func(c *Client) (any, error) {
				return c.StartInterrogation(ctx, InterrogationStartRequest{
					Source:         InterrogationSource{Platform: "k8s", K8s: &InterrogationK8sSource{Namespace: "claims", Kind: "Deployment", Name: "intake"}},
					TransactionIDs: []int64{9007199254740993},
					Changes:        InterrogationChanges{"custom_instrumentation": {}},
					Actor:          "dana@example.com",
				})
			},
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/interrogations",
			wantQuery:  url.Values{},
			wantBody:   `{"source":{"platform":"k8s","k8s":{"namespace":"claims","kind":"Deployment","name":"intake"}},"transaction_ids":[9007199254740993],"changes":{"custom_instrumentation":{}},"actor":"dana@example.com"}`,
			response:   run,
		},
		{
			name: "stop and keep",
			call: func(c *Client) (any, error) {
				return c.StopInterrogation(ctx, "run-1", InterrogationStopBody{Changes: "keep", Actor: "dana"})
			},
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/interrogations/run-1/stop",
			wantQuery:  url.Values{},
			wantBody:   `{"changes":"keep","actor":"dana"}`,
			response:   run,
		},
		{
			name: "extend",
			call: func(c *Client) (any, error) {
				return c.ExtendInterrogation(ctx, "run-1", InterrogationExtendBody{Seconds: 1800})
			},
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/interrogations/run-1/extend",
			wantQuery:  url.Values{},
			wantBody:   `{"seconds":1800}`,
			response:   run,
		},
		{
			name:       "list changes",
			call:       func(c *Client) (any, error) { return c.ListInterrogationChanges(ctx, intPtr(500)) },
			wantMethod: http.MethodGet,
			wantPath:   "/api/v1/interrogation-changes",
			wantQuery:  url.Values{"limit": {"500"}},
			response:   `{"count":1,"items":[` + change + `]}`,
		},
		{
			name:       "get changes summary",
			call:       func(c *Client) (any, error) { return c.GetInterrogationChangesSummary(ctx) },
			wantMethod: http.MethodGet,
			wantPath:   "/api/v1/interrogation-changes/summary",
			wantQuery:  url.Values{},
			response:   `{"total":3,"enabled":1,"by_kind":{"custom_instrumentation":1}}`,
		},
		{
			name: "enable a rule",
			call: func(c *Client) (any, error) {
				return c.SetInterrogationChangeEnabled(ctx, "run-1", "interrogation-run1-a1", true, InterrogationChangeActionBody{Actor: "dana"})
			},
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/interrogations/run-1/changes/interrogation-run1-a1/enable",
			wantQuery:  url.Values{},
			wantBody:   `{"actor":"dana"}`,
			response:   change,
		},
		{
			name: "disable a rule",
			call: func(c *Client) (any, error) {
				return c.SetInterrogationChangeEnabled(ctx, "run-1", "interrogation-run1-a1", false, InterrogationChangeActionBody{})
			},
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/interrogations/run-1/changes/interrogation-run1-a1/disable",
			wantQuery:  url.Values{},
			wantBody:   `{}`,
			response:   change,
		},
		{
			name: "disable all on a source",
			call: func(c *Client) (any, error) {
				return c.DisableAllInterrogationChanges(ctx, InterrogationDisableAllBody{
					Source: &InterrogationSource{Platform: "k8s", K8s: &InterrogationK8sSource{Namespace: "claims", Kind: "Deployment", Name: "intake"}},
					Actor:  "dana",
				})
			},
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/interrogation-changes/disable-all",
			wantQuery:  url.Values{},
			wantBody:   `{"source":{"platform":"k8s","k8s":{"namespace":"claims","kind":"Deployment","name":"intake"}},"actor":"dana"}`,
			response:   `{"count":2}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, captured := newCapturingClient(t, tt.response)
			_, err := tt.call(client)
			require.NoError(t, err)
			assert.Equal(t, tt.wantMethod, captured.method)
			assert.Equal(t, tt.wantPath, captured.path)
			assert.Equal(t, tt.wantQuery, captured.query)
			assert.Equal(t, tt.wantBody, captured.body)
		})
	}
}

func TestDisableAllReturnsTheCount(t *testing.T) {
	client, _ := newCapturingClient(t, `{"count":2}`)
	count, err := client.DisableAllInterrogationChanges(context.Background(), InterrogationDisableAllBody{})
	require.NoError(t, err)
	assert.Equal(t, 2, count)
}

// The UI acts on the reason (a busy source links to the run that holds it), so it
// has to reach the GraphQL error as data, with the API's own message.
func TestGraphQLErrorWithReasonCarriesTheDetails(t *testing.T) {
	client := newStatusClient(t, http.StatusConflict, `{"error":{"code":"conflict","message":"claims/Deployment/intake already has an open interrogation (INT-0B6F6C1E)","details":{"reason":"source_busy","interrogation_id":"0b6f6c1e","display_id":"INT-0B6F6C1E"}}}`)
	_, err := client.StartInterrogation(context.Background(), InterrogationStartRequest{})
	require.ErrorIs(t, err, ErrConflict)

	var gqlErr *gqlerror.Error
	require.True(t, errors.As(GraphQLErrorWithReason(context.Background(), err), &gqlErr))
	assert.Equal(t, "claims/Deployment/intake already has an open interrogation (INT-0B6F6C1E)", gqlErr.Message)
	assert.Equal(t, CodeConflict, gqlErr.Extensions["code"])
	assert.Equal(t, "source_busy", gqlErr.Extensions["reason"])
	assert.Equal(t, map[string]any{"reason": "source_busy", "interrogation_id": "0b6f6c1e", "display_id": "INT-0B6F6C1E"}, gqlErr.Extensions["details"])
}

func TestGraphQLErrorWithReasonWithoutDetails(t *testing.T) {
	gqlErr := GraphQLErrorWithReason(context.Background(), ErrNotEnabled).(*gqlerror.Error)
	assert.Equal(t, ErrNotEnabled.Error(), gqlErr.Message)
	assert.Equal(t, map[string]any{"code": CodeNotEnabled}, gqlErr.Extensions)
}

func TestInterrogationToModel(t *testing.T) {
	var run Interrogation
	require.NoError(t, json.Unmarshal([]byte(`{
		"id": "run-1",
		"display_id": "INT-RUN1",
		"title": "Why is it slow?",
		"source": {"platform": "k8s", "k8s": {"namespace": "claims", "kind": "deployment", "name": "intake"}},
		"question": "",
		"transaction_ids": [9007199254740993],
		"allowed_changes": {},
		"budget": {"time_limit_seconds": 3600, "max_changes": 20, "max_rounds": 5},
		"trigger": {"kind": "manual"},
		"status": "running",
		"end_reason": "",
		"created_at": "2026-11-17T09:38:00Z",
		"scope": [{"transaction_id": 4211, "operation": "POST /claims", "kind": "HTTP", "selected_by": "auto"}],
		"progress": {"round": 1, "max_rounds": 5, "node": "wait_observe", "wait": {"reason": "observe", "since": "2026-11-17T09:41:00Z"}},
		"change_counts": {"total": 2, "active": 2, "disabled": 0, "enabled_by_user": 0, "refused": 0},
		"changes": [{"rule_name": "interrogation-run1-a1", "kind": "custom_instrumentation", "round": 1, "probe": {"language": "java", "target": "com.claims.Intake.submit"}, "state": "active", "created_at": "2026-11-17T09:41:00Z", "measured": {"window_seconds": 60, "measured_at": "2026-11-17T09:42:00Z", "spans": 12, "errors": 0, "avg_ms": 4.2, "max_ms": 9.1, "self_avg_ms": 3.8, "top_errors": []}}],
		"usage": {"rounds": 1, "duration_seconds": 120, "changes_used": 2, "max_changes": 20, "model_calls": 1, "input_tokens": 12000, "output_tokens": 800},
		"last_sequence": 14,
		"answer": {"text": "The approve path has no spans.", "summary": "Fraud scoring is the bottleneck.", "certainty": 82, "final": false, "round": 1, "updated_at": "2026-11-17T09:42:00Z",
			"reasons": [{"text": "submit 4.2 of 1,060 ms", "basis": "measured", "change_ids": ["interrogation-run1-a1"], "transaction_ids": ["7636099928166363546"]},
				{"text": "No other caller", "basis": "inferred", "change_ids": [], "transaction_ids": null}]},
		"rounds": [{"round": 1, "state": "in_progress", "final": false, "started_at": "2026-11-17T09:38:02Z", "nodes": [], "proposed": ["interrogation-run1-a1"], "applied": ["interrogation-run1-a1"],
			"reply": {"text": "", "summary": "Fraud scoring is the bottleneck.", "reasons": [{"text": "submit 4.2 of 1,060 ms", "basis": "measured", "change_ids": ["interrogation-run1-a1"], "transaction_ids": []}], "certainty": 82, "done": false},
			"timings": [{"transaction_id": 7636099928166363546, "window_seconds": 168, "requests": 16, "errors": 0, "avg_ms": 1060.28, "max_ms": 1066.1, "avg_spans": 16, "uncovered_avg_ms": 0.67}]}]
	}`), &run))

	got := InterrogationToModel(run)
	assert.Equal(t, model.K8sResourceKindDeployment, got.Source.Kind, "a kind in another case still maps")
	assert.Equal(t, []string{"9007199254740993"}, got.TransactionIds, "64-bit ids keep every digit")
	assert.Equal(t, "4211", got.Scope[0].TransactionID)
	assert.Equal(t, "intake", got.Source.Name)
	assert.Equal(t, []string{}, got.AllowChanges, "a read-only run lists no kinds, not null")
	assert.Equal(t, 20, got.Budget.MaxChanges)
	assert.Nil(t, got.Trigger.Actor, "an empty actor is absent")
	assert.Nil(t, got.ExtendedSeconds, "never extended is absent")
	require.NotNil(t, got.Answer)
	assert.Equal(t, "Fraud scoring is the bottleneck.", *got.Answer.Summary)
	require.Len(t, got.Answer.Reasons, 2)
	assert.Equal(t, "measured", got.Answer.Reasons[0].Basis)
	assert.Equal(t, []string{"interrogation-run1-a1"}, got.Answer.Reasons[0].ChangeIds)
	assert.Equal(t, []string{"7636099928166363546"}, got.Answer.Reasons[0].TransactionIds)
	assert.Equal(t, []string{}, got.Answer.Reasons[1].TransactionIds, "a missing id list is empty, not null")
	assert.Equal(t, "wait_observe", *got.Progress.Node)
	assert.Equal(t, "observe", got.Progress.Wait.Reason)
	assert.Equal(t, 12000, got.Usage.InputTokens)
	assert.Equal(t, 2, got.ChangeCounts.Active, "the counts are in change_counts; the detail's changes array still decodes")
	assert.Equal(t, 20, got.Usage.MaxChanges)
	require.Len(t, got.Rounds, 1)
	assert.Equal(t, []string{"interrogation-run1-a1"}, got.Rounds[0].Proposed)
	require.NotNil(t, got.Rounds[0].Reply)
	assert.Equal(t, "", got.Rounds[0].Reply.Text, "the summary can carry the whole reply")
	assert.Equal(t, "Fraud scoring is the bottleneck.", *got.Rounds[0].Reply.Summary)
	require.Len(t, got.Rounds[0].Reply.Reasons, 1)
	require.Len(t, got.Rounds[0].Timings, 1)
	assert.Equal(t, "7636099928166363546", got.Rounds[0].Timings[0].TransactionID, "a timing's 64-bit transaction id keeps every digit")
	assert.Equal(t, 1060.28, got.Rounds[0].Timings[0].AvgMs)
	assert.Nil(t, got.Rounds[0].Timings[0].P95Ms, "no p95 below 20 requests")
	require.Len(t, got.Changes, 1)
	assert.Equal(t, "interrogation-run1-a1", got.Changes[0].RuleName)
	require.NotNil(t, got.Changes[0].Measured)
	assert.Equal(t, 4.2, got.Changes[0].Measured.AvgMs)
	assert.Equal(t, 3.8, got.Changes[0].Measured.SelfAvgMs)
	assert.Equal(t, 12, got.Changes[0].Measured.Spans)
	assert.NotNil(t, got.Changes[0].Measured.TopErrors, "no errors is an empty list, not null")

	older := InterrogationToModel(Interrogation{Answer: &InterrogationAnswer{Text: "The whole answer."}})
	assert.Nil(t, older.Answer.Summary, "an answer from before summaries has none")
	assert.Nil(t, older.Answer.Reasons, "and no reasons, not an empty list")

	listed := InterrogationToModel(Interrogation{})
	assert.Nil(t, listed.Rounds, "the list has no rounds")
	assert.Nil(t, listed.Changes, "the list has no changes")

	probing := InterrogationToModel(Interrogation{AllowedChanges: InterrogationChanges{"kernel_spans": {}, "custom_instrumentation": {}}})
	assert.Equal(t, []string{"custom_instrumentation", "kernel_spans"}, probing.AllowChanges, "sorted, so polls keep the order")
}

func TestInterrogationChangesSummaryToModelSortsKinds(t *testing.T) {
	got := InterrogationChangesSummaryToModel(InterrogationChangesSummary{
		Total:    4,
		Enabled:  3,
		ByKind:   map[string]int{"kernel_spans": 1, "custom_instrumentation": 2},
		BySource: []InterrogationChangesBySource{{Source: InterrogationSource{Platform: "k8s", K8s: &InterrogationK8sSource{Namespace: "claims", Kind: "Deployment", Name: "intake"}}, Total: 4, Enabled: 3, Disabled: 1}},
	})
	require.Len(t, got.ByKind, 2)
	assert.Equal(t, "custom_instrumentation", got.ByKind[0].Kind)
	assert.Equal(t, 2, got.ByKind[0].Enabled)
	assert.Equal(t, "kernel_spans", got.ByKind[1].Kind)
	assert.Equal(t, 1, got.BySource[0].Disabled)
	assert.Equal(t, "intake", got.BySource[0].Source.Name)
}

// Each field of a change is pinned on a change of each shape: refused, enabled by
// a person after its run, and one of a kind other than custom instrumentation,
// whose arguments come as JSON.
func TestInterrogationChangesToModel(t *testing.T) {
	var changes []InterrogationChange
	require.NoError(t, json.Unmarshal([]byte(`[
		{"rule_name": "refused-run1-2", "interrogation_id": "run-1", "kind": "payload_collection", "round": 2,
			"source": {"platform": "k8s", "k8s": {"namespace": "claims", "kind": "Deployment", "name": "intake"}},
			"state": "refused", "in_effect": false, "created_at": "2026-11-17T09:45:10Z", "args": null,
			"reason": "The request body shows which claims take the slow path.",
			"refused": "kind_not_allowed", "refused_detail": "the start request did not allow payload_collection"},
		{"rule_name": "interrogation-run1-a1", "interrogation_id": "run-1",
			"interrogation": {"id": "run-1", "display_id": "INT-RUN1", "title": "Why is it slow?", "status": "completed", "round": 3, "trigger": {"kind": "manual", "actor": "jane"}},
			"kind": "custom_instrumentation", "round": 1,
			"source": {"platform": "k8s", "k8s": {"namespace": "claims", "kind": "Deployment", "name": "intake"}},
			"state": "enabled_by_user", "in_effect": false, "created_at": "2026-11-17T09:41:02Z", "applied_at": "2026-11-17T09:41:07Z",
			"settled": "disable", "settled_at": "2026-11-17T09:52:40Z", "enabled_by": "dana", "enabled_at": "2026-11-17T10:05:00Z",
			"probe": {"language": "java", "target": "com.claims.Intake.submit"}, "reason": "submit sits before the fraud call."},
		{"rule_name": "interrogation-run1-b2", "interrogation_id": "run-1", "kind": "kernel_spans", "round": 2,
			"source": {"platform": "k8s", "k8s": {"namespace": "claims", "kind": "Deployment", "name": "intake"}},
			"state": "active", "in_effect": true, "created_at": "2026-11-17T09:47:30Z", "applied_at": "2026-11-17T09:47:36Z",
			"args": {"enabled":true}, "reason": "The time is outside the application's spans."}
	]`), &changes))

	source := &model.K8sWorkloadID{Namespace: "claims", Kind: model.K8sResourceKindDeployment, Name: "intake"}
	assert.Equal(t, []*model.InterrogationChange{
		{
			RuleName:        "refused-run1-2",
			InterrogationID: "run-1",
			Kind:            "payload_collection",
			Round:           2,
			Source:          source,
			State:           "refused",
			CreatedAt:       "2026-11-17T09:45:10Z",
			Reason:          "The request body shows which claims take the slow path.",
			Refused:         strPtr("kind_not_allowed"),
			RefusedDetail:   strPtr("the start request did not allow payload_collection"),
		},
		{
			RuleName:        "interrogation-run1-a1",
			InterrogationID: "run-1",
			Interrogation: &model.InterrogationChangeRef{
				ID: "run-1", DisplayID: "INT-RUN1", Title: "Why is it slow?", Status: "completed", Round: 3,
				Trigger: &model.InterrogationTrigger{Kind: "manual", Actor: strPtr("jane")},
			},
			Kind:      "custom_instrumentation",
			Round:     1,
			Source:    source,
			State:     "enabled_by_user",
			CreatedAt: "2026-11-17T09:41:02Z",
			AppliedAt: strPtr("2026-11-17T09:41:07Z"),
			Settled:   strPtr("disable"),
			SettledAt: strPtr("2026-11-17T09:52:40Z"),
			EnabledBy: strPtr("dana"),
			EnabledAt: strPtr("2026-11-17T10:05:00Z"),
			Probe:     &model.InterrogationProbe{Language: "java", Target: "com.claims.Intake.submit"},
			Reason:    "submit sits before the fraud call.",
		},
		{
			RuleName:        "interrogation-run1-b2",
			InterrogationID: "run-1",
			Kind:            "kernel_spans",
			Round:           2,
			Source:          source,
			State:           "active",
			InEffect:        true,
			CreatedAt:       "2026-11-17T09:47:30Z",
			AppliedAt:       strPtr("2026-11-17T09:47:36Z"),
			Args:            strPtr(`{"enabled":true}`),
			Reason:          "The time is outside the application's spans.",
		},
	}, InterrogationChangesToModel(changes), "args: null and absent args both map to no args")
}

// A kind the API adds later must not be turned on for every run the form starts.
func TestInterrogationOptionsPreselectOnlyTheDefaultKinds(t *testing.T) {
	got := InterrogationOptionsToModel(InterrogationOptions{Changes: InterrogationChangeOptions{
		Kinds: []string{"custom_instrumentation", "kernel_spans", "payload_collection", "headers_collection", "code_attributes", "trace_verbosity", "heap_dumps"},
	}})
	preselected := map[string]bool{}
	for _, kind := range got.ChangeKinds {
		assert.True(t, kind.Supported, kind.Value)
		preselected[kind.Value] = kind.Default
	}
	assert.Equal(t, map[string]bool{
		"custom_instrumentation": true, "kernel_spans": true, "code_attributes": true, "trace_verbosity": true,
		"payload_collection": false, "headers_collection": false, "heap_dumps": false,
	}, preselected)
}

func TestInterrogationStartRequestFromModel(t *testing.T) {
	question := "  Why is it slow?  "
	maxChanges := 10
	request, err := InterrogationStartRequestFromModel(model.StartInterrogationInput{
		Source:         &model.K8sWorkloadIDInput{Namespace: "claims", Kind: model.K8sResourceKindDeployment, Name: "intake"},
		Question:       &question,
		TransactionIds: []string{"9007199254740993"},
		AllowChanges:   []string{"custom_instrumentation", "kernel_spans"},
		Budget:         &model.InterrogationBudgetInput{MaxChanges: &maxChanges},
	}, "dana")
	require.NoError(t, err)
	assert.Equal(t, InterrogationStartRequest{
		Source:         InterrogationSource{Platform: "k8s", K8s: &InterrogationK8sSource{Namespace: "claims", Kind: "Deployment", Name: "intake"}},
		Question:       "Why is it slow?",
		TransactionIDs: []int64{9007199254740993},
		Changes:        InterrogationChanges{"custom_instrumentation": {}, "kernel_spans": {}},
		Budget:         &InterrogationBudget{MaxChanges: 10},
		Actor:          "dana",
	}, request)

	readOnly, err := InterrogationStartRequestFromModel(model.StartInterrogationInput{
		Source: &model.K8sWorkloadIDInput{Namespace: "claims", Kind: model.K8sResourceKindDeployment, Name: "intake"},
		Goal:   strPtr(""),
	}, "")
	require.NoError(t, err)
	assert.Nil(t, readOnly.Changes, "no kinds is a read-only run")

	for _, input := range []model.StartInterrogationInput{
		{Source: &model.K8sWorkloadIDInput{Namespace: "claims", Kind: model.K8sResourceKindDeployment, Name: "intake"}, Goal: strPtr("security")},
		{Source: &model.K8sWorkloadIDInput{Namespace: "claims", Kind: model.K8sResourceKindDeployment, Name: "intake"}, AllowChanges: []string{"custom_instrumentation", "kernel_span"}},
	} {
		_, err = InterrogationStartRequestFromModel(input, "")
		assert.ErrorIs(t, err, ErrBadRequest)
	}

	_, err = InterrogationStartRequestFromModel(model.StartInterrogationInput{
		Source:         &model.K8sWorkloadIDInput{Namespace: "claims", Kind: model.K8sResourceKindDeployment, Name: "intake"},
		TransactionIds: []string{"POST /claims"},
	}, "")
	assert.ErrorIs(t, err, ErrBadRequest)

	empty, err := InterrogationStartRequestFromModel(model.StartInterrogationInput{
		Source: &model.K8sWorkloadIDInput{Namespace: "claims", Kind: model.K8sResourceKindDeployment, Name: "intake"},
		Budget: &model.InterrogationBudgetInput{},
	}, "")
	require.NoError(t, err)
	assert.Nil(t, empty.Budget, "an empty budget keeps the API's defaults")
}
