package awsprovider

import (
	"context"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/iam"

	baseapi "github.com/odigos-io/odigos/connectors/base/api"
	"github.com/odigos-io/odigos/connectors/providers/aws/pkg/iampermissions"
)

const permissionCheckTimeout = 2 * time.Minute

// PermissionReport implements base.PermissionReporter.
func (p *Provider) PermissionReport() (baseapi.PermissionReport, bool) {
	report := p.permissions.Load()
	if report == nil {
		return baseapi.PermissionReport{}, false
	}
	return *report, true
}

// checkPermissions compares the connector identity's IAM permissions with what its capabilities
// require and keeps the result for the heartbeat. It runs once per process, so every upgrade and
// capability change (both restart the pod) re-checks. It never fails startup: a connector that
// cannot check still runs.
func (p *Provider) checkPermissions(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, permissionCheckTimeout)
	defer cancel()
	report := p.runPermissionCheck(ctx)
	report.CheckedAt = time.Now().UTC().Truncate(time.Second)
	p.permissions.Store(&report)

	switch {
	case len(report.Missing) > 0:
		awslog.Warn("connector IAM identity is missing required permissions; add them to its policy",
			"principal", report.Principal, "missing", report.Missing, "restricted", report.Restricted)
	case !report.Verified:
		awslog.Warn("connector IAM permissions were not verified", "principal", report.Principal, "reason", report.Message)
	default:
		awslog.Info("connector IAM permissions verified", "principal", report.Principal, "restricted", report.Restricted)
	}
	if len(report.Optional) > 0 {
		awslog.Info("connector IAM identity lacks permissions used only by opt-in features", "principal", report.Principal, "optional", report.Optional)
	}
	if report.ExtrasChecked && (len(report.Extra) > 0 || len(report.Broad) > 0) {
		awslog.Info("connector IAM identity grants permissions no enabled capability requires",
			"principal", report.Principal, "extra", report.Extra, "broad", report.Broad)
	}
}

func (p *Provider) runPermissionCheck(ctx context.Context) baseapi.PermissionReport {
	principal, roleName, err := iampermissions.PrincipalARN(p.cfg.Credentials.RoleARN, p.cache.CallerARN())
	if err != nil {
		return baseapi.PermissionReport{Message: "cannot verify IAM permissions: " + err.Error()}
	}
	cfg, err := p.cache.BootstrapConfig(ctx)
	if err != nil {
		return baseapi.PermissionReport{Principal: principal, Message: "cannot verify IAM permissions: " + err.Error()}
	}
	s := p.Spec()
	result, err := iampermissions.Check(ctx, iam.NewFromConfig(cfg), principal, roleName,
		s.RequiredPermissions(p.cfg.Capabilities), s.OptionalPermissions(p.cfg.Capabilities))
	if err != nil {
		return baseapi.PermissionReport{Principal: principal, Message: "IAM permission check failed: " + err.Error()}
	}
	var notes []string
	for _, note := range []string{result.Reason, result.ExtrasReason} {
		if note != "" {
			notes = append(notes, note)
		}
	}
	return baseapi.PermissionReport{
		Principal:     result.Principal,
		Verified:      result.Verified,
		Message:       strings.Join(notes, "; "),
		Missing:       result.Missing,
		Restricted:    result.Restricted,
		Optional:      result.Optional,
		ExtrasChecked: result.ExtrasChecked,
		Extra:         result.Extra,
		Broad:         result.Broad,
	}
}
