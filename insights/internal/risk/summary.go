package risk

import (
	"fmt"
	"strings"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

// ViolationTitle names a guardrail violation finding by what happened.
func ViolationTitle(key repo.RuleKey) string {
	rule, ok := GuardrailRuleByKey(key)
	switch {
	case !ok:
		return string(key)
	case rule.ViolationTitle != "":
		return rule.ViolationTitle
	default:
		return rule.Label
	}
}

// ViolationSummary is the render-ready sentence for a guardrail violation. It
// deliberately omits the service: callers show service and title separately,
// so the sentence only adds what broke the rule. Shared by the product API
// and the notifier so a Slack message reads like the findings feed.
func ViolationSummary(key repo.RuleKey, offending string) string {
	rule, ok := GuardrailRuleByKey(key)
	if !ok {
		return fmt.Sprintf("%s broken by %s.", key, offending)
	}
	if rule.NewItem == "" {
		return fmt.Sprintf("%s broken by %s.", rule.Label, offending)
	}
	if key == RuleAllowedTransactions {
		offending = describeTransaction(offending)
	}
	return fmt.Sprintf("%s: %s.", rule.NewItem, offending)
}

// describeTransaction renders a transaction identity (see repo.TransactionIdentity)
// for prose: "HTTP\tGET /a [http.response.status_code=404]" reads "HTTP GET /a returning 404".
func describeTransaction(identity string) string {
	kind, operation, found := strings.Cut(identity, "\t")
	if !found {
		kind, operation = "", identity
	}
	name, dims := repo.SplitOperationIdentity(operation)
	parts := make([]string, 0, len(dims)+2)
	if kind != "" {
		parts = append(parts, kind)
	}
	parts = append(parts, name)
	for _, d := range dims {
		switch d.Key {
		case repo.IdentityDimHTTPStatusCode:
			parts = append(parts, "returning "+d.Value)
		case repo.IdentityDimRPCGRPCStatus:
			parts = append(parts, "returning gRPC status "+d.Value)
		default:
			parts = append(parts, fmt.Sprintf("with %s=%s", d.Key, d.Value))
		}
	}
	return strings.Join(parts, " ")
}

// AnomalySummary is the render-ready sentence for an anomaly finding: the
// summary the engine recorded with it, or, for an issue recorded before
// summaries existed, the human labels of the triggered classes (deduped,
// catalog order preserved). It omits service and operation, which callers show
// separately.
func AnomalySummary(summary string, classes []repo.DeviationClass) string {
	if summary != "" {
		return summary
	}
	labels := make([]string, 0, len(classes))
	seen := make(map[string]bool, len(classes))
	for _, c := range classes {
		l := ClassLabel(c)
		if l == "" || seen[l] {
			continue
		}
		seen[l] = true
		labels = append(labels, l)
	}
	if len(labels) == 0 {
		return "Deviated from its baseline"
	}
	return joinHuman(labels)
}

// joinHuman joins labels for prose: "a", "a and b", "a, b and c".
func joinHuman(parts []string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	case 2:
		return parts[0] + " and " + parts[1]
	default:
		return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
	}
}
