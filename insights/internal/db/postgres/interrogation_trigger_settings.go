package postgres

import (
	"context"
	"fmt"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

func (r *Repo) GetInterrogationTriggerSettings(ctx context.Context) (repo.InterrogationTriggerSettings, error) {
	s, _, err := queryRow(ctx, r.pool, "get interrogation trigger settings",
		`SELECT enabled, namespaces, alert_names, changes, updated_at FROM interrogation_trigger_settings WHERE id = $1`,
		scanInterrogationTriggerSettings, int16(repo.InterrogationTriggerSettingsID))
	return s, err
}

// UpsertInterrogationTriggerSettings stores s and returns it as stored.
func (r *Repo) UpsertInterrogationTriggerSettings(ctx context.Context, s repo.InterrogationTriggerSettings) (repo.InterrogationTriggerSettings, error) {
	if err := s.Validate(); err != nil {
		return repo.InterrogationTriggerSettings{}, err
	}
	if s.Namespaces == nil {
		s.Namespaces = []string{}
	}
	out, _, err := queryRow(ctx, r.pool, "upsert interrogation trigger settings",
		`INSERT INTO interrogation_trigger_settings (id, enabled, namespaces, alert_names, changes, updated_at)
		 VALUES ($1, $2, $3, $4, $5, now())
		 ON CONFLICT (id) DO UPDATE SET
			enabled = EXCLUDED.enabled, namespaces = EXCLUDED.namespaces, alert_names = EXCLUDED.alert_names,
			changes = EXCLUDED.changes, updated_at = EXCLUDED.updated_at
		 RETURNING enabled, namespaces, alert_names, changes, updated_at`,
		scanInterrogationTriggerSettings,
		int16(repo.InterrogationTriggerSettingsID), s.Enabled, s.Namespaces, s.AlertNames, s.Changes)
	if err != nil {
		return repo.InterrogationTriggerSettings{}, fmt.Errorf("upsert interrogation trigger settings: %w", err)
	}
	return out, nil
}

func scanInterrogationTriggerSettings(s rowScanner) (repo.InterrogationTriggerSettings, error) {
	var out repo.InterrogationTriggerSettings
	err := s.Scan(&out.Enabled, &out.Namespaces, &out.AlertNames, &out.Changes, &out.UpdatedAt)
	return out, err
}
