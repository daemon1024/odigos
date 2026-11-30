/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/odigos-io/odigos/cli/pkg/kube"
	"github.com/odigos-io/odigos/common/consts"
	operatorv1alpha1 "github.com/odigos-io/odigos/operator/api/v1alpha1"
)

const ownershipTestNamespace = "odigos-operator-system"

func ownershipScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := operatorv1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("add operator scheme: %v", err)
	}
	return s
}

func odigosResource(name string) *operatorv1alpha1.Odigos {
	return &operatorv1alpha1.Odigos{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  ownershipTestNamespace,
			Generation: 1,
		},
	}
}

func newOwnershipReconciler(t *testing.T, objects ...client.Object) *OdigosReconciler {
	t.Helper()
	s := ownershipScheme(t)
	c := fake.NewClientBuilder().
		WithScheme(s).
		WithObjects(objects...).
		WithStatusSubresource(&operatorv1alpha1.Odigos{}).
		Build()
	return &OdigosReconciler{Client: c, Scheme: s}
}

// A second Odigos resource is rejected because the first one owns the
// installation. It installs nothing, so it must not be given the finalizer that
// turns its deletion into an uninstall of the installation it does not own.
func TestInstall_RejectedResourceDoesNotTakeTheFinalizer(t *testing.T) {
	ctx := context.Background()
	owner := odigosResource("odigos-sample")
	duplicate := odigosResource("odigos")
	r := newOwnershipReconciler(t, owner, duplicate)

	if _, err := r.install(ctx, nil, duplicate, duplicate.DeepCopy()); err != nil {
		t.Fatalf("install: %v", err)
	}

	stored := &operatorv1alpha1.Odigos{}
	if err := r.Get(ctx, types.NamespacedName{Name: "odigos", Namespace: ownershipTestNamespace}, stored); err != nil {
		t.Fatalf("get duplicate: %v", err)
	}
	cond := meta.FindStatusCondition(stored.Status.Conditions, odigosInstalledCondition)
	if cond == nil || cond.Reason != alreadyInstalledReason {
		t.Fatalf("condition = %+v, want %s", cond, alreadyInstalledReason)
	}
	if controllerutil.ContainsFinalizer(stored, operatorFinalizer) {
		t.Fatalf("rejected resource holds %q: deleting it would uninstall the release owned by %q",
			operatorFinalizer, owner.GetName())
	}
}

// The resource that installed Odigos holds the finalizer. Reconciling it while a
// duplicate exists (an operator restart reconciles every resource) must not
// mark it AlreadyInstalled: that would block its upgrades and make its deletion
// skip the Helm uninstall.
func TestInstall_OwnerIsNotRejectedWhileADuplicateExists(t *testing.T) {
	ctx := context.Background()
	// With no version install() stops right after the ownership check, before
	// it needs a cluster.
	t.Setenv(consts.OdigosVersionEnvVarName, "")
	owner := odigosResource("odigos-sample")
	owner.Finalizers = []string{operatorFinalizer}
	duplicate := odigosResource("odigos")
	r := newOwnershipReconciler(t, owner, duplicate)

	if _, err := r.install(ctx, nil, owner, owner.DeepCopy()); err != nil {
		t.Fatalf("install: %v", err)
	}

	stored := &operatorv1alpha1.Odigos{}
	if err := r.Get(ctx, types.NamespacedName{Name: "odigos-sample", Namespace: ownershipTestNamespace}, stored); err != nil {
		t.Fatalf("get owner: %v", err)
	}
	cond := meta.FindStatusCondition(stored.Status.Conditions, odigosInstalledCondition)
	if cond == nil || cond.Reason != "InvalidOdigosVersion" {
		t.Fatalf("condition = %+v, want the owner to pass the ownership check and stop at InvalidOdigosVersion", cond)
	}
	if rejectedAsAlreadyInstalled(stored) {
		t.Fatalf("owner rejected because of duplicate %q: deleting it would skip the Helm uninstall", duplicate.GetName())
	}
}

