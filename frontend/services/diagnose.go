package services

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/odigos-io/odigos/frontend/graph/model"
	"github.com/odigos-io/odigos/frontend/kube"
	"github.com/odigos-io/odigos/frontend/services/sse"
	"github.com/odigos-io/odigos/k8sutils/pkg/diagnose"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"
)

// Single diagnose output - replaced on each new request
var (
	diagnoseTempDir string
	diagnoseLock    sync.RWMutex
)

// DiagnoseGraphQL is the GraphQL resolver for diagnose
// This is similar to the CLI diagnose command. It collects Odigos component
// logs, CRDs, profiles, metrics, configmaps, and source workloads.
// It can be run in dry-run mode to estimate the size of the output.
// If not in dry-run mode, it creates a tar.gz archive of the output and returns a download URL.
// The output is written to a temporary directory and then archived into a tar.gz file.
func DiagnoseGraphQL(
	ctx context.Context,
	input *model.DiagnoseInput,
	dryRun *bool,
) (*model.DiagnoseResponse, error) {
	opts := diagnoseOptions(input)
	includeProfiles := opts.IncludeProfiles
	includeMetrics := opts.IncludeMetrics
	includeSourceWorkloads := opts.IncludeSourceWorkloads
	sourceWorkloadNamespaces := opts.SourceWorkloadNamespaces

	// Generate root directory name
	rootDir := diagnose.GetRootDir()

	isDryRun := dryRun != nil && *dryRun

	// Detach from the GraphQL/HTTP request context. Selecting source workloads
	// issues many concurrent API calls alongside pprof collection; if the
	// request is aborted (proxy timeout, client cancel) client-go reports
	// "client rate limiter Wait returned an error: context canceled".
	collectCtx, collectCancel := diagnose.CollectionContext(ctx)
	defer collectCancel()

	if isDryRun {
		// Create dry-run builder to estimate size
		builder := diagnose.NewDryRunBuilder()

		if err := diagnose.RunDiagnose(
			collectCtx,
			kube.DefaultClient,
			kube.DefaultClient.DynamicClient,
			kube.DefaultClient.Discovery(),
			kube.DefaultClient.OdigosClient,
			builder,
			rootDir,
			opts,
			nil, // no progress callback for dry run
		); err != nil {
			return nil, fmt.Errorf("failed to run diagnose: %w", err)
		}

		stats := builder.GetStats()
		return &model.DiagnoseResponse{
			Stats: &model.DiagnoseStats{
				FileCount:      int(stats.FileCount),
				TotalSizeBytes: int(stats.TotalSize),
				TotalSizeHuman: diagnose.FormatBytes(stats.TotalSize),
			},
			IncludeProfiles:          includeProfiles,
			IncludeMetrics:           includeMetrics,
			IncludeSourceWorkloads:   includeSourceWorkloads,
			SourceWorkloadNamespaces: sourceWorkloadNamespaces,
		}, nil
	}

	// Clean up any existing diagnose temp directory
	diagnoseLock.Lock()
	if diagnoseTempDir != "" {
		os.RemoveAll(diagnoseTempDir)
	}

	// Create temporary directory for collecting files
	mainTempDir, err := os.MkdirTemp("", "odigos-diagnose")
	if err != nil {
		diagnoseLock.Unlock()
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}
	diagnoseTempDir = mainTempDir
	diagnoseLock.Unlock()

	// The builder will write to mainTempDir/rootDir
	builderRootDir := filepath.Join(mainTempDir, rootDir)
	if err := os.MkdirAll(builderRootDir, os.ModePerm); err != nil {
		os.RemoveAll(mainTempDir)
		return nil, fmt.Errorf("failed to create builder root directory: %w", err)
	}

	if err := collectDiagnose(collectCtx, opts, builderRootDir); err != nil {
		os.RemoveAll(mainTempDir)
		return nil, err
	}

	// Get file stats
	fileCount, totalSize := countFilesAndSize(mainTempDir)

	return &model.DiagnoseResponse{
		Stats: &model.DiagnoseStats{
			FileCount:      fileCount,
			TotalSizeBytes: int(totalSize),
			TotalSizeHuman: diagnose.FormatBytes(totalSize),
		},
		IncludeProfiles:          includeProfiles,
		IncludeMetrics:           includeMetrics,
		IncludeSourceWorkloads:   includeSourceWorkloads,
		SourceWorkloadNamespaces: sourceWorkloadNamespaces,
	}, nil
}

