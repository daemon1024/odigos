package opamp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func selfSignedCAPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "central.example.test"},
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

// TestDefaultTLSStampsNothing: the default must leave a Collector's workload definition exactly as it was
// before these settings existed, or upgrading redeploys every Collector in the fleet.
func TestDefaultTLSStampsNothing(t *testing.T) {
	for name, settings := range map[string]TLS{
		"zero value":      {},
		"blank CA bundle": {CAPEM: " \n"},
		"skip-verify off": {InsecureSkipVerify: false},
	} {
		t.Run(name, func(t *testing.T) {
			if env := settings.Env(); len(env) != 0 {
				t.Errorf("Env() = %v, want nothing", env)
			}
		})
	}
}

func TestTLSSurvivesTheEnvironment(t *testing.T) {
	want := TLS{CAPEM: selfSignedCAPEM(t), InsecureSkipVerify: true}
	env := want.Env()

	got, err := TLSFromEnv(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("TLSFromEnv: %v", err)
	}
	if got != want {
		t.Errorf("TLSFromEnv(%v) = %+v, want %+v", env, got, want)
	}
}

func TestTLSFromEnvRefusesANonBoolean(t *testing.T) {
	env := map[string]string{EnvTLSInsecureSkipVerify: "yes please"}
	if _, err := TLSFromEnv(func(name string) string { return env[name] }); err == nil {
		t.Error("accepted a skip-verify value that is not a boolean")
	}
}

func TestValidateCABundle(t *testing.T) {
	if err := (TLS{}).Validate(); err != nil {
		t.Errorf("no CA bundle: %v", err)
	}
	if err := (TLS{CAPEM: selfSignedCAPEM(t)}).Validate(); err != nil {
		t.Errorf("a PEM-encoded CA: %v", err)
	}
	if err := (TLS{CAPEM: "not a certificate"}).Validate(); err == nil {
		t.Error("accepted a CA bundle with no certificate in it")
	}
}
