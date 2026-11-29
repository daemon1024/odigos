package agentenabled

import (
	"context"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/distros"
	"github.com/odigos-io/odigos/instrumentor/controllers/agentenabled/rollout"
	odgiosK8s "github.com/odigos-io/odigos/k8sutils/pkg/conditions"
	"github.com/odigos-io/odigos/k8sutils/pkg/utils"
	"github.com/odigos-io/odigos/status"
	ruleAddedToSourcesConfig "github.com/odigos-io/odigos/status/instrumentationrule/generated"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type InstrumentationRuleReconciler struct {
	client.Client
	DistrosProvider           *distros.Provider
	RolloutConcurrencyLimiter *rollout.RolloutConcurrencyLimiter
}

func (r *InstrumentationRuleReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	// This reconciler is fired everytime an instrumentation rule is created, deleted,
	// or has its spec changed. A rule that is no longer relevant for agent injection
	// should still be processed to potentially revert its original effects.

	// Load the rule before reconcileAll so status is updated from the same
	// object generation that drove source config reconciliation.
	rule := &odigosv1.InstrumentationRule{}
	err := r.Get(ctx, req.NamespacedName, rule)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		// Rule deleted: still reconcile sources so its config is removed.
		rule = nil
	}

	result, err := reconcileAll(ctx, r.Client, r.DistrosProvider, r.RolloutConcurrencyLimiter)
	if err != nil {
		return utils.K8SUpdateErrorHandler(err)
	}
	// Sync status even when reconcileAll asks to requeue (e.g. rollout wait):
	// InstrumentationConfigs are already updated before rollout requeue.
	if rule != nil {
		if syncErr := syncRuleAddedToSourcesConfig(ctx, r.Client, rule); syncErr != nil {
			return utils.K8SUpdateErrorHandler(syncErr)
		}
	}
	return result, nil
}

// syncRuleAddedToSourcesConfig sets AddedToSourcesConfig to added or
// removed-because-disabled.
func syncRuleAddedToSourcesConfig(ctx context.Context, c client.Client, rule *odigosv1.InstrumentationRule) error {
	if rule.Spec.Disabled {
		return setRuleAddedToSourcesConfigReason(ctx, c, rule, ruleAddedToSourcesConfig.AddedToSourcesConfigConfigRemovedDisabled)
	}
	return setRuleAddedToSourcesConfigReason(ctx, c, rule, ruleAddedToSourcesConfig.AddedToSourcesConfigConfigUpdated)
}

func setRuleAddedToSourcesConfigReason(ctx context.Context, c client.Client, rule *odigosv1.InstrumentationRule, reason status.Reason) error {
	message, _ := status.RenderMessage(reason, nil)
	return odgiosK8s.UpdateStatusConditions(ctx, c, rule, &rule.Status.Conditions,
		reason.K8sConditionStatus,
		ruleAddedToSourcesConfig.AddedToSourcesConfigType,
		reason.Name,
		message,
	)
}
