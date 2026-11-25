package instrumentor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/odigos-io/odigos/connectors/providers/aws/pkg/awsclient"
)

// headersSecretField is the field of a headers secret that holds the destination headers, as the
// OTEL_EXPORTER_OTLP_HEADERS list. Shared with the Lambda layer's launcher, the AgentCore bootstraps and the CDK
// (aws-connector-artifacts): ECS injects the same field into the container environment.
const headersSecretField = "otlp_headers"

// Tags on a headers secret. odigos-connector names the owner; the two fingerprints record which value and which
// grants the secret holds, because the connector cannot read a secret back (it holds no GetSecretValue).
const (
	tagHeadersManaged   = "odigos-managed"
	tagHeadersConnector = "odigos-connector"
	tagHeadersVersion   = "odigos-headers-version"
	tagHeadersGrants    = "odigos-headers-grants"
)

// headersSecretRef points a workload at the secret holding the destination headers. Version changes whenever the
// value does, so a workload that reads the secret only when it starts is replaced and reads the new value.
type headersSecretRef struct {
	ARN     string
	Version string
}

// headersDelivery is how a workload is expected to receive the destination headers.
type headersDelivery struct {
	// secret is the connector's headers secret, when the connector delivers the headers that way.
	secret headersSecretRef
	// anySecret accepts a reference to any secret in place of the headers: in manual mode the customer's IaC owns
	// the secret, and its value cannot be read to compare.
	anySecret bool
}

// headersSecretsAPI is the slice of Secrets Manager headers secrets need. GetSecretValue is deliberately absent:
// the connector writes the headers but never reads them back.
type headersSecretsAPI interface {
	DescribeSecret(ctx context.Context, in *secretsmanager.DescribeSecretInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error)
	CreateSecret(ctx context.Context, in *secretsmanager.CreateSecretInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error)
	PutSecretValue(ctx context.Context, in *secretsmanager.PutSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error)
	TagResource(ctx context.Context, in *secretsmanager.TagResourceInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.TagResourceOutput, error)
	RestoreSecret(ctx context.Context, in *secretsmanager.RestoreSecretInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.RestoreSecretOutput, error)
	PutResourcePolicy(ctx context.Context, in *secretsmanager.PutResourcePolicyInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.PutResourcePolicyOutput, error)
	DeleteResourcePolicy(ctx context.Context, in *secretsmanager.DeleteResourcePolicyInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.DeleteResourcePolicyOutput, error)
}

// headersSecrets keeps the destination headers in one Secrets Manager secret per region and workload kind, which
// only the roles of that kind's instrumented workloads may read. One secret per kind keeps the grants local to the
// reconciler that knows those roles.
type headersSecrets struct {
	connector string
	kind      string
	client    func(ctx context.Context, region string) (headersSecretsAPI, error)
}

func newHeadersSecrets(cache *awsclient.Cache, connector, kind string) *headersSecrets {
	return &headersSecrets{connector: connector, kind: kind, client: func(ctx context.Context, region string) (headersSecretsAPI, error) {
		cfg, err := cache.Config(ctx, region)
		if err != nil {
			return nil, err
		}
		return secretsmanager.NewFromConfig(cfg), nil
	}}
}

// headersSecretPrefix starts the name of every headers secret.
const headersSecretPrefix = "odigos/workload/"

func headersSecretName(connector, kind string) string {
	return headersSecretPrefix + connector + "/" + kind + "/otlp-headers"
}

// headersSecretValue is the secret's value and its version: a digest, enough to tell two values apart and
// useless for recovering either. ECS hands the list to the SDK as it is, so it takes the encoding every SDK decodes.
func headersSecretValue(headers map[string]string) (string, string) {
	raw, _ := json.Marshal(map[string]string{headersSecretField: otlpHeadersList(headers)})
	return string(raw), fingerprint([]string{string(raw)})
}

// headersSecretPolicy grants GetSecretValue to exactly roles.
func headersSecretPolicy(roles []string) string {
	raw, _ := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Sid":       "OdigosInstrumentedWorkloads",
			"Effect":    "Allow",
			"Principal": map[string]any{"AWS": roles},
			"Action":    "secretsmanager:GetSecretValue",
			"Resource":  "*",
		}},
	})
	return string(raw)
}

