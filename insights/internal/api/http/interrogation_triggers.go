package http

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/prometheus/common/model"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

	"github.com/odigos-io/odigos/common/collector/sourceidentity"
	"github.com/odigos-io/odigos/common/consts"

	"github.com/odigos-io/odigos/insights/internal/api/http/apimap"
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/interrogation"
	"github.com/odigos-io/odigos/insights/internal/metrics"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// alertTriggers are the settings a notification is decided by.
type alertTriggers struct {
	repo.InterrogationTriggerSettings
	// names is AlertNames compiled. Nil allows no alert.
	names *regexp.Regexp
}

const (
	maxAlertNotificationBody = 1 << 20
	maxAlertName             = 128
	maxAlertFingerprint      = 128
	maxAlertSummary          = 500
	maxAlertURL              = 2048

	alertFiring   = "firing"
	alertResolved = "resolved"
)

// Outcomes of an alert, as InterrogationTriggerOutcome.
const (
	outcomeStarted         = "started"
	outcomeWouldStart      = "would_start"
	outcomeDuplicate       = "duplicate"
	outcomeResolved        = "resolved"
	outcomeInvalid         = "invalid"
	outcomeOwnAlert        = "own_alert"
	outcomeNotAllowed      = "not_allowed"
	outcomeNoSourceMatch   = "no_source_match"
	outcomeAmbiguousSource = "ambiguous_source"
	outcomeNoEvidence      = "no_evidence"
	outcomeNoModel         = "no_model"
	outcomeSourceBusy      = "source_busy"
	// outcomeError is only counted: the notification is answered 503.
	outcomeError = "error"
)

const interrogationTriggerSettingsPath = "/api/v1/interrogation-triggers/settings"

var (
	errAlertTriggersNeedInterrogation = &interrogationError{
		status:  http.StatusNotFound,
		reason:  reasonNotEnabled,
		details: map[string]any{"requires": "insights.interrogation.enabled"},
		err:     errors.New("alert triggers need insights.interrogation.enabled=true"),
	}
	errAlertTriggersNotEnabled = &interrogationError{
		status:  http.StatusNotFound,
		reason:  reasonNotEnabled,
		details: map[string]any{"requires": interrogationTriggerSettingsPath},
		err:     errors.New("alert triggers are off: enable them in " + interrogationTriggerSettingsPath),
	}
)

type interrogationTriggerSettingsError struct{ error }

func (e interrogationTriggerSettingsError) Unwrap() error { return e.error }

// workloadLabel is a label that names a workload of kind.
type workloadLabel struct {
	names []string
	kind  string
}

// otelLabelNames are the label names of an OpenTelemetry resource attribute:
// as Prometheus escapes it, and as it is.
func otelLabelNames(attr string) []string {
	return []string{strings.ReplaceAll(attr, ".", "_"), attr}
}

var (
	otelNamespaceLabels = otelLabelNames(string(semconv.K8SNamespaceNameKey))
	odigosKindLabels    = otelLabelNames(consts.OdigosWorkloadKindAttribute)
	odigosNameLabels    = otelLabelNames(consts.OdigosWorkloadNameAttribute)
	otelWorkloadLabels  = func() []workloadLabel {
		out := make([]workloadLabel, 0, len(sourceidentity.K8sWorkloadNameAttributes))
		for _, a := range sourceidentity.K8sWorkloadNameAttributes {
			out = append(out, workloadLabel{names: otelLabelNames(a.Key), kind: a.Kind})
		}
		return out
	}()
	kubeStateWorkloadLabels = []workloadLabel{
		{names: []string{"deployment"}, kind: "Deployment"},
		{names: []string{"statefulset"}, kind: "StatefulSet"},
		{names: []string{"daemonset"}, kind: "DaemonSet"},
	}
)

// alertSource reads the workload an alert names from its labels: the
// OpenTelemetry resource attributes Odigos identifies a source by, or else
// kube-state-metrics labels. Each family names the workload only with its own
// namespace label, so a scraped metric's namespace, the scrape target's, is
// never paired with the other family's workload. The outcome says why there
// is no workload.
func alertSource(labels map[string]string) (apitypes.InterrogationK8sSource, string) {
	if ns := firstLabel(labels, otelNamespaceLabels); ns != "" {
		// Preferred, as Odigos does, over the workload attributes, which name
		// an OpenShift DeploymentConfig as its Deployment.
		if kind, name := firstLabel(labels, odigosKindLabels), firstLabel(labels, odigosNameLabels); kind != "" && name != "" {
			return apitypes.InterrogationK8sSource{Namespace: ns, Kind: kind, Name: name}, ""
		}
		if src, outcome := oneWorkload(labels, ns, otelWorkloadLabels); outcome != outcomeNoSourceMatch {
			return src, outcome
		}
	}
	if ns := labels["namespace"]; ns != "" {
		return oneWorkload(labels, ns, kubeStateWorkloadLabels)
	}
	return apitypes.InterrogationK8sSource{}, outcomeNoSourceMatch
}

