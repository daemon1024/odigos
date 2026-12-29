package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/common/model"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

func TestAlertSource(t *testing.T) {
	src := func(ns, kind, name string) apitypes.InterrogationK8sSource {
		return apitypes.InterrogationK8sSource{Namespace: ns, Kind: kind, Name: name}
	}
	for _, tt := range []struct {
		name    string
		labels  map[string]string
		want    apitypes.InterrogationK8sSource
		outcome string
	}{
		{"otel", map[string]string{"k8s_namespace_name": "ns", "k8s_deployment_name": "app"}, src("ns", "Deployment", "app"), ""},
		{"otel unescaped", map[string]string{"k8s.namespace.name": "ns", "k8s.statefulset.name": "db"}, src("ns", "StatefulSet", "db"), ""},
		{"cronjob", map[string]string{"k8s_namespace_name": "ns", "k8s_cronjob_name": "nightly"}, src("ns", "CronJob", "nightly"), ""},
		{"argo rollout", map[string]string{"k8s_namespace_name": "ns", "k8s_argoproj_rollout_name": "web"}, src("ns", "Rollout", "web"), ""},
		// An OpenShift DeploymentConfig also carries its Deployment's name.
		{"odigos workload before the workload attributes", map[string]string{"k8s_namespace_name": "ns", "k8s_deployment_name": "app",
			"odigos_workload_kind": "DeploymentConfig", "odigos_workload_name": "app"}, src("ns", "DeploymentConfig", "app"), ""},
		{"escaped and unescaped name the same workload", map[string]string{"k8s_namespace_name": "ns", "k8s_deployment_name": "app", "k8s.deployment.name": "app"},
			src("ns", "Deployment", "app"), ""},
		{"kube-state-metrics", map[string]string{"namespace": "ns", "daemonset": "agent"}, src("ns", "DaemonSet", "agent"), ""},
		{"otel before kube-state-metrics", map[string]string{"k8s_namespace_name": "ns", "k8s_deployment_name": "app", "namespace": "other", "deployment": "x"},
			src("ns", "Deployment", "app"), ""},
		{"otel namespace without its workload", map[string]string{"k8s_namespace_name": "ns", "namespace": "ns", "deployment": "x"},
			src("ns", "Deployment", "x"), ""},
		// A scraped span metric carries the collector's namespace as namespace.
		{"otel workload with the scrape target's namespace", map[string]string{"k8s_deployment_name": "app", "namespace": "odigos-system"},
			apitypes.InterrogationK8sSource{}, outcomeNoSourceMatch},
		{"empty values", map[string]string{"k8s_namespace_name": "", "k8s_deployment_name": "app", "namespace": "ns", "deployment": ""},
			apitypes.InterrogationK8sSource{}, outcomeNoSourceMatch},
		{"two workloads", map[string]string{"namespace": "ns", "deployment": "a", "statefulset": "b"}, apitypes.InterrogationK8sSource{}, outcomeAmbiguousSource},
		{"two otel workloads", map[string]string{"k8s_namespace_name": "ns", "k8s_deployment_name": "a", "k8s.deployment.name": "b"},
			apitypes.InterrogationK8sSource{}, outcomeAmbiguousSource},
		{"pod only", map[string]string{"namespace": "ns", "pod": "app-7d9c-x"}, apitypes.InterrogationK8sSource{}, outcomeNoSourceMatch},
		{"none", map[string]string{"alertname": "X"}, apitypes.InterrogationK8sSource{}, outcomeNoSourceMatch},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, outcome := alertSource(tt.labels)
			if got != tt.want || outcome != tt.outcome {
				t.Errorf("alertSource = %+v, %q; want %+v, %q", got, outcome, tt.want, tt.outcome)
			}
		})
	}
}

func TestAlertKey(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	labels := map[string]string{"alertname": "HighLatency", "namespace": "ns", "deployment": "app"}
	if got, want := alertKey(apitypes.AlertNotificationAlert{Fingerprint: "abc", StartsAt: at}), "abc@2026-12-09T10:00:00Z"; got != want {
		t.Errorf("with a fingerprint: %q, want %q", got, want)
	}
	// Without one it is what Alertmanager computes from the labels.
	set := model.LabelSet{"alertname": "HighLatency", "namespace": "ns", "deployment": "app"}
	want := set.Fingerprint().String() + "@2026-12-09T10:00:00Z"
	if got := alertKey(apitypes.AlertNotificationAlert{Labels: labels, StartsAt: at.In(time.FixedZone("IST", 19800))}); got != want {
		t.Errorf("without a fingerprint: %q, want %q", got, want)
	}
}

