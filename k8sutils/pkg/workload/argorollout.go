package workload

import (
	"context"
	"fmt"

	argorolloutsv1alpha1 "github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ResolveWorkloadRef fills, in memory only, the pod template and selector of an Argo Rollout
// that takes them from another workload through spec.workloadRef.
// Such a Rollout has an empty spec.template and usually no spec.selector in the API server,
// and Argo itself resolves them the same way before acting on the Rollout.
// Objects of any other kind, and Rollouts without workloadRef, are left as they are.
//
// Only a Deployment reference is resolved: it is the common case, and instrumentor already caches Deployments.
// Argo also accepts ReplicaSet and PodTemplate references; those Rollouts are left unresolved.
//
// A missing referenced Deployment is not an error: the Rollout is left unresolved, as Argo cannot run it either.
//
// The resolved fields are excluded from the Rollout's JSON (see RolloutSpec.MarshalJSON),
// so they are never written back to the API server.
func ResolveWorkloadRef(ctx context.Context, c client.Reader, obj client.Object) error {
	rollout, ok := obj.(*argorolloutsv1alpha1.Rollout)
	if !ok || rollout.Spec.WorkloadRef == nil {
		return nil
	}

	ref := rollout.Spec.WorkloadRef
	gvk := schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind)
	if gvk.Group != appsv1.GroupName || gvk.Kind != "Deployment" {
		return nil
	}

	var deployment appsv1.Deployment
	if err := c.Get(ctx, client.ObjectKey{Namespace: rollout.Namespace, Name: ref.Name}, &deployment); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to get deployment %s referenced by argo rollout %s/%s: %w", ref.Name, rollout.Namespace, rollout.Name, err)
	}

	if rollout.Spec.EmptyTemplate() && len(rollout.Spec.Template.Spec.Containers) == 0 {
		rollout.Spec.SetResolvedTemplate(deployment.Spec.Template)
	}
	if rollout.Spec.Selector == nil && deployment.Spec.Selector != nil {
		rollout.Spec.SetResolvedSelector(deployment.Spec.Selector.DeepCopy())
	}
	return nil
}
