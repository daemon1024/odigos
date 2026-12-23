// Package rules holds the InstrumentationRules interrogations create. Each
// change a run makes is one rule in the Odigos namespace, labeled with the
// run's id and the round that examines it; the cluster is the record of a
// run's changes. When the run ends its rules are settled: disabled, or kept
// when a stop asked to keep them. A person may enable a settled rule again.
package rules

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"
	"github.com/odigos-io/odigos/k8sutils/pkg/rulebuilder"
)

// Kind is a kind of change a run may be allowed to make.
type Kind string

const (
	KindCustomInstrumentation Kind = "custom_instrumentation"
	KindKernelSpans           Kind = "kernel_spans"
	KindPayloadCollection     Kind = "payload_collection"
	KindHeadersCollection     Kind = "headers_collection"
	KindCodeAttributes        Kind = "code_attributes"
	KindTraceVerbosity        Kind = "trace_verbosity"
)

// Kinds are every kind, in the order they are offered.
var Kinds = []Kind{
	KindCustomInstrumentation, KindKernelSpans, KindPayloadCollection,
	KindHeadersCollection, KindCodeAttributes, KindTraceVerbosity,
}

// ruleTypes are the rule types of create_instrumentation_rule that make each
// kind. Custom instrumentation has a tool of its own.
var ruleTypes = map[Kind]string{
	KindKernelSpans:       rulebuilder.RuleTypeKernelTraces,
	KindPayloadCollection: rulebuilder.RuleTypePayload,
	KindHeadersCollection: rulebuilder.RuleTypeHeaders,
	KindCodeAttributes:    rulebuilder.RuleTypeCodeAttributes,
	KindTraceVerbosity:    rulebuilder.RuleTypeTraceVerbosity,
}

// RuleType is the rule type of create_instrumentation_rule that makes k,
// empty for custom instrumentation.
func (k Kind) RuleType() string { return ruleTypes[k] }

// KindOfRuleType is the kind a rule type makes; ok is false for a rule type
// no run may create.
func KindOfRuleType(ruleType string) (Kind, bool) {
	for k, t := range ruleTypes {
		if t == ruleType {
			return k, true
		}
	}
	return "", false
}

// Annotations on a run's rules.
const (
	// KindAnnotation is the rule's Kind.
	KindAnnotation = "odigos.io/interrogation-kind"
	// SettledAnnotation is set when the run ended: Keep or Disable.
	SettledAnnotation = "odigos.io/interrogation-settled"
	// EnabledByAnnotation and EnabledAtAnnotation record the last person who
	// enabled or disabled the rule after its run ended.
	EnabledByAnnotation = "odigos.io/interrogation-enabled-by"
	EnabledAtAnnotation = "odigos.io/interrogation-enabled-at"
)

// How a rule is settled, the values of a stop's changes.
const (
	Keep    = "keep"
	Disable = "disable"
)

// createTimeout bounds a create. The caller holds the run's lock across it.
const createTimeout = 15 * time.Second

// maxSummary bounds the summary in a rule's spec.ruleName.
const maxSummary = 160

// Change is a rule a run creates.
type Change struct {
	InterrogationID string
	// Round is the round that creates the rule; the next one examines it.
	Round   int
	Kind    Kind
	Summary string
	Reason  string
	// Workload is what the rule applies to; a run never makes a
	// cluster-wide rule.
	Workload k8sconsts.PodWorkload
	// Spec is the kind's part of the rule. Its name, notes and scope are
	// set by New.
	Spec odigosv1.InstrumentationRuleSpec
}

// Name is the name of a rule a run creates, made of the run and key. The apply
// step keys a block's recommendation, so the step retried finds the rule it
// created. A tool call is keyed by its invocation and function call, which a
// retried step does not repeat.
func Name(interrogationID string, key ...string) string {
	return "interrogation-" + ShortID(interrogationID) + "-" + Hash(interrogationID, key...)
}

