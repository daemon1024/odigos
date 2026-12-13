package config

import (
	"fmt"
	"time"

	"github.com/odigos-io/odigos/common"
)

const (
	gcpProjectIdKey = "GCP_PROJECT_ID"
	gcpTimeoutKey   = "GCP_TIMEOUT"
)

type GoogleCloud struct{}

func (g *GoogleCloud) DestType() common.DestinationType {
	return common.GoogleCloudDestinationType
}

func (g *GoogleCloud) ModifyConfig(dest ExporterConfigurer, currentConfig *Config) ([]string, error) {
	var pipelineNames []string

	// the collector parses the exporter's timeout as a duration, so a value it cannot parse
	// fails the whole collector config rather than just this destination.
	timeout := dest.GetConfig()[gcpTimeoutKey]
	if timeout != "" {
		duration, err := time.ParseDuration(timeout)
		if err != nil || duration <= 0 {
			return nil, fmt.Errorf("GCP_TIMEOUT must be a positive duration")
		}
	}

	if isTracingEnabled(dest) {
		exporterName := "googlecloud/" + dest.GetID()
		exporterConfig := GenericMap{}
		if projectId, exists := dest.GetConfig()[gcpProjectIdKey]; exists {
			exporterConfig["project"] = projectId
		}
		if timeout != "" {
			exporterConfig["timeout"] = timeout
		}

		currentConfig.Exporters[exporterName] = exporterConfig

		tracesPipelineName := "traces/googlecloud-" + dest.GetID()
		currentConfig.Service.Pipelines[tracesPipelineName] = Pipeline{
			Exporters: []string{exporterName},
		}
		pipelineNames = append(pipelineNames, tracesPipelineName)
	}

	if isLoggingEnabled(dest) {
		exporterName := "googlecloud/" + dest.GetID()
		exporterConfig := GenericMap{
			"log": GenericMap{
				"default_log_name": "opentelemetry.io/collector-exported-log",
			},
		}
		if timeout != "" {
			exporterConfig["timeout"] = timeout
		}

		if projectId, exists := dest.GetConfig()[gcpProjectIdKey]; exists {
			exporterConfig["project"] = projectId
		}

		currentConfig.Exporters[exporterName] = exporterConfig

		logsPipelineName := "logs/googlecloud-" + dest.GetID()
		currentConfig.Service.Pipelines[logsPipelineName] = Pipeline{
			Exporters: []string{exporterName},
		}
		pipelineNames = append(pipelineNames, logsPipelineName)
	}

	return pipelineNames, nil
}
