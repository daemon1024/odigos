package services

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/odigos-io/odigos/central-backend/graph/model"
	"github.com/odigos-io/odigos/central-backend/internal/consts"
	websocketserver "github.com/odigos-io/odigos/central-backend/internal/websocket"
)

// Single diagnose output — replaced on each new prepare (same model as OSS frontend).
var (
	diagnoseBytes    []byte
	diagnoseFilename string
	diagnoseLock     sync.RWMutex
)

// Agent GraphQL mutation (agents-api generateDiagnoseBundle). Kept inline so
// Central Backend does not depend on the TS apollo client package.
const generateDiagnoseBundleQuery = `
mutation GenerateDiagnoseBundle($includeContent: Boolean) {
  generateDiagnoseBundle(includeContent: $includeContent) {
    id
    filePath
    createdAt
    sizeBytes
    contentBase64
    error
  }
}
`

type agentDiagnoseBundle struct {
	ID            string   `json:"id"`
	FilePath      string   `json:"filePath"`
	CreatedAt     string   `json:"createdAt"`
	SizeBytes     *float64 `json:"sizeBytes"`
	ContentBase64 *string  `json:"contentBase64"`
	Error         *string  `json:"error"`
}

type agentDiagnoseEnvelope struct {
	Data   *struct {
		GenerateDiagnoseBundle *agentDiagnoseBundle `json:"generateDiagnoseBundle"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// Odigos UI GraphQL mutation (frontend generateDiagnoseBundle) for Kubernetes
// clusters. central-proxy gives this operation name a longer timeout than
// other requests, so keep the name in step with it.
const generateK8sDiagnoseBundleQuery = `
mutation GenerateDiagnoseBundle($input: DiagnoseInput, $maxBytes: Int) {
  generateDiagnoseBundle(input: $input, maxBytes: $maxBytes) {
    stats {
      fileCount
      totalSizeBytes
      totalSizeHuman
    }
    filename
    contentBase64
  }
}
`

type k8sDiagnoseBundle struct {
	Stats *struct {
		FileCount      int    `json:"fileCount"`
		TotalSizeBytes int    `json:"totalSizeBytes"`
		TotalSizeHuman string `json:"totalSizeHuman"`
	} `json:"stats"`
	Filename      string `json:"filename"`
	ContentBase64 string `json:"contentBase64"`
}

// central-proxy answers with the GraphQL data fields and adds the response's
// errors under data.errors.
type k8sDiagnoseEnvelope struct {
	Data *struct {
		GenerateDiagnoseBundle *k8sDiagnoseBundle `json:"generateDiagnoseBundle"`
		Errors                 []struct {
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"data"`
}

// RemoteFetchFunc matches graph.Query.RemoteFetch for server-side agent calls.
type RemoteFetchFunc func(ctx context.Context, proxyID string, query string, variables map[string]any) (string, error)

// DiagnoseGraphQL prepares a diagnose archive via remoteFetch, caches the bytes
// for DiagnoseDownload, and returns kit-compatible stats. contentBase64 never
// leaves Central Backend. Kubernetes clusters get the Odigos UI's
// generateDiagnoseBundle; any other platform gets the VM agent's.
func DiagnoseGraphQL(
	ctx context.Context,
	proxyID string,
	input *model.DiagnoseInput,
	dryRun *bool,
	remoteFetch RemoteFetchFunc,
	platformType consts.PlatformType,
) (*model.DiagnoseResponse, error) {
	includeProfiles := true
	includeMetrics := true
	includeSourceWorkloads := false
	var sourceWorkloadNamespaces []string
	if input != nil {
		if input.IncludeProfiles != nil {
			includeProfiles = *input.IncludeProfiles
		}
		if input.IncludeMetrics != nil {
			includeMetrics = *input.IncludeMetrics
		}
		if input.IncludeSourceWorkloads != nil {
			includeSourceWorkloads = *input.IncludeSourceWorkloads
		}
		sourceWorkloadNamespaces = input.SourceWorkloadNamespaces
	}

	resp := &model.DiagnoseResponse{
		Stats: &model.DiagnoseStats{
			FileCount:      0,
			TotalSizeBytes: 0,
			TotalSizeHuman: formatDiagnoseBytes(0),
		},
		IncludeProfiles:          includeProfiles,
		IncludeMetrics:           includeMetrics,
		IncludeSourceWorkloads:   includeSourceWorkloads,
		SourceWorkloadNamespaces: sourceWorkloadNamespaces,
	}

	if dryRun != nil && *dryRun {
		return resp, nil
	}
	if proxyID == "" {
		return nil, fmt.Errorf("proxyID is required")
	}
	if remoteFetch == nil {
		return nil, fmt.Errorf("remote fetch is not configured")
	}
	if platformType == consts.PlatformTypeK8s {
		return diagnoseK8s(ctx, proxyID, input, resp, remoteFetch)
	}

	raw, err := remoteFetch(ctx, proxyID, generateDiagnoseBundleQuery, map[string]any{
		"includeContent": true,
	})
	if err != nil {
		return nil, err
	}

	var envelope agentDiagnoseEnvelope
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return nil, fmt.Errorf("failed to parse agent diagnose response: %w", err)
	}
	if len(envelope.Errors) > 0 {
		return nil, fmt.Errorf("%s", envelope.Errors[0].Message)
	}
	if envelope.Data == nil || envelope.Data.GenerateDiagnoseBundle == nil {
		return nil, fmt.Errorf("agent returned no diagnose bundle")
	}
	bundle := envelope.Data.GenerateDiagnoseBundle
	if bundle.Error != nil && *bundle.Error != "" {
		return nil, fmt.Errorf("%s", *bundle.Error)
	}
	if bundle.ContentBase64 == nil || *bundle.ContentBase64 == "" {
		return nil, fmt.Errorf("agent did not return diagnose content for download")
	}

	content, err := base64.StdEncoding.DecodeString(*bundle.ContentBase64)
	if err != nil {
		return nil, fmt.Errorf("invalid diagnose content encoding: %w", err)
	}
	if len(content) == 0 {
		return nil, fmt.Errorf("empty diagnose bundle")
	}

	filename := "odigos-diagnose.tar.gz"
	if bundle.FilePath != "" {
		if base := baseName(bundle.FilePath); base != "" {
			filename = base
		}
	}

	storeDiagnoseBundle(content, filename)

	sizeBytes := len(content)
	if bundle.SizeBytes != nil {
		sizeBytes = int(*bundle.SizeBytes)
	}
	resp.Stats = &model.DiagnoseStats{
		FileCount:      1,
		TotalSizeBytes: int32(sizeBytes),
		TotalSizeHuman: formatDiagnoseBytes(sizeBytes),
	}
	return resp, nil
}

