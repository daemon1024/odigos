package services

import (
	"context"
	"testing"

	"github.com/odigos-io/odigos/central-backend/internal/k8s"
	cloudv1 "github.com/odigos-io/odigos/api/cloud-connectors/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestCreateConnectorPersistsBootstrapRegion(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := cloudv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctrl := fake.NewClientBuilder().WithScheme(scheme).Build()
	svc := &CloudConnectorService{k8sClient: &k8s.Client{Ctrl: ctrl}, namespace: "odigos-central"}
	name, err := svc.CreateConnector(context.Background(), CreateConnectorParams{Provider: "aws", AccountID: "123456789012", BootstrapRegion: "eu-west-1"})
	if err != nil {
		t.Fatal(err)
	}
	var got cloudv1.OdigosCloudConnector
	if err := ctrl.Get(context.Background(), client.ObjectKey{Namespace: "odigos-central", Name: name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.BootstrapRegion != "eu-west-1" {
		t.Fatalf("persisted bootstrap region = %q", got.Spec.BootstrapRegion)
	}
}

// The delivery a client chose is persisted; a client that does not offer the choice keeps the existing one.
func TestCreateConnectorPersistsHeadersDelivery(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := cloudv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctrl := fake.NewClientBuilder().WithScheme(scheme).Build()
	svc := &CloudConnectorService{k8sClient: &k8s.Client{Ctrl: ctrl}, namespace: "odigos-central"}
	delivery := func(params CreateConnectorParams) string {
		params.Provider, params.AccountID = "aws", "123456789012"
		name, err := svc.CreateConnector(context.Background(), params)
		if err != nil {
			t.Fatal(err)
		}
		var got cloudv1.OdigosCloudConnector
		if err := ctrl.Get(context.Background(), client.ObjectKey{Namespace: "odigos-central", Name: name}, &got); err != nil {
			t.Fatal(err)
		}
		return got.Spec.DestinationHeaders.Delivery
	}
	if got := delivery(CreateConnectorParams{HeadersDelivery: "secret"}); got != "secret" {
		t.Fatalf("created with delivery %q, want secret", got)
	}
	if got := delivery(CreateConnectorParams{}); got != "secret" {
		t.Fatalf("an update without a delivery changed it to %q", got)
	}
	if got := delivery(CreateConnectorParams{HeadersDelivery: "environment"}); got != "environment" {
		t.Fatalf("an update choosing environment left %q", got)
	}
}
