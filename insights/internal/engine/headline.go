package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/odigos-io/odigos/insights/internal/repo"
	"github.com/odigos-io/odigos/insights/internal/risk"
)

const (
	// headlineBudget is the length past which no further class phrase is added,
	// so a findings-list row stays on one line.
	headlineBudget = 90
	// headlineItems is how many items a class phrase names before "+N".
	headlineItems = 2
)

// AnomalyHeadline is the findings-list sentence for an anomaly: what deviated,
// riskiest class first, as many class phrases as fit the budget, then how many
// classes were left out, e.g. "New method Accounts.get · Egress to kafka · +3 more".
func AnomalyHeadline(deviated []repo.DeviationClass, evidence map[string]json.RawMessage) string {
	classes := append([]repo.DeviationClass(nil), deviated...)
	sort.SliceStable(classes, func(i, j int) bool {
		return risk.Catalog[classes[i]].Weight > risk.Catalog[classes[j]].Weight
	})

	const sep = " · "
	var parts []string
	length := 0
	for _, class := range classes {
		phrase := classHeadline(class, evidence[string(class)])
		added := utf8.RuneCountInString(phrase)
		if len(parts) > 0 {
			added += utf8.RuneCountInString(sep)
		}
		if len(parts) > 0 && length+added > headlineBudget {
			break
		}
		length += added
		parts = append(parts, phrase)
	}
	if rest := len(classes) - len(parts); rest > 0 {
		parts = append(parts, fmt.Sprintf("+%d more", rest))
	}
	return strings.Join(parts, sep)
}

func classHeadline(class repo.DeviationClass, evidence json.RawMessage) string {
	if h, ok := headlinerByClass()[class]; ok {
		if phrase := h.Headline(evidence); phrase != "" {
			return phrase
		}
	}
	return risk.ClassLabel(class)
}

var headlinerByClass = sync.OnceValue(func() map[repo.DeviationClass]Headliner {
	m := map[repo.DeviationClass]Headliner{}
	for _, s := range defaultScorers() {
		if h, ok := s.(Headliner); ok {
			m[s.Class()] = h
		}
	}
	return m
})

// headlineList names the first items after the prefix and counts the rest:
// "Egress to kafka, postgres +2". Empty when there are no items.
func headlineList(prefix string, items []string) string {
	items = slices.DeleteFunc(dedupe(items), func(s string) bool { return s == "" })
	if len(items) == 0 {
		return ""
	}
	shown := items[:min(len(items), headlineItems)]
	out := prefix + " " + strings.Join(shown, ", ")
	if rest := len(items) - len(shown); rest > 0 {
		out += fmt.Sprintf(" +%d", rest)
	}
	return out
}

// humanBytes renders a byte count compactly (B / KB / MB).
func humanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}