func firstLabel(labels map[string]string, names []string) string {
	for _, n := range names {
		if v := labels[n]; v != "" {
			return v
		}
	}
	return ""
}

// oneWorkload is the workload in namespace ns that the labels name, when
// they name exactly one.
func oneWorkload(labels map[string]string, ns string, set []workloadLabel) (apitypes.InterrogationK8sSource, string) {
	var found []apitypes.InterrogationK8sSource
	for _, w := range set {
		for _, n := range w.names {
			src := apitypes.InterrogationK8sSource{Namespace: ns, Kind: w.kind, Name: labels[n]}
			if src.Name != "" && !slices.Contains(found, src) {
				found = append(found, src)
			}
		}
	}
	switch len(found) {
	case 0:
		return apitypes.InterrogationK8sSource{}, outcomeNoSourceMatch
	case 1:
		return found[0], ""
	}
	return apitypes.InterrogationK8sSource{}, outcomeAmbiguousSource
}

// alertKey identifies one firing of an alert: its fingerprint, or what
// Alertmanager would compute from its labels, and when it started.
func alertKey(al apitypes.AlertNotificationAlert) string {
	fp := al.Fingerprint
	if fp == "" {
		set := make(model.LabelSet, len(al.Labels))
		for k, v := range al.Labels {
			set[model.LabelName(k)] = model.LabelValue(v)
		}
		fp = set.Fingerprint().String()
	}
	return fp + "@" + al.StartsAt.UTC().Format(time.RFC3339Nano)
}

// validAlertText refuses what a person could not have typed as an alert's
// name or a sender as a fingerprint. Grafana's names are free text, so
// anything else is allowed.
func validAlertText(s string, maxRunes int) bool {
	if utf8.RuneCountInString(s) > maxRunes || !utf8.ValidString(s) {
		return false
	}
	return !strings.ContainsFunc(s, unicode.IsControl)
}

// alertURL is the alert's source when it is an http(s) URL short enough to
// show.
func alertURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxAlertURL || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return raw
}

// alertSummary is the summary annotation for display: control characters
// dropped, cut at maxAlertSummary characters.
func alertSummary(s string) string {
	s = strings.ToValidUTF8(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s), "")
	if r := []rune(s); len(r) > maxAlertSummary {
		s = string(r[:maxAlertSummary])
	}
	return s
}

// alertTriggersOrErr returns the configuration and the settings when alert
// triggers are on. The settings are read for every notification, so a change
// applies to the next one on every replica.
func (a *API) alertTriggersOrErr(ctx context.Context) (*InterrogationsConfig, alertTriggers, error) {
	cfg := a.interrogations.Load()
	switch {
	case cfg == nil:
		return nil, alertTriggers{}, notReady(errors.New("not configured yet"))
	case !cfg.Enabled:
		return nil, alertTriggers{}, errAlertTriggersNeedInterrogation
	case cfg.Sessions == nil:
		return nil, alertTriggers{}, notReady(errors.New("the session store is not open"))
	}
	s, err := a.Repo.GetInterrogationTriggerSettings(ctx)
	if err != nil {
		return nil, alertTriggers{}, notReady(err)
	}
	if !s.Enabled {
		return nil, alertTriggers{}, errAlertTriggersNotEnabled
	}
	t := alertTriggers{InterrogationTriggerSettings: s}
	// Saving rejects a pattern that does not compile; one that still does
	// not allows no alert.
	t.names, _ = s.AlertNamesRegexp()
	return cfg, t, nil
}

// StartInterrogationsFromAlerts decides each alert of a notification and
// starts the runs it may. An error a retry may get past fails the
// notification once every alert was tried; the alerts it started then answer
// duplicate on the retry.
func (a *API) StartInterrogationsFromAlerts(ctx context.Context, cfg *InterrogationsConfig, alerts alertTriggers, body apitypes.AlertNotification, dryRun bool) (apitypes.InterrogationTriggerResults, error) {
	out := apitypes.InterrogationTriggerResults{Results: make([]apitypes.InterrogationTriggerResult, 0, len(body.Alerts))}
	var failed error
	for _, al := range body.Alerts {
		res, src, decided := checkAlert(cfg, alerts, al)
		if !decided {
			var err error
			if res, err = a.startFromAlert(ctx, cfg, alerts, body.Receiver, al, res, src, dryRun); err != nil {
				metrics.IncInterrogationTrigger(string(repo.InterrogationTriggerAlert), outcomeError)
				failed = cmp.Or(failed, err)
				continue
			}
		}
		metrics.IncInterrogationTrigger(string(repo.InterrogationTriggerAlert), res.Outcome)
		out.Results = append(out.Results, res)
	}
	if failed != nil {
		return apitypes.InterrogationTriggerResults{}, failed
	}
	return out, nil
}

