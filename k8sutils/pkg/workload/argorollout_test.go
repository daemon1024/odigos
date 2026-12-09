package workload

import (
	"context"
	"encoding/json"
	"testing"

	argorolloutsv1alpha1 "github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newRolloutTestScheme(t *testing.T) *runtime.Scheme {
	s := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(s))
	require.NoError(t, argorolloutsv1alpha1.AddToScheme(s))
	return s
}

func newWorkloadRefRollout(kind, apiVersion string) *argorolloutsv1alpha1.Rollout {
	return &argorolloutsv1alpha1.Rollout{
		ObjectMeta: metav1.ObjectMeta{Name: "card-broker", Namespace: "payments"},
		Spec: argorolloutsv1alpha1.RolloutSpec{
			WorkloadRef: &argorolloutsv1alpha1.ObjectRef{APIVersion: apiVersion, Kind: kind, Name: "card-broker"},
		},
	}
}

func TestResolveWorkloadRef_Deployment(t *testing.T) {
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "card-broker", Namespace: "payments"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "card-broker"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "card-broker"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "card-broker"}, {Name: "linkerd-proxy"}}},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(newRolloutTestScheme(t)).WithObjects(deployment).Build()
	rollout := newWorkloadRefRollout("Deployment", "apps/v1")

	require.NoError(t, ResolveWorkloadRef(context.Background(), c, rollout))

	w, err := ObjectToWorkload(rollout)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"app": "card-broker"}, w.LabelSelector().MatchLabels)
	assert.Len(t, w.PodSpec().Containers, 2)

	// resolved fields must not be serialized, so they can never be written back to the API server
	data, err := json.Marshal(rollout)
	require.NoError(t, err)
	var roundTrip argorolloutsv1alpha1.Rollout
	require.NoError(t, json.Unmarshal(data, &roundTrip))
	assert.Nil(t, roundTrip.Spec.Selector)
	assert.Empty(t, roundTrip.Spec.Template.Spec.Containers)
}

func TestResolveWorkloadRef_KeepsOwnSelector(t *testing.T) {
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "card-broker", Namespace: "payments"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "from-deployment"}},
		},
	}
	c := fake.NewClientBuilder().WithScheme(newRolloutTestScheme(t)).WithObjects(deployment).Build()
	rollout := newWorkloadRefRollout("Deployment", "apps/v1")
	rollout.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "from-rollout"}}

	require.NoError(t, ResolveWorkloadRef(context.Background(), c, rollout))
	assert.Equal(t, "from-rollout", rollout.Spec.Selector.MatchLabels["app"])
}

func TestResolveWorkloadRef_MissingOrUnsupported(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newRolloutTestScheme(t)).Build()

	missing := newWorkloadRefRollout("Deployment", "apps/v1")
	require.NoError(t, ResolveWorkloadRef(context.Background(), c, missing))
	assert.Nil(t, missing.Spec.Selector)

	podTemplate := newWorkloadRefRollout("PodTemplate", "v1")
	require.NoError(t, ResolveWorkloadRef(context.Background(), c, podTemplate))
	assert.Nil(t, podTemplate.Spec.Selector)

	require.NoError(t, ResolveWorkloadRef(context.Background(), c, &appsv1.Deployment{}))
}