// A duplicate from an operator version that took the finalizer before the
// ownership check holds the finalizer too. It is told apart from the owner by
// its AlreadyInstalled mark and stays rejected.
func TestInstall_RejectedResourceHoldingTheFinalizerStaysRejected(t *testing.T) {
	ctx := context.Background()
	t.Setenv(consts.OdigosVersionEnvVarName, "")
	owner := odigosResource("odigos-sample")
	owner.Finalizers = []string{operatorFinalizer}
	duplicate := odigosResource("odigos")
	duplicate.Finalizers = []string{operatorFinalizer}
	meta.SetStatusCondition(&duplicate.Status.Conditions, metav1.Condition{
		Type:               odigosInstalledCondition,
		Status:             metav1.ConditionFalse,
		Reason:             alreadyInstalledReason,
		Message:            "odigos is already installed in namespace " + ownershipTestNamespace,
		ObservedGeneration: 1,
	})
	r := newOwnershipReconciler(t, owner, duplicate)

	if _, err := r.install(ctx, nil, duplicate, duplicate.DeepCopy()); err != nil {
		t.Fatalf("install: %v", err)
	}

	stored := &operatorv1alpha1.Odigos{}
	if err := r.Get(ctx, types.NamespacedName{Name: "odigos", Namespace: ownershipTestNamespace}, stored); err != nil {
		t.Fatalf("get duplicate: %v", err)
	}
	if !rejectedAsAlreadyInstalled(stored) {
		t.Fatalf("duplicate passed the ownership check, it would install over the release owned by %q", owner.GetName())
	}
}

// Deleting a rejected resource that still carries the finalizer (written by an
// operator version that took it before the ownership check) must release the
// finalizer without running the Helm uninstall.
func TestUninstall_RejectedResourceDoesNotUninstallTheRelease(t *testing.T) {
	ctx := context.Background()
	owner := odigosResource("odigos-sample")

	now := metav1.NewTime(time.Now())
	duplicate := odigosResource("odigos")
	duplicate.Finalizers = []string{operatorFinalizer}
	duplicate.DeletionTimestamp = &now
	meta.SetStatusCondition(&duplicate.Status.Conditions, metav1.Condition{
		Type:               odigosInstalledCondition,
		Status:             metav1.ConditionFalse,
		Reason:             alreadyInstalledReason,
		Message:            "odigos is already installed in namespace " + ownershipTestNamespace,
		ObservedGeneration: 1,
	})

	r := newOwnershipReconciler(t, owner, duplicate)

	// An unreachable API server: reaching Helm at all fails the test, which is
	// exactly what must not happen for a resource that installed nothing.
	unreachable := &kube.Client{Config: &rest.Config{Host: "http://127.0.0.1:1"}}

	if _, err := r.uninstall(ctx, unreachable, duplicate, duplicate.DeepCopy()); err != nil {
		t.Fatalf("uninstall ran against the release owned by %q: %v", owner.GetName(), err)
	}
	if controllerutil.ContainsFinalizer(duplicate, operatorFinalizer) {
		t.Fatalf("finalizer %q not released, the resource stays in Terminating", operatorFinalizer)
	}
}

// The resource that did install Odigos still uninstalls on deletion.
func TestUninstall_OwnerStillUninstallsTheRelease(t *testing.T) {
	ctx := context.Background()
	now := metav1.NewTime(time.Now())
	owner := odigosResource("odigos-sample")
	owner.Finalizers = []string{operatorFinalizer}
	owner.DeletionTimestamp = &now
	meta.SetStatusCondition(&owner.Status.Conditions, metav1.Condition{
		Type:               odigosInstalledCondition,
		Status:             metav1.ConditionTrue,
		Reason:             "OdigosComponentsInstalled",
		Message:            "All Odigos components successfully installed via Helm",
		ObservedGeneration: 1,
	})

	r := newOwnershipReconciler(t, owner)
	unreachable := &kube.Client{Config: &rest.Config{Host: "http://127.0.0.1:1"}}

	if _, err := r.uninstall(ctx, unreachable, owner, owner.DeepCopy()); err == nil {
		t.Fatal("owner deletion skipped the Helm uninstall")
	}
	if !controllerutil.ContainsFinalizer(owner, operatorFinalizer) {
		t.Fatal("finalizer released even though the uninstall failed")
	}
}