// defaultDiagnoseBundleMaxBytes caps GenerateDiagnoseBundle when the caller
// doesn't pass maxBytes. Base64 grows the archive by a third, so 24MiB keeps
// the response under the 32MiB default message limit between central-proxy
// and Central.
const defaultDiagnoseBundleMaxBytes = 24 << 20

var errDiagnoseBundleTooLarge = errors.New("diagnose archive is over the size limit")

// GenerateDiagnoseBundle is the GraphQL resolver for generateDiagnoseBundle.
// It collects the same data as DiagnoseGraphQL, but into a temp directory of
// its own that it removes when done, and returns the tar.gz archive inline.
// Callers that can't reach GET /diagnose/download (Central, through
// central-proxy) use it. It leaves the output that GET /diagnose/download
// serves untouched, so the two flows don't overwrite each other.
func GenerateDiagnoseBundle(
	ctx context.Context,
	input *model.DiagnoseInput,
	maxBytes *int,
) (*model.DiagnoseBundle, error) {
	limit := defaultDiagnoseBundleMaxBytes
	if maxBytes != nil && *maxBytes > 0 {
		limit = *maxBytes
	}
	opts := diagnoseOptions(input)

	// Detached from the request for the same reason as DiagnoseGraphQL.
	collectCtx, collectCancel := diagnose.CollectionContext(ctx)
	defer collectCancel()

	tempDir, err := os.MkdirTemp("", "odigos-diagnose-bundle")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer os.RemoveAll(tempDir)

	rootDir := diagnose.GetRootDir()
	builderRootDir := filepath.Join(tempDir, rootDir)
	if err := os.MkdirAll(builderRootDir, os.ModePerm); err != nil {
		return nil, fmt.Errorf("failed to create builder root directory: %w", err)
	}

	if err := collectDiagnose(collectCtx, opts, builderRootDir); err != nil {
		return nil, err
	}

	fileCount, totalSize := countFilesAndSize(tempDir)

	var archive bytes.Buffer
	if err := writeTarGzToWriter(tempDir, &cappedWriter{w: &archive, remaining: limit}); err != nil {
		if errors.Is(err, errDiagnoseBundleTooLarge) {
			return nil, fmt.Errorf("the diagnose archive is over the %s limit for this download. Turn off profiles or metrics, select fewer namespaces, or run `odigos diagnose` with the CLI", diagnose.FormatBytes(int64(limit)))
		}
		return nil, fmt.Errorf("failed to archive diagnose output: %w", err)
	}

	return &model.DiagnoseBundle{
		Stats: &model.DiagnoseStats{
			FileCount:      fileCount,
			TotalSizeBytes: int(totalSize),
			TotalSizeHuman: diagnose.FormatBytes(totalSize),
		},
		Filename:      rootDir + ".tar.gz",
		ContentBase64: base64.StdEncoding.EncodeToString(archive.Bytes()),
	}, nil
}

// diagnoseOptions turns the GraphQL input into collection options that match
// the CLI diagnose behavior.
func diagnoseOptions(input *model.DiagnoseInput) diagnose.Options {
	opts := diagnose.DefaultOptions()
	opts.OdigosNamespace = env.GetCurrentNamespace()
	opts.IncludeProfiles = true
	opts.IncludeMetrics = true
	opts.IncludeSourceWorkloads = false
	opts.SourceWorkloadNamespaces = nil

	if input == nil {
		return opts
	}
	if input.IncludeProfiles != nil {
		opts.IncludeProfiles = *input.IncludeProfiles
	}
	if input.IncludeMetrics != nil {
		opts.IncludeMetrics = *input.IncludeMetrics
	}
	if input.IncludeSourceWorkloads != nil {
		opts.IncludeSourceWorkloads = *input.IncludeSourceWorkloads
	}
	opts.SourceWorkloadNamespaces = input.SourceWorkloadNamespaces
	if len(opts.SourceWorkloadNamespaces) > 0 {
		// If specific namespaces were selected, include source workloads from those namespaces
		opts.IncludeSourceWorkloads = true
	}
	return opts
}

