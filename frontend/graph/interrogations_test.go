package graph

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/odigos-io/odigos/common/consts"
	"github.com/odigos-io/odigos/frontend/services"
	"github.com/odigos-io/odigos/frontend/services/insights"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// The examples of insights/api/openapi.yaml, as the interrogations API serves them.
const (
	interrogationExample  = `{"id":"0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21","display_id":"INT-0B6F6C1E","title":"Why is claim submission slow for some users?","source":{"platform":"k8s","k8s":{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake"}},"question":"Why is claim submission slow for some users?","transaction_ids":[],"allowed_changes":{"custom_instrumentation":{}},"budget":{"time_limit_seconds":3600,"max_changes":20,"max_rounds":5},"trigger":{"kind":"manual","actor":"jane.doe"},"status":"queued","end_reason":"","created_at":"2026-11-17T09:38:00Z","scope":[],"progress":{"round":0,"max_rounds":5},"change_counts":{"total":0,"active":0,"disabled":0,"enabled_by_user":0,"refused":0},"usage":{"rounds":0,"duration_seconds":0,"changes_used":0,"max_changes":20,"model_calls":0,"input_tokens":0,"output_tokens":0},"last_sequence":0}`
	changeExample         = `{"rule_name":"interrogation-0b6f6c1e-3f9a1c07b2d44e6a","interrogation_id":"0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21","kind":"custom_instrumentation","round":1,"source":{"platform":"k8s","k8s":{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake"}},"state":"disabled","in_effect":false,"created_at":"2026-11-17T09:41:02Z","applied_at":"2026-11-17T09:41:07Z","settled":"disable","settled_at":"2026-11-17T09:52:40Z","probe":{"language":"java","target":"com.claims.intake.ClaimValidator.validate"},"reason":"ClaimValidator.validate is called from ClaimController.submit and sits before FraudClient.score."}`
	changesSummaryExample = `{"total":3,"enabled":1,"disabled":2,"by_kind":{"custom_instrumentation":1},"by_source":[{"source":{"platform":"k8s","k8s":{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake"}},"total":3,"enabled":1,"disabled":2}]}`
	optionsExample        = `{"enabled":true,"model_configured":false,"cases":[{"id":"latency_breakdown","question":"Where does the slowest transaction spend its time?"}],"changes":{"kinds":["custom_instrumentation","kernel_spans","payload_collection","headers_collection","code_attributes","trace_verbosity"]},"scope_by":[{"value":"slowest","default_with_case":true,"default_with_question":false},{"value":"call_graph","default_with_case":false,"default_with_question":true}],"budget":{"time_limit_seconds":{"supported":true,"default":3600,"min":300,"max":14400,"choices":[900,3600,14400]},"max_changes":{"supported":true,"default":20,"min":1,"max":50,"choices":[]}},"max_rounds":5,"extend":{"default_seconds":1800,"max_total_seconds":28800},"max_transaction_ids":20}`
)

type interrogationsUpstreamCall struct {
	method string
	path   string
	body   string
}

func newInterrogationsGraphQLServer(t *testing.T, serve func(w http.ResponseWriter, r *http.Request)) (http.Handler, *[]interrogationsUpstreamCall) {
	t.Helper()
	calls := &[]interrogationsUpstreamCall{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*calls = append(*calls, interrogationsUpstreamCall{method: r.Method, path: r.URL.Path, body: string(body)})
		w.Header().Set("Content-Type", "application/json")
		serve(w, r)
	}))
	t.Cleanup(upstream.Close)

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	config := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: consts.OdigosEffectiveConfigName, Namespace: env.GetCurrentNamespace()}, Data: map[string]string{consts.OdigosConfigurationFileName: "insights:\n  enabled: true\n"}}
	client, err := insights.NewClient(upstream.URL)
	require.NoError(t, err)
	resolver := &Resolver{K8sCacheClient: fake.NewClientBuilder().WithScheme(scheme).WithObjects(config).Build(), InsightsClient: client}
	return handler.NewDefaultServer(NewExecutableSchema(Config{Resolvers: resolver})), calls
}

