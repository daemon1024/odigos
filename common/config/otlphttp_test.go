package config

import (
	"testing"

	"github.com/odigos-io/odigos/common"
	"github.com/stretchr/testify/assert"
)

func TestParseOtlpHttpEndpoint(t *testing.T) {
	type args struct {
		rawURL string
		port   string
		path   string
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		{
			name: "valid url with http scheme",
			args: args{
				rawURL: "http://localhost:4318",
				port:   "4318",
				path:   "",
			},
			want:    "http://localhost:4318",
			wantErr: false,
		},
		{
			name: "valid url with https scheme",
			args: args{
				rawURL: "https://localhost:4318",
				port:   "4318",
				path:   "",
			},
			want:    "https://localhost:4318",
			wantErr: false,
		},
		{
			name: "invalid scheme",
			args: args{
				rawURL: "invalid://localhost:4318",
				port:   "4318",
				path:   "",
			},
			want:    "",
			wantErr: true,
		},
		{
			name: "path allowed",
			args: args{
				rawURL: "http://localhost:4318/some-path",
				port:   "4318",
				path:   "/some-path",
			},
			want:    "http://localhost:4318/some-path",
			wantErr: false,
		},
		{
			name: "path mismatch not allowed",
			args: args{
				rawURL: "http://localhost:4318/some-path",
				port:   "4318",
				path:   "/some-other-path",
			},
			want:    "",
			wantErr: true,
		},
		{
			name: "path in URL allowed",
			args: args{
				rawURL: "http://localhost:4318/some-path",
				port:   "4318",
				path:   "",
			},
			want:    "http://localhost:4318/some-path",
			wantErr: false,
		},
		{
			name: "ipv4",
			args: args{
				rawURL: "http://127.0.0.1:4318",
				port:   "4318",
				path:   "",
			},
			want:    "http://127.0.0.1:4318",
			wantErr: false,
		},
		{
			name: "ipv6",
			args: args{
				rawURL: "http://[::1]:4318",
				port:   "4318",
				path:   "",
			},
			want:    "http://[::1]:4318",
			wantErr: false,
		},
		{
			name: "do not add port when missing",
			args: args{
				rawURL: "http://localhost",
				port:   "",
				path:   "",
			},
			want:    "http://localhost",
			wantErr: false,
		},
		{
			name: "do not add port when missing with ipv6",
			args: args{
				rawURL: "http://[::1]",
				port:   "",
				path:   "",
			},
			want:    "http://[::1]",
			wantErr: false,
		},
		{
			name: "host with dots",
			args: args{
				rawURL: "http://jaeger.tracing:4318",
				port:   "4318",
				path:   "",
			},
			want:    "http://jaeger.tracing:4318",
			wantErr: false,
		},
		{
			name: "non numeric port",
			args: args{
				rawURL: "http://localhost:port",
				port:   "",
				path:   "",
			},
			want:    "",
			wantErr: true,
		},
		{
			name: "non numeric port with ipv6",
			args: args{
				rawURL: "http://[::1]:port",
				port:   "",
				path:   "",
			},
			want:    "",
			wantErr: true,
		},
		{
			name: "default port",
			args: args{
				rawURL: "http://localhost",
				port:   "1234",
				path:   "",
			},
			want:    "http://localhost:1234",
			wantErr: false,
		},
		{
			name: "non default port",
			args: args{
				rawURL: "http://localhost:1234",
				port:   "1234",
				path:   "",
			},
			want:    "http://localhost:1234",
			wantErr: false,
		},
		{
			name: "default port missmatched",
			args: args{
				rawURL: "http://localhost:1234",
				port:   "1111",
				path:   "",
			},
			want:    "http://localhost:1234",
			wantErr: false,
		},
		{
			name: "whitespaces",
			args: args{
				rawURL: "  http://localhost:4318  ",
				port:   "4318",
				path:   "",
			},
			want:    "http://localhost:4318",
			wantErr: false,
		},
		{
			name:    "no scheme defaults to http",
			args:    args{rawURL: "localhost:4318", port: "4318", path: ""},
			want:    "http://localhost:4318",
			wantErr: false,
		},
		{
			name:    "no scheme, dotted host and no port",
			args:    args{rawURL: "collector.example.com", port: "4318", path: ""},
			want:    "http://collector.example.com:4318",
			wantErr: false,
		},
		{
			name:    "no scheme, ip and port",
			args:    args{rawURL: "10.0.0.1:4318", port: "", path: ""},
			want:    "http://10.0.0.1:4318",
			wantErr: false,
		},
		{
			name:    "no scheme, with path",
			args:    args{rawURL: "collector:4318/v1/traces", port: "", path: "/v1/traces"},
			want:    "http://collector:4318/v1/traces",
			wantErr: false,
		},
		{
			name:    "https is kept",
			args:    args{rawURL: "https://collector:4318", port: "", path: ""},
			want:    "https://collector:4318",
			wantErr: false,
		},
		{
			name:    "other scheme is still an error",
			args:    args{rawURL: "invalid://localhost:4318", port: "", path: ""},
			want:    "",
			wantErr: true,
		},
		{
			name:    "empty is an error",
			args:    args{rawURL: "   ", port: "4318", path: ""},
			want:    "",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseOtlpHttpEndpoint(tt.args.rawURL, tt.args.port, tt.args.path)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseOtlpHttpEndpoint() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("parseOtlpHttpEndpoint() = %v, want %v", got, tt.want)
			}
		})
	}
}

