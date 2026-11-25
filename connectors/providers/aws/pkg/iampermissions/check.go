// Package iampermissions checks the connector identity's IAM permissions against the actions the
// connector spec requires for its enabled capabilities. Missing actions come from an IAM policy
// simulation; actions the identity grants beyond that come from its own policy documents, and only
// when the identity may read them.
package iampermissions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/smithy-go"
)

// API is the IAM surface the check uses.
type API interface {
	iam.SimulatePrincipalPolicyAPIClient
	iam.ListRolePoliciesAPIClient
	iam.ListAttachedRolePoliciesAPIClient
	GetRolePolicy(context.Context, *iam.GetRolePolicyInput, ...func(*iam.Options)) (*iam.GetRolePolicyOutput, error)
	GetPolicy(context.Context, *iam.GetPolicyInput, ...func(*iam.Options)) (*iam.GetPolicyOutput, error)
	GetPolicyVersion(context.Context, *iam.GetPolicyVersionInput, ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error)
}

// Report is the outcome of one check.
type Report struct {
	// Principal is the IAM role or user the simulation ran against.
	Principal string
	// Verified is false when the simulation could not run; Reason says why and how to enable it.
	Verified bool
	Reason   string
	// Missing are required actions the principal is not allowed to perform on any resource.
	Missing []string
	// Restricted are required actions the principal allows only on specific resources or under
	// conditions a simulation on "*" cannot reproduce, so they are reported without a verdict.
	Restricted []string
	// Optional are denied actions that only an opt-in sub-feature uses, which the setup may leave out.
	Optional []string
	// ExtrasChecked is false when the principal may not read its own policies; ExtrasReason says why.
	ExtrasChecked bool
	ExtrasReason  string
	// Extra are granted actions or patterns that match no required action.
	Extra []string
	// Broad are wildcard grants that cover required actions and possibly more.
	Broad []string
}

// ReadPolicyPermissions is the permission set that turns on the extra-permissions report. It is optional:
// without it the check still reports missing permissions.
var ReadPolicyPermissions = []string{"iam:ListRolePolicies", "iam:GetRolePolicy", "iam:ListAttachedRolePolicies", "iam:GetPolicy", "iam:GetPolicyVersion"}

// The setup policy denies these actions outside the resources the customer lists (NotResource), so a
// simulation on "*" is denied even when the policy is correct.
var resourceScoped = map[string]bool{
	"iam:passrole":         true,
	"iam:attachrolepolicy": true,
}

// PrincipalARN returns the IAM principal to simulate and, for a role, its name. An explicitly
// configured role ARN wins because it keeps the role's path, which an assumed-role ARN drops.
func PrincipalARN(configuredRoleARN, callerARN string) (principal, roleName string, err error) {
	if configuredRoleARN != "" {
		return configuredRoleARN, roleNameFromARN(configuredRoleARN), nil
	}
	// arn:<partition>:sts::<account>:assumed-role/<role>/<session>
	parts := strings.SplitN(callerARN, ":", 6)
	if len(parts) != 6 {
		return "", "", fmt.Errorf("unrecognized caller ARN %q", callerARN)
	}
	resource := parts[5]
	switch {
	case strings.HasPrefix(resource, "assumed-role/"):
		segments := strings.Split(resource, "/")
		if len(segments) < 3 {
			return "", "", fmt.Errorf("unrecognized assumed-role ARN %q", callerARN)
		}
		return fmt.Sprintf("arn:%s:iam::%s:role/%s", parts[1], parts[4], segments[1]), segments[1], nil
	case strings.HasPrefix(resource, "user/"):
		return callerARN, "", nil
	default:
		return "", "", fmt.Errorf("permission check supports IAM roles and users, not %q", callerARN)
	}
}

func roleNameFromARN(roleARN string) string {
	return roleARN[strings.LastIndex(roleARN, "/")+1:]
}