// postGraphQL sends one operation as the signed-in user "dana@example.com".
func postGraphQL(t *testing.T, server http.Handler, query string) map[string]json.RawMessage {
	t.Helper()
	body, err := json.Marshal(map[string]string{"query": query})
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	request = request.WithContext(services.WithActor(request.Context(), "dana@example.com"))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	var result map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	return result
}

const interrogationFields = `id displayId title source { namespace kind name } goal question transactionIds allowChanges
	budget { maxChanges timeLimitSeconds maxRounds } trigger { kind actor } status endReason error createdAt startedAt
	deadlineAt extendedSeconds endedAt stop { requestedAt changes actor }
	scope { transactionId operation kind selectedBy }
	progress { round maxRounds node wait { reason since deadlineAt } } certainty
	changeCounts { total active disabled enabledByUser refused }
	usage { rounds durationSeconds changesUsed maxChanges modelCalls inputTokens outputTokens model } lastSequence
	answer { text summary reasons { text basis changeIds transactionIds } certainty final round updatedAt }
	rounds { round state outcome final startedAt endedAt nodes { name state visits enteredAt leftAt }
		observed { transactions functions edges newEdges } reply { text summary reasons { text basis changeIds transactionIds } certainty done } proposed applied
		observedAfter { transactions functions edges newEdges }
		timings { transactionId windowSeconds requests errors avgMs p95Ms maxMs avgSpans uncoveredAvgMs } }
	changes { ruleName measured { windowSeconds measuredAt spans errors avgMs p95Ms maxMs selfAvgMs topErrors { message count } } }`

const changeFields = `ruleName interrogationId interrogation { id displayId title status round trigger { kind actor } }
	kind round source { namespace kind name } state inEffect createdAt appliedAt settled settledAt endedAt endReason
	enabledBy enabledAt probe { language target } args reason refused refusedDetail
	measured { windowSeconds measuredAt spans errors avgMs p95Ms maxMs selfAvgMs topErrors { message count } }`