// ensure converges the region's headers secret to headers, grants exactly roles read access, and returns the
// reference workloads carry. Nothing is written when the value and the grants are already current.
func (h *headersSecrets) ensure(ctx context.Context, region string, headers map[string]string, roles []string) (headersSecretRef, error) {
	api, err := h.client(ctx, region)
	if err != nil {
		return headersSecretRef{}, err
	}
	name := headersSecretName(h.connector, h.kind)
	value, version := headersSecretValue(headers)
	roles = slices.Compact(slices.Sorted(slices.Values(roles)))
	grants := fingerprint(roles)

	var arn string
	var tags map[string]string
	described, err := api.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(name)})
	var notFound *smtypes.ResourceNotFoundException
	switch {
	case errors.As(err, &notFound):
		created, err := api.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
			Name:         aws.String(name),
			Description:  aws.String("Destination headers for workloads instrumented by the Odigos connector " + h.connector),
			SecretString: aws.String(value),
			Tags: []smtypes.Tag{
				{Key: aws.String(tagHeadersManaged), Value: aws.String("true")},
				{Key: aws.String(tagHeadersConnector), Value: aws.String(h.connector)},
				{Key: aws.String(tagHeadersVersion), Value: aws.String(version)},
			},
		})
		if err != nil {
			return headersSecretRef{}, fmt.Errorf("create headers secret %s in %s: %w", name, region, err)
		}
		arn = aws.ToString(created.ARN)
		tags = map[string]string{tagHeadersVersion: version}
	case err != nil:
		return headersSecretRef{}, fmt.Errorf("describe headers secret %s in %s: %w", name, region, err)
	default:
		arn = aws.ToString(described.ARN)
		tags = map[string]string{}
		for _, tag := range described.Tags {
			tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
		}
		if tags[tagHeadersConnector] != h.connector {
			return headersSecretRef{}, fmt.Errorf("headers secret %s in %s exists and is not owned by connector %s", name, region, h.connector)
		}
		if described.DeletedDate != nil {
			if _, err := api.RestoreSecret(ctx, &secretsmanager.RestoreSecretInput{SecretId: aws.String(arn)}); err != nil {
				return headersSecretRef{}, fmt.Errorf("restore headers secret %s in %s: %w", name, region, err)
			}
			// A restored secret holds whatever it held before deletion; write the current value regardless.
			tags[tagHeadersVersion] = ""
		}
		if tags[tagHeadersVersion] != version {
			if _, err := api.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{SecretId: aws.String(arn), SecretString: aws.String(value)}); err != nil {
				return headersSecretRef{}, fmt.Errorf("update headers secret %s in %s: %w", name, region, err)
			}
			if err := h.tag(ctx, api, arn, tagHeadersVersion, version); err != nil {
				return headersSecretRef{}, err
			}
		}
	}

	if tags[tagHeadersGrants] != grants {
		if len(roles) == 0 {
			if _, err := api.DeleteResourcePolicy(ctx, &secretsmanager.DeleteResourcePolicyInput{SecretId: aws.String(arn)}); err != nil {
				return headersSecretRef{}, fmt.Errorf("remove grants from headers secret %s in %s: %w", name, region, err)
			}
		} else if _, err := api.PutResourcePolicy(ctx, &secretsmanager.PutResourcePolicyInput{
			SecretId: aws.String(arn), ResourcePolicy: aws.String(headersSecretPolicy(roles)), BlockPublicPolicy: aws.Bool(true),
		}); err != nil {
			return headersSecretRef{}, fmt.Errorf("grant workload roles read access to headers secret %s in %s: %w", name, region, err)
		}
		if err := h.tag(ctx, api, arn, tagHeadersGrants, grants); err != nil {
			return headersSecretRef{}, err
		}
	}
	return headersSecretRef{ARN: arn, Version: version}, nil
}

func (h *headersSecrets) tag(ctx context.Context, api headersSecretsAPI, arn, key, value string) error {
	if _, err := api.TagResource(ctx, &secretsmanager.TagResourceInput{SecretId: aws.String(arn), Tags: []smtypes.Tag{{Key: aws.String(key), Value: aws.String(value)}}}); err != nil {
		return fmt.Errorf("tag headers secret %s: %w", arn, err)
	}
	return nil
}

// regional converges one headers secret per region, for the workloads that export straight to the
// destination with headers. roles holds each such workload's reading role, keyed by region. Every region gets its
// reference or its error, so one region's failure never blocks another.
func (h *headersSecrets) regional(ctx context.Context, headers map[string]map[string]string, roles map[string][]string) (map[string]headersSecretRef, map[string]error) {
	refs, errs := map[string]headersSecretRef{}, map[string]error{}
	for region, regionHeaders := range headers {
		ref, err := h.ensure(ctx, region, regionHeaders, roles[region])
		if err != nil {
			errs[region] = err
			continue
		}
		refs[region] = ref
	}
	return refs, errs
}

// headersSecretPass is one reconcile pass's headers secrets: each region's reference, and the roles granted so
// far, which ref extends with a role the pass had not seen. Safe for concurrent use.
type headersSecretPass struct {
	secrets *headersSecrets
	mu      sync.Mutex
	headers map[string]map[string]string
	roles   map[string][]string
	refs    map[string]headersSecretRef
	errs    map[string]error
}

// pass converges each region's headers secret, granting the roles already known, and returns the pass that
// grants any further role.
func (h *headersSecrets) pass(ctx context.Context, headers map[string]map[string]string, roles map[string][]string) *headersSecretPass {
	p := &headersSecretPass{secrets: h, headers: headers, roles: roles}
	p.refs, p.errs = h.regional(ctx, headers, roles)
	return p
}

// ref returns the region's headers secret, first granting role if this pass has not.
func (p *headersSecretPass) ref(ctx context.Context, region, role string) (headersSecretRef, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.errs[region]; err != nil {
		return headersSecretRef{}, err
	}
	if !slices.Contains(p.roles[region], role) {
		ref, err := p.secrets.ensure(ctx, region, p.headers[region], append(slices.Clone(p.roles[region]), role))
		if err != nil {
			return headersSecretRef{}, err
		}
		p.roles[region] = append(p.roles[region], role)
		p.refs[region] = ref
	}
	return p.refs[region], nil
}