// Check simulates the required actions for the principal and, for a role, compares them with what its
// policies grant. optional is the subset of required that only opt-in sub-features use. It returns an
// error only for failures that are neither access denials nor a missing principal; those are reported
// in the Report instead.
func Check(ctx context.Context, api API, principal, roleName string, required, optional []string) (Report, error) {
	report := Report{Principal: principal}
	denied, err := simulate(ctx, api, principal, required)
	switch {
	case isAccessDenied(err):
		report.Reason = fmt.Sprintf("cannot verify IAM permissions: allow iam:SimulatePrincipalPolicy on %s", principal)
	case isNoSuchEntity(err):
		report.Reason = fmt.Sprintf("cannot verify IAM permissions: %s was not found; set the connector's role ARN including its path", principal)
	case err != nil:
		return report, err
	default:
		report.Verified = true
		// The simulation itself just ran, so the principal holds the permission even when it is scoped to
		// the principal's own ARN, which a simulation on "*" reports as denied.
		denied = slices.DeleteFunc(denied, func(a string) bool { return strings.EqualFold(a, "iam:SimulatePrincipalPolicy") })
	}

	var grants []grant
	if roleName == "" {
		report.ExtrasReason = "extra permissions are checked only for IAM roles"
	} else {
		grants, err = roleGrants(ctx, api, roleName)
		switch {
		case isAccessDenied(err):
			report.ExtrasReason = fmt.Sprintf("extra permissions not checked: allow %s on the role and its attached policies to enable", strings.Join(ReadPolicyPermissions, ", "))
		case err != nil:
			return report, err
		default:
			report.ExtrasChecked = true
			report.Extra, report.Broad = extras(grants, required)
		}
	}

	for _, action := range denied {
		switch {
		case slices.Contains(optional, action):
			report.Optional = append(report.Optional, action)
		case resourceScoped[strings.ToLower(action)] || scopedGrant(grants, action):
			report.Restricted = append(report.Restricted, action)
		default:
			report.Missing = append(report.Missing, action)
		}
	}
	sort.Strings(report.Missing)
	sort.Strings(report.Restricted)
	sort.Strings(report.Optional)
	return report, nil
}

// Odigos makes these calls only with these condition values; passing them lets the setup policy's
// condition-guarded Deny statements evaluate as they will at runtime.
func contextEntries(principal string) []iamtypes.ContextEntry {
	partition := "aws"
	if parts := strings.SplitN(principal, ":", 3); len(parts) == 3 {
		partition = parts[1]
	}
	entry := func(key, value string) iamtypes.ContextEntry {
		return iamtypes.ContextEntry{ContextKeyName: aws.String(key), ContextKeyType: iamtypes.ContextKeyTypeEnumString, ContextKeyValues: []string{value}}
	}
	return []iamtypes.ContextEntry{
		entry("iam:PassedToService", "ecs-tasks.amazonaws.com"),
		entry("iam:PolicyARN", "arn:"+partition+":iam::aws:policy/CloudWatchLambdaApplicationSignalsExecutionRolePolicy"),
		entry("iam:AWSServiceName", "application-signals.cloudwatch.amazonaws.com"),
	}
}

func simulate(ctx context.Context, api API, principal string, actions []string) ([]string, error) {
	if len(actions) == 0 {
		return nil, nil
	}
	pages := iam.NewSimulatePrincipalPolicyPaginator(api, &iam.SimulatePrincipalPolicyInput{
		PolicySourceArn: aws.String(principal),
		ActionNames:     actions,
		ContextEntries:  contextEntries(principal),
	})
	var denied []string
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, result := range page.EvaluationResults {
			if result.EvalDecision != iamtypes.PolicyEvaluationDecisionTypeAllowed {
				denied = append(denied, aws.ToString(result.EvalActionName))
			}
		}
	}
	return denied, nil
}

type grant struct {
	action string
	// scoped is true when the Allow names specific resources or carries conditions.
	scoped bool
}