// TestInterrogationsGraphQLReads runs every read through the real executor on the
// API's own examples, so a non-null field the API can leave out, or a kind the
// K8sResourceKind enum rejects, fails here and not on the page.
func TestInterrogationsGraphQLReads(t *testing.T) {
	server, _ := newInterrogationsGraphQLServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/interrogations":
			_, _ = w.Write([]byte(`{"count":1,"items":[` + interrogationExample + `]}`))
		case "/api/v1/interrogations/0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21":
			// The detail also carries the run's changes, a list (the counts are in change_counts).
			_, _ = w.Write([]byte(interrogationExample[:len(interrogationExample)-1] + `,"changes":[` + changeExample[:len(changeExample)-1] + `,"measured":{"window_seconds":168,"measured_at":"2026-11-17T09:44:00Z","spans":24,"errors":2,"avg_ms":1005.39,"p95_ms":2048,"max_ms":1006.34,"self_avg_ms":0.73,"top_errors":[{"message":"fraud service timeout","count":2}]}}],"answer":{"text":"","summary":"ClaimValidator.validate takes the request's second.","reasons":[{"text":"validate 1,005 of 1,060 ms","basis":"measured","change_ids":["interrogation-0b6f6c1e-3f9a1c07b2d44e6a"],"transaction_ids":[]}],"certainty":82,"final":false,"round":1,"updated_at":"2026-11-17T09:44:00Z"}}`))
		case "/api/v1/interrogations/0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21/changes", "/api/v1/interrogation-changes":
			_, _ = w.Write([]byte(`{"count":1,"items":[` + changeExample + `]}`))
		case "/api/v1/interrogations/summary":
			_, _ = w.Write([]byte(`{"queued":1,"running":0,"running_sources":[],"total":1,"concluded":0,"changes":` + changesSummaryExample + `,"model_usage":{"calls":0,"input_tokens":0,"output_tokens":0,"model":""}}`))
		case "/api/v1/interrogations/options":
			_, _ = w.Write([]byte(optionsExample))
		case "/api/v1/interrogation-changes/summary":
			_, _ = w.Write([]byte(changesSummaryExample))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	result := postGraphQL(t, server, `{ insights {
		interrogations(limit: 50) { `+interrogationFields+` }
		interrogation(id: "0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21") { `+interrogationFields+` }
		interrogationRunChanges(id: "0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21") { `+changeFields+` }
		interrogationChanges { `+changeFields+` }
		interrogationSummary { queued running runningSources { name } total concluded avgRounds avgDurationSeconds
			changes { total enabled disabled byKind { kind enabled } bySource { source { name } total enabled disabled } }
			modelUsage { calls inputTokens outputTokens model gateway } }
		interrogationOptions { enabled modelConfigured goals { value supported default } cases { id goal question } changeKinds { value supported default }
			scopeBy { value defaultWithCase defaultWithQuestion }
			budget { maxChanges { supported default min max choices } maxAddedSpansPerMin { supported default min max choices }
				timeLimitSeconds { supported default min max choices } }
			maxRounds extend { defaultSeconds maxTotalSeconds } maxTransactionIds }
		interrogationChangesSummary { total enabled disabled byKind { kind enabled }
			bySource { source { namespace kind name } total enabled disabled } }
	} }`)
	require.NotContains(t, result, "errors", string(result["errors"]))

	var data struct {
		Insights struct {
			Interrogations []struct {
				Source       struct{ Namespace, Kind, Name string }
				Goal         string
				AllowChanges []string
				Budget       struct{ MaxChanges, TimeLimitSeconds int }
				Trigger      struct{ Actor *string }
				Rounds       []any
				Changes      []any
			}
			Interrogation struct {
				Progress struct{ Node *string }
				Answer   struct {
					Summary *string
					Reasons []struct {
						Basis          string
						ChangeIds      []string
						TransactionIds []string
					}
				}
				ChangeCounts struct{ Total int }
				Changes      []struct {
					RuleName string
					Measured struct {
						AvgMs     float64
						P95Ms     *float64
						TopErrors []struct{ Message string }
					}
				}
			}
			InterrogationChanges []struct {
				RuleName string
				State    string
				Settled  *string
				Probe    struct{ Target string }
				Args     *string
				Reason   string
			}
			InterrogationChangesSummary struct {
				ByKind   []struct{ Kind string }
				BySource []struct{ Enabled, Disabled int }
			}
			InterrogationOptions struct {
				ModelConfigured bool
				Goals           []any
				Cases           []struct{ ID, Goal, Question string }
				ChangeKinds     []struct {
					Value              string
					Supported, Default bool
				}
				Budget struct {
					MaxChanges struct {
						Supported    bool
						Default, Max int
					}
					MaxAddedSpansPerMin struct{ Supported bool }
				}
				ScopeBy []struct {
					Value                                string
					DefaultWithCase, DefaultWithQuestion bool
				}
				Extend struct{ MaxTotalSeconds int }
			}
		}
	}
	require.NoError(t, json.Unmarshal(result["data"], &data))
	require.Len(t, data.Insights.Interrogations, 1)
	assert.Equal(t, "Deployment", data.Insights.Interrogations[0].Source.Kind)
	assert.Equal(t, "claims-demo", data.Insights.Interrogations[0].Source.Namespace)
	assert.Equal(t, "claims-intake", data.Insights.Interrogations[0].Source.Name)
	assert.Empty(t, data.Insights.Interrogations[0].Goal, "the API has no goals")
	assert.Equal(t, []string{"custom_instrumentation"}, data.Insights.Interrogations[0].AllowChanges)
	assert.Equal(t, 20, data.Insights.Interrogations[0].Budget.MaxChanges)
	assert.Equal(t, 3600, data.Insights.Interrogations[0].Budget.TimeLimitSeconds)
	assert.Equal(t, "jane.doe", *data.Insights.Interrogations[0].Trigger.Actor)
	assert.Nil(t, data.Insights.Interrogations[0].Rounds, "the list has no rounds")
	assert.Nil(t, data.Insights.Interrogation.Progress.Node, "a queued run is in no node")
	assert.Nil(t, data.Insights.Interrogations[0].Changes, "the list has no changes")
	assert.Equal(t, "ClaimValidator.validate takes the request's second.", *data.Insights.Interrogation.Answer.Summary)
	require.Len(t, data.Insights.Interrogation.Answer.Reasons, 1)
	assert.Equal(t, []string{"interrogation-0b6f6c1e-3f9a1c07b2d44e6a"}, data.Insights.Interrogation.Answer.Reasons[0].ChangeIds)
	assert.Equal(t, []string{}, data.Insights.Interrogation.Answer.Reasons[0].TransactionIds)
	require.Len(t, data.Insights.Interrogation.Changes, 1)
	assert.Equal(t, "interrogation-0b6f6c1e-3f9a1c07b2d44e6a", data.Insights.Interrogation.Changes[0].RuleName)
	assert.Equal(t, 1005.39, data.Insights.Interrogation.Changes[0].Measured.AvgMs)
	assert.Equal(t, 2048.0, *data.Insights.Interrogation.Changes[0].Measured.P95Ms)
	assert.Equal(t, "fraud service timeout", data.Insights.Interrogation.Changes[0].Measured.TopErrors[0].Message)
	require.Len(t, data.Insights.InterrogationChanges, 1)
	assert.Equal(t, "interrogation-0b6f6c1e-3f9a1c07b2d44e6a", data.Insights.InterrogationChanges[0].RuleName)
	assert.Equal(t, "disabled", data.Insights.InterrogationChanges[0].State)
	assert.Equal(t, "disable", *data.Insights.InterrogationChanges[0].Settled)
	assert.Equal(t, "com.claims.intake.ClaimValidator.validate", data.Insights.InterrogationChanges[0].Probe.Target)
	assert.Nil(t, data.Insights.InterrogationChanges[0].Args, "a probe has no args")
	assert.NotEmpty(t, data.Insights.InterrogationChanges[0].Reason)
	assert.Equal(t, "custom_instrumentation", data.Insights.InterrogationChangesSummary.ByKind[0].Kind)
	assert.Equal(t, 2, data.Insights.InterrogationChangesSummary.BySource[0].Disabled)
	assert.Equal(t, 28800, data.Insights.InterrogationOptions.Extend.MaxTotalSeconds)
	assert.False(t, data.Insights.InterrogationOptions.ModelConfigured)
	require.Len(t, data.Insights.InterrogationOptions.Cases, 1)
	assert.Equal(t, "latency_breakdown", data.Insights.InterrogationOptions.Cases[0].ID)
	assert.Empty(t, data.Insights.InterrogationOptions.Cases[0].Goal)
	assert.Empty(t, data.Insights.InterrogationOptions.Goals)
	preselected := map[string]bool{}
	for _, kind := range data.Insights.InterrogationOptions.ChangeKinds {
		assert.True(t, kind.Supported, kind.Value)
		preselected[kind.Value] = kind.Default
	}
	assert.Equal(t, map[string]bool{
		"custom_instrumentation": true, "kernel_spans": true, "code_attributes": true, "trace_verbosity": true,
		"payload_collection": false, "headers_collection": false,
	}, preselected, "the form preselects every kind but those that collect values")
	assert.True(t, data.Insights.InterrogationOptions.Budget.MaxChanges.Supported)
	assert.Equal(t, 20, data.Insights.InterrogationOptions.Budget.MaxChanges.Default)
	assert.Equal(t, 50, data.Insights.InterrogationOptions.Budget.MaxChanges.Max)
	assert.False(t, data.Insights.InterrogationOptions.Budget.MaxAddedSpansPerMin.Supported)
	require.Len(t, data.Insights.InterrogationOptions.ScopeBy, 2)
	assert.Equal(t, "slowest", data.Insights.InterrogationOptions.ScopeBy[0].Value)
	assert.True(t, data.Insights.InterrogationOptions.ScopeBy[0].DefaultWithCase)
	assert.True(t, data.Insights.InterrogationOptions.ScopeBy[1].DefaultWithQuestion)
}

