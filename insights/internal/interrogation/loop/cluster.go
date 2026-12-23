package loop

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"

	"github.com/odigos-io/odigos/insights/internal/interrogation/rules"
	"github.com/odigos-io/odigos/insights/internal/interrogation/store"
)

// InstrumentationConfig returns the workload's InstrumentationConfig, nil
// when the workload is not instrumented.
func (m *Manager) InstrumentationConfig(ctx context.Context, source store.SourceKey) (*odigosv1.InstrumentationConfig, error) {
	ic, err := instrumentationConfigForSource(ctx, m.Client, source)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return ic, err
}

// RunRules returns the rules of one run as the API server has them now.
func (m *Manager) RunRules(ctx context.Context, interrogationID string) ([]odigosv1.InstrumentationRule, error) {
	return rules.List(ctx, m.Direct, interrogationID)
}

// CreateRule creates a rule of a run.
func (m *Manager) CreateRule(ctx context.Context, r *odigosv1.InstrumentationRule) error {
	return rules.Create(ctx, m.Direct, r)
}

// SettleRules settles the rules of one run that are not settled yet, as how
// says: rules.Keep or rules.Disable.
func (m *Manager) SettleRules(ctx context.Context, interrogationID, how string) error {
	rs, err := m.RunRules(ctx, interrogationID)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(rs))
	for i := range rs {
		names = append(names, rs[i].Name)
	}
	_, err = rules.Settle(ctx, m.Direct, names, how)
	return err
}
