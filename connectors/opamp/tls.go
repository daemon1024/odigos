package opamp

import (
	"crypto/x509"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// How a managed Collector verifies the certificate Central's OpAMP endpoint presents, from the
// OdigosCloudConnector's spec.collectorOpAMP.tls. Like EnvEndpoint, both variables are carried on the
// connector Deployment and on the Collector's own workload, where odigosopampsupervisor applies them to
// its server::tls settings.
const (
	// EnvTLSCAPEM carries a PEM-encoded CA bundle the Collector trusts in addition to the system ones.
	EnvTLSCAPEM = "ODIGOS_OPAMP_TLS_CA_PEM"
	// EnvTLSInsecureSkipVerify is "true" to disable verification of Central's certificate.
	EnvTLSInsecureSkipVerify = "ODIGOS_OPAMP_TLS_INSECURE_SKIP_VERIFY"
)

// TLS is how a managed Collector verifies Central's certificate. The zero value is the default: the
// system certificate authorities only.
type TLS struct {
	CAPEM              string
	InsecureSkipVerify bool
}

// Env returns the variables carrying t.
//
// A setting left at its default is omitted rather than stamped empty, so a Collector deployed without TLS
// settings has exactly the workload definition it had before they existed, and upgrading does not
// redeploy the fleet.
func (t TLS) Env() map[string]string {
	env := map[string]string{}
	if strings.TrimSpace(t.CAPEM) != "" {
		env[EnvTLSCAPEM] = t.CAPEM
	}
	if t.InsecureSkipVerify {
		env[EnvTLSInsecureSkipVerify] = "true"
	}
	return env
}

// TLSFromEnv reads the settings Env wrote.
func TLSFromEnv(getenv func(string) string) (TLS, error) {
	t := TLS{CAPEM: getenv(EnvTLSCAPEM)}
	if raw := getenv(EnvTLSInsecureSkipVerify); raw != "" {
		skip, err := strconv.ParseBool(raw)
		if err != nil {
			return TLS{}, fmt.Errorf("%s must be true or false, got %q", EnvTLSInsecureSkipVerify, raw)
		}
		t.InsecureSkipVerify = skip
	}
	return t, nil
}

// Validate reports a CA bundle the Collector could not load.
//
// Checked before a Collector is deployed with it: the Supervisor parses the bundle only when it starts, in
// the customer's account, and refuses to start on one it cannot parse.
func (t TLS) Validate() error {
	if strings.TrimSpace(t.CAPEM) == "" {
		return nil
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(t.CAPEM)) {
		return errors.New("the OpAMP CA bundle holds no PEM-encoded certificate")
	}
	return nil
}