// TestInterrogationChangesGraphQL pins every field of a change through the
// executor, on a change of each shape: refused, enabled by a person after its
// run, and one of a kind other than custom instrumentation, with arguments.
func TestInterrogationChangesGraphQL(t *testing.T) {
	const (
		source        = `"source":{"platform":"k8s","k8s":{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake"}}`
		refused       = `{"rule_name":"refused-0b6f6c1e-2","interrogation_id":"0b6f6c1e","kind":"payload_collection","round":2,` + source + `,"state":"refused","in_effect":false,"created_at":"2026-11-17T09:45:10Z","args":null,"reason":"The request body shows which claims take the slow path.","refused":"kind_not_allowed","refused_detail":"the start request did not allow payload_collection"}`
		enabledByUser = `{"rule_name":"interrogation-0b6f6c1e-3f9a1c07b2d44e6a","interrogation_id":"0b6f6c1e","kind":"custom_instrumentation","round":1,` + source + `,"state":"enabled_by_user","in_effect":false,"created_at":"2026-11-17T09:41:02Z","applied_at":"2026-11-17T09:41:07Z","settled":"disable","settled_at":"2026-11-17T09:52:40Z","enabled_by":"dana@example.com","enabled_at":"2026-11-17T10:05:00Z","probe":{"language":"java","target":"com.claims.intake.ClaimValidator.validate"},"reason":"ClaimValidator.validate sits before FraudClient.score."}`
		withArgs      = `{"rule_name":"interrogation-0b6f6c1e-9c4d2e18a7b3f650","interrogation_id":"0b6f6c1e","kind":"kernel_spans","round":2,` + source + `,"state":"active","in_effect":true,"created_at":"2026-11-17T09:47:30Z","applied_at":"2026-11-17T09:47:36Z","args":{"enabled":true},"reason":"The time is outside the application's spans."}`
	)
	server, _ := newInterrogationsGraphQLServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"count":3,"items":[` + refused + `,` + enabledByUser + `,` + withArgs + `]}`))
	})

	result := postGraphQL(t, server, `{ insights { interrogationRunChanges(id: "0b6f6c1e") { `+changeFields+` } } }`)
	require.NotContains(t, result, "errors", string(result["errors"]))
	const (
		wantSource = `"source":{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake"}`
		unset      = `"interrogation":null,"measured":null`
	)
	assert.JSONEq(t, `{"insights":{"interrogationRunChanges":[
		{"ruleName":"refused-0b6f6c1e-2","interrogationId":"0b6f6c1e",`+unset+`,"kind":"payload_collection","round":2,`+wantSource+`,
			"state":"refused","inEffect":false,"createdAt":"2026-11-17T09:45:10Z","appliedAt":null,"settled":null,"settledAt":null,
			"endedAt":null,"endReason":null,"enabledBy":null,"enabledAt":null,"probe":null,"args":null,
			"reason":"The request body shows which claims take the slow path.",
			"refused":"kind_not_allowed","refusedDetail":"the start request did not allow payload_collection"},
		{"ruleName":"interrogation-0b6f6c1e-3f9a1c07b2d44e6a","interrogationId":"0b6f6c1e",`+unset+`,"kind":"custom_instrumentation","round":1,`+wantSource+`,
			"state":"enabled_by_user","inEffect":false,"createdAt":"2026-11-17T09:41:02Z","appliedAt":"2026-11-17T09:41:07Z",
			"settled":"disable","settledAt":"2026-11-17T09:52:40Z","endedAt":null,"endReason":null,
			"enabledBy":"dana@example.com","enabledAt":"2026-11-17T10:05:00Z",
			"probe":{"language":"java","target":"com.claims.intake.ClaimValidator.validate"},"args":null,
			"reason":"ClaimValidator.validate sits before FraudClient.score.","refused":null,"refusedDetail":null},
		{"ruleName":"interrogation-0b6f6c1e-9c4d2e18a7b3f650","interrogationId":"0b6f6c1e",`+unset+`,"kind":"kernel_spans","round":2,`+wantSource+`,
			"state":"active","inEffect":true,"createdAt":"2026-11-17T09:47:30Z","appliedAt":"2026-11-17T09:47:36Z",
			"settled":null,"settledAt":null,"endedAt":null,"endReason":null,"enabledBy":null,"enabledAt":null,
			"probe":null,"args":"{\"enabled\":true}",
			"reason":"The time is outside the application's spans.","refused":null,"refusedDetail":null}
	]}}`, string(result["data"]))
}