// checkAlert decides what it can of an alert without the database. When it
// does not decide, the result has the alert's key and src is its workload.
func checkAlert(cfg *InterrogationsConfig, alerts alertTriggers, al apitypes.AlertNotificationAlert) (apitypes.InterrogationTriggerResult, apitypes.InterrogationK8sSource, bool) {
	name := al.Labels["alertname"]
	res := apitypes.InterrogationTriggerResult{Alertname: name}
	decide := func(o, format string, args ...any) (apitypes.InterrogationTriggerResult, apitypes.InterrogationK8sSource, bool) {
		res.Outcome, res.Message = o, fmt.Sprintf(format, args...)
		return res, apitypes.InterrogationK8sSource{}, true
	}
	switch {
	case al.Status == alertResolved:
		return decide(outcomeResolved, "resolved alerts start nothing")
	case al.Status != alertFiring:
		return decide(outcomeInvalid, "status %q is neither %s nor %s", al.Status, alertFiring, alertResolved)
	case name == "" || !validAlertText(name, maxAlertName):
		return decide(outcomeInvalid, "the alertname label must be 1 to %d characters with no control characters", maxAlertName)
	case !validAlertText(al.Fingerprint, maxAlertFingerprint):
		return decide(outcomeInvalid, "the fingerprint must be at most %d characters with no control characters", maxAlertFingerprint)
	case al.StartsAt.IsZero():
		return decide(outcomeInvalid, "startsAt is required")
	case al.Labels["odigos_kind"] != "":
		return decide(outcomeOwnAlert, "alerts Insights sends start nothing")
	case alerts.names == nil:
		return decide(outcomeNotAllowed, "the alert_names setting is not a valid regular expression")
	case !alerts.names.MatchString(name):
		return decide(outcomeNotAllowed, "alert %q does not match the alert_names setting", name)
	}
	src, miss := alertSource(al.Labels)
	switch {
	case miss == outcomeNoSourceMatch:
		return decide(miss, "the labels name no workload with its namespace")
	case miss != "":
		return decide(miss, "the labels name more than one workload")
	case !slices.Contains(alerts.Namespaces, src.Namespace):
		return decide(outcomeNotAllowed, "namespace %q is not in the namespaces setting", src.Namespace)
	case !cfg.ModelConfigured:
		return decide(outcomeNoModel, "runs started by alerts need a model")
	}
	res.Key = alertKey(al)
	return res, src, false
}

// startFromAlert starts the run of an alert checkAlert left undecided. The
// error is one a retry may get past; every other outcome is in the result.
func (a *API) startFromAlert(ctx context.Context, cfg *InterrogationsConfig, alerts alertTriggers, receiver string, al apitypes.AlertNotificationAlert,
	res apitypes.InterrogationTriggerResult, src apitypes.InterrogationK8sSource, dryRun bool) (apitypes.InterrogationTriggerResult, error) {
	outcome := func(o, format string, args ...any) (apitypes.InterrogationTriggerResult, error) {
		res.Outcome, res.Message = o, fmt.Sprintf(format, args...)
		return res, nil
	}
	req, err := interrogationRequest(apitypes.InterrogationStart{
		Source:   apitypes.InterrogationSource{Platform: string(repo.SourcePlatformK8s), K8s: &src},
		Question: fmt.Sprintf("The alert %q started firing at %s. Find what in this workload explains it.", res.Alertname, al.StartsAt.UTC().Format(time.RFC3339)),
		ScopeBy:  string(repo.InterrogationScopeBySlowest),
		Actor:    receiver,
	})
	if err != nil {
		// A label value the store cannot hold, such as one with a NUL.
		return outcome(outcomeInvalid, "%s", err.Error())
	}
	req.Changes = alerts.Changes
	req.Trigger.Kind = repo.InterrogationTriggerAlert
	req.Trigger.Alert = &repo.InterrogationAlert{
		Name: res.Alertname, Key: res.Key, StartedAt: al.StartsAt.UTC(), URL: alertURL(al.GeneratorURL), Summary: alertSummary(al.Annotations["summary"]),
	}
	workload := req.Source.Workload()
	var ie *interrogationError
	if err := a.checkInterrogationEvidence(ctx, req); err != nil {
		if errors.As(err, &ie) && ie.reason == reasonNoEvidence {
			return outcome(outcomeNoEvidence, "%s", ie.Error())
		}
		return res, err
	}
	if dryRun {
		return outcome(outcomeWouldStart, "%s would be interrogated", workload)
	}

	id := uuid.NewString()
	err = a.createInterrogation(ctx, cfg, id, req)
	var dup *interrogation.DuplicateError
	switch {
	case err == nil:
		res.InterrogationId, res.DisplayId = id, apimap.DisplayID(id)
		return outcome(outcomeStarted, "%s is interrogated", workload)
	case errors.As(err, &dup):
		res.InterrogationId, res.DisplayId = dup.InterrogationID, apimap.DisplayID(dup.InterrogationID)
		return outcome(outcomeDuplicate, "this firing already started %s", res.DisplayId)
	case errors.As(err, &ie) && ie.reason == reasonSourceBusy:
		res.InterrogationId, _ = ie.details["interrogation_id"].(string)
		res.DisplayId, _ = ie.details["display_id"].(string)
		return outcome(outcomeSourceBusy, "%s", ie.Error())
	}
	return res, err
}

