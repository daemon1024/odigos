package loop

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/odigos-io/odigos/api/k8sconsts"
	"github.com/odigos-io/odigos/insights/internal/interrogation/schema"
	"github.com/odigos-io/odigos/insights/internal/interrogation/store"
)

const interrogationRuleLabelKey = "odigos.io/interrogation-workload"

// DefaultMaxProbesPerWorkload caps the distinct custom probes on one workload
// when INTERROGATION_MAX_PROBES_PER_WORKLOAD is unset. It matches the Helm
// chart default.
const DefaultMaxProbesPerWorkload = 20

func workloadScopes(source store.SourceKey) *k8sconsts.SourcesScopes {
	return &k8sconsts.SourcesScopes{
		Sources: []k8sconsts.PodWorkload{{
			Name:      source.WorkloadName,
			Namespace: source.Namespace,
			Kind:      k8sconsts.WorkloadKind(source.WorkloadKind),
		}},
	}
}

var dnsLabelSanitizer = regexp.MustCompile(`[^a-z0-9-]+`)

// labelValueSanitizer keeps only characters allowed in Kubernetes label values.
var labelValueSanitizer = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// InterrogationRuleObjectName is the name of the InstrumentationRule that
// holds an interrogation's probes on the workload,
// interrogation-<id>-<namespace>-<kind>-<workload>, so an interrogation's
// rules list together. A name over 253 characters, the limit of a resource
// name, ends with a hash of the workload instead.
func InterrogationRuleObjectName(source store.SourceKey, interrogationID string) string {
	prefix := "interrogation-" + interrogationShortID(interrogationID) + "-"
	var parts []string
	for _, p := range []string{source.Namespace, source.WorkloadKind, source.WorkloadName} {
		parts = append(parts, strings.Trim(dnsLabelSanitizer.ReplaceAllString(strings.ToLower(p), "-"), "-"))
	}
	name := prefix + strings.Join(parts, "-")
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}
	if len(name) <= 253 {
		return strings.TrimRight(name, "-")
	}
	h := sha256.Sum256([]byte(source.Namespace + "\x00" + source.WorkloadKind + "\x00" + source.WorkloadName))
	return prefix + hex.EncodeToString(h[:12])
}

func interrogationRuleName(source store.SourceKey, interrogationID string) string {
	return fmt.Sprintf("interrogation-%s-%s", interrogationShortID(interrogationID), source.WorkloadName)
}

// interrogationShortID is the first block of the id, which is a UUID.
func interrogationShortID(interrogationID string) string {
	return interrogationID[:min(8, len(interrogationID))]
}

// interrogationRuleLabels label an interrogation's rule. The id is a UUID,
// which is a valid label value as it is.
func interrogationRuleLabels(source store.SourceKey, interrogationID string, round int) map[string]string {
	return map[string]string{
		k8sconsts.OdigosProfilesManagedByLabel:  k8sconsts.OdigosInterrogationLoopManagedByValue,
		interrogationRuleLabelKey:               workloadLabelValue(source),
		k8sconsts.OdigosInterrogationIDLabel:    interrogationID,
		k8sconsts.OdigosInterrogationRoundLabel: strconv.Itoa(round),
	}
}

func workloadLabelValue(source store.SourceKey) string {
	parts := []string{source.Namespace, source.WorkloadKind, source.WorkloadName}
	var out []string
	for _, p := range parts {
		p = labelValueSanitizer.ReplaceAllString(p, "-")
		p = strings.Trim(p, "-_.")
		if p == "" {
			p = "x"
		}
		out = append(out, p)
	}
	s := strings.Join(out, ".")
	if len(s) > 63 {
		h := sha256.Sum256([]byte(source.Namespace + "\x00" + source.WorkloadKind + "\x00" + source.WorkloadName))
		return "w" + hex.EncodeToString(h[:15])
	}
	return s
}

// ProbeTarget is the identity of a recommendation's probe within its
// language, as rules and change ids name it.
func ProbeTarget(rec schema.Recommendation) string {
	switch rec.Language {
	case schema.LangJava:
		return rec.Probe.ClassName + "." + rec.Probe.MethodName
	case schema.LangGo:
		if rec.Probe.FunctionName != "" {
			return rec.Probe.PackageName + "." + rec.Probe.FunctionName
		}
		return rec.Probe.PackageName + ".(*" + rec.Probe.ReceiverName + ")." + rec.Probe.ReceiverMethodName
	case schema.LangPHP:
		if rec.Probe.ClassName == "" {
			return rec.Probe.FunctionName
		}
		return rec.Probe.ClassName + "::" + rec.Probe.FunctionName
	case schema.LangCpp:
		return rec.Probe.Signature
	default:
		return rec.Function
	}
}