// TestInterrogationsGraphQLMutations pins what each mutation sends: the right
// endpoint, and the signed-in user as `actor` (never a value from the browser).
func TestInterrogationsGraphQLMutations(t *testing.T) {
	server, calls := newInterrogationsGraphQLServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/interrogations/0b6f6c1e/changes/interrogation-0b6f6c1e-3f9a1c07b2d44e6a/enable",
			"/api/v1/interrogations/0b6f6c1e/changes/interrogation-0b6f6c1e-3f9a1c07b2d44e6a/disable":
			_, _ = w.Write([]byte(changeExample))
		case "/api/v1/interrogation-changes/disable-all":
			_, _ = w.Write([]byte(`{"count":2}`))
		default:
			_, _ = w.Write([]byte(interrogationExample))
		}
	})

	tests := []struct {
		name     string
		query    string
		wantPath string
		wantBody string
	}{
		{
			name:     "start",
			query:    `mutation { startInterrogation(input: {source: {namespace: "claims-demo", kind: Deployment, name: "claims-intake"}, question: "Why is claim submission slow?", transactionIds: ["4211", "9007199254740993"], allowChanges: ["custom_instrumentation", "kernel_spans"], budget: {maxChanges: 10}}) { id status } }`,
			wantPath: "/api/v1/interrogations",
			wantBody: `{"source":{"platform":"k8s","k8s":{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake"}},"question":"Why is claim submission slow?","transaction_ids":[4211,9007199254740993],"changes":{"custom_instrumentation":{},"kernel_spans":{}},"budget":{"max_changes":10},"actor":"dana@example.com"}`,
		},
		{
			name:     "start with a case",
			query:    `mutation { startInterrogation(input: {source: {namespace: "claims-demo", kind: Deployment, name: "claims-intake"}, case: "latency_breakdown", scopeBy: "call_graph"}) { id status } }`,
			wantPath: "/api/v1/interrogations",
			wantBody: `{"source":{"platform":"k8s","k8s":{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake"}},"case":"latency_breakdown","scope_by":"call_graph","actor":"dana@example.com"}`,
		},
		{
			name:     "stop, with the API's default for the changes",
			query:    `mutation { stopInterrogation(id: "0b6f6c1e") { id } }`,
			wantPath: "/api/v1/interrogations/0b6f6c1e/stop",
			wantBody: `{"actor":"dana@example.com"}`,
		},
		{
			name:     "stop, keeping the changes",
			query:    `mutation { stopInterrogation(id: "0b6f6c1e", changes: "keep") { id } }`,
			wantPath: "/api/v1/interrogations/0b6f6c1e/stop",
			wantBody: `{"changes":"keep","actor":"dana@example.com"}`,
		},
		{
			name:     "extend",
			query:    `mutation { extendInterrogation(id: "0b6f6c1e", seconds: 1800) { id } }`,
			wantPath: "/api/v1/interrogations/0b6f6c1e/extend",
			wantBody: `{"seconds":1800,"actor":"dana@example.com"}`,
		},
		{
			name:     "enable a rule",
			query:    `mutation { setInterrogationChangeEnabled(interrogationId: "0b6f6c1e", ruleName: "interrogation-0b6f6c1e-3f9a1c07b2d44e6a", enabled: true) { ruleName state } }`,
			wantPath: "/api/v1/interrogations/0b6f6c1e/changes/interrogation-0b6f6c1e-3f9a1c07b2d44e6a/enable",
			wantBody: `{"actor":"dana@example.com"}`,
		},
		{
			name:     "disable a rule",
			query:    `mutation { setInterrogationChangeEnabled(interrogationId: "0b6f6c1e", ruleName: "interrogation-0b6f6c1e-3f9a1c07b2d44e6a", enabled: false) { ruleName state } }`,
			wantPath: "/api/v1/interrogations/0b6f6c1e/changes/interrogation-0b6f6c1e-3f9a1c07b2d44e6a/disable",
			wantBody: `{"actor":"dana@example.com"}`,
		},
		{
			name:     "disable all on a source",
			query:    `mutation { disableAllInterrogationChanges(source: {namespace: "claims-demo", kind: Deployment, name: "claims-intake"}) }`,
			wantPath: "/api/v1/interrogation-changes/disable-all",
			wantBody: `{"source":{"platform":"k8s","k8s":{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake"}},"actor":"dana@example.com"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			*calls = nil
			result := postGraphQL(t, server, tt.query)
			require.NotContains(t, result, "errors", string(result["errors"]))
			require.Len(t, *calls, 1)
			assert.Equal(t, http.MethodPost, (*calls)[0].method)
			assert.Equal(t, tt.wantPath, (*calls)[0].path)
			assert.JSONEq(t, tt.wantBody, (*calls)[0].body)
		})
	}
}

// The API ignores a change kind it doesn't know, so a typo would start a
// read-only run; it has to fail before reaching the API.
func TestStartInterrogationRefusesAnUnknownChangeKind(t *testing.T) {
	server, calls := newInterrogationsGraphQLServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(interrogationExample))
	})

	result := postGraphQL(t, server, `mutation { startInterrogation(input: {source: {namespace: "claims-demo", kind: Deployment, name: "claims-intake"}, allowChanges: ["custom_instrumentation", "kernel_span"]}) { id } }`)
	var errs []struct {
		Message    string
		Extensions map[string]any
	}
	require.NoError(t, json.Unmarshal(result["errors"], &errs))
	require.Len(t, errs, 1)
	assert.Equal(t, `insights request is invalid: unknown change kind "kernel_span"`, errs[0].Message)
	assert.Equal(t, insights.CodeBadRequest, errs[0].Extensions["code"])
	assert.Empty(t, *calls)
}

// A busy source comes back with the API's message and the run that holds it, so
// the dialog can link to that run.
func TestStartInterrogationErrorCarriesTheReason(t *testing.T) {
	server, _ := newInterrogationsGraphQLServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"conflict","message":"claims-demo/Deployment/claims-intake already has an open interrogation (INT-0B6F6C1E)","details":{"reason":"source_busy","interrogation_id":"0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21","display_id":"INT-0B6F6C1E"}}}`))
	})

	result := postGraphQL(t, server, `mutation { startInterrogation(input: {source: {namespace: "claims-demo", kind: Deployment, name: "claims-intake"}}) { id } }`)
	var errs []struct {
		Message    string
		Extensions map[string]any
	}
	require.NoError(t, json.Unmarshal(result["errors"], &errs))
	require.Len(t, errs, 1)
	assert.Equal(t, "claims-demo/Deployment/claims-intake already has an open interrogation (INT-0B6F6C1E)", errs[0].Message)
	assert.Equal(t, insights.CodeConflict, errs[0].Extensions["code"])
	assert.Equal(t, "source_busy", errs[0].Extensions["reason"])
	assert.Equal(t, "0b6f6c1e-5d0a-4b53-9f3e-0c1d7a9e4f21", errs[0].Extensions["details"].(map[string]any)["interrogation_id"])
}