// A scheme-less endpoint is the format the destination spec tells users to enter
// ("The format is `host:port`"). net/http only negotiates TLS for an https URL, so defaulting
// such a value to http on a destination that enabled TLS exports in cleartext while the rendered
// exporter still says "insecure: false" and the UI still reads "TLS: Encrypted".
func TestOtlpHttpSchemeLessEndpointHonorsTls(t *testing.T) {
	tests := []struct {
		name         string
		config       map[string]string
		wantEndpoint string
	}{
		{
			name:         "no scheme and no tls stays http",
			config:       map[string]string{"OTLP_HTTP_ENDPOINT": "collector.example.com:4318"},
			wantEndpoint: "http://collector.example.com:4318",
		},
		{
			name: "no scheme with tls enabled becomes https",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":    "collector.example.com:4318",
				"OTLP_HTTP_TLS_ENABLED": "true",
				"OTLP_HTTP_CA_PEM":      "-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----",
			},
			wantEndpoint: "https://collector.example.com:4318",
		},
		{
			name: "no scheme with mtls enabled becomes https",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":     "collector.example.com:4318",
				"OTLP_HTTP_MTLS_ENABLED": "true",
			},
			wantEndpoint: "https://collector.example.com:4318",
		},
		{
			name: "an explicit scheme is never rewritten",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":    "http://collector.example.com:4318",
				"OTLP_HTTP_TLS_ENABLED": "true",
			},
			wantEndpoint: "http://collector.example.com:4318",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			currentConfig := &Config{
				Extensions: make(map[string]any),
				Exporters:  make(map[string]any),
				Service: Service{
					Extensions: []string{},
					Pipelines:  make(map[string]Pipeline),
				},
			}

			_, err := (&OTLPHttp{}).ModifyConfig(&mockDestination{id: "test-id", config: tt.config}, currentConfig)
			assert.NoError(t, err)

			exporterConfig := currentConfig.Exporters["otlp_http/generic-test-id"].(GenericMap)
			assert.Equal(t, tt.wantEndpoint, exporterConfig["endpoint"])

			// the scheme and the tls block must agree
			tls := exporterConfig["tls"].(GenericMap)
			tlsOn := tt.config["OTLP_HTTP_TLS_ENABLED"] == "true" || tt.config["OTLP_HTTP_MTLS_ENABLED"] == "true"
			assert.Equal(t, !tlsOn, tls["insecure"])
			if ca := tt.config["OTLP_HTTP_CA_PEM"]; ca != "" {
				assert.Equal(t, ca, tls["ca_pem"])
			}
		})
	}
}

