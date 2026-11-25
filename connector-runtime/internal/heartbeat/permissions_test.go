package heartbeat

import (
	"encoding/json"
	"testing"
	"time"

	cloudconnectorsv1 "github.com/odigos-io/odigos/api/cloud-connectors/v1alpha1"
)

// permissionsWire is what connectors/base writes as api.PermissionReport; its test pins the same literal.
const permissionsWire = `{"principal":"arn:aws:iam::123456789012:role/OdigosConnectorRole","verified":true,"missing":["lambda:ListAliases"],"restricted":["iam:PassRole"],"optional":["iam:GetRole"],"extrasChecked":true,"extra":["s3:*"],"checkedAt":"2026-11-25T12:00:00Z"}`

func TestPermissionsWireFormat(t *testing.T) {
	var got cloudconnectorsv1.CloudConnectorPermissionsStatus
	if err := json.Unmarshal([]byte(permissionsWire), &got); err != nil {
		t.Fatal(err)
	}
	if got.Principal != "arn:aws:iam::123456789012:role/OdigosConnectorRole" || !got.Verified || !got.ExtrasChecked ||
		len(got.Missing) != 1 || len(got.Restricted) != 1 || len(got.Optional) != 1 || len(got.Extra) != 1 ||
		got.CheckedAt == nil || !got.CheckedAt.Time.Equal(time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("decoded %+v", got)
	}
}