// diagnoseK8s asks a Kubernetes cluster's Odigos UI for the archive inline and
// caches it like the VM path does.
func diagnoseK8s(
	ctx context.Context,
	proxyID string,
	input *model.DiagnoseInput,
	resp *model.DiagnoseResponse,
	remoteFetch RemoteFetchFunc,
) (*model.DiagnoseResponse, error) {
	raw, err := remoteFetch(ctx, proxyID, generateK8sDiagnoseBundleQuery, map[string]any{
		"input":    input,
		"maxBytes": diagnoseBundleMaxBytes(websocketserver.MaxMessageSize),
	})
	if err != nil {
		return nil, err
	}

	var envelope k8sDiagnoseEnvelope
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return nil, fmt.Errorf("failed to parse cluster diagnose response: %w", err)
	}
	if envelope.Data != nil && len(envelope.Data.Errors) > 0 {
		return nil, k8sDiagnoseError(envelope.Data.Errors[0].Message)
	}
	if envelope.Data == nil || envelope.Data.GenerateDiagnoseBundle == nil {
		return nil, fmt.Errorf("cluster returned no diagnose bundle")
	}
	bundle := envelope.Data.GenerateDiagnoseBundle

	content, err := base64.StdEncoding.DecodeString(bundle.ContentBase64)
	if err != nil {
		return nil, fmt.Errorf("invalid diagnose content encoding: %w", err)
	}
	if len(content) == 0 {
		return nil, fmt.Errorf("empty diagnose bundle")
	}

	filename := "odigos-diagnose.tar.gz"
	if base := baseName(bundle.Filename); base != "" {
		filename = base
	}
	storeDiagnoseBundle(content, filename)

	// The cluster reports the uncompressed output, as the in-cluster UI does.
	resp.Stats = &model.DiagnoseStats{
		FileCount:      1,
		TotalSizeBytes: int32(len(content)),
		TotalSizeHuman: formatDiagnoseBytes(len(content)),
	}
	if bundle.Stats != nil && bundle.Stats.FileCount > 0 {
		resp.Stats = &model.DiagnoseStats{
			FileCount:      int32(bundle.Stats.FileCount),
			TotalSizeBytes: int32(bundle.Stats.TotalSizeBytes),
			TotalSizeHuman: bundle.Stats.TotalSizeHuman,
		}
	}
	return resp, nil
}

