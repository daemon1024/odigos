package awsprovider

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	baseapi "github.com/odigos-io/odigos/connectors/base/api"
	baseconfig "github.com/odigos-io/odigos/connectors/base/config"
	"github.com/odigos-io/odigos/connectors/base/domain/collectorimage"
	"github.com/odigos-io/odigos/connectors/opamp"
	collectorsettings "github.com/odigos-io/odigos/connectors/providers/aws/pkg/collector/settings"
	providerconfig "github.com/odigos-io/odigos/connectors/providers/aws/pkg/config"
	"github.com/odigos-io/odigos/connectors/spec"
)

// testOpAMPCA is a real CA bundle that is multi-line and carries a quote and a shell variable, so a variant
// that quotes it wrongly either fails to parse or delivers something other than these exact bytes.
func testOpAMPCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "central.example.com"},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return "# Central's CA ($HOME)\n" + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func instructionsWithOpAMPTLS(t *testing.T, tlsSettings opamp.TLS) (*baseapi.ManagedCollectorInstructions, error) {
	t.Helper()
	pin, err := collectorimage.FromReference("registry.example.com/collector:v1")
	if err != nil {
		t.Fatal(err)
	}
	defaults := baseconfig.Defaults()
	defaults["collector"] = map[string]any{"regions": map[string]any{"us-east-1": map[string]any{"networkId": "vpc-123"}}}
	p := &Provider{
		cfg: providerconfig.Config{Config: baseconfig.Config{
			CollectorImage: pin, PlatformIDFromCR: true, PlatformID: "test-uid", ConnectorName: "test",
			OpAMPTLS: tlsSettings,
		}},
		cfgMgr: baseconfig.NewManager(nil, defaults),
	}
	return p.ManagedCollectorInstructions(context.Background(), "us-east-1")
}

func documentFor(t *testing.T, instructions *baseapi.ManagedCollectorInstructions, variant string) string {
	t.Helper()
	for _, doc := range instructions.Documents {
		if doc.Variant == variant {
			return doc.Content
		}
	}
	t.Fatalf("no %s document", variant)
	return ""
}

// TestManualArtifactsOmitOpAMPTLSByDefault: without spec.collectorOpAMP.tls the published artifacts are
// the ones published before the setting existed.
func TestManualArtifactsOmitOpAMPTLSByDefault(t *testing.T) {
	instructions, err := instructionsWithOpAMPTLS(t, opamp.TLS{})
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range instructions.Documents {
		if strings.Contains(doc.Content, "ODIGOS_OPAMP_TLS_") {
			t.Errorf("%s carries OpAMP TLS settings that were never configured", doc.Variant)
		}
	}
}

