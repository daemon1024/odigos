package instrumentor

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	baseapi "github.com/odigos-io/odigos/connectors/base/api"
	"github.com/odigos-io/odigos/connectors/providers/aws/pkg/workload/store"
)

// fakeHeadersSecrets is an in-memory Secrets Manager holding one secret, recording every write.
type fakeHeadersSecrets struct {
	exists  bool
	deleted bool
	value   string
	tags    map[string]string
	policy  string
	writes  []string
}

const fakeSecretARN = "arn:aws:secretsmanager:us-east-1:111122223333:secret:odigos/workload/prod/lambda/otlp-headers-AbCdEf"

func (f *fakeHeadersSecrets) DescribeSecret(_ context.Context, _ *secretsmanager.DescribeSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	if !f.exists {
		return nil, &smtypes.ResourceNotFoundException{Message: aws.String("not found")}
	}
	out := &secretsmanager.DescribeSecretOutput{ARN: aws.String(fakeSecretARN)}
	if f.deleted {
		out.DeletedDate = aws.Time(time.Now())
	}
	for k, v := range f.tags {
		out.Tags = append(out.Tags, smtypes.Tag{Key: aws.String(k), Value: aws.String(v)})
	}
	return out, nil
}

func (f *fakeHeadersSecrets) CreateSecret(_ context.Context, in *secretsmanager.CreateSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	f.writes = append(f.writes, "create")
	f.exists, f.value, f.tags = true, aws.ToString(in.SecretString), map[string]string{}
	for _, t := range in.Tags {
		f.tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return &secretsmanager.CreateSecretOutput{ARN: aws.String(fakeSecretARN)}, nil
}

func (f *fakeHeadersSecrets) PutSecretValue(_ context.Context, in *secretsmanager.PutSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	f.writes = append(f.writes, "put-value")
	f.value = aws.ToString(in.SecretString)
	return &secretsmanager.PutSecretValueOutput{}, nil
}

func (f *fakeHeadersSecrets) TagResource(_ context.Context, in *secretsmanager.TagResourceInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.TagResourceOutput, error) {
	for _, t := range in.Tags {
		f.writes = append(f.writes, "tag:"+aws.ToString(t.Key))
		f.tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return &secretsmanager.TagResourceOutput{}, nil
}

func (f *fakeHeadersSecrets) RestoreSecret(_ context.Context, _ *secretsmanager.RestoreSecretInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.RestoreSecretOutput, error) {
	f.writes = append(f.writes, "restore")
	f.deleted = false
	return &secretsmanager.RestoreSecretOutput{}, nil
}

func (f *fakeHeadersSecrets) PutResourcePolicy(_ context.Context, in *secretsmanager.PutResourcePolicyInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.PutResourcePolicyOutput, error) {
	f.writes = append(f.writes, "put-policy")
	if !aws.ToBool(in.BlockPublicPolicy) {
		panic("a headers secret policy must block public access")
	}
	f.policy = aws.ToString(in.ResourcePolicy)
	return &secretsmanager.PutResourcePolicyOutput{}, nil
}

func (f *fakeHeadersSecrets) DeleteResourcePolicy(_ context.Context, _ *secretsmanager.DeleteResourcePolicyInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.DeleteResourcePolicyOutput, error) {
	f.writes = append(f.writes, "delete-policy")
	f.policy = ""
	return &secretsmanager.DeleteResourcePolicyOutput{}, nil
}

func secretsOver(f *fakeHeadersSecrets) *headersSecrets {
	return &headersSecrets{connector: "prod", kind: "lambda", client: func(context.Context, string) (headersSecretsAPI, error) { return f, nil }}
}

func TestHeadersSecretConverges(t *testing.T) {
	f := &fakeHeadersSecrets{}
	h := secretsOver(f)
	roles := []string{"arn:aws:iam::111122223333:role/b", "arn:aws:iam::111122223333:role/a", "arn:aws:iam::111122223333:role/a"}
	ref, err := h.ensure(context.Background(), "us-east-1", map[string]string{"api-key": "s3cr3t"}, roles)
	if err != nil || ref.ARN != fakeSecretARN || ref.Version == "" {
		t.Fatalf("first ensure = %+v, %v", ref, err)
	}
	var value map[string]string
	if err := json.Unmarshal([]byte(f.value), &value); err != nil || value[headersSecretField] != "api-key=s3cr3t" {
		t.Fatalf("secret value = %s", f.value)
	}
	var policy struct {
		Statement []struct {
			Principal struct{ AWS []string }
			Action    string
		}
	}
	if err := json.Unmarshal([]byte(f.policy), &policy); err != nil || !slices.Equal(policy.Statement[0].Principal.AWS, []string{"arn:aws:iam::111122223333:role/a", "arn:aws:iam::111122223333:role/b"}) || policy.Statement[0].Action != "secretsmanager:GetSecretValue" {
		t.Fatalf("policy = %s", f.policy)
	}

	// Steady state: the same value and roles write nothing, so a reconcile pass costs one DescribeSecret.
	f.writes = nil
	again, err := h.ensure(context.Background(), "us-east-1", map[string]string{"api-key": "s3cr3t"}, roles[:2])
	if err != nil || again != ref || len(f.writes) != 0 {
		t.Fatalf("steady state wrote %v (ref %+v, %v)", f.writes, again, err)
	}

	// A new value gets a new version, which is what makes workloads pick it up.
	rotated, err := h.ensure(context.Background(), "us-east-1", map[string]string{"api-key": "n3w"}, roles)
	if err != nil || rotated.Version == ref.Version || !slices.Equal(f.writes, []string{"put-value", "tag:" + tagHeadersVersion}) {
		t.Fatalf("rotation wrote %v, version %q -> %q, %v", f.writes, ref.Version, rotated.Version, err)
	}

	// No workload left to read it: the grant is removed rather than left behind.
	f.writes = nil
	if _, err := h.ensure(context.Background(), "us-east-1", map[string]string{"api-key": "n3w"}, nil); err != nil || !slices.Contains(f.writes, "delete-policy") || f.policy != "" {
		t.Fatalf("emptied grants wrote %v, policy %q, %v", f.writes, f.policy, err)
	}
}

func TestHeadersSecretRestoresADeletedSecret(t *testing.T) {
	value, version := headersSecretValue(map[string]string{"api-key": "s3cr3t"})
	f := &fakeHeadersSecrets{exists: true, deleted: true, value: value, tags: map[string]string{tagHeadersConnector: "prod", tagHeadersVersion: version}}
	if _, err := secretsOver(f).ensure(context.Background(), "us-east-1", map[string]string{"api-key": "s3cr3t"}, []string{"arn:aws:iam::111122223333:role/a"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.writes[:2], []string{"restore", "put-value"}) {
		t.Fatalf("writes = %v, want a restore and the value written again", f.writes)
	}
}

func TestHeadersSecretRefusesAnotherConnectorsSecret(t *testing.T) {
	f := &fakeHeadersSecrets{exists: true, tags: map[string]string{tagHeadersConnector: "staging"}}
	_, err := secretsOver(f).ensure(context.Background(), "us-east-1", map[string]string{"api-key": "s3cr3t"}, nil)
	if err == nil || !strings.Contains(err.Error(), "not owned") || len(f.writes) != 0 {
		t.Fatalf("err = %v, writes = %v", err, f.writes)
	}
}

// The connector writes headers secrets but must never be able to read one back.
func TestHeadersSecretsAPIIsWriteOnly(t *testing.T) {
	api := reflect.TypeOf((*headersSecretsAPI)(nil)).Elem()
	for i := range api.NumMethod() {
		if name := api.Method(i).Name; strings.Contains(name, "GetSecretValue") {
			t.Fatalf("headersSecretsAPI exposes %s", name)
		}
	}
}

// A function whose headers live in a secret carries only the reference. The connector holds its own secret to the
// exact version; a customer's secret (manual mode) is accepted as it is; and when the connector delivers headers in
// the configuration again, a leftover reference is drift to converge.
func TestLambdaHeadersSecretDelivery(t *testing.T) {
	const runtime = "python3.12"
	var distro string
	for _, r := range lambdaRecipes() {
		if r.Language == "python" {
			distro = r.Name
			break
		}
	}
	plainCfg, _ := renderCollectorConfig(observeDest, map[string]string{"api-key": "s3cr3t"})
	secretCfg, _ := renderCollectorConfig(observeDest, nil)
	ref := headersSecretRef{ARN: fakeSecretARN, Version: "v1"}
	fn := store.LambdaFunction{FunctionName: "checkout", Runtime: runtime, Architecture: "x86_64"}

	build := func(headers map[string]string, secret headersSecretRef, cfg string) map[string]string {
		env := map[string]string{}
		m := buildManifest(env, "sdk")
		applyHandlerEnv(env, runtime, distro, "checkout", observeDest, false, cfg)
		if err := compactLambdaEnvironment(env, m, false, runtime, distro, "checkout", observeDest, headers, false, secret); err != nil {
			t.Fatal(err)
		}
		env[store.EnvOdigosManaged], _ = marshalManifest(m)
		return env
	}
	bySecret := build(nil, ref, secretCfg)
	c, err := parseLambdaConfig(bySecret[EnvLambdaConfig])
	if err != nil || c.HeadersSecret != ref.ARN || c.HeadersVersion != ref.Version || len(c.Headers) != 0 || strings.Contains(bySecret[EnvLambdaConfig], "s3cr3t") {
		t.Fatalf("config = %s (%v)", bySecret[EnvLambdaConfig], err)
	}

	diff := func(env map[string]string, cfg string, delivery headersDelivery) []string {
		return instrumentationDiff(false, fn, env, nil, "", observeDest, false, "checkout", cfg, distro, delivery)
	}
	if got := diff(bySecret, secretCfg, headersDelivery{secret: ref}); len(got) != 0 {
		t.Errorf("the connector's own secret: diff %v", got)
	}
	if got := diff(bySecret, secretCfg, headersDelivery{secret: headersSecretRef{ARN: ref.ARN, Version: "v2"}}); !slices.Equal(got, []string{componentCollectorExport}) {
		t.Errorf("a rotated value: diff %v, want collectorExport", got)
	}
	if got := diff(bySecret, plainCfg, headersDelivery{}); !slices.Equal(got, []string{componentCollectorExport}) {
		t.Errorf("back to configuration delivery: diff %v, want collectorExport", got)
	}
	if got := diff(bySecret, plainCfg, headersDelivery{anySecret: true}); len(got) != 0 {
		t.Errorf("manual mode with the customer's secret: diff %v", got)
	}
	plain := build(map[string]string{"api-key": "s3cr3t"}, headersSecretRef{}, plainCfg)
	if got := diff(plain, plainCfg, headersDelivery{anySecret: true}); len(got) != 0 {
		t.Errorf("manual mode with plain headers: diff %v", got)
	}
	if got := diff(plain, secretCfg, headersDelivery{secret: ref}); !slices.Equal(got, []string{componentCollectorExport}) {
		t.Errorf("plain headers when the connector delivers by secret: diff %v, want collectorExport", got)
	}
}

const fakeFargateSecretARN = "arn:aws:secretsmanager:us-east-1:111122223333:secret:odigos/workload/prod/fargate/otlp-headers-AbCdEf"

// A task whose headers live in a secret gets an ECS secrets entry and a version marker, never the value. Rollback
// removes only the connector's own entry.
func TestFargateHeadersSecretDelivery(t *testing.T) {
	rec := testRecipe(t, LangJava, "")
	ref := headersSecretRef{ARN: fakeFargateSecretARN, Version: "v1"}
	bySecret := testExport()
	bySecret.headersSecret = ref
	in, err := applyInstrumentation(sampleTaskDef(), oneTarget(0, rec, bySecret), nil, testAgentsImage, "svc-checkout", "us-east-1", false)
	if err != nil {
		t.Fatal(err)
	}
	td := tdFromRegisterInput(in)
	app := &td.ContainerDefinitions[0]
	env := containerEnvMap(app)
	if valueFrom, ok := containerSecretValueFrom(app, envOTLPHeaders); !ok || valueFrom != fakeFargateSecretARN+":otlp_headers::" {
		t.Fatalf("secrets entry = %q (%v)", valueFrom, ok)
	}
	if _, inEnv := env[envOTLPHeaders]; inEnv || env[envOTLPHeadersVersion] != "v1" {
		t.Fatalf("environment = %v", env)
	}
	diff := func(export ecsExportTarget) []string {
		return containerDiff(app, oneTarget(0, rec, export)[0], "svc-checkout", "us-east-1", false)
	}
	if got := diff(bySecret); len(got) != 0 {
		t.Errorf("as delivered: diff %v", got)
	}
	rotated := bySecret
	rotated.headersSecret.Version = "v2"
	if got := diff(rotated); !slices.Contains(got, componentCollectorExport) {
		t.Errorf("a rotated value: diff %v, want collectorExport", got)
	}
	plain := testExport()
	plain.headers = map[string]string{"api-key": "s3cr3t"}
	if got := diff(plain); !slices.Contains(got, componentCollectorExport) {
		t.Errorf("back to environment delivery: diff %v, want collectorExport", got)
	}

	// Manual mode: a customer's own secret stands in for the value, which cannot be read to compare.
	customer := sampleTaskDef()
	customer.ContainerDefinitions[0].Secrets = []ecstypes.Secret{{Name: aws.String(envOTLPHeaders), ValueFrom: aws.String("arn:aws:secretsmanager:us-east-1:111122223333:secret:team/otlp-AbCdEf:otlp_headers::")}}
	manual := plain
	manual.anyHeadersSecret = true
	if !containerHeadersAsDesired(&customer.ContainerDefinitions[0], containerEnvMap(&customer.ContainerDefinitions[0]), manual) {
		t.Error("manual mode rejected the customer's own headers secret")
	}

	if !rollbackContainer(app) {
		t.Fatal("rollback found no marker")
	}
	if _, ok := containerSecretValueFrom(app, envOTLPHeaders); ok {
		t.Error("rollback left the connector's secrets entry")
	}
	if _, ok := containerEnvMap(app)[envOTLPHeadersVersion]; ok {
		t.Error("rollback left the version marker")
	}
}

func TestFargateHeadersSecretRefusals(t *testing.T) {
	rec := testRecipe(t, LangJava, "")
	f := &fakeHeadersSecrets{}
	pass := &headersSecretPass{secrets: &headersSecrets{connector: "prod", kind: "fargate", client: func(context.Context, string) (headersSecretsAPI, error) { return f, nil }},
		headers: map[string]map[string]string{"us-east-1": {"api-key": "s3cr3t"}}, roles: map[string][]string{}, refs: map[string]headersSecretRef{}, errs: map[string]error{}}
	inst := &ECSFargateInstrumentor{}
	svc := store.ECSService{Region: "us-east-1"}
	headers := map[string]string{"api-key": "s3cr3t"}

	noRole := sampleTaskDef()
	noRole.ExecutionRoleArn = nil
	if err := inst.deliverHeaders(context.Background(), noRole, svc, oneTarget(0, rec, testExport()), headers, pass); !errors.Is(err, ErrUnsupportedInstrumentation) {
		t.Errorf("no execution role: err = %v", err)
	}
	own := sampleTaskDef()
	own.ContainerDefinitions[0].Secrets = []ecstypes.Secret{{Name: aws.String(envOTLPHeaders), ValueFrom: aws.String("arn:aws:secretsmanager:us-east-1:111122223333:secret:team/otlp-AbCdEf")}}
	if err := inst.deliverHeaders(context.Background(), own, svc, oneTarget(0, rec, testExport()), headers, pass); !errors.Is(err, ErrUnsupportedInstrumentation) {
		t.Errorf("customer's own headers secret: err = %v", err)
	}
	if len(f.writes) != 0 {
		t.Fatalf("a refused service wrote %v", f.writes)
	}

	// A role the pass had not seen is granted before the revision references the secret.
	targets := oneTarget(0, rec, testExport())
	if err := inst.deliverHeaders(context.Background(), sampleTaskDef(), svc, targets, headers, pass); err != nil {
		t.Fatal(err)
	}
	if targets[0].export.headersSecret.ARN == "" || len(targets[0].export.headers) != 0 || !strings.Contains(f.policy, "arn:aws:iam::111122223333:role/exec") {
		t.Fatalf("export = %+v, policy = %s", targets[0].export, f.policy)
	}
}

func TestAgentCoreHeadersSecretDelivery(t *testing.T) {
	r, s, f := newAgentCoreTest("python")
	secrets := &fakeHeadersSecrets{}
	r.secrets = &headersSecrets{connector: "prod", kind: "agentcore", client: func(context.Context, string) (headersSecretsAPI, error) { return secrets, nil }}
	s.headers = map[string]string{"api-key": "s3cr3t"}
	ctx := context.Background()

	if err := r.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	env := f.live.EnvironmentVariables
	if env[envOTLPHeadersSecret] != fakeSecretARN || env[envOTLPHeadersVersion] == "" {
		t.Fatalf("runtime does not reference the headers secret: %v", env)
	}
	if _, ok := env[envOTLPHeaders]; ok {
		t.Error("headers left in the environment")
	}
	for key, value := range env {
		if strings.Contains(value, "s3cr3t") {
			t.Errorf("%s carries the header value", key)
		}
	}
	if !strings.Contains(secrets.policy, aws.ToString(f.live.RoleArn)) {
		t.Errorf("runtime role not granted: %s", secrets.policy)
	}
	writes := len(secrets.writes)
	if err := r.Reconcile(ctx); err != nil || len(f.updates) != 1 || len(secrets.writes) != writes {
		t.Fatalf("converged runtime rewritten: err=%v updates=%d writes=%v", err, len(f.updates), secrets.writes)
	}

	version := env[envOTLPHeadersVersion]
	s.headers = map[string]string{"api-key": "n3w"}
	if err := r.Reconcile(ctx); err != nil || f.live.EnvironmentVariables[envOTLPHeadersVersion] == version {
		t.Fatalf("rotated headers did not replace the runtime's version: err=%v", err)
	}

	// Without headers a runtime stops reading the secret, which would otherwise keep serving the old ones.
	s.headers = nil
	if err := r.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.live.EnvironmentVariables[envOTLPHeadersSecret]; ok {
		t.Error("runtime still reads the headers secret without headers")
	}

	s.headers = map[string]string{"api-key": "s3cr3t"}
	if err := r.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	r.secrets = nil
	if err := r.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	env = f.live.EnvironmentVariables
	if _, ok := env[envOTLPHeadersSecret]; ok || env[envOTLPHeaders] != "api-key=s3cr3t" {
		t.Fatalf("environment delivery did not replace the secret: %v", env)
	}
}

func TestAgentCoreHeadersSecretRefusesADOT(t *testing.T) {
	r, s, f := newAgentCoreTest("python")
	r.installer = &agentCoreInstallerFake{mode: agentCoreSDKADOT}
	r.secrets = &headersSecrets{connector: "prod", kind: "agentcore", client: func(context.Context, string) (headersSecretsAPI, error) { return &fakeHeadersSecrets{}, nil }}
	s.headers = map[string]string{"api-key": "s3cr3t"}
	if err := r.Reconcile(context.Background()); !errors.Is(err, ErrUnsupportedInstrumentation) || len(f.updates) != 0 {
		t.Fatalf("ADOT runtime instrumented by secret: err=%v updates=%d", err, len(f.updates))
	}
}

func TestAgentCoreObserverAcceptsTheCustomersHeadersSecret(t *testing.T) {
	r, s, f := newAgentCoreTest("python")
	s.headers = map[string]string{"api-key": "s3cr3t"}
	ctx := context.Background()
	if err := r.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	env := f.live.EnvironmentVariables
	delete(env, "ODIGOS_MANAGED")
	env["ODIGOS_IAC"] = `{"v":1}`
	delete(env, envOTLPHeaders)
	env[envOTLPHeadersSecret] = "arn:aws:secretsmanager:us-west-2:123456789012:secret:team/otlp-AbCdEf"
	if err := (&AgentCoreObserver{runtime: r}).Observe(ctx); err != nil {
		t.Fatal(err)
	}
	if s.state["conformance"] != baseapi.ConformanceConformant {
		t.Fatalf("runtime reading its own headers secret not conformant: %v", s.state)
	}
}

// The value is the list every consumer decodes: a + would reach Python and Node.js exporters as a plus sign.
func TestHeadersSecretValueEncodesSpacesForEverySDK(t *testing.T) {
	value, _ := headersSecretValue(map[string]string{"Authorization": "Bearer a+b/c="})
	if value != `{"otlp_headers":"Authorization=Bearer%20a%2Bb%2Fc%3D"}` {
		t.Fatalf("value = %s", value)
	}
}
