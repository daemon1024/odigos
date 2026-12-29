package apimap

import (
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

func FromInterrogationTriggerSettings(s repo.InterrogationTriggerSettings) apitypes.InterrogationTriggerSettings {
	out := apitypes.InterrogationTriggerSettings{
		Enabled:    s.Enabled,
		Namespaces: s.Namespaces,
		AlertNames: s.AlertNames,
		Changes:    fromInterrogationChanges(s.Changes),
	}
	if out.Namespaces == nil {
		out.Namespaces = []string{}
	}
	if !s.UpdatedAt.IsZero() {
		out.UpdatedAt = &s.UpdatedAt
	}
	return out
}
