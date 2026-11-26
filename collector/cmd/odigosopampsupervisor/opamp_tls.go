// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/tls"
	"encoding/pem"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.uber.org/zap"
)

// How the Supervisor verifies Central's certificate on the OpAMP endpoint. The connector stamps these
// from the OdigosCloudConnector's spec.collectorOpAMP.tls (connectors/opamp/tls.go), and only when set:
// unset, server::tls stays as bundled and only the system certificate authorities are trusted.
const (
	// EnvOpAMPTLSCAPEM is a PEM-encoded CA bundle trusted in addition to the system ones.
	EnvOpAMPTLSCAPEM = "ODIGOS_OPAMP_TLS_CA_PEM"
	// EnvOpAMPTLSInsecureSkipVerify is "true" to disable verification of Central's certificate.
	EnvOpAMPTLSInsecureSkipVerify = "ODIGOS_OPAMP_TLS_INSECURE_SKIP_VERIFY"
)

// installOpAMPTLS applies the deployment's TLS settings to server::tls.
//
// Applied here rather than as ${…} references in supervisor.yaml so that disabled verification is logged
// as a warning, and a skip-verify value that is not a boolean stops the Supervisor with an error naming
// the variable.
func installOpAMPTLS(cfg *config.Supervisor, logger *zap.Logger) error {
	if ca := os.Getenv(EnvOpAMPTLSCAPEM); strings.TrimSpace(ca) != "" {
		cfg.Server.TLS.CAPem = configopaque.String(ca)
		// Without the system pool the bundle replaces it, and a Central that later moves to a publicly
		// trusted certificate would be refused.
		cfg.Server.TLS.IncludeSystemCACertsPool = true
		logger.Info("trusting the deployment's CA bundle for the OpAMP server, in addition to the system certificate authorities",
			zap.String("variable", EnvOpAMPTLSCAPEM))
	}

	raw := os.Getenv(EnvOpAMPTLSInsecureSkipVerify)
	if raw == "" {
		return nil
	}
	skip, err := strconv.ParseBool(raw)
	if err != nil {
		return fmt.Errorf("%s must be true or false, got %q", EnvOpAMPTLSInsecureSkipVerify, raw)
	}
	cfg.Server.TLS.InsecureSkipVerify = skip
	if skip {
		logger.Warn("OpAMP server certificate verification is disabled: anyone who can intercept the "+
			"connection can impersonate the server and take this Collector's OpAMP credential",
			zap.String("variable", EnvOpAMPTLSInsecureSkipVerify))
	}
	return nil
}

const (
	// selfMetricsTrustDirName is the directory under storage.directory holding the certificates the
	// Collector process trusts for its own metrics.
	selfMetricsTrustDirName = "opamp-server-trust"
	selfMetricsTrustFile    = "opamp-server.pem"
	// envCertDir lists the directories Go reads its system certificate authorities from.
	envCertDir = "SSL_CERT_DIR"
	// presentedCertificateTimeout bounds reading the certificate the OpAMP server presents at startup.
	presentedCertificateTimeout = 10 * time.Second
)

// defaultCertDirs are Go's Linux defaults, kept after the trust directory so the system's own
// certificate authorities stay trusted.
var defaultCertDirs = []string{"/etc/ssl/certs", "/etc/pki/tls/certs"}

// installSelfMetricsTrust gives the Collector process the trust server::tls has, for its own metrics.
//
// Central offers the own-metrics destination over OpAMP on the OpAMP endpoint's host, and the Supervisor
// renders that exporter from a template with no TLS settings, so it verifies Central against the system
// certificate authorities only. Go reads those from SSL_CERT_DIR, so the Collector is given a directory
// holding the CA bundle or, with verification disabled, the certificate the server presents now. That
// widens the Collector's trust process-wide, which is the trust the deployment already gave the server.
//
// Never fatal: without its own metrics the Collector is still configured and running.
func installSelfMetricsTrust(cfg *config.Supervisor, logger *zap.Logger) {
	dir := filepath.Join(cfg.Storage.Directory, selfMetricsTrustDirName)
	// Cleared first, so a certificate written for an earlier deployment is not trusted after its setting
	// is removed.
	if err := os.RemoveAll(dir); err != nil {
		logger.Warn("could not clear the Collector's OpAMP server trust directory; its own metrics may "+
			"trust a certificate an earlier deployment configured", zap.String("path", dir), zap.Error(err))
		return
	}

	// A ws:// or http:// endpoint is offered own metrics over plain http, so there is nothing to trust.
	if u, err := url.Parse(cfg.Server.Endpoint); err != nil || (u.Scheme != "wss" && u.Scheme != "https") {
		return
	}

	var trusted []byte
	switch {
	case cfg.Server.TLS.InsecureSkipVerify:
		presented, err := presentedCertificates(cfg.Server.Endpoint)
		if err != nil {
			logger.Warn("could not read the certificate the OpAMP server presents; the Collector's own "+
				"metrics will not reach it until the Supervisor restarts", zap.Error(err))
			return
		}
		trusted = presented
	case cfg.Server.TLS.CAPem != "":
		trusted = []byte(cfg.Server.TLS.CAPem)
	default:
		return
	}

	if err := os.MkdirAll(dir, bootstrapStorageMode); err != nil {
		logger.Warn("could not create the Collector's OpAMP server trust directory; its own metrics will "+
			"not reach the server", zap.String("path", dir), zap.Error(err))
		return
	}
	if err := os.WriteFile(filepath.Join(dir, selfMetricsTrustFile), trusted, bootstrapFileMode); err != nil {
		logger.Warn("could not write the Collector's OpAMP server trust; its own metrics will not reach "+
			"the server", zap.String("path", dir), zap.Error(err))
		return
	}

	base := cfg.Agent.Env[envCertDir]
	if base == "" {
		base = os.Getenv(envCertDir)
	}
	if base == "" {
		base = strings.Join(defaultCertDirs, string(os.PathListSeparator))
	}
	if cfg.Agent.Env == nil {
		cfg.Agent.Env = map[string]string{}
	}
	cfg.Agent.Env[envCertDir] = dir + string(os.PathListSeparator) + base
	logger.Info("the Collector trusts the OpAMP server's certificate for its own metrics",
		zap.String(envCertDir, cfg.Agent.Env[envCertDir]))
}

// presentedCertificates returns, PEM-encoded, the certificates the OpAMP server presents.
func presentedCertificates(endpoint string) ([]byte, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("parse the OpAMP endpoint: %w", err)
	}
	address := u.Host
	if u.Port() == "" {
		address = net.JoinHostPort(u.Hostname(), "443")
	}
	dialer := &net.Dialer{Timeout: presentedCertificateTimeout}
	//nolint:gosec // The deployment disabled verification of this server; this reads what it presents.
	conn, err := tls.DialWithDialer(dialer, "tcp", address, &tls.Config{InsecureSkipVerify: true, ServerName: u.Hostname()})
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", address, err)
	}
	defer conn.Close()

	var out bytes.Buffer
	for _, certificate := range conn.ConnectionState().PeerCertificates {
		if err := pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw}); err != nil {
			return nil, err
		}
	}
	if out.Len() == 0 {
		return nil, fmt.Errorf("%s presented no certificate", address)
	}
	return out.Bytes(), nil
}
