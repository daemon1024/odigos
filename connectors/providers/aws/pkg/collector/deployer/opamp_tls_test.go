package deployer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"github.com/odigos-io/odigos/connectors/base/domain/collectorstatus"
	"github.com/odigos-io/odigos/connectors/opamp"
)

func testCAPEM(t *testing.T) string {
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
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// TestDefaultOpAMPTLSKeepsTheDefinition: with no spec.collectorOpAMP.tls the Collector's environment is
// what it was before the setting existed, so upgrading registers no revision for any Collector.
func TestDefaultOpAMPTLSKeepsTheDefinition(t *testing.T) {
	rendered, problems := RenderTaskDefinition(taskDefinitionInput())
	if collectorstatus.HasError(problems) {
		t.Fatalf("problems = %v", codes(problems))
	}
	env := rendered.Containers[0].Environment
	for _, name := range []string{opamp.EnvTLSCAPEM, opamp.EnvTLSInsecureSkipVerify} {
		if value, present := env[name]; present {
			t.Errorf("%s = %q with no TLS settings, want it absent", name, value)
		}
	}
}

// TestOpAMPTLSReachesTheCollector: both settings land in the environment the Supervisor reads, and a
// multi-line CA bundle read back from ECS does not read as drift.
func TestOpAMPTLSReachesTheCollector(t *testing.T) {
	in := taskDefinitionInput()
	in.OpAMPTLS = opamp.TLS{CAPEM: testCAPEM(t), InsecureSkipVerify: true}

	rendered, problems := RenderTaskDefinition(in)
	if collectorstatus.HasError(problems) {
		t.Fatalf("problems = %v", codes(problems))
	}
	env := rendered.Containers[0].Environment
	if env[opamp.EnvTLSCAPEM] != in.OpAMPTLS.CAPEM {
		t.Errorf("%s = %q, want the configured CA bundle", opamp.EnvTLSCAPEM, env[opamp.EnvTLSCAPEM])
	}
	if env[opamp.EnvTLSInsecureSkipVerify] != "true" {
		t.Errorf("%s = %q, want true", opamp.EnvTLSInsecureSkipVerify, env[opamp.EnvTLSInsecureSkipVerify])
	}

	api := newFakeECS()
	if _, err := EnsureTaskDefinition(context.Background(), api, in); err != nil {
		t.Fatal(err)
	}
	settled, err := EnsureTaskDefinition(context.Background(), api, in)
	if err != nil {
		t.Fatal(err)
	}
	if settled.Registered {
		t.Error("the pass after registering a CA bundle registered another revision")
	}
}

func TestAnUnloadableOpAMPCABundleRefuses(t *testing.T) {
	in := taskDefinitionInput()
	in.OpAMPTLS.CAPEM = "not a certificate"

	_, problems := RenderTaskDefinition(in)
	if !collectorstatus.HasError(problems) || !hasCode(problems, ProblemOpAMPTLSInvalid) {
		t.Errorf("problems = %v, want %s refusing the definition", codes(problems), ProblemOpAMPTLSInvalid)
	}
}