// The kit tells an open run (run_open) from a rule that is gone by the error's
// code and reason.
func TestSetInterrogationChangeEnabledErrors(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		response    string
		wantMessage string
		wantCode    string
		wantReason  any
	}{
		{
			name:        "the run is open",
			status:      http.StatusConflict,
			response:    `{"error":{"code":"conflict","message":"interrogation 0b6f6c1e is still open; its rules can be enabled or disabled once it ends","details":{"reason":"run_open"}}}`,
			wantMessage: "interrogation 0b6f6c1e is still open; its rules can be enabled or disabled once it ends",
			wantCode:    insights.CodeConflict,
			wantReason:  "run_open",
		},
		{
			name:        "no such rule",
			status:      http.StatusNotFound,
			response:    `{"error":{"code":"not_found","message":"interrogation change not found"}}`,
			wantMessage: "interrogation change not found",
			wantCode:    insights.CodeNotFound,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, _ := newInterrogationsGraphQLServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.response))
			})

			result := postGraphQL(t, server, `mutation { setInterrogationChangeEnabled(interrogationId: "0b6f6c1e", ruleName: "interrogation-0b6f6c1e-3f9a1c07b2d44e6a", enabled: true) { ruleName } }`)
			var errs []struct {
				Message    string
				Extensions map[string]any
			}
			require.NoError(t, json.Unmarshal(result["errors"], &errs))
			require.Len(t, errs, 1)
			assert.Equal(t, tt.wantMessage, errs[0].Message)
			assert.Equal(t, tt.wantCode, errs[0].Extensions["code"])
			assert.Equal(t, tt.wantReason, errs[0].Extensions["reason"])
		})
	}
}
