package k8sconsts

import "fmt"

const (
	OdigosInsightsServiceName = "odigos-insights"
	OdigosInsightsOTLPPort    = 4317
	OdigosInsightsHTTPPort    = 8080

	// OdigosInsightsHeadlessServiceName is a headless (ClusterIP: None)
	// companion Service that fronts the insights pods on the OTLP gRPC port.
	// The cluster gateway targets this name via the dns:/// resolver so it can
	// client-side load balance (round_robin) across all insights replicas,
	// instead of pinning to a single pod behind the regular ClusterIP VIP.
	OdigosInsightsHeadlessServiceName = "odigos-insights-headless"

	// OdigosInterrogationIDLabel is set on an InstrumentationRule created by an
	// interrogation. The value is the interrogation's id (a UUID).
	OdigosInterrogationIDLabel = "odigos.io/interrogation-id"
	// OdigosInterrogationRoundLabel is set on an InstrumentationRule created by an
	// interrogation. The value is the round that examines the rule's newest probes,
	// the one after the round that added them, in decimal ("2", "3", ...).
	OdigosInterrogationRoundLabel = "odigos.io/interrogation-round"
)

// InsightsHTTPEndpoint returns the base URL of the insights HTTP API in the
// given namespace (Kubernetes cluster DNS: odigos-insights.<namespace>).
func InsightsHTTPEndpoint(namespace string) string {
	return fmt.Sprintf("http://%s.%s:%d", OdigosInsightsServiceName, namespace, OdigosInsightsHTTPPort)
}
