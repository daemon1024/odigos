package api

import (
	"encoding/json"
	"testing"
	"time"
)

// connector-runtime decodes this exact literal into the OdigosCloudConnector status
// (connector-runtime/internal/heartbeat/permissions_test.go).
const permissionsWire = `{"principal":"arn:aws:iam::123456789012:role/OdigosConnectorRole","verified":true,"missing":["lambda:ListAliases"],"restricted":["iam:PassRole"],"optional":["iam:GetRole"],"extrasChecked":true,"extra":["s3:*"],"checkedAt":"2026-11-25T12:00:00Z"}`

func TestPermissionReportWireFormat(t *testing.T) {
	report := PermissionReport{
		Principal:     "arn:aws:iam::123456789012:role/OdigosConnectorRole",
		Verified:      true,
		Missing:       []string{"lambda:ListAliases"},
		Restricted:    []string{"iam:PassRole"},
		Optional:      []string{"iam:GetRole"},
		ExtrasChecked: true,
		Extra:         []string{"s3:*"},
		CheckedAt:     time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
	}
	got, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != permissionsWire {
		t.Fatalf("got %s\nwant %s", got, permissionsWire)
	}
}
