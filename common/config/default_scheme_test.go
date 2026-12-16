package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/odigos-io/odigos/common"
)

func TestWithDefaultScheme(t *testing.T) {
	tests := []struct {
		in        string
		encrypted bool
		want      string
	}{
		{"localhost:4318", false, "http://localhost:4318"},
		{"localhost:4318", true, "https://localhost:4318"},
		{"10.0.0.1:9200/path", false, "http://10.0.0.1:9200/path"},
		{"collector.example", true, "https://collector.example"},
		// a scheme the user typed is never rewritten
		{"http://localhost", true, "http://localhost"},
		{"https://localhost", false, "https://localhost"},
		{"ftp://localhost:4318", false, "ftp://localhost:4318"},
		{"", true, ""},
		// a mistyped scheme is left for the caller to reject, not turned into a host name
		{"https:/es.internal", false, "https:/es.internal"},
		{"http:/es.internal", true, "http:/es.internal"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, withDefaultScheme(tt.in, tt.encrypted), tt.in)
	}
}

// A scheme-less endpoint gets a default scheme: https when the destination asked for TLS
// or is a managed service that is sent a credential, http otherwise. net/http only does a TLS handshake for an https URL, so http with TLS
// settings would export in cleartext.
func TestSchemelessEndpointDefaultScheme(t *testing.T) {
	signals := []common.ObservabilitySignal{common.TracesObservabilitySignal}
	newConfig := func() *Config {
		return &Config{Exporters: GenericMap{}, Processors: GenericMap{}, Extensions: GenericMap{}, Connectors: GenericMap{}, Service: Service{Pipelines: map[string]Pipeline{}}}
	}

	t.Run("appdynamics", func(t *testing.T) {
		for in, want := range map[string]string{
			"abc.saas.appdynamics.com":         "https://abc.saas.appdynamics.com",
			"https://abc.saas.appdynamics.com": "https://abc.saas.appdynamics.com",
			"http://appd.internal:8090":        "http://appd.internal:8090",
		} {
			cfg := newConfig()
			dest := &mockDestination{id: "d", signals: signals, config: map[string]string{
				APPDYNAMICS_ENDPOINT_URL: in, APPDYNAMICS_ACCOUNT_NAME: "acct",
			}}
			_, err := (&AppDynamics{}).ModifyConfig(dest, cfg)
			require.NoError(t, err)
			assert.Equal(t, want, cfg.Exporters["otlp_http/appdynamics-d"].(GenericMap)["endpoint"])
		}

		_, err := (&AppDynamics{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: map[string]string{
			APPDYNAMICS_ENDPOINT_URL: "ftp://abc.saas.appdynamics.com", APPDYNAMICS_ACCOUNT_NAME: "acct",
		}}, newConfig())
		require.Error(t, err)
	})

	t.Run("openobserve", func(t *testing.T) {
		for in, want := range map[string]string{
			"api.openobserve.ai/api/default":               "https://api.openobserve.ai/api/default",
			"https://api.openobserve.ai/api/default":       "https://api.openobserve.ai/api/default",
			"http://openobserve.internal:5080/api/default": "http://openobserve.internal:5080/api/default",
		} {
			cfg := newConfig()
			dest := &mockDestination{id: "d", signals: signals, config: map[string]string{
				OPEN_OBSERVE_ENDPOINT: in, OPEN_OBSERVE_STREAM_NAME: "default",
			}}
			_, err := (&OpenObserve{}).ModifyConfig(dest, cfg)
			require.NoError(t, err)
			assert.Equal(t, want, cfg.Exporters["otlp_http/openobserve-d"].(GenericMap)["endpoint"])
		}

		// whitespace is trimmed before the scheme is added
		cfg := newConfig()
		_, err := (&OpenObserve{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: map[string]string{
			OPEN_OBSERVE_ENDPOINT: " api.openobserve.ai/api/default ", OPEN_OBSERVE_STREAM_NAME: "default",
		}}, cfg)
		require.NoError(t, err)
		assert.Equal(t, "https://api.openobserve.ai/api/default", cfg.Exporters["otlp_http/openobserve-d"].(GenericMap)["endpoint"])

		for _, in := range []string{"", "  ", "ftp://openobserve.internal:5080"} {
			_, err := (&OpenObserve{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: map[string]string{
				OPEN_OBSERVE_ENDPOINT: in, OPEN_OBSERVE_STREAM_NAME: "default",
			}}, newConfig())
			require.Error(t, err, "%q", in)
		}
	})

	t.Run("elasticsearch", func(t *testing.T) {
		tests := []struct {
			name   string
			config map[string]string
			want   string
		}{
			{"no tls", map[string]string{ElasticsearchUrlKey: "es.internal:9200"}, "http://es.internal:9200"},
			{"no port", map[string]string{ElasticsearchUrlKey: "es.internal"}, "http://es.internal:9200"},
			{"tls checkbox", map[string]string{ElasticsearchUrlKey: "es.internal:9200", esTlsKey: "true"}, "https://es.internal:9200"},
			{"ca pem", map[string]string{ElasticsearchUrlKey: "es.internal:9200", esCaPem: "CA"}, "https://es.internal:9200"},
			{"explicit http is kept", map[string]string{ElasticsearchUrlKey: "http://es.internal:9200", esTlsKey: "true"}, "http://es.internal:9200"},
		}
		for _, tt := range tests {
			cfg := newConfig()
			_, err := (&Elasticsearch{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: tt.config}, cfg)
			require.NoError(t, err, tt.name)
			assert.Equal(t, []string{tt.want}, cfg.Exporters["elasticsearch/d"].(GenericMap)["endpoints"], tt.name)
		}

		for _, in := range []string{":9200", "http://:9200", "https:/es.internal"} {
			_, err := (&Elasticsearch{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: map[string]string{ElasticsearchUrlKey: in}}, newConfig())
			require.Error(t, err, "%q", in)
		}
	})

	t.Run("victorialogs", func(t *testing.T) {
		signals := []common.ObservabilitySignal{common.LogsObservabilitySignal}
		tests := []struct {
			name   string
			config map[string]string
			want   string
		}{
			{"no tls", map[string]string{"VICTORIA_LOGS_ENDPOINT": "vl.internal:9428"}, "http://vl.internal:9428/insert/opentelemetry/v1/logs"},
			{"ca pem", map[string]string{"VICTORIA_LOGS_ENDPOINT": "vl.internal:9428", "VICTORIA_LOGS_CA_PEM": "CA"}, "https://vl.internal:9428/insert/opentelemetry/v1/logs"},
			{"skip verify", map[string]string{"VICTORIA_LOGS_ENDPOINT": "vl.internal:9428", "VICTORIA_LOGS_INSECURE_SKIP_VERIFY": "true"}, "https://vl.internal:9428/insert/opentelemetry/v1/logs"},
			{"explicit http is kept", map[string]string{"VICTORIA_LOGS_ENDPOINT": "http://vl.internal:9428", "VICTORIA_LOGS_CA_PEM": "CA"}, "http://vl.internal:9428/insert/opentelemetry/v1/logs"},
		}
		for _, tt := range tests {
			cfg := newConfig()
			_, err := (&VictoriaLogs{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: tt.config}, cfg)
			require.NoError(t, err, tt.name)
			for name, exp := range cfg.Exporters {
				m := exp.(GenericMap)
				assert.Equal(t, tt.want, m["logs_endpoint"], tt.name+" "+name)
				assert.Equal(t, !strings.HasPrefix(tt.want, "https://"), m["tls"].(GenericMap)["insecure"], tt.name)
			}
			assert.Len(t, cfg.Exporters, 1, tt.name)
		}
	})

	t.Run("victoriatraces", func(t *testing.T) {
		tests := []struct {
			name   string
			config map[string]string
			want   string
		}{
			{"no tls", map[string]string{"VICTORIA_TRACES_ENDPOINT": "vt.internal:10428"}, "http://vt.internal:10428/insert/opentelemetry/v1/traces"},
			{"ca pem", map[string]string{"VICTORIA_TRACES_ENDPOINT": "vt.internal:10428", otlpHttpCaPemKey: "CA"}, "https://vt.internal:10428/insert/opentelemetry/v1/traces"},
			{"explicit http is kept", map[string]string{"VICTORIA_TRACES_ENDPOINT": "http://vt.internal:10428", otlpHttpCaPemKey: "CA"}, "http://vt.internal:10428/insert/opentelemetry/v1/traces"},
		}
		for _, tt := range tests {
			cfg := newConfig()
			_, err := (&VictoriaTraces{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: tt.config}, cfg)
			require.NoError(t, err, tt.name)
			require.Len(t, cfg.Exporters, 1, tt.name)
			for _, exp := range cfg.Exporters {
				m := exp.(GenericMap)
				assert.Equal(t, tt.want, m["traces_endpoint"], tt.name)
				assert.Equal(t, !strings.HasPrefix(tt.want, "https://"), m["tls"].(GenericMap)["insecure"], tt.name)
			}
		}
	})

	// Managed services with a token: a scheme-less endpoint must not send it over http.
	t.Run("managed destinations default to https", func(t *testing.T) {
		tests := []struct {
			configer Configer
			config   map[string]string
			key      string
			want     string
		}{
			{&Lumigo{}, map[string]string{"LUMIGO_ENDPOINT": "ga-otlp.lumigo-tracer-edge.golumigo.com"}, "LUMIGO_ENDPOINT", "https://ga-otlp.lumigo-tracer-edge.golumigo.com"},
			{&Traceloop{}, map[string]string{"TRACELOOP_ENDPOINT": "api.traceloop.com"}, "TRACELOOP_ENDPOINT", "https://api.traceloop.com"},
			{&Oracle{}, map[string]string{"ORACLE_ENDPOINT": "abc.apm-agt.us-ashburn-1.oci.oraclecloud.com", "ORACLE_DATA_KEY_TYPE": "private"}, "ORACLE_ENDPOINT", "https://abc.apm-agt.us-ashburn-1.oci.oraclecloud.com/20200101/opentelemetry"},
			{&Greptime{}, map[string]string{"GREPTIME_ENDPOINT": "x.us-west-2.aws.greptime.cloud", "GREPTIME_DB_NAME": "db", "GREPTIME_BASIC_USERNAME": "u"}, "GREPTIME_ENDPOINT", "https://x.us-west-2.aws.greptime.cloud/v1/otlp"},
			{&VictoriaMetricsCloud{}, map[string]string{"VICTORIA_METRICS_CLOUD_ENDPOINT": "gw.victoriametrics.cloud"}, "VICTORIA_METRICS_CLOUD_ENDPOINT", "https://gw.victoriametrics.cloud/opentelemetry"},
			{&Bonree{}, map[string]string{"BONREE_ENDPOINT": "oneupload.bonree.com"}, "BONREE_ENDPOINT", "https://oneupload.bonree.com"},
			{&Tingyun{}, map[string]string{"TINGYUN_ENDPOINT": "otlp.tingyun.com"}, "TINGYUN_ENDPOINT", "https://otlp.tingyun.com"},
		}
		all := []common.ObservabilitySignal{common.TracesObservabilitySignal, common.MetricsObservabilitySignal, common.LogsObservabilitySignal}
		for _, tt := range tests {
			cfg := newConfig()
			_, err := tt.configer.ModifyConfig(&mockDestination{id: "d", signals: all, config: tt.config}, cfg)
			require.NoError(t, err, tt.key)
			require.Len(t, cfg.Exporters, 1, tt.key)
			for _, exp := range cfg.Exporters {
				assert.Equal(t, tt.want, exp.(GenericMap)["endpoint"], tt.key)
			}

			// a scheme the user typed is kept
			tt.config[tt.key] = "http://" + tt.config[tt.key]
			cfg = newConfig()
			_, err = tt.configer.ModifyConfig(&mockDestination{id: "d", signals: all, config: tt.config}, cfg)
			require.NoError(t, err, tt.key)
			require.Len(t, cfg.Exporters, 1, tt.key)
			for _, exp := range cfg.Exporters {
				assert.True(t, strings.HasPrefix(exp.(GenericMap)["endpoint"].(string), "http://"), tt.key)
			}
		}
	})

	t.Run("whitespace is trimmed before the scheme is added", func(t *testing.T) {
		cfg := newConfig()
		_, err := (&AppDynamics{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: map[string]string{
			APPDYNAMICS_ENDPOINT_URL: " abc.saas.appdynamics.com ", APPDYNAMICS_ACCOUNT_NAME: "acct",
		}}, cfg)
		require.NoError(t, err)
		assert.Equal(t, "https://abc.saas.appdynamics.com", cfg.Exporters["otlp_http/appdynamics-d"].(GenericMap)["endpoint"])

		cfg = newConfig()
		_, err = (&Elasticsearch{}).ModifyConfig(&mockDestination{id: "d", signals: signals, config: map[string]string{
			ElasticsearchUrlKey: " es.internal:9200 ",
		}}, cfg)
		require.NoError(t, err)
		assert.Equal(t, []string{"http://es.internal:9200"}, cfg.Exporters["elasticsearch/d"].(GenericMap)["endpoints"])
	})
}

// A value with no host is rejected instead of becoming "http://:4318", which dials localhost.
func TestSchemelessEndpointNeedsHost(t *testing.T) {
	for _, in := range []string{":4318", "/just/path", "//collector:4318", "?q=1", "http://:4318", "https:/collector"} {
		_, err := parseOtlpHttpEndpointWithDefaultScheme(in, "", "", false)
		require.Error(t, err, "%q", in)
	}
}