func TestManualCloudFormationAndTerraformCarryTheOpAMPTLSSettings(t *testing.T) {
	ca := testOpAMPCA(t)
	instructions, err := instructionsWithOpAMPTLS(t, opamp.TLS{CAPEM: ca, InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}

	var template yaml.Node
	if err := yaml.Unmarshal([]byte(documentFor(t, instructions, "cloudformation")), &template); err != nil {
		t.Fatalf("CloudFormation document is not valid YAML: %v", err)
	}
	environment := map[string]string{}
	var entries []struct {
		Name  string `yaml:"Name"`
		Value string `yaml:"Value"`
	}
	if err := findMappingValue(&template, "Environment").Decode(&entries); err != nil {
		t.Fatalf("decode the CloudFormation Environment: %v", err)
	}
	for _, entry := range entries {
		environment[entry.Name] = entry.Value
	}
	assertOpAMPTLSEnvironment(t, "CloudFormation", environment, ca)

	terraform := documentFor(t, instructions, "terraform")
	for name, value := range map[string]string{opamp.EnvTLSCAPEM: ca, opamp.EnvTLSInsecureSkipVerify: "true"} {
		if want := "{ name = " + strconv.Quote(name) + ", value = " + strconv.Quote(value) + " }"; !strings.Contains(terraform, want) {
			t.Errorf("Terraform environment does not carry %s as %s", name, want)
		}
	}
}

func TestManualArtifactsRefuseAnUnloadableOpAMPCABundle(t *testing.T) {
	if _, err := instructionsWithOpAMPTLS(t, opamp.TLS{CAPEM: "not a certificate"}); err == nil {
		t.Error("published artifacts for a Collector whose Supervisor would refuse to start")
	}
}

// TestManualAWSCLIRegistersTheOpAMPTLSSettings runs the script against a stand-in aws and reads the task
// definition it registered, which is where bash quoting would have mangled the CA bundle.
func TestManualAWSCLIRegistersTheOpAMPTLSSettings(t *testing.T) {
	scaling := collectorsettings.ResolvedScaling{Mode: collectorsettings.ScalingManual, DesiredCount: 2}
	values := collectorInstructionValues("us-east-2", "vpc-0123456789abcdef0", "connector", "uid", "https://opamp.example", "image@sha256:abc", "1024", "2048", "X86_64", 2, scaling, false, "sg-0123456789abcdef0")
	values["ClusterRef"] = "arn:aws:ecs:us-east-2:123456789012:cluster/collector-cluster"
	values["ClusterName"] = "collector-cluster"
	values["ExecutionRoleARN"] = "arn:aws:iam::123456789012:role/collector-execution"
	values["SubnetIDs"] = []string{"subnet-0123456789abcdef0", "subnet-0123456789abcdef1"}
	values["CredentialSecretARN"] = "arn:aws:secretsmanager:us-east-2:123456789012:secret:odigos/collector/connector/us-east-2/credential-AbCdEf"
	ca := testOpAMPCA(t)
	values["OpAMPTLSEnv"] = opamp.TLS{CAPEM: ca, InsecureSkipVerify: true}.Env()
	var doc baseapi.InstructionDocument
	for _, authored := range spec.MustGet("aws").Collectors.Instructions.Documents {
		if authored.Variant == "aws-cli" {
			var err error
			if doc, err = renderCollectorDocument(authored, values); err != nil {
				t.Fatal(err)
			}
		}
	}

	dir := t.TempDir()
	mock := `#!/bin/sh
case "$1 $2" in
  "secretsmanager describe-secret") echo arn:aws:secretsmanager:us-east-2:123456789012:secret:license-AbCdEf ;;
  "ecs register-task-definition") echo arn:aws:ecs:us-east-2:123456789012:task-definition/collector:2 ;;
  "elbv2 describe-load-balancers")
    case "$*" in *DNSName*) echo collector.internal.example ;; *) echo arn:aws:elasticloadbalancing:us-east-2:123456789012:loadbalancer/net/collector/abc ;; esac ;;
  "elbv2 describe-target-groups")
    case "$*" in *4317*) echo arn:aws:elasticloadbalancing:us-east-2:123456789012:targetgroup/grpc/abc ;; *) echo arn:aws:elasticloadbalancing:us-east-2:123456789012:targetgroup/http/abc ;; esac ;;
  "elbv2 describe-listeners")
    case "$*" in *4317*) echo arn:aws:elasticloadbalancing:us-east-2:123456789012:listener/net/grpc/abc ;; *) echo arn:aws:elasticloadbalancing:us-east-2:123456789012:listener/net/http/abc ;; esac ;;
  "ecs describe-services") echo ACTIVE ;;
  *) : ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "aws"), []byte(mock), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", doc.Content)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, output)
	}

	registered, err := os.ReadFile(filepath.Join(dir, "odigos-collector-task.json"))
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		ContainerDefinitions []struct {
			Environment []struct{ Name, Value string }
		}
	}
	if err := json.Unmarshal(registered, &task); err != nil {
		t.Fatalf("registered task definition is not JSON: %v", err)
	}
	environment := map[string]string{}
	for _, entry := range task.ContainerDefinitions[0].Environment {
		environment[entry.Name] = entry.Value
	}
	assertOpAMPTLSEnvironment(t, "AWS CLI", environment, ca)
	if environment["ODIGOS_OPAMP_ENDPOINT"] != "https://opamp.example" {
		t.Errorf("the TLS settings displaced the existing environment: %v", environment)
	}
}

func assertOpAMPTLSEnvironment(t *testing.T, variant string, environment map[string]string, ca string) {
	t.Helper()
	if got := environment[opamp.EnvTLSCAPEM]; got != ca {
		t.Errorf("%s %s = %q, want %q", variant, opamp.EnvTLSCAPEM, got, ca)
	}
	if got := environment[opamp.EnvTLSInsecureSkipVerify]; got != "true" {
		t.Errorf("%s %s = %q, want true", variant, opamp.EnvTLSInsecureSkipVerify, got)
	}
}

// findMappingValue returns the value of the first mapping key named key, depth first.
func findMappingValue(node *yaml.Node, key string) *yaml.Node {
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
	}
	for _, child := range node.Content {
		if found := findMappingValue(child, key); found != nil {
			return found
		}
	}
	return nil
}
