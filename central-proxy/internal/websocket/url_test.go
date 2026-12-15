package websocketserver

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

const testQuery = "proxyID=p&platformName=c&version=v1.40.0&platformType=k8s"

// legacyProxyURL is the URL building that shipped before schemes were accepted.
// Values without a scheme must keep producing exactly this URL.
func legacyProxyURL(wsURL string) string {
	scheme := "ws"
	if strings.HasSuffix(wsURL, ":443") {
		scheme = "wss"
	}
	u := url.URL{Scheme: scheme, Host: wsURL, Path: "/ws/proxy", RawQuery: testQuery}
	return u.String()
}

func TestBuildProxyURL_NoSchemeKeepsLegacyURL(t *testing.T) {
	for _, in := range []string{
		"odigos-central.example.com",
		"odigos-central.example.com:443",
		"odigos-central.example.com:8081",
		"localhost:8081",
		"central-backend.odigos-central:8081",
		"central-backend.odigos-central.svc.cluster.local:8081",
		"10.0.0.5:443",
		"10.0.0.5:8081",
		"[::1]:443",
		"[::1]:8081",
	} {
		t.Run(in, func(t *testing.T) {
			got, err := buildProxyURL(in, testQuery)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if want := legacyProxyURL(in); got.String() != want {
				t.Fatalf("got %q, want legacy %q", got.String(), want)
			}
		})
	}
}

func TestBuildProxyURL_WithScheme(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"https://odigos-central.example.com", "wss://odigos-central.example.com/ws/proxy"},
		{"https://odigos-central.example.com/", "wss://odigos-central.example.com/ws/proxy"},
		{"https://odigos-central.example.com:443", "wss://odigos-central.example.com:443/ws/proxy"},
		{"https://central-backend.example.com:8081", "wss://central-backend.example.com:8081/ws/proxy"},
		{"HTTPS://odigos-central.example.com", "wss://odigos-central.example.com/ws/proxy"},
		{"wss://odigos-central.example.com", "wss://odigos-central.example.com/ws/proxy"},
		{"http://central-backend.odigos-central:8081", "ws://central-backend.odigos-central:8081/ws/proxy"},
		{"ws://localhost:8081", "ws://localhost:8081/ws/proxy"},
		{"http://odigos-central.example.com", "ws://odigos-central.example.com/ws/proxy"},
		{"https://[::1]:8443", "wss://[::1]:8443/ws/proxy"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := buildProxyURL(tc.in, testQuery)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if want := fmt.Sprintf("%s?%s", tc.want, testQuery); got.String() != want {
				t.Fatalf("got %q, want %q", got.String(), want)
			}
		})
	}
}

func TestBuildProxyURL_Invalid(t *testing.T) {
	for _, in := range []string{
		"ftp://odigos-central.example.com",
		"https://",
		"https://odigos-central.example.com/central",
		"https://odigos-central.example.com/ws/proxy",
		"https://odigos-central.example.com?x=1",
		"https://odigos-central.example.com#frag",
		"https://odigos-central.example.com:port",
		"odigos-central.example.com:443/ws/proxy",
		"odigos-central.example.com/central",
		"odigos-central.example.com:443?x=1",
		"odigos-central.example.com:443#frag",
		"odigos-central.example.com//",
		"/",
	} {
		t.Run(in, func(t *testing.T) {
			if got, err := buildProxyURL(in, testQuery); err == nil {
				t.Fatalf("expected an error, got %q", got.String())
			} else if !strings.Contains(err.Error(), in) {
				t.Fatalf("error should name the configured value, got %v", err)
			}
		})
	}
}

func TestBuildProxyURL_Normalizes(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{" odigos-central.example.com:443", "wss://odigos-central.example.com:443/ws/proxy"},
		{"odigos-central.example.com:443 ", "wss://odigos-central.example.com:443/ws/proxy"},
		{"odigos-central.example.com:443\n", "wss://odigos-central.example.com:443/ws/proxy"},
		{"odigos-central.example.com:443/", "wss://odigos-central.example.com:443/ws/proxy"},
		{"odigos-central.example.com:8081/", "ws://odigos-central.example.com:8081/ws/proxy"},
		{"odigos-central.example.com/", "ws://odigos-central.example.com/ws/proxy"},
		{"  https://odigos-central.example.com/\n", "wss://odigos-central.example.com/ws/proxy"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := buildProxyURL(tc.in, testQuery)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if want := fmt.Sprintf("%s?%s", tc.want, testQuery); got.String() != want {
				t.Fatalf("got %q, want %q", got.String(), want)
			}
		})
	}
}

func TestBuildProxyURL_RejectsUserInfoWithoutLeakingIt(t *testing.T) {
	for _, in := range []string{
		"https://admin:s3cret@odigos-central.example.com",
		"https://admin:s3cret@odigos-central.example.com:port",
		"wss://s3cret@odigos-central.example.com",
		"admin:s3cret@odigos-central.example.com:443",
	} {
		t.Run(in, func(t *testing.T) {
			_, err := buildProxyURL(in, testQuery)
			if err == nil {
				t.Fatal("expected an error")
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("error leaks the password: %v", err)
			}
			if !strings.Contains(err.Error(), "odigos-central.example.com") {
				t.Fatalf("error should still name the host, got %v", err)
			}
		})
	}
}

// Every value whose handling changed, accepted or rejected, must have been unusable before:
// the legacy code built a URL that doesn't parse, so it never connected.
func TestBuildProxyURL_ChangedValuesNeverWorkedBefore(t *testing.T) {
	for _, in := range []string{
		"https://odigos-central.example.com",
		"https://odigos-central.example.com:443",
		"https://central-backend.example.com:8081",
		"wss://odigos-central.example.com",
		"http://central-backend.odigos-central:8081",
		"ws://localhost:8081",
		" odigos-central.example.com:443",
		"odigos-central.example.com:443 ",
		"odigos-central.example.com:443\n",
		"odigos-central.example.com:443/",
		"odigos-central.example.com/",
		"odigos-central.example.com:443/ws/proxy",
		"odigos-central.example.com:443?x=1",
		"odigos-central.example.com:443#frag",
		"admin:s3cret@odigos-central.example.com:443",
	} {
		t.Run(in, func(t *testing.T) {
			legacy := legacyProxyURL(in)
			if _, err := url.Parse(legacy); err == nil {
				t.Fatalf("legacy URL %q parses, so changing how %q is handled could break a working install", legacy, in)
			}
		})
	}
}