// Hash is 16 hex digits of a hash of the run's full id and key, so runs
// whose ids share their short form do not share names.
func Hash(interrogationID string, key ...string) string {
	h := sha256.New()
	for _, k := range append([]string{interrogationID}, key...) {
		_, _ = h.Write([]byte(k)) // a hash.Hash never fails a write
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ShortID is the first block of a run's id, which is a UUID.
func ShortID(interrogationID string) string {
	return interrogationID[:min(8, len(interrogationID))]
}

// New is the rule ch describes, named name.
func New(name string, ch Change) *odigosv1.InstrumentationRule {
	spec := ch.Spec
	summary := []rune(ch.Summary)
	if len(summary) > maxSummary {
		summary = append(summary[:maxSummary-1], '…')
	}
	spec.RuleName = fmt.Sprintf("interrogation %s round %d: %s %s", ShortID(ch.InterrogationID), ch.Round, ch.Kind, string(summary))
	spec.Notes = ch.Reason
	spec.Scopes = &k8sconsts.SourcesScopes{Sources: []k8sconsts.PodWorkload{ch.Workload}}
	return &odigosv1.InstrumentationRule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: env.GetCurrentNamespace(),
			Labels: map[string]string{
				k8sconsts.OdigosProfilesManagedByLabel:  k8sconsts.OdigosInterrogationLoopManagedByValue,
				k8sconsts.OdigosInterrogationIDLabel:    ch.InterrogationID,
				k8sconsts.OdigosInterrogationRoundLabel: strconv.Itoa(ch.Round + 1),
			},
			Annotations: map[string]string{KindAnnotation: string(ch.Kind)},
		},
		Spec: spec,
	}
}

// Create creates r. A rule of that name of the same run that exists already
// is the one an earlier attempt of the same call created; one of another run,
// or of none, is an error.
func Create(ctx context.Context, c client.Client, r *odigosv1.InstrumentationRule) error {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	err := c.Create(ctx, r)
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create instrumentation rule %s: %w", r.Name, err)
	}
	var existing odigosv1.InstrumentationRule
	if err := c.Get(ctx, client.ObjectKeyFromObject(r), &existing); err != nil {
		return fmt.Errorf("read existing instrumentation rule %s: %w", r.Name, err)
	}
	if RunID(&existing) != RunID(r) {
		return fmt.Errorf("instrumentation rule %s exists and is not of interrogation %s", r.Name, RunID(r))
	}
	return nil
}

// List returns the rules of one run, oldest first.
func List(ctx context.Context, r client.Reader, interrogationID string) ([]odigosv1.InstrumentationRule, error) {
	return list(ctx, r, client.MatchingLabels{k8sconsts.OdigosInterrogationIDLabel: interrogationID})
}

// ListAll returns the rules of every run, oldest first.
func ListAll(ctx context.Context, r client.Reader) ([]odigosv1.InstrumentationRule, error) {
	return list(ctx, r, client.HasLabels{k8sconsts.OdigosInterrogationIDLabel})
}

func list(ctx context.Context, r client.Reader, sel client.ListOption) ([]odigosv1.InstrumentationRule, error) {
	var l odigosv1.InstrumentationRuleList
	if err := r.List(ctx, &l, client.InNamespace(env.GetCurrentNamespace()), sel); err != nil {
		return nil, fmt.Errorf("list interrogation rules: %w", err)
	}
	slices.SortFunc(l.Items, func(a, b odigosv1.InstrumentationRule) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), cmp.Compare(a.Name, b.Name))
	})
	return l.Items, nil
}

// RunID is the id of the run that created r.
func RunID(r *odigosv1.InstrumentationRule) string {
	return r.Labels[k8sconsts.OdigosInterrogationIDLabel]
}

