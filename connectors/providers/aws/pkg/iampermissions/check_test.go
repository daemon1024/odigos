package iampermissions

import (
	"context"
	"net/url"
	"reflect"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/smithy-go"
)

const roleARN = "arn:aws:iam::123456789012:role/odigos/OdigosConnectorRole"

type fakeIAM struct {
	allowed     map[string]bool
	simulateErr error
	readErr     error
	inline      map[string]string
	attached    map[string]string
	simulated   *iam.SimulatePrincipalPolicyInput
}

func (f *fakeIAM) SimulatePrincipalPolicy(_ context.Context, in *iam.SimulatePrincipalPolicyInput, _ ...func(*iam.Options)) (*iam.SimulatePrincipalPolicyOutput, error) {
	if f.simulateErr != nil {
		return nil, f.simulateErr
	}
	f.simulated = in
	out := &iam.SimulatePrincipalPolicyOutput{}
	for _, action := range in.ActionNames {
		decision := iamtypes.PolicyEvaluationDecisionTypeImplicitDeny
		if f.allowed[action] {
			decision = iamtypes.PolicyEvaluationDecisionTypeAllowed
		}
		out.EvaluationResults = append(out.EvaluationResults, iamtypes.EvaluationResult{EvalActionName: aws.String(action), EvalDecision: decision})
	}
	return out, nil
}

func (f *fakeIAM) ListRolePolicies(context.Context, *iam.ListRolePoliciesInput, ...func(*iam.Options)) (*iam.ListRolePoliciesOutput, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	out := &iam.ListRolePoliciesOutput{}
	for name := range f.inline {
		out.PolicyNames = append(out.PolicyNames, name)
	}
	return out, nil
}

func (f *fakeIAM) GetRolePolicy(_ context.Context, in *iam.GetRolePolicyInput, _ ...func(*iam.Options)) (*iam.GetRolePolicyOutput, error) {
	return &iam.GetRolePolicyOutput{PolicyDocument: aws.String(url.QueryEscape(f.inline[aws.ToString(in.PolicyName)]))}, nil
}

func (f *fakeIAM) ListAttachedRolePolicies(context.Context, *iam.ListAttachedRolePoliciesInput, ...func(*iam.Options)) (*iam.ListAttachedRolePoliciesOutput, error) {
	out := &iam.ListAttachedRolePoliciesOutput{}
	for arn := range f.attached {
		out.AttachedPolicies = append(out.AttachedPolicies, iamtypes.AttachedPolicy{PolicyArn: aws.String(arn)})
	}
	return out, nil
}

func (f *fakeIAM) GetPolicy(_ context.Context, in *iam.GetPolicyInput, _ ...func(*iam.Options)) (*iam.GetPolicyOutput, error) {
	return &iam.GetPolicyOutput{Policy: &iamtypes.Policy{Arn: in.PolicyArn, DefaultVersionId: aws.String("v1")}}, nil
}

func (f *fakeIAM) GetPolicyVersion(_ context.Context, in *iam.GetPolicyVersionInput, _ ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error) {
	return &iam.GetPolicyVersionOutput{PolicyVersion: &iamtypes.PolicyVersion{Document: aws.String(url.QueryEscape(f.attached[aws.ToString(in.PolicyArn)]))}}, nil
}

func accessDenied() error {
	return &smithy.GenericAPIError{Code: "AccessDenied", Message: "not authorized"}
}

func allow(actions ...string) map[string]bool {
	out := map[string]bool{}
	for _, a := range actions {
		out[a] = true
	}
	return out
}

