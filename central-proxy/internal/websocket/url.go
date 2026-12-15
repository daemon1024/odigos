package websocketserver

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/odigos-io/odigos/central-proxy/internal/consts"
)

const proxyPath = "/ws/proxy"

// buildProxyURL turns the configured centralBackendURL into the WebSocket URL the proxy dials.
//
// Two forms are accepted:
//   - host[:port] with no scheme, the original form. It is used as the URL host as is, and
//     wss is chosen only when it ends in ":443". Existing installs rely on this, so it must
//     keep building exactly the same URL.
//   - a URL with a scheme (https, wss, http or ws). https and wss dial wss, http and ws dial ws,
//     and the port stays as given (or defaults by scheme).
//
// Everything else this function accepts or rejects (a scheme, surrounding whitespace, a trailing
// slash, a path, user info) used to build an invalid URL that never connected, so no working
// install depends on how it is handled.
func buildProxyURL(centralBackendURL string, rawQuery string) (*url.URL, error) {
	value := strings.TrimSpace(centralBackendURL)
	shown := redactUserInfo(value)

	if !strings.Contains(value, "://") {
		host := strings.TrimSuffix(value, "/")
		if host == "" {
			return nil, fmt.Errorf("invalid centralBackendURL %q: missing host", shown)
		}
		if strings.Contains(host, "@") {
			return nil, fmt.Errorf("invalid centralBackendURL %q: must not include a user name or password", shown)
		}
		if strings.ContainsAny(host, "/?#") {
			return nil, fmt.Errorf("invalid centralBackendURL %q: must be host:port, without a path, query or fragment", shown)
		}

		scheme := "ws"
		if strings.HasSuffix(host, ":443") {
			scheme = "wss"
		}
		return &url.URL{Scheme: scheme, Host: host, Path: proxyPath, RawQuery: rawQuery}, nil
	}

	parsed, err := url.Parse(value)
	if err != nil {
		// url.Error repeats the raw value, which may hold a password; keep only the cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("invalid centralBackendURL %q: %w", shown, err)
	}

	var scheme string
	switch strings.ToLower(parsed.Scheme) {
	case "https", "wss":
		scheme = "wss"
	case "http", "ws":
		scheme = "ws"
	default:
		return nil, fmt.Errorf("invalid centralBackendURL %q: unsupported scheme %q (use https, wss, http or ws)", shown, parsed.Scheme)
	}

	if parsed.User != nil {
		return nil, fmt.Errorf("invalid centralBackendURL %q: must not include a user name or password", shown)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("invalid centralBackendURL %q: missing host", shown)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return nil, fmt.Errorf("invalid centralBackendURL %q: must not include a path, got %q", shown, parsed.Path)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("invalid centralBackendURL %q: must not include a query or fragment", shown)
	}

	return &url.URL{Scheme: scheme, Host: parsed.Host, Path: proxyPath, RawQuery: rawQuery}, nil
}

// redactUserInfo hides anything before an "@" in the authority, so errors and logs never show a
// password typed into the URL.
func redactUserInfo(value string) string {
	start := 0
	if i := strings.Index(value, "://"); i >= 0 {
		start = i + len("://")
	}
	authority := value[start:]
	if end := strings.IndexAny(authority, "/?#"); end >= 0 {
		authority = authority[:end]
	}
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return value
	}
	return value[:start] + "xxxxx" + value[start+at:]
}

// proxyQuery builds the query string Central reads to identify this proxy.
func proxyQuery(proxyID, clusterName, odigosVersion string) string {
	return fmt.Sprintf("proxyID=%s&platformName=%s&version=%s&platformType=%s", proxyID, clusterName, odigosVersion, consts.PlatformTypeK8sString)
}