func (a *API) startInterrogationsFromAlerts(c *gin.Context) {
	cfg, alerts, err := a.alertTriggersOrErr(c.Request.Context())
	if err != nil {
		writeInterrogationError(c, err)
		return
	}
	var params apitypes.StartInterrogationsFromAlertsParams
	if err := c.ShouldBindQuery(&params); err != nil {
		writeBindError(c, err)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAlertNotificationBody)
	var body apitypes.AlertNotification
	if !bindJSON(c, &body) {
		return
	}
	if len(body.Alerts) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("alerts must name at least one alert"))
		return
	}
	if err := checkActor(body.Receiver); err != nil {
		writeInterrogationError(c, invalidArgument("receiver", "receiver must be at most %d characters with no NUL", interrogationMaxActor))
		return
	}
	out, err := a.StartInterrogationsFromAlerts(c.Request.Context(), cfg, alerts, body, params.DryRun)
	if err != nil {
		var ie *interrogationError
		if !errors.As(err, &ie) {
			err = notReady(err)
		}
		writeInterrogationError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// LoadInterrogationTriggerSettings backs GET /interrogation-triggers/settings.
func (a *API) LoadInterrogationTriggerSettings(ctx context.Context) (apitypes.InterrogationTriggerSettings, error) {
	s, err := a.Repo.GetInterrogationTriggerSettings(ctx)
	if err != nil {
		return apitypes.InterrogationTriggerSettings{}, err
	}
	return apimap.FromInterrogationTriggerSettings(s), nil
}

// ApplyInterrogationTriggerSettings backs PUT /interrogation-triggers/settings
// and returns the settings as stored.
func (a *API) ApplyInterrogationTriggerSettings(ctx context.Context, body apitypes.InterrogationTriggerSettings) (apitypes.InterrogationTriggerSettings, error) {
	namespaces := slices.Clone(body.Namespaces)
	slices.Sort(namespaces)
	s := repo.InterrogationTriggerSettings{
		Enabled:    body.Enabled,
		Namespaces: slices.Compact(namespaces),
		AlertNames: body.AlertNames,
		Changes:    interrogationChanges(body.Changes),
	}
	if err := s.Validate(); err != nil {
		return apitypes.InterrogationTriggerSettings{}, interrogationTriggerSettingsError{err}
	}
	stored, err := a.Repo.UpsertInterrogationTriggerSettings(ctx, s)
	if err != nil {
		return apitypes.InterrogationTriggerSettings{}, err
	}
	return apimap.FromInterrogationTriggerSettings(stored), nil
}

func (a *API) getInterrogationTriggerSettings(c *gin.Context) {
	s, err := a.LoadInterrogationTriggerSettings(c.Request.Context())
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, s)
}

func (a *API) putInterrogationTriggerSettings(c *gin.Context) {
	var body apitypes.InterrogationTriggerSettings
	if !bindJSON(c, &body) {
		return
	}
	s, err := a.ApplyInterrogationTriggerSettings(c.Request.Context(), body)
	if err != nil {
		var se interrogationTriggerSettingsError
		if errors.As(err, &se) {
			writeError(c, http.StatusUnprocessableEntity, se)
		} else {
			writeError(c, http.StatusInternalServerError, err)
		}
		return
	}
	c.JSON(http.StatusOK, s)
}