func TestOtlpHttpPerSignalEndpointsHonorTls(t *testing.T) {
	currentConfig := &Config{
		Extensions: make(map[string]any),
		Exporters:  make(map[string]any),
		Service: Service{
			Extensions: []string{},
			Pipelines:  make(map[string]Pipeline),
		},
	}

	dest := &mockDestination{
		id: "test-id",
		config: map[string]string{
			"OTLP_HTTP_TRACES_ENDPOINT":   "collector.example.com:4318/v1/traces",
			"OTLP_HTTP_METRICS_ENDPOINT":  "collector.example.com:4318/v1/metrics",
			"OTLP_HTTP_LOGS_ENDPOINT":     "collector.example.com:4318/v1/logs",
			"OTLP_HTTP_PROFILES_ENDPOINT": "collector.example.com:4318/v1/profiles",
			"OTLP_HTTP_TLS_ENABLED":       "true",
		},
	}

	_, err := (&OTLPHttp{}).ModifyConfig(dest, currentConfig)
	assert.NoError(t, err)

	exporterConfig := currentConfig.Exporters["otlp_http/generic-test-id"].(GenericMap)
	assert.Equal(t, "https://collector.example.com:4318/v1/traces", exporterConfig["traces_endpoint"])
	assert.Equal(t, "https://collector.example.com:4318/v1/metrics", exporterConfig["metrics_endpoint"])
	assert.Equal(t, "https://collector.example.com:4318/v1/logs", exporterConfig["logs_endpoint"])
	assert.Equal(t, "https://collector.example.com:4318/v1/profiles", exporterConfig["profiles_endpoint"])
}