// diagnoseBundleEnvelopeBytes leaves room for the JSON around the archive in
// the cluster's response message.
const diagnoseBundleEnvelopeBytes = 64 << 10

// diagnoseBundleMaxBytes is the largest archive a cluster may send back. The
// archive arrives base64 encoded (4 bytes for every 3) inside one websocket
// message, and Central drops the cluster's connection on a message over
// maxMessageSize. So the cluster must refuse a larger archive instead.
func diagnoseBundleMaxBytes(maxMessageSize int) int {
	return max((maxMessageSize-diagnoseBundleEnvelopeBytes)/4*3, 1)
}

// k8sDiagnoseError turns the cluster's error into one the user can act on.
func k8sDiagnoseError(message string) error {
	switch {
	case strings.Contains(message, `Cannot query field "generateDiagnoseBundle"`),
		strings.Contains(message, `Unknown type "DiagnoseInput"`):
		return errors.New("this cluster's Odigos version can't send diagnose bundles to Central. Upgrade Odigos in the cluster, or run `odigos diagnose` with the CLI")
	case strings.Contains(message, "readonly mode"):
		return errors.New("the cluster's UI is in read-only mode, which blocks diagnose for your role")
	case strings.Contains(message, "context deadline exceeded"):
		return errors.New("the cluster didn't finish collecting diagnose data in time. Turn off profiles, or run `odigos diagnose` with the CLI")
	default:
		return errors.New(message)
	}
}

// DiagnoseDownload streams the last prepared diagnose archive (OSS-compatible).
func DiagnoseDownload(c *gin.Context) {
	diagnoseLock.RLock()
	content := diagnoseBytes
	filename := diagnoseFilename
	diagnoseLock.RUnlock()

	if len(content) == 0 {
		c.JSON(404, gin.H{"error": "No diagnose output available. Run diagnose query first."})
		return
	}
	if filename == "" {
		filename = "odigos-diagnose.tar.gz"
	}

	c.Header("Content-Type", "application/gzip")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filename))
	c.Header("Content-Length", fmt.Sprintf("%d", len(content)))
	c.Header("Cache-Control", "no-store")
	c.Data(200, "application/gzip", content)
}

func storeDiagnoseBundle(content []byte, filename string) {
	diagnoseLock.Lock()
	defer diagnoseLock.Unlock()
	diagnoseBytes = content
	diagnoseFilename = filename
}

func baseName(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' || path[i] == '\\' {
			return path[i+1:]
		}
	}
	return path
}

func formatDiagnoseBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}