func TestCheckAllAllowed(t *testing.T) {
	required := []string{"lambda:ListFunctions", "lambda:ListAliases"}
	api := &fakeIAM{
		allowed: allow(required...),
		inline:  map[string]string{"odigos": `{"Statement":[{"Effect":"Allow","Action":["lambda:ListFunctions","lambda:ListAliases"],"Resource":"*"}]}`},
	}
	report, err := Check(context.Background(), api, roleARN, "OdigosConnectorRole", required, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Verified || !report.ExtrasChecked || len(report.Missing) != 0 || len(report.Extra) != 0 || len(report.Broad) != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if aws.ToString(api.simulated.PolicySourceArn) != roleARN || len(api.simulated.ContextEntries) == 0 {
		t.Fatalf("simulation input: %+v", api.simulated)
	}
}

func TestCheckTrustsItsOwnSimulatePermission(t *testing.T) {
	// Scoped to the principal's ARN, the permission is denied on "*" yet the call that checks it succeeded.
	required := []string{"iam:SimulatePrincipalPolicy", "lambda:ListAliases"}
	api := &fakeIAM{allowed: allow("lambda:ListAliases")}
	report, err := Check(context.Background(), api, roleARN, "OdigosConnectorRole", required, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Missing) != 0 {
		t.Fatalf("missing = %v, want none", report.Missing)
	}
}

func TestCheckReportsMissingAndExtra(t *testing.T) {
	required := []string{"lambda:ListFunctions", "lambda:ListAliases", "iam:PassRole", "s3:GetObject", "iam:GetRole", "iam:AttachRolePolicy"}
	optional := []string{"iam:GetRole", "iam:AttachRolePolicy"}
	api := &fakeIAM{
		allowed: allow("lambda:ListFunctions"),
		inline: map[string]string{"odigos": `{"Statement":[
			{"Effect":"Allow","Action":["lambda:ListFunctions","lambda:Invoke*"],"Resource":"*"},
			{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::artifacts/*"}
		]}`},
		attached: map[string]string{"arn:aws:iam::aws:policy/ReadOnly": `{"Statement":{"Effect":"Allow","Action":"lambda:List*","Resource":"*"}}`},
	}
	report, err := Check(context.Background(), api, roleARN, "OdigosConnectorRole", required, optional)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"lambda:ListAliases"}; !reflect.DeepEqual(report.Missing, want) {
		t.Fatalf("missing = %v, want %v", report.Missing, want)
	}
	// Optional wins over resource scoping: iam:AttachRolePolicy is both.
	if want := []string{"iam:AttachRolePolicy", "iam:GetRole"}; !reflect.DeepEqual(report.Optional, want) {
		t.Fatalf("optional = %v, want %v", report.Optional, want)
	}
	// PassRole is scoped by the setup policy; s3:GetObject is granted only on specific objects.
	if want := []string{"iam:PassRole", "s3:GetObject"}; !reflect.DeepEqual(report.Restricted, want) {
		t.Fatalf("restricted = %v, want %v", report.Restricted, want)
	}
	if want := []string{"lambda:Invoke*"}; !reflect.DeepEqual(report.Extra, want) {
		t.Fatalf("extra = %v, want %v", report.Extra, want)
	}
	if want := []string{"lambda:List*"}; !reflect.DeepEqual(report.Broad, want) {
		t.Fatalf("broad = %v, want %v", report.Broad, want)
	}
}

func TestCheckWithoutSimulatePermission(t *testing.T) {
	api := &fakeIAM{simulateErr: accessDenied(), readErr: accessDenied()}
	report, err := Check(context.Background(), api, roleARN, "OdigosConnectorRole", []string{"lambda:ListFunctions"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if report.Verified || report.Reason == "" || report.ExtrasChecked || report.ExtrasReason == "" || len(report.Missing) != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestCheckSurfacesOtherErrors(t *testing.T) {
	api := &fakeIAM{simulateErr: &smithy.GenericAPIError{Code: "Throttling"}}
	if _, err := Check(context.Background(), api, roleARN, "OdigosConnectorRole", []string{"lambda:ListFunctions"}, nil); err == nil {
		t.Fatal("expected an error for a non-permission failure")
	}
}

func TestNotActionCountsAsExtra(t *testing.T) {
	grants, err := parseGrants(url.QueryEscape(`{"Statement":[{"Effect":"Allow","NotAction":"iam:*","Resource":"*"},{"Effect":"Deny","Action":"*","Resource":"*"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	extra, broad := extras(grants, []string{"lambda:ListFunctions"})
	if len(extra) != 0 || !reflect.DeepEqual(broad, []string{"*"}) {
		t.Fatalf("extra = %v, broad = %v", extra, broad)
	}
}

func TestPrincipalARN(t *testing.T) {
	tests := []struct {
		name, configured, caller, wantPrincipal, wantRole string
		wantErr                                           bool
	}{
		{name: "configured role keeps its path", configured: roleARN, caller: "arn:aws:sts::123456789012:assumed-role/OdigosConnectorRole/s", wantPrincipal: roleARN, wantRole: "OdigosConnectorRole"},
		{name: "assumed role", caller: "arn:aws:sts::123456789012:assumed-role/OdigosConnectorRole/s", wantPrincipal: "arn:aws:iam::123456789012:role/OdigosConnectorRole", wantRole: "OdigosConnectorRole"},
		{name: "gov partition", caller: "arn:aws-us-gov:sts::123456789012:assumed-role/R/s", wantPrincipal: "arn:aws-us-gov:iam::123456789012:role/R", wantRole: "R"},
		{name: "user", caller: "arn:aws:iam::123456789012:user/odigos", wantPrincipal: "arn:aws:iam::123456789012:user/odigos"},
		{name: "root is not checked", caller: "arn:aws:iam::123456789012:root", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			principal, role, err := PrincipalARN(tt.configured, tt.caller)
			if (err != nil) != tt.wantErr || principal != tt.wantPrincipal || role != tt.wantRole {
				t.Fatalf("got (%q, %q, %v)", principal, role, err)
			}
		})
	}
}
