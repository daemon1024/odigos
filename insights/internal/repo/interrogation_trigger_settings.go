package repo

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	InterrogationTriggerSettingsID = 1

	MaxInterrogationTriggerNamespaces = 100
	MaxInterrogationTriggerAlertNames = 1024
)

// InterrogationTriggerSettings decide which alerts start interrogations.
type InterrogationTriggerSettings struct {
	Enabled bool
	// Namespaces are the namespaces whose workloads alerts may interrogate.
	Namespaces []string
	// AlertNames is an RE2 pattern the whole alertname must match.
	AlertNames string
	// Changes are the changes a run started by an alert may make.
	Changes   InterrogationChanges
	UpdatedAt time.Time
}

func (s InterrogationTriggerSettings) Validate() error {
	if len(s.Namespaces) > MaxInterrogationTriggerNamespaces {
		return fmt.Errorf("namespaces: at most %d", MaxInterrogationTriggerNamespaces)
	}
	for _, ns := range s.Namespaces {
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return fmt.Errorf("namespaces: %q: %s", ns, strings.Join(errs, "; "))
		}
	}
	if len(s.AlertNames) > MaxInterrogationTriggerAlertNames {
		return fmt.Errorf("alert_names: at most %d bytes", MaxInterrogationTriggerAlertNames)
	}
	if _, err := s.AlertNamesRegexp(); err != nil {
		return fmt.Errorf("alert_names: %w", err)
	}
	if s.Enabled && (len(s.Namespaces) == 0 || s.AlertNames == "") {
		return fmt.Errorf("enabled needs namespaces and alert_names")
	}
	return nil
}

// AlertNamesRegexp matches a whole alertname against AlertNames. Nil when
// AlertNames is empty.
func (s InterrogationTriggerSettings) AlertNamesRegexp() (*regexp.Regexp, error) {
	if s.AlertNames == "" {
		return nil, nil
	}
	// Compiled alone first: a pattern such as "A)|(?:B" would close the
	// anchoring group and match substrings.
	if _, err := regexp.Compile(s.AlertNames); err != nil {
		return nil, err
	}
	return regexp.Compile(`^(?:` + s.AlertNames + `)$`)
}
