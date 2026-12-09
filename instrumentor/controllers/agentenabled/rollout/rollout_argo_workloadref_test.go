package rollout_test

import (
	"testing"

	argorolloutsv1alpha1 "github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1alpha1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/instrumentor/controllers/agentenabled/rollout"
	"github.com/odigos-io/odigos/instrumentor/internal/testutil"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// newMockArgoRolloutWithWorkloadRef creates a stable Argo Rollout that takes its pod template and selector
// from a Deployment through spec.workloadRef, so its own spec.selector and spec.template are empty.
func newMockArgoRolloutWithWorkloadRef(ns *corev1.Namespace, name, deploymentName string) *argorolloutsv1alpha1.Rollout {
	return &argorolloutsv1alpha1.Rollout{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  ns.Name,
			Generation: 1,
		},
		Spec: argorolloutsv1alpha1.RolloutSpec{
			WorkloadRef: &argorolloutsv1alpha1.ObjectRef{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       deploymentName,
			},
		},
		Status: argorolloutsv1alpha1.RolloutStatus{
			ObservedGeneration: "1",
		},
	}
}

func Test_Rollout_ArgoRolloutWorkloadRef_ICNil_HasAgents_Restarts(t *testing.T) {
	s := newTestSetup()
	deployment := testutil.NewMockTestDeployment(s.ns, "test-deployment")
	argoRollout := newMockArgoRolloutWithWorkloadRef(s.ns, "test-rollout", deployment.Name)
	pw := k8sconsts.PodWorkload{Name: argoRollout.Name, Namespace: argoRollout.Namespace, Kind: k8sconsts.WorkloadKindArgoRollout}

	podLabels := map[string]string{k8sconsts.OdigosAgentsMetaHashLabel: "abc123"}
	for k, v := range deployment.Spec.Selector.MatchLabels {
		podLabels[k] = v
	}
	instrumentedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pod", Namespace: s.ns.Name, Labels: podLabels},
	}

	fakeClient := s.newFakeClient(deployment, argoRollout, instrumentedPod)
	var ic *odigosv1alpha1.InstrumentationConfig

	rolloutResult, err := rollout.Do(s.ctx, fakeClient, ic, pw, s.conf, s.distroProvider, newRolloutConcurrencyLimiterNoLimit())

	assertNoStatusChange(t, rolloutResult, err)
	var updatedRollout argorolloutsv1alpha1.Rollout
	err = fakeClient.Get(s.ctx, client.ObjectKey{Name: argoRollout.Name, Namespace: argoRollout.Namespace}, &updatedRollout)
	assert.NoError(t, err)
	assert.NotNil(t, updatedRollout.Spec.RestartAt, "expected restartAt to be set for Argo Rollout")
	// the selector and template resolved from the Deployment must never be written back to the Rollout
	assert.Nil(t, updatedRollout.Spec.Selector)
	assert.Empty(t, updatedRollout.Spec.Template.Spec.Containers)
}

func Test_TriggeredRollout_ArgoRolloutWorkloadRef(t *testing.T) {
	s := newTestSetup()
	deployment := testutil.NewMockTestDeployment(s.ns, "test-deployment")
	argoRollout := newMockArgoRolloutWithWorkloadRef(s.ns, "test-rollout", deployment.Name)
	ic := mockICRolloutRequiredDistro(testutil.NewMockInstrumentationConfig(argoRollout))
	ic.Spec.AgentInjectionEnabled = true
	pw := k8sconsts.PodWorkload{Name: argoRollout.Name, Namespace: argoRollout.Namespace, Kind: k8sconsts.WorkloadKindArgoRollout}

	fakeClient := s.newFakeClient(deployment, argoRollout)

	rolloutResult, err := rollout.Do(s.ctx, fakeClient, ic, pw, s.conf, s.distroProvider, newRolloutConcurrencyLimiterNoLimit())

	assertTriggeredRolloutWithRequeue(t, rolloutResult, err)
	assert.Equal(t, string(odigosv1alpha1.WorkloadRolloutReasonTriggeredSuccessfully), ic.Status.Conditions[0].Reason)
	var updatedRollout argorolloutsv1alpha1.Rollout
	err = fakeClient.Get(s.ctx, client.ObjectKey{Name: argoRollout.Name, Namespace: argoRollout.Namespace}, &updatedRollout)
	assert.NoError(t, err)
	assert.NotNil(t, updatedRollout.Spec.RestartAt, "expected restartAt to be set for Argo Rollout")
}

func Test_ArgoRolloutWorkloadRef_MissingDeployment_DoesNotPanic(t *testing.T) {
	s := newTestSetup()
	argoRollout := newMockArgoRolloutWithWorkloadRef(s.ns, "test-rollout", "missing-deployment")
	pw := k8sconsts.PodWorkload{Name: argoRollout.Name, Namespace: argoRollout.Namespace, Kind: k8sconsts.WorkloadKindArgoRollout}

	fakeClient := s.newFakeClient(argoRollout)
	var ic *odigosv1alpha1.InstrumentationConfig

	assert.NotPanics(t, func() {
		_, err := rollout.Do(s.ctx, fakeClient, ic, pw, s.conf, s.distroProvider, newRolloutConcurrencyLimiterNoLimit())
		assert.Error(t, err)
	})
	assert.NotPanics(t, func() {
		_, err := rollout.WorkloadHasNonInstrumentedPodInBackoff(s.ctx, fakeClient, argoRollout)
		assert.Error(t, err)
	})
}
