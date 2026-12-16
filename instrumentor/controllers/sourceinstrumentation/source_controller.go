package sourceinstrumentation

import (
	"context"

	"k8s.io/apimachinery/pkg/runtime"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/odigos-io/odigos/api/k8sconsts"
	"github.com/odigos-io/odigos/api/odigos/v1alpha1"
	k8slogger "github.com/odigos-io/odigos/k8sutils/pkg/logger"
	sourceutils "github.com/odigos-io/odigos/k8sutils/pkg/source"
	k8sutils "github.com/odigos-io/odigos/k8sutils/pkg/utils"
)

type SourceReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

func (r *SourceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := k8slogger.FromContext(ctx)
	source := &v1alpha1.Source{}
	var err error
	err = r.Get(ctx, req.NamespacedName, source)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	logger.Info("Reconciling Source object", "name", req.Name, "namespace", req.Namespace, "workload-kind", source.Spec.Workload.Kind, "workload-name", source.Spec.Workload.Name)

	var result ctrl.Result
	if source.Spec.Workload.Kind == k8sconsts.WorkloadKindCluster {
		result, err = syncClusterWorkloads(ctx, r.Client, r.Scheme)
	} else if source.Spec.Workload.Kind == k8sconsts.WorkloadKindNamespace {
		result, err = syncNamespaceWorkloads(ctx, r.Client, r.Scheme, source.Spec.Workload.Namespace)
	} else if source.Spec.MatchWorkloadNameAsRegex {
		// For regex sources, sync all matching workloads
		result, err = syncRegexSourceWorkloads(ctx, r.Client, r.Scheme, source)
	} else {
		// Get the object referenced by the Source to check whether the workload is being actively instrumented.
		// The Source itself doesn't have enough information about the global state of this workload:
		// For example, a deleted Workload Source might still be covered by a Namespace Source.
		result, err = syncWorkload(ctx, r.Client, r.Scheme, source.Spec.Workload)
	}
	// We could get a non-error Requeue signal from the reconcile functions,
	// such as a conflict updating the instrumentationconfig status
	if !result.IsZero() || client.IgnoreNotFound(err) != nil {
		// either the result is non-zero, or we had a non-NotFound error
		// need to filter NotFound errors out
		return result, client.IgnoreNotFound(err)
	}

	if k8sutils.IsTerminating(source) {
		// Migration: Remove old finalizers if present, these will be removed
		if controllerutil.ContainsFinalizer(source, k8sconsts.StartLangDetectionFinalizer) {
			controllerutil.RemoveFinalizer(source, k8sconsts.StartLangDetectionFinalizer)
		}
		if controllerutil.ContainsFinalizer(source, k8sconsts.DeleteInstrumentationConfigFinalizer) {
			controllerutil.RemoveFinalizer(source, k8sconsts.DeleteInstrumentationConfigFinalizer)
		}
		if controllerutil.ContainsFinalizer(source, k8sconsts.SourceInstrumentationFinalizer) {
			controllerutil.RemoveFinalizer(source, k8sconsts.SourceInstrumentationFinalizer)
		}
		if err := r.Update(ctx, source); err != nil {
			return k8sutils.K8SUpdateErrorHandler(err)
		}
	}

	return ctrl.Result{}, nil
}

// clusterSourcesRequests maps a change of the effective config to the cluster Sources,
// because the namespaces they instrument depend on its ignoredNamespaces.
func (r *SourceReconciler) clusterSourcesRequests(ctx context.Context, _ client.Object) []reconcile.Request {
	clusterSources, err := sourceutils.ListClusterSources(ctx, r.Client)
	if err != nil {
		k8slogger.FromContext(ctx).Error(err, "Failed to list cluster Sources after the effective config changed")
		return nil
	}

	requests := make([]reconcile.Request, 0, len(clusterSources.Items))
	for i := range clusterSources.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&clusterSources.Items[i])})
	}
	return requests
}
