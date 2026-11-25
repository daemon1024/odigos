package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	cloudconnectorsv1 "github.com/odigos-io/odigos/api/cloud-connectors/v1alpha1"

	"github.com/odigos-io/odigos/connector-runtime/internal/heartbeat"
	cpg "github.com/odigos-io/odigos/connectors/postgres"
)

func TestComputePhase(t *testing.T) {
	cases := []struct {
		name      string
		ready     bool
		hb        heartbeat.Snapshot
		stale     bool
		wantPhase cloudconnectorsv1.CloudConnectorPhase
	}{
		{"deployment not ready", false, heartbeat.Snapshot{}, false, cloudconnectorsv1.CloudConnectorPhaseStarting},
		{"ready, no heartbeat", true, heartbeat.Snapshot{}, false, cloudconnectorsv1.CloudConnectorPhaseStarting},
		{"ready, connected", true, heartbeat.Snapshot{Found: true, Status: cpg.HeartbeatStatusConnected}, false, cloudconnectorsv1.CloudConnectorPhaseConnected},
		{"ready, connected, permissions unverified", true, heartbeat.Snapshot{Found: true, Status: cpg.HeartbeatStatusConnected, Permissions: &cloudconnectorsv1.CloudConnectorPermissionsStatus{}}, false, cloudconnectorsv1.CloudConnectorPhaseConnected},
		{"ready, connected, missing permissions -> degraded", true, heartbeat.Snapshot{Found: true, Status: cpg.HeartbeatStatusConnected, Permissions: &cloudconnectorsv1.CloudConnectorPermissionsStatus{Verified: true, Missing: []string{"lambda:ListAliases"}}}, false, cloudconnectorsv1.CloudConnectorPhaseDegraded},
		{"ready, connected but stale -> degraded", true, heartbeat.Snapshot{Found: true, Status: cpg.HeartbeatStatusConnected}, true, cloudconnectorsv1.CloudConnectorPhaseDegraded},
		{"ready, degraded", true, heartbeat.Snapshot{Found: true, Status: cpg.HeartbeatStatusDegraded}, false, cloudconnectorsv1.CloudConnectorPhaseDegraded},
		{"ready, error", true, heartbeat.Snapshot{Found: true, Status: cpg.HeartbeatStatusError}, false, cloudconnectorsv1.CloudConnectorPhaseError},
		{"ready, unknown status", true, heartbeat.Snapshot{Found: true, Status: "Bogus"}, false, cloudconnectorsv1.CloudConnectorPhaseStarting},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := computePhase(tc.ready, tc.hb, tc.stale); got != tc.wantPhase {
				t.Errorf("computePhase = %q, want %q", got, tc.wantPhase)
			}
		})
	}
}

func TestPermissionsCondition(t *testing.T) {
	cases := []struct {
		name       string
		in         *cloudconnectorsv1.CloudConnectorPermissionsStatus
		wantStatus metav1.ConditionStatus
		wantReason string
	}{
		{"not reported", nil, metav1.ConditionUnknown, "AwaitingPermissionCheck"},
		{"missing", &cloudconnectorsv1.CloudConnectorPermissionsStatus{Verified: true, Principal: "arn:aws:iam::1:role/r", Missing: []string{"lambda:ListAliases"}}, metav1.ConditionFalse, "MissingPermissions"},
		{"unverified", &cloudconnectorsv1.CloudConnectorPermissionsStatus{Message: "allow iam:SimulatePrincipalPolicy"}, metav1.ConditionUnknown, "PermissionsUnverified"},
		{"granted", &cloudconnectorsv1.CloudConnectorPermissionsStatus{Verified: true, Extra: []string{"s3:*"}}, metav1.ConditionTrue, "RequiredPermissionsGranted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := permissionsCondition(tc.in, 3)
			if got.Type != condPermissions || got.Status != tc.wantStatus || got.Reason != tc.wantReason || got.ObservedGeneration != 3 || got.Message == "" {
				t.Fatalf("permissionsCondition() = %+v", got)
			}
		})
	}
}
