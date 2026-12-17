package k8sconsts

import (
	"github.com/odigos-io/odigos/common/consts"
)

const (
	OdigosDeploymentConfigMapName                    = "odigos-deployment"
	OdigosDeploymentConfigMapVersionKey              = consts.OdigosVersionEnvVarName
	OdigosDeploymentConfigMapInstallationMethodKey   = "installation-method"
	OdigosDeploymentConfigMapKubernetesVersionKey    = "kubernetes-version"
	OdigosDeploymentConfigMapOnPremTokenAudKey       = "onprem-token-audience"
	OdigosDeploymentConfigMapOnPremTokenExpKey       = "onprem-token-expiration"
	OdigosDeploymentConfigMapOnPremClientProfilesKey = "onprem-profiles"
	OdigosDeploymentConfigMapOdigosDeploymentIDKey   = "odigos-deployment-id"
	OdigosDeploymentConfigMapInstallationStatusKey   = "installation-status"

	// Keys with this prefix record one-time migrations and are preserved by the helm chart across upgrades.
	OdigosDeploymentConfigMapMigrationKeyPrefix            = "migration-"
	OdigosDeploymentConfigMapPythonEbpfDefaultMigrationKey = OdigosDeploymentConfigMapMigrationKeyPrefix + "python-ebpf-default"
)