// collectDiagnose writes the diagnose output under rootDir and reports each
// stage over SSE for the progress UI.
func collectDiagnose(ctx context.Context, opts diagnose.Options, rootDir string) error {
	builder := diagnose.NewBuilder()

	// Send initial SSE with the list of stages that will run (for progress UI).
	stagesRequested := diagnose.RequestedStages(opts)
	if stagesJSON, err := json.Marshal(stagesRequested); err == nil {
		sse.SendMessageToClient(sse.SSEMessage{
			Type:  sse.MessageTypeInfo,
			Event: sse.MessageEventDiagnoseStagesRequested,
			Data:  string(stagesJSON),
		})
	}

	// Channel for stage completion; send SSE for each completed stage (stage id, status success/error, and message on error).
	stageCh := make(chan diagnose.StageResult, len(stagesRequested)+1)
	done := make(chan struct{})
	go func() {
		for result := range stageCh {
			payload := map[string]string{"stage": string(result.Stage)}
			if result.Status == nil {
				payload["status"] = "success"
			} else {
				payload["status"] = "error"
				payload["message"] = result.Status.Error()
			}
			data, _ := json.Marshal(payload)
			sse.SendMessageToClient(sse.SSEMessage{
				Type:  sse.MessageTypeInfo,
				Event: sse.MessageEventDiagnoseStageCompleted,
				Data:  string(data),
			})
		}
		close(done)
	}()

	// Run the diagnose collection
	err := diagnose.RunDiagnose(
		ctx,
		kube.DefaultClient,
		kube.DefaultClient.DynamicClient,
		kube.DefaultClient.Discovery(),
		kube.DefaultClient.OdigosClient,
		builder,
		rootDir,
		opts,
		stageCh,
	)
	close(stageCh)
	<-done
	if err != nil {
		return fmt.Errorf("failed to run diagnose: %w", err)
	}
	return nil
}

// cappedWriter fails with errDiagnoseBundleTooLarge once more than remaining
// bytes are written, so an oversized archive is never held in memory in full.
type cappedWriter struct {
	w         io.Writer
	remaining int
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if len(p) > c.remaining {
		return 0, errDiagnoseBundleTooLarge
	}
	c.remaining -= len(p)
	return c.w.Write(p)
}

// DiagnoseDownload handles the download of the current diagnose output
func DiagnoseDownload(c *gin.Context) {
	diagnoseLock.RLock()
	tempDir := diagnoseTempDir
	diagnoseLock.RUnlock()

	if tempDir == "" {
		c.JSON(404, gin.H{"error": "No diagnose output available. Run diagnose query first."})
		return
	}

	// Get the root dir name from temp directory
	entries, err := os.ReadDir(tempDir)
	if err != nil || len(entries) == 0 {
		c.JSON(500, gin.H{"error": "Failed to read diagnose output"})
		return
	}
	rootDirName := entries[0].Name()

	// Set headers for file download
	filename := fmt.Sprintf("%s.tar.gz", rootDirName)
	c.Header("Content-Type", "application/gzip")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filename))

	// Stream tar.gz directly to response
	if err := writeTarGzToWriter(tempDir, c.Writer); err != nil {
		c.JSON(500, gin.H{"error": "Failed to write tar.gz to response"})
	}

	c.Status(200)
}

// countFilesAndSize counts files and total size in a directory
func countFilesAndSize(dir string) (int, int64) {
	var count int
	var size int64
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.Mode().IsRegular() {
			count++
			size += info.Size()
		}
		return nil
	})
	return count, size
}

// writeTarGzToWriter creates a tar.gz archive from sourceDir and writes it to w.
// It returns the errors of closing the tar and gzip writers too: they flush the
// archive's last bytes, so a failed close means a truncated archive.
func writeTarGzToWriter(sourceDir string, w io.Writer) error {
	gzipWriter := gzip.NewWriter(w)
	tarWriter := tar.NewWriter(gzipWriter)

	if err := addDirToTar(sourceDir, tarWriter); err != nil {
		tarWriter.Close()
		gzipWriter.Close()
		return err
	}
	if err := tarWriter.Close(); err != nil {
		gzipWriter.Close()
		return err
	}
	return gzipWriter.Close()
}

func addDirToTar(sourceDir string, tarWriter *tar.Writer) error {
	return filepath.Walk(sourceDir, func(file string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		header, err := tar.FileInfoHeader(fi, fi.Name())
		if err != nil {
			return err
		}

		header.Name, err = filepath.Rel(sourceDir, file)
		if err != nil {
			return err
		}

		if err := tarWriter.WriteHeader(header); err != nil {
			return err
		}

		if !fi.Mode().IsRegular() {
			return nil
		}

		fileContent, err := os.Open(file)
		if err != nil {
			return err
		}
		defer fileContent.Close()

		if _, err := io.Copy(tarWriter, fileContent); err != nil {
			return err
		}

		return nil
	})
}
