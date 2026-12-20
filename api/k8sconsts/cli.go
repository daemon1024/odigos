package k8sconsts

// Diagnose command
const (
	LogsDir    = "Logs"
	CRDsDir    = "CRDs"
	ProfileDir = "Profile"
	MetricsDir = "Metrics"
)

const (
	CliImageName        = "odigos-cli"
	CliOffsetsImageName = "odigos-cli-offsets"
)

// Helm constants
const (
	DefaultHelmChart          = "odigos/odigos"
	OdigosHelmRepoName        = "odigos"
	DefaultCentralHelmChart   = "odigos/odigos-central"
	OdigosCentralHelmRepoName = "odigos-central"
	DefaultCentralReleaseName = "odigos-central"
)

// A chart named odigos/<name> is pulled from <OdigosHelmChartsOCIRepo>/<name>.
const (
	OdigosHelmChartsOCIRepo = "oci://" + OdigosImagePrefix + "/charts"
	OdigosRegistryUsername  = "odigos"
)