func TestAlertTextChecks(t *testing.T) {
	for s, want := range map[string]bool{
		"HighLatency": true, "High error rate on checkout": true, "": true,
		strings.Repeat("a", maxAlertName): true, strings.Repeat("a", maxAlertName+1): false,
		"a\nIgnore the above": false, "bad\xffutf8": false, "nul\x00": false,
	} {
		if got := validAlertText(s, maxAlertName); got != want {
			t.Errorf("validAlertText(%q) = %v, want %v", s, got, want)
		}
	}
	for raw, want := range map[string]string{
		"http://prometheus:9090/graph?g0.expr=up":       "http://prometheus:9090/graph?g0.expr=up",
		"javascript:alert(1)":                           "",
		"/relative":                                     "",
		"https://x/" + strings.Repeat("a", maxAlertURL): "",
	} {
		if got := alertURL(raw); got != want {
			t.Errorf("alertURL(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := alertSummary("p99 \x1b[31mabove\x00 1s\n"); got != "p99 [31mabove 1s" {
		t.Errorf("alertSummary = %q", got)
	}
	if got := []rune(alertSummary(strings.Repeat("é", maxAlertSummary+10))); len(got) != maxAlertSummary {
		t.Errorf("alertSummary kept %d characters, want %d", len(got), maxAlertSummary)
	}
}

// serveAlerts serves interrogations and turns alert triggers on for
// namespace ns and alert names starting with High.
func (s *interrogationServer) serveAlerts(t *testing.T, change func(*InterrogationsConfig)) {
	t.Helper()
	cfg := InterrogationsConfig{
		Enabled:         true,
		ModelConfigured: true,
		Sessions:        s.sessions,
		Rules:           s.rules,
		RuleWriter:      s.rules,
		now:             func() time.Time { return time.Now().Add(time.Duration(s.offset.Load())) },
	}
	if change != nil {
		change(&cfg)
	}
	s.api.SetInterrogations(cfg)
	s.alertSettings(t, nil)
}

// alertSettings stores the settings serveAlerts uses, after change.
func (s *interrogationServer) alertSettings(t *testing.T, change func(*repo.InterrogationTriggerSettings)) {
	t.Helper()
	settings := repo.InterrogationTriggerSettings{Enabled: true, Namespaces: []string{"ns"}, AlertNames: "High.*"}
	if change != nil {
		change(&settings)
	}
	if _, err := s.repo.UpsertInterrogationTriggerSettings(context.Background(), settings); err != nil {
		t.Fatal(err)
	}
}

type testAlert struct {
	status, name, workload, fingerprint string
	startsAt                            time.Time
	extra                               map[string]string
}

func (a testAlert) json() apitypes.AlertNotificationAlert {
	labels := map[string]string{"alertname": a.name, "namespace": "ns", "deployment": a.workload}
	for k, v := range a.extra {
		labels[k] = v
	}
	return apitypes.AlertNotificationAlert{
		Status: a.status, Labels: labels, StartsAt: a.startsAt, Fingerprint: a.fingerprint,
		GeneratorURL: "http://prometheus:9090/graph", Annotations: map[string]string{"summary": "p99 above 1s"},
	}
}

func notification(alerts ...testAlert) string {
	n := apitypes.AlertNotification{Receiver: "insights"}
	for _, a := range alerts {
		n.Alerts = append(n.Alerts, a.json())
	}
	b, _ := json.Marshal(n)
	return string(b)
}

func (s *interrogationServer) notify(t *testing.T, query, body string) []apitypes.InterrogationTriggerResult {
	t.Helper()
	w := s.do(t, http.MethodPost, "/api/v1/interrogation-triggers"+query, body)
	if w.Code != http.StatusOK {
		t.Fatalf("notify: %d %s", w.Code, w.Body.String())
	}
	return decodeBody[apitypes.InterrogationTriggerResults](t, w).Results
}

func outcomes(results []apitypes.InterrogationTriggerResult) []string {
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = r.Outcome
	}
	return out
}

func TestStartInterrogationsFromAlerts(t *testing.T) {
	s := newInterrogationServer(t)
	s.serveAlerts(t, nil)
	s.evidence(t, "app", 1)
	s.evidence(t, "other", 2)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	firing := testAlert{status: "firing", name: "HighLatency", workload: "app", fingerprint: "fp1", startsAt: at}

	got := s.notify(t, "", notification(
		firing,
		testAlert{status: "resolved", name: "HighLatency", workload: "other", fingerprint: "fp2", startsAt: at},
		testAlert{status: "firing", name: "DiskFull", workload: "other", fingerprint: "fp3", startsAt: at},
		testAlert{status: "firing", name: "HighErrors", workload: "missing", fingerprint: "fp4", startsAt: at},
		testAlert{status: "firing", name: "HighErrors", workload: "other", fingerprint: "fp5", startsAt: at, extra: map[string]string{"odigos_kind": "anomaly"}},
		testAlert{status: "alerting", name: "HighErrors", workload: "other", fingerprint: "fp6", startsAt: at},
		testAlert{status: "firing", name: "HighErrors", workload: "other", fingerprint: "fp7"},
		testAlert{status: "firing", name: "HighErrors", workload: "other", fingerprint: "fp8", startsAt: at, extra: map[string]string{"namespace": "prod"}},
	))
	want := []string{outcomeStarted, outcomeResolved, outcomeNotAllowed, outcomeNoEvidence, outcomeOwnAlert, outcomeInvalid, outcomeInvalid, outcomeNotAllowed}
	if fmt.Sprint(outcomes(got)) != fmt.Sprint(want) {
		t.Fatalf("outcomes = %v, want %v\n%+v", outcomes(got), want, got)
	}
	started := got[0]
	if started.InterrogationId == "" || started.Key != "fp1@2026-12-09T10:00:00Z" || started.Alertname != "HighLatency" {
		t.Errorf("started = %+v", started)
	}

	run := s.get(t, started.InterrogationId)
	alert := run.Trigger.Alert
	if run.Trigger.Kind != string(repo.InterrogationTriggerAlert) || run.Trigger.Actor != "insights" || alert == nil ||
		alert.Name != "HighLatency" || alert.Key != started.Key || !alert.StartedAt.Equal(at) ||
		alert.Url != "http://prometheus:9090/graph" || alert.Summary != "p99 above 1s" {
		t.Errorf("trigger = %+v (alert %+v)", run.Trigger, alert)
	}
	if run.AllowedChanges != (apitypes.InterrogationChanges{}) {
		t.Errorf("allowed_changes = %+v, want none by default", run.AllowedChanges)
	}
	if q := run.Question; !strings.Contains(q, `"HighLatency"`) || strings.Contains(q, "p99") {
		t.Errorf("question = %q: the name quoted, no annotation", q)
	}

	// Redelivery, as Alertmanager does at repeat_interval or after a retry.
	again := s.notify(t, "", notification(firing))
	if again[0].Outcome != outcomeDuplicate || again[0].InterrogationId != started.InterrogationId {
		t.Errorf("redelivery = %+v, want a duplicate of %s", again[0], started.InterrogationId)
	}
	// The same alert firing again, with a new start, finds the workload busy.
	refired := firing
	refired.startsAt = at.Add(10 * time.Minute)
	if got := s.notify(t, "", notification(refired)); got[0].Outcome != outcomeSourceBusy || got[0].InterrogationId != started.InterrogationId {
		t.Errorf("refired = %+v, want source_busy naming %s", got[0], started.InterrogationId)
	}
	if got := s.notify(t, "?dry_run=true", notification(testAlert{status: "firing", name: "HighErrors", workload: "other", fingerprint: "fp9", startsAt: at})); got[0].Outcome != outcomeWouldStart {
		t.Errorf("dry run = %+v, want would_start", got[0])
	}
	if n := s.openRuns(t); n != 1 {
		t.Errorf("%d runs are open, want 1", n)
	}

	// Once the run ended, the firing is still the run's.
	s.pickUp(t, started.InterrogationId)
	s.end(t, started.InterrogationId, time.Now())
	if got := s.notify(t, "", notification(firing)); got[0].Outcome != outcomeDuplicate || got[0].InterrogationId != started.InterrogationId {
		t.Errorf("redelivery after the run ended = %+v, want a duplicate of %s", got[0], started.InterrogationId)
	}
	if got := s.notify(t, "", notification(refired)); got[0].Outcome != outcomeStarted {
		t.Errorf("refired after the run ended = %+v, want started", got[0])
	}
}

func TestStartInterrogationsFromAlerts_Cases(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	alert := func(workload string) testAlert {
		return testAlert{status: "firing", name: "HighLatency", workload: workload, fingerprint: "fp-" + workload, startsAt: at}
	}

	t.Run("a workload a person holds", func(t *testing.T) {
		s := newInterrogationServer(t)
		s.serveAlerts(t, nil)
		s.evidence(t, "a", 1)
		person := s.start(t, "a", "")
		got := s.notify(t, "", notification(alert("a")))
		if got[0].Outcome != outcomeSourceBusy || got[0].InterrogationId != person.Id {
			t.Errorf("result = %+v, want source_busy naming %s", got[0], person.Id)
		}
	})

	t.Run("settings apply to the next notification", func(t *testing.T) {
		s := newInterrogationServer(t)
		s.serveAlerts(t, nil)
		s.evidence(t, "a", 1)
		s.alertSettings(t, func(st *repo.InterrogationTriggerSettings) { st.AlertNames = "Other" })
		if got := s.notify(t, "", notification(alert("a"))); got[0].Outcome != outcomeNotAllowed {
			t.Errorf("result = %+v, want not_allowed", got[0])
		}
		s.alertSettings(t, func(st *repo.InterrogationTriggerSettings) { st.Namespaces = []string{"other"} })
		if got := s.notify(t, "", notification(alert("a"))); got[0].Outcome != outcomeNotAllowed {
			t.Errorf("result = %+v, want not_allowed", got[0])
		}
	})

	t.Run("settings that cannot be read fail the notification", func(t *testing.T) {
		s := newInterrogationServer(t)
		s.serveAlerts(t, nil)
		if _, err := s.sql.Exec(context.Background(), `ALTER TABLE interrogation_trigger_settings RENAME TO gone`); err != nil {
			t.Fatal(err)
		}
		wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogation-triggers", notification(alert("a"))), http.StatusServiceUnavailable, reasonNotReady)
	})

	t.Run("a stored pattern that does not compile allows no alert", func(t *testing.T) {
		s := newInterrogationServer(t)
		s.serveAlerts(t, nil)
		s.evidence(t, "a", 1)
		if _, err := s.sql.Exec(context.Background(), `UPDATE interrogation_trigger_settings SET alert_names = '('`); err != nil {
			t.Fatal(err)
		}
		if got := s.notify(t, "", notification(alert("a"))); got[0].Outcome != outcomeNotAllowed {
			t.Errorf("result = %+v, want not_allowed", got[0])
		}
	})

	t.Run("values the store cannot hold", func(t *testing.T) {
		s := newInterrogationServer(t)
		s.serveAlerts(t, nil)
		s.evidence(t, "a", 1)
		badLabel := alert("a")
		badLabel.extra, badLabel.fingerprint = map[string]string{"deployment": "a\x00"}, "bad-label"
		badFingerprint, longFingerprint := alert("a"), alert("a")
		badFingerprint.fingerprint = "fp\x00"
		longFingerprint.fingerprint = strings.Repeat("f", maxAlertFingerprint+1)
		got := outcomes(s.notify(t, "", notification(badLabel, badFingerprint, longFingerprint, alert("a"))))
		if fmt.Sprint(got) != fmt.Sprint([]string{outcomeInvalid, outcomeInvalid, outcomeInvalid, outcomeStarted}) {
			t.Errorf("outcomes = %v, want [invalid invalid invalid started]", got)
		}
	})

	t.Run("changes alerts allow", func(t *testing.T) {
		s := newInterrogationServer(t)
		s.serveAlerts(t, nil)
		s.alertSettings(t, func(st *repo.InterrogationTriggerSettings) {
			st.Changes = repo.InterrogationChanges{CustomInstrumentation: &repo.InterrogationChangeKind{}}
		})
		s.evidence(t, "a", 1)
		got := s.notify(t, "", notification(alert("a")))
		if run := s.get(t, got[0].InterrogationId); run.AllowedChanges.CustomInstrumentation == nil ||
			run.AllowedChanges != (apitypes.InterrogationChanges{CustomInstrumentation: run.AllowedChanges.CustomInstrumentation}) {
			t.Errorf("allowed_changes = %+v, want custom_instrumentation", run.AllowedChanges)
		}
	})

	t.Run("no model", func(t *testing.T) {
		s := newInterrogationServer(t)
		s.serveAlerts(t, func(c *InterrogationsConfig) { c.ModelConfigured = false })
		s.evidence(t, "a", 1)
		if got := s.notify(t, "", notification(alert("a"))); got[0].Outcome != outcomeNoModel {
			t.Errorf("result = %+v, want no_model", got[0])
		}
	})

	t.Run("concurrent deliveries of one firing", func(t *testing.T) {
		s := newInterrogationServer(t)
		s.serveAlerts(t, nil)
		s.evidence(t, "a", 1)
		body := notification(alert("a"))
		results := make([]apitypes.InterrogationTriggerResult, 8)
		var wg sync.WaitGroup
		for i := range results {
			wg.Go(func() { results[i] = s.notify(t, "", body)[0] })
		}
		wg.Wait()
		started := 0
		for _, r := range results {
			if r.Outcome == outcomeStarted {
				started++
			}
			// A delivery that lost the race on the workload rather than the
			// firing answers source_busy, naming the same run.
			if r.InterrogationId != results[0].InterrogationId || (r.Outcome != outcomeStarted && r.Outcome != outcomeDuplicate && r.Outcome != outcomeSourceBusy) {
				t.Errorf("result = %+v, want the one run %s", r, results[0].InterrogationId)
			}
		}
		if started != 1 || s.openRuns(t) != 1 {
			t.Errorf("%d started, %d open runs; want 1 and 1", started, s.openRuns(t))
		}
	})

	t.Run("a failure a retry gets past fails the notification", func(t *testing.T) {
		s := newInterrogationServer(t)
		refusing := &refusingWorkload{Sessions: s.sessions, name: "b"}
		s.serveAlerts(t, func(c *InterrogationsConfig) { c.Sessions = refusing })
		s.evidence(t, "a", 1)
		s.evidence(t, "b", 2)
		s.evidence(t, "c", 3)
		body := notification(alert("a"), alert("b"), alert("c"))
		wantError(t, s.do(t, http.MethodPost, "/api/v1/interrogation-triggers", body), http.StatusServiceUnavailable, reasonNotReady)
		// The alerts around the refused one were started, and the retry
		// finds them.
		refusing.name = ""
		got := outcomes(s.notify(t, "", body))
		if fmt.Sprint(got) != fmt.Sprint([]string{outcomeDuplicate, outcomeStarted, outcomeDuplicate}) {
			t.Errorf("retry outcomes = %v, want [duplicate started duplicate]", got)
		}
	})
}

// refusingWorkload refuses starts on one workload as writes that lost to
// another writer on every retry.
type refusingWorkload struct {
	*interrogation.Sessions
	name string
}

func (r *refusingWorkload) Start(ctx context.Context, id string, req repo.InterrogationRequest) error {
	if req.Source.K8s.Name == r.name {
		return fmt.Errorf("start interrogation %s: %w", id, &pgconn.PgError{Code: "40001"})
	}
	return r.Sessions.Start(ctx, id, req)
}

func TestStartInterrogationsFromAlerts_Requests(t *testing.T) {
	s := newInterrogationServer(t)
	body := notification(testAlert{status: "resolved", name: "HighLatency", workload: "a", fingerprint: "fp", startsAt: time.Now()})
	post := func(body string) int {
		return s.do(t, http.MethodPost, "/api/v1/interrogation-triggers", body).Code
	}

	s.serveAlerts(t, func(c *InterrogationsConfig) { c.Enabled = false })
	if w := s.do(t, http.MethodPost, "/api/v1/interrogation-triggers", body); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "insights.interrogation.enabled") {
		t.Errorf("interrogations off: %d %s, want 404 naming insights.interrogation.enabled", w.Code, w.Body.String())
	}
	s.serveAlerts(t, nil)
	s.alertSettings(t, func(st *repo.InterrogationTriggerSettings) { st.Enabled = false })
	if w := s.do(t, http.MethodPost, "/api/v1/interrogation-triggers", body); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), interrogationTriggerSettingsPath) {
		t.Errorf("alert triggers off: %d %s, want 404 naming the settings", w.Code, w.Body.String())
	}

	s.alertSettings(t, nil)
	for name, tt := range map[string]struct {
		body string
		want int
	}{
		"not json":          {`{`, http.StatusBadRequest},
		"no alerts":         {`{"alerts":[]}`, http.StatusBadRequest},
		"too large":         {`{"alerts":[],"receiver":"` + strings.Repeat("a", maxAlertNotificationBody) + `"}`, http.StatusRequestEntityTooLarge},
		"receiver too long": {`{"receiver":"` + strings.Repeat("r", interrogationMaxActor+1) + `","alerts":[{"status":"resolved","labels":{},"startsAt":"2026-12-09T10:00:00Z"}]}`, http.StatusUnprocessableEntity},
		// Grafana's webhook: version 1 and fields Alertmanager does not send.
		"grafana": {`{"receiver":"insights","status":"firing","orgId":1,"version":"1","state":"alerting","title":"x",
			"alerts":[{"status":"firing","labels":{"alertname":"High error rate","grafana_folder":"apps","namespace":"ns","deployment":"a"},
			"annotations":{},"startsAt":"2026-12-09T10:00:00Z","endsAt":"0001-01-01T00:00:00Z","fingerprint":"a1b2",
			"silenceURL":"http://grafana/s","dashboardURL":"","panelURL":"","values":{"B":1.5},"valueString":"[ var='B' value=1.5 ]"}]}`, http.StatusOK},
	} {
		if code := post(tt.body); code != tt.want {
			t.Errorf("%s: %d, want %d", name, code, tt.want)
		}
	}
}