func TestOAuth2Configuration(t *testing.T) {
	tests := []struct {
		name            string
		config          map[string]string
		expectedError   bool
		expectedAuth    bool
		expectedExtName string
		expectedScopes  []string
		expectTLSConfig bool
	}{
		{
			name: "OAuth2 enabled with all parameters",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":         "https://example.com:4318",
				"OTLP_HTTP_OAUTH2_ENABLED":   "true",
				"OTLP_HTTP_OAUTH2_CLIENT_ID": "test-client-id",
				"OTLP_HTTP_OAUTH2_TOKEN_URL": "https://auth.example.com/token",
				"OTLP_HTTP_OAUTH2_SCOPES":    "api.metrics,api.traces",
				"OTLP_HTTP_OAUTH2_AUDIENCE":  "api.example.com",
				// Note: OTLP_HTTP_OAUTH2_CLIENT_SECRET is handled separately through secrets
			},
			expectedAuth:    true,
			expectedExtName: "oauth2client/otlphttp-test-id",
			expectedScopes:  []string{"api.metrics", "api.traces"},
			expectTLSConfig: true,
		},
		{
			name: "Real user configuration",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":             "http://eden.com",
				"OTLP_HTTP_COMPRESSION":          "none",
				"OTLP_HTTP_TLS_ENABLED":          "false",
				"OTLP_HTTP_INSECURE_SKIP_VERIFY": "false",
				"OTLP_HTTP_OAUTH2_ENABLED":       "true",
				"OTLP_HTTP_OAUTH2_CLIENT_ID":     "123123",
				"OTLP_HTTP_OAUTH2_TOKEN_URL":     "https://gooogle.com",
				"OTLP_HTTP_OAUTH2_SCOPES":        "asdasd",
				"OTLP_HTTP_OAUTH2_AUDIENCE":      "ccccx",
				// Client secret stored separately in secret
			},
			expectedAuth:    true,
			expectedExtName: "oauth2client/otlphttp-test-id",
			expectedScopes:  []string{"asdasd"},
			expectTLSConfig: true,
		},
		{
			name: "TLS enabled without authentication",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":    "https://example.com:4318",
				"OTLP_HTTP_TLS_ENABLED": "true",
			},
			expectedAuth:    false,
			expectTLSConfig: true,
		},
		{
			name: "mTLS enabled adds client cert and key env placeholders",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":     "https://example.com:4318",
				"OTLP_HTTP_TLS_ENABLED":  "true",
				"OTLP_HTTP_MTLS_ENABLED": "true",
				"OTLP_HTTP_CA_PEM":       "-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----",
			},
			expectedAuth:    false,
			expectTLSConfig: true,
		},
		{
			name: "mTLS enabled forces TLS when TLS was disabled",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":     "https://example.com:4318",
				"OTLP_HTTP_TLS_ENABLED":  "false",
				"OTLP_HTTP_MTLS_ENABLED": "true",
			},
			expectedAuth:    false,
			expectTLSConfig: true,
		},
		{
			name: "Basic Auth without TLS",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":            "https://example.com:4318",
				"OTLP_HTTP_TLS_ENABLED":         "false",
				"OTLP_HTTP_BASIC_AUTH_USERNAME": "user",
				"OTLP_HTTP_BASIC_AUTH_PASSWORD": "pass",
			},
			expectedAuth:    true,
			expectedExtName: "basicauth/otlphttp-test-id",
			expectTLSConfig: true,
		},
		{
			name: "Neither TLS nor authentication - no TLS config",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT": "http://example.com:4318",
				// No TLS, no OAuth2, no Basic Auth
			},
			expectedAuth:    false,
			expectTLSConfig: true,
		},
		{
			name: "OAuth2 disabled",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":       "https://example.com:4318",
				"OTLP_HTTP_OAUTH2_ENABLED": "false",
			},
			expectedAuth:    false,
			expectTLSConfig: true,
		},
		{
			name: "OAuth2 enabled but missing required fields",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":         "https://example.com:4318",
				"OTLP_HTTP_OAUTH2_ENABLED":   "true",
				"OTLP_HTTP_OAUTH2_CLIENT_ID": "test-client-id",
				// Missing TOKEN_URL
			},
			expectedError: true,
		},
		{
			name: "Basic Auth takes precedence when OAuth2 disabled",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":            "https://example.com:4318",
				"OTLP_HTTP_OAUTH2_ENABLED":      "false",
				"OTLP_HTTP_BASIC_AUTH_USERNAME": "user",
				"OTLP_HTTP_BASIC_AUTH_PASSWORD": "pass",
			},
			expectedAuth:    true,
			expectedExtName: "basicauth/otlphttp-test-id",
			expectTLSConfig: true,
		},
		{
			name: "OAuth2 takes precedence over Basic Auth",
			config: map[string]string{
				"OTLP_HTTP_ENDPOINT":            "https://example.com:4318",
				"OTLP_HTTP_OAUTH2_ENABLED":      "true",
				"OTLP_HTTP_OAUTH2_CLIENT_ID":    "test-client-id",
				"OTLP_HTTP_OAUTH2_TOKEN_URL":    "https://auth.example.com/token",
				"OTLP_HTTP_BASIC_AUTH_USERNAME": "user",
				"OTLP_HTTP_BASIC_AUTH_PASSWORD": "pass",
			},
			expectedAuth:    true,
			expectedExtName: "oauth2client/otlphttp-test-id",
			expectTLSConfig: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a mock destination
			dest := &mockDestination{
				id:     "test-id",
				config: tt.config,
			}

			// Create OTLP HTTP configurator
			otlpHttp := &OTLPHttp{}

			// Create initial config
			config := &Config{
				Extensions: make(map[string]any),
				Exporters:  make(map[string]any),
				Service: Service{
					Extensions: []string{},
					Pipelines:  make(map[string]Pipeline),
				},
			}

			// Apply the configuration
			pipelineNames, err := otlpHttp.ModifyConfig(dest, config)
			if tt.expectedError {
				assert.Error(t, err)
				return
			}

			if tt.config["OTLP_HTTP_ENDPOINT"] == "" {
				// Should fail if no endpoint
				assert.Error(t, err)
				return
			}

			assert.NoError(t, err)
			assert.NotEmpty(t, pipelineNames)

			// Check exporter configuration
			exporterName := "otlp_http/generic-test-id"
			assert.Contains(t, config.Exporters, exporterName)
			exporterConfig := config.Exporters[exporterName].(GenericMap)

			// Check TLS configuration presence
			if tt.expectTLSConfig {
				assert.Contains(t, exporterConfig, "tls", "TLS config should be present")
				tlsConfig := exporterConfig["tls"].(GenericMap)
				// When authentication is used without explicit TLS, it should be insecure: true
				// When TLS or mTLS is explicitly enabled, it should be insecure: false
				finalTlsEnabled := tt.config["OTLP_HTTP_TLS_ENABLED"] == "true" || tt.config["OTLP_HTTP_MTLS_ENABLED"] == "true"
				expectedInsecure := !finalTlsEnabled
				assert.Equal(t, expectedInsecure, tlsConfig["insecure"].(bool))

				if tt.config["OTLP_HTTP_MTLS_ENABLED"] == "true" {
					assert.Equal(t, "${ODIGOS_DEST_test_id_OTLP_HTTP_CLIENT_CERT_PEM}", tlsConfig["cert_pem"])
					assert.Equal(t, "${ODIGOS_DEST_test_id_OTLP_HTTP_CLIENT_KEY_PEM}", tlsConfig["key_pem"])
				} else {
					assert.NotContains(t, tlsConfig, "cert_pem")
					assert.NotContains(t, tlsConfig, "key_pem")
				}

				if caPem, ok := tt.config["OTLP_HTTP_CA_PEM"]; ok && caPem != "" {
					assert.Equal(t, caPem, tlsConfig["ca_pem"])
				}
			} else {
				assert.NotContains(t, exporterConfig, "tls", "TLS config should NOT be present when neither TLS nor authentication are enabled")
			}

			// Check if OAuth2 extension is configured correctly
			if tt.expectedAuth {
				assert.Contains(t, config.Service.Extensions, tt.expectedExtName)
				assert.Contains(t, config.Extensions, tt.expectedExtName)

				// Verify the extension configuration
				if tt.expectedExtName == "oauth2client/otlphttp-test-id" {
					extConfig := config.Extensions[tt.expectedExtName].(GenericMap)
					assert.Equal(t, tt.config["OTLP_HTTP_OAUTH2_CLIENT_ID"], extConfig["client_id"])
					assert.Equal(t, "${ODIGOS_DEST_test_id_OTLP_HTTP_OAUTH2_CLIENT_SECRET}", extConfig["client_secret"])
					assert.Equal(t, tt.config["OTLP_HTTP_OAUTH2_TOKEN_URL"], extConfig["token_url"])

					if tt.expectedScopes != nil {
						assert.Equal(t, tt.expectedScopes, extConfig["scopes"])
					}

					if tt.config["OTLP_HTTP_OAUTH2_AUDIENCE"] != "" {
						endpointParams := extConfig["endpoint_params"].(GenericMap)
						assert.Equal(t, tt.config["OTLP_HTTP_OAUTH2_AUDIENCE"], endpointParams["audience"])
					}
				}

				// Verify exporter has auth configuration
				authConfig := exporterConfig["auth"].(GenericMap)
				assert.Equal(t, tt.expectedExtName, authConfig["authenticator"])
			} else {
				// Should not have OAuth2 extension
				assert.NotContains(t, config.Service.Extensions, "oauth2client/otlphttp-test-id")
				assert.NotContains(t, config.Extensions, "oauth2client/otlphttp-test-id")
				assert.Nil(t, exporterConfig["auth"])
			}
		})
	}
}

// Mock destination for testing
type mockDestination struct {
	id     string
	config map[string]string
	// when empty, all signals are reported as enabled
	signals []common.ObservabilitySignal
}

func (m *mockDestination) GetID() string {
	return m.id
}

func (m *mockDestination) GetExporterSettings() *ExporterSettings { return nil }
func (m *mockDestination) GetConfig() map[string]string {
	return m.config
}

func (m *mockDestination) GetSignals() []common.ObservabilitySignal {
	if len(m.signals) > 0 {
		return m.signals
	}
	return []common.ObservabilitySignal{
		common.TracesObservabilitySignal,
		common.MetricsObservabilitySignal,
		common.LogsObservabilitySignal,
	}
}

func (m *mockDestination) GetType() common.DestinationType {
	return common.OtlpHttpDestinationType
}
