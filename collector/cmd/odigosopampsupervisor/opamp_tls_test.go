// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

// TestOpAMPTLSDecidesWhetherASelfSignedCentralIsTrusted reproduces a self-hosted Central whose ingress
// serves a self-signed certificate: refused by default with x509 "unknown authority", and trusted once
// the deployment supplies its CA or disables verification.
func TestOpAMPTLSDecidesWhetherASelfSignedCentralIsTrusted(t *testing.T) {
	central := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(central.Close)
	centralCA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: central.Certificate().Raw}))

	for _, tc := range []struct {
		name        string
		env         map[string]string
		wantTrusted bool
	}{
		{name: "default", wantTrusted: false},
		{name: "central's CA", env: map[string]string{EnvOpAMPTLSCAPEM: centralCA}, wantTrusted: true},
		{name: "skip-verify", env: map[string]string{EnvOpAMPTLSInsecureSkipVerify: "true"}, wantTrusted: true},
		{name: "skip-verify off", env: map[string]string{EnvOpAMPTLSInsecureSkipVerify: "false"}, wantTrusted: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvOpAMPTLSCAPEM, "")
			t.Setenv(EnvOpAMPTLSInsecureSkipVerify, "")
			for name, value := range tc.env {
				t.Setenv(name, value)
			}

			var cfg config.Supervisor
			if err := installOpAMPTLS(&cfg, zaptest.NewLogger(t)); err != nil {
				t.Fatalf("installOpAMPTLS: %v", err)
			}
			tlsConfig, err := cfg.Server.TLS.LoadTLSConfig(context.Background())
			if err != nil {
				t.Fatalf("LoadTLSConfig: %v", err)
			}

			conn, err := tls.Dial("tcp", central.Listener.Addr().String(), tlsConfig)
			if conn != nil {
				_ = conn.Close()
			}
			if trusted := err == nil; trusted != tc.wantTrusted {
				t.Errorf("handshake error = %v, want trusted = %v", err, tc.wantTrusted)
			}
			var unknownAuthority x509.UnknownAuthorityError
			if !tc.wantTrusted && !errors.As(err, &unknownAuthority) {
				t.Errorf("handshake error = %v, want x509 unknown authority", err)
			}
		})
	}
}

func TestOpAMPTLSRefusesANonBooleanSkipVerify(t *testing.T) {
	t.Setenv(EnvOpAMPTLSCAPEM, "")
	t.Setenv(EnvOpAMPTLSInsecureSkipVerify, "yes please")

	var cfg config.Supervisor
	if err := installOpAMPTLS(&cfg, zaptest.NewLogger(t)); err == nil {
		t.Error("accepted a skip-verify value that is not a boolean")
	}
}

// selfMetricsURLEnv tells TestHelperSelfMetricsClient which URL to fetch when it runs as a child process.
const selfMetricsURLEnv = "ODIGOS_TEST_SELF_METRICS_URL"

// TestHelperSelfMetricsClient is not a test: it is the child process standing in for the Collector, whose
// own-metrics exporter verifies the server against the system certificate authorities.
func TestHelperSelfMetricsClient(t *testing.T) {
	target := os.Getenv(selfMetricsURLEnv)
	if target == "" {
		t.Skip("runs only as the child process of TestSelfMetricsTrustReachesTheCollectorProcess")
	}
	resp, err := http.Get(target)
	if err != nil {
		fmt.Fprint(os.Stderr, err)
		os.Exit(3)
	}
	_ = resp.Body.Close()
	os.Exit(0)
}

// TestSelfMetricsTrustReachesTheCollectorProcess runs a child process with the environment the Supervisor
// gives the Collector, against a self-signed server standing in for Central's own-metrics endpoint.
func TestSelfMetricsTrustReachesTheCollectorProcess(t *testing.T) {
	central := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(central.Close)
	centralCA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: central.Certificate().Raw}))

	for _, tc := range []struct {
		name        string
		tls         func(*config.Supervisor)
		wantTrusted bool
	}{
		{name: "default", tls: func(*config.Supervisor) {}, wantTrusted: false},
		{name: "central's CA", tls: func(cfg *config.Supervisor) {
			cfg.Server.TLS.CAPem = configopaque.String(centralCA)
		}, wantTrusted: true},
		{name: "skip-verify", tls: func(cfg *config.Supervisor) {
			cfg.Server.TLS.InsecureSkipVerify = true
		}, wantTrusted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg config.Supervisor
			cfg.Storage.Directory = t.TempDir()
			cfg.Server.Endpoint = "wss://" + central.Listener.Addr().String() + "/v1/opamp"
			tc.tls(&cfg)

			installSelfMetricsTrust(&cfg, zaptest.NewLogger(t))

			if !tc.wantTrusted && cfg.Agent.Env != nil {
				t.Errorf("agent::env = %v with no TLS settings, want it left unset", cfg.Agent.Env)
			}
			child := exec.Command(os.Args[0], "-test.run=^TestHelperSelfMetricsClient$")
			child.Env = append(os.Environ(), selfMetricsURLEnv+"="+central.URL, envCertDir+"=")
			for name, value := range cfg.Agent.Env {
				child.Env = append(child.Env, name+"="+value)
			}
			output, err := child.CombinedOutput()
			if trusted := err == nil; trusted != tc.wantTrusted {
				t.Errorf("child trusted the server = %v, want %v: %s", trusted, tc.wantTrusted, output)
			}
		})
	}
}

// TestSelfMetricsTrustForgetsAnEarlierDeployment: a certificate written for a setting that has since been
// removed must not stay trusted.
func TestSelfMetricsTrustForgetsAnEarlierDeployment(t *testing.T) {
	var cfg config.Supervisor
	cfg.Storage.Directory = t.TempDir()
	stale := filepath.Join(cfg.Storage.Directory, selfMetricsTrustDirName)
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, selfMetricsTrustFile), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	installSelfMetricsTrust(&cfg, zaptest.NewLogger(t))

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the trust directory from an earlier deployment is still there: %v", err)
	}
	if cfg.Agent.Env != nil {
		t.Errorf("agent::env = %v with no TLS settings, want it left unset", cfg.Agent.Env)
	}
}

// TestSelfMetricsTrustIsNotNeededInPlaintext: a ws:// endpoint gets its own metrics over plain http, so
// skip-verify must not try to read a certificate from a server that speaks no TLS.
func TestSelfMetricsTrustIsNotNeededInPlaintext(t *testing.T) {
	plain := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(plain.Close)

	var cfg config.Supervisor
	cfg.Storage.Directory = t.TempDir()
	cfg.Server.Endpoint = "ws://" + plain.Listener.Addr().String() + "/v1/opamp"
	cfg.Server.TLS.InsecureSkipVerify = true

	installSelfMetricsTrust(&cfg, zaptest.NewLogger(t, zaptest.Level(zap.WarnLevel)))

	if cfg.Agent.Env != nil {
		t.Errorf("agent::env = %v for a plaintext endpoint, want it left unset", cfg.Agent.Env)
	}
	if _, err := os.Stat(filepath.Join(cfg.Storage.Directory, selfMetricsTrustDirName)); !os.IsNotExist(err) {
		t.Errorf("a trust directory was written for a plaintext endpoint: %v", err)
	}
}