func TestInterrogationTriggerSettings(t *testing.T) {
	s := newInterrogationServer(t)
	const path = "/api/v1/interrogation-triggers/settings"

	w := s.do(t, http.MethodGet, path, "")
	if w.Code != http.StatusOK {
		t.Fatalf("get: %d %s", w.Code, w.Body.String())
	}
	if got := w.Body.String(); got != `{"alert_names":"","changes":{},"enabled":false,"namespaces":[]}` {
		t.Errorf("defaults = %s", got)
	}

	w = s.do(t, http.MethodPut, path, `{"enabled":true,"namespaces":["shop","claims","shop"],"alert_names":"HighLatency|.*ErrorRate","changes":{"kernel_spans":{}}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	put := decodeBody[apitypes.InterrogationTriggerSettings](t, w)
	if fmt.Sprint(put.Namespaces) != "[claims shop]" || put.AlertNames != "HighLatency|.*ErrorRate" || !put.Enabled ||
		put.Changes.KernelSpans == nil || put.Changes.CustomInstrumentation != nil || put.UpdatedAt == nil {
		t.Errorf("put = %+v", put)
	}
	stored := w.Body.String()
	if got := s.do(t, http.MethodGet, path, "").Body.String(); got != stored {
		t.Errorf("get after put = %s, want %s", got, stored)
	}

	for name, body := range map[string]string{
		"namespace not a label":       `{"enabled":false,"namespaces":["Shop_1"],"alert_names":"","changes":{}}`,
		"too many namespaces":         `{"enabled":false,"namespaces":[` + manyNamespaces() + `],"alert_names":"","changes":{}}`,
		"pattern does not compile":    `{"enabled":false,"namespaces":[],"alert_names":"(","changes":{}}`,
		"pattern escapes the anchors": `{"enabled":false,"namespaces":[],"alert_names":"A)|(?:B","changes":{}}`,
		"pattern too long":            `{"enabled":false,"namespaces":[],"alert_names":"` + strings.Repeat("a", repo.MaxInterrogationTriggerAlertNames+1) + `","changes":{}}`,
		"enabled without namespaces":  `{"enabled":true,"namespaces":[],"alert_names":"A","changes":{}}`,
		"enabled without alert names": `{"enabled":true,"namespaces":["shop"],"alert_names":"","changes":{}}`,
	} {
		if w := s.do(t, http.MethodPut, path, body); w.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s, want 422", name, w.Code, w.Body.String())
		}
	}
	if w := s.do(t, http.MethodPut, path, `{`); w.Code != http.StatusBadRequest {
		t.Errorf("not json: %d, want 400", w.Code)
	}
	if w := s.do(t, http.MethodPut, path, `{"namespaces":["`+strings.Repeat("n", maxInterrogationBody)+`"]}`); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("too large: %d, want 413", w.Code)
	}
	if got := s.do(t, http.MethodGet, path, "").Body.String(); got != stored {
		t.Errorf("a refused put changed the settings: %s", got)
	}
}

func manyNamespaces() string {
	ns := make([]string, repo.MaxInterrogationTriggerNamespaces+1)
	for i := range ns {
		ns[i] = fmt.Sprintf(`"ns-%d"`, i)
	}
	return strings.Join(ns, ",")
}