func roleGrants(ctx context.Context, api API, roleName string) ([]grant, error) {
	var docs []string
	inline := iam.NewListRolePoliciesPaginator(api, &iam.ListRolePoliciesInput{RoleName: aws.String(roleName)})
	for inline.HasMorePages() {
		page, err := inline.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, name := range page.PolicyNames {
			out, err := api.GetRolePolicy(ctx, &iam.GetRolePolicyInput{RoleName: aws.String(roleName), PolicyName: aws.String(name)})
			if err != nil {
				return nil, err
			}
			docs = append(docs, aws.ToString(out.PolicyDocument))
		}
	}
	attached := iam.NewListAttachedRolePoliciesPaginator(api, &iam.ListAttachedRolePoliciesInput{RoleName: aws.String(roleName)})
	for attached.HasMorePages() {
		page, err := attached.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range page.AttachedPolicies {
			policy, err := api.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: p.PolicyArn})
			if err != nil {
				return nil, err
			}
			version, err := api.GetPolicyVersion(ctx, &iam.GetPolicyVersionInput{PolicyArn: p.PolicyArn, VersionId: policy.Policy.DefaultVersionId})
			if err != nil {
				return nil, err
			}
			docs = append(docs, aws.ToString(version.PolicyVersion.Document))
		}
	}
	var grants []grant
	for _, doc := range docs {
		g, err := parseGrants(doc)
		if err != nil {
			return nil, err
		}
		grants = append(grants, g...)
	}
	return grants, nil
}

// IAM accepts a single string or a list wherever a list is allowed.
type stringOrList []string

func (s *stringOrList) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*s = []string{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*s = many
	return nil
}

type statement struct {
	Effect    string          `json:"Effect"`
	Action    stringOrList    `json:"Action"`
	NotAction stringOrList    `json:"NotAction"`
	Resource  stringOrList    `json:"Resource"`
	Condition json.RawMessage `json:"Condition"`
}

// parseGrants returns the actions a policy document allows. IAM returns documents URL-encoded.
func parseGrants(encoded string) ([]grant, error) {
	doc, err := url.QueryUnescape(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode policy document: %w", err)
	}
	var policy struct {
		Statement json.RawMessage `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &policy); err != nil {
		return nil, fmt.Errorf("parse policy document: %w", err)
	}
	var statements []statement
	if err := json.Unmarshal(policy.Statement, &statements); err != nil {
		var one statement
		if err := json.Unmarshal(policy.Statement, &one); err != nil {
			return nil, fmt.Errorf("parse policy statements: %w", err)
		}
		statements = []statement{one}
	}
	var grants []grant
	for _, st := range statements {
		if st.Effect != "Allow" {
			continue
		}
		scoped := len(st.Condition) > 0 || len(st.Resource) == 0
		for _, r := range st.Resource {
			if r != "*" {
				scoped = true
			}
		}
		actions := st.Action
		// NotAction allows everything it does not list.
		if len(st.NotAction) > 0 {
			actions = []string{"*"}
		}
		for _, a := range actions {
			grants = append(grants, grant{action: a, scoped: scoped})
		}
	}
	return grants, nil
}

// IAM action names are case-insensitive and allow * and ? wildcards.
func actionMatch(pattern, action string) bool {
	ok, _ := path.Match(strings.ToLower(pattern), strings.ToLower(action))
	return ok
}

func scopedGrant(grants []grant, action string) bool {
	for _, g := range grants {
		if g.scoped && actionMatch(g.action, action) {
			return true
		}
	}
	return false
}

func extras(grants []grant, required []string) (extra, broad []string) {
	seen := map[string]bool{}
	for _, g := range grants {
		key := strings.ToLower(g.action)
		if seen[key] {
			continue
		}
		seen[key] = true
		matched := false
		for _, r := range required {
			if actionMatch(g.action, r) {
				matched = true
				break
			}
		}
		switch {
		case !matched:
			extra = append(extra, g.action)
		case strings.ContainsAny(g.action, "*?"):
			broad = append(broad, g.action)
		}
	}
	sort.Strings(extra)
	sort.Strings(broad)
	return extra, broad
}

func errorCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	return ""
}

func isAccessDenied(err error) bool {
	code := errorCode(err)
	return strings.Contains(code, "AccessDenied") || code == "UnauthorizedOperation"
}

func isNoSuchEntity(err error) bool {
	return errorCode(err) == "NoSuchEntity"
}