// Round is the round that examines r, 0 when its label is not a round.
func Round(r *odigosv1.InstrumentationRule) int {
	n, err := strconv.Atoi(r.Labels[k8sconsts.OdigosInterrogationRoundLabel])
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// KindOf is r's kind: its annotation, or for a rule without one, what its
// spec makes.
func KindOf(r *odigosv1.InstrumentationRule) Kind {
	if k := Kind(r.Annotations[KindAnnotation]); k != "" {
		return k
	}
	s := r.Spec
	switch {
	case s.CustomInstrumentations != nil:
		return KindCustomInstrumentation
	case s.KernelTraces != nil:
		return KindKernelSpans
	case s.PayloadCollection != nil:
		return KindPayloadCollection
	case s.HeadersCollection != nil:
		return KindHeadersCollection
	case s.CodeAttributes != nil:
		return KindCodeAttributes
	case s.TraceVerbosity != nil:
		return KindTraceVerbosity
	}
	return ""
}

// Settled is how r was settled, empty while its run is open.
func Settled(r *odigosv1.InstrumentationRule) string {
	return r.Annotations[SettledAnnotation]
}

// JavaTargets are the functions r's Java probes instrument, as
// Class.method.
func JavaTargets(r *odigosv1.InstrumentationRule) []string {
	ci := r.Spec.CustomInstrumentations
	if ci == nil {
		return nil
	}
	out := make([]string, 0, len(ci.Java))
	for _, p := range ci.Java {
		out = append(out, p.String())
	}
	return out
}

// Settle marks the rules named that are not settled yet as settled how:
// Disable also disables them, Keep leaves them as they are. Each is read
// again through c and written in one update, retried on conflict. A rule gone
// meanwhile is skipped. It returns how many it settled.
func Settle(ctx context.Context, c client.Client, names []string, how string) (int, error) {
	n := 0
	for _, name := range names {
		settled, err := update(ctx, c, name, func(r *odigosv1.InstrumentationRule) bool {
			if Settled(r) != "" {
				return false
			}
			if r.Annotations == nil {
				r.Annotations = map[string]string{}
			}
			r.Annotations[SettledAnnotation] = how
			if how != Keep {
				r.Spec.Disabled = true
			}
			return true
		})
		if err != nil {
			return n, err
		}
		if settled {
			n++
		}
	}
	return n, nil
}

// SetEnabled enables or disables a rule of an ended run for a person,
// recording who and when. A rule the run's end did not settle yet is settled
// as settle says, the run's end, so the sweep leaves the person's choice
// alone. It reports false when the rule is gone.
func SetEnabled(ctx context.Context, c client.Client, name string, enabled bool, settle, actor string, now time.Time) (bool, error) {
	found := false
	_, err := update(ctx, c, name, func(r *odigosv1.InstrumentationRule) bool {
		found = true
		if r.Annotations == nil {
			r.Annotations = map[string]string{}
		}
		if Settled(r) == "" {
			r.Annotations[SettledAnnotation] = settle
		}
		r.Spec.Disabled = !enabled
		r.Annotations[EnabledByAnnotation] = actor
		r.Annotations[EnabledAtAnnotation] = now.UTC().Format(time.RFC3339)
		return true
	})
	return found, err
}

// update reads the rule name through c and writes what change makes of it,
// when change reports a change, retrying on conflict. It reports whether it
// wrote; a rule that is gone is no error.
func update(ctx context.Context, c client.Client, name string, change func(*odigosv1.InstrumentationRule) bool) (bool, error) {
	wrote := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		wrote = false
		var r odigosv1.InstrumentationRule
		if err := c.Get(ctx, client.ObjectKey{Namespace: env.GetCurrentNamespace(), Name: name}, &r); err != nil {
			return err
		}
		if !change(&r) {
			return nil
		}
		if err := c.Update(ctx, &r); err != nil {
			return err
		}
		wrote = true
		return nil
	})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("update instrumentation rule %s: %w", name, err)
	}
	return wrote, nil
}

// Delete deletes the rule name; one that is gone is no error.
func Delete(ctx context.Context, c client.Writer, name string) error {
	r := &odigosv1.InstrumentationRule{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: env.GetCurrentNamespace()}}
	if err := c.Delete(ctx, r); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete instrumentation rule %s: %w", name, err)
	}
	return nil
}

// Workload is the workload r is scoped to; ok is false for a rule scoped to
// anything else.
func Workload(r *odigosv1.InstrumentationRule) (k8sconsts.PodWorkload, bool) {
	s := r.Spec.Scopes
	if s == nil || len(s.Sources) != 1 {
		return k8sconsts.PodWorkload{}, false
	}
	return s.Sources[0], true
}
