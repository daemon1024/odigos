package services

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/odigos-io/odigos/central-backend/graph/model"
	"github.com/odigos-io/odigos/central-backend/internal/consts"
	websocketserver "github.com/odigos-io/odigos/central-backend/internal/websocket"
)

type fakeRemoteFetch struct {
	payload   map[string]any
	query     string
	variables map[string]any
}

// fetch answers like Central's remoteFetch: the proxy's message, with the
// GraphQL response under "data".
func (f *fakeRemoteFetch) fetch(_ context.Context, _ string, query string, variables map[string]any) (string, error) {
	f.query = query
	f.variables = variables
	b, err := json.Marshal(map[string]any{"type": "graphql_response", "request_id": "r", "data": f.payload})
	return string(b), err
}

func cachedDiagnoseBundle() ([]byte, string) {
	diagnoseLock.RLock()
	defer diagnoseLock.RUnlock()
	return diagnoseBytes, diagnoseFilename
}

func resetDiagnoseBundle(t *testing.T) {
	t.Helper()
	storeDiagnoseBundle(nil, "")
	t.Cleanup(func() { storeDiagnoseBundle(nil, "") })
}

func TestDiagnoseK8sCachesTheClusterArchive(t *testing.T) {
	resetDiagnoseBundle(t)
	archive := []byte("tar.gz bytes")
	f := &fakeRemoteFetch{payload: map[string]any{
		"generateDiagnoseBundle": map[string]any{
			"stats":         map[string]any{"fileCount": 42, "totalSizeBytes": 2048, "totalSizeHuman": "2.0 KB"},
			"filename":      "odigos_debug_14122026120000.tar.gz",
			"contentBase64": base64.StdEncoding.EncodeToString(archive),
		},
	}}
	includeProfiles := false
	input := &model.DiagnoseInput{IncludeProfiles: &includeProfiles, SourceWorkloadNamespaces: []string{"shop"}}

	resp, err := DiagnoseGraphQL(context.Background(), "proxy-1", input, nil, f.fetch, consts.PlatformTypeK8s)
	if err != nil {
		t.Fatalf("DiagnoseGraphQL: %v", err)
	}

	if !strings.Contains(f.query, "mutation GenerateDiagnoseBundle(") || !strings.Contains(f.query, "maxBytes: $maxBytes") {
		t.Errorf("sent the wrong document to a Kubernetes cluster:\n%s", f.query)
	}
	if f.variables["input"] != input {
		t.Errorf("input variable = %#v, want the caller's input", f.variables["input"])
	}
	if got, want := f.variables["maxBytes"], diagnoseBundleMaxBytes(websocketserver.MaxMessageSize); got != want {
		t.Errorf("maxBytes = %v, want %d", got, want)
	}

	content, filename := cachedDiagnoseBundle()
	if !bytes.Equal(content, archive) {
		t.Errorf("cached %q, want %q", content, archive)
	}
	if filename != "odigos_debug_14122026120000.tar.gz" {
		t.Errorf("cached filename %q", filename)
	}
	if resp.Stats.FileCount != 42 || resp.Stats.TotalSizeBytes != 2048 {
		t.Errorf("stats = %+v, want the cluster's", resp.Stats)
	}
}

func TestDiagnoseNonK8sKeepsTheAgentMutation(t *testing.T) {
	for _, platformType := range []consts.PlatformType{consts.PlatformTypeVM, ""} {
		t.Run(string(platformType), func(t *testing.T) {
			resetDiagnoseBundle(t)
			f := &fakeRemoteFetch{payload: map[string]any{
				"generateDiagnoseBundle": map[string]any{
					"id":            "b",
					"filePath":      "/var/odigos/diagnose/vm.tar.gz",
					"contentBase64": base64.StdEncoding.EncodeToString([]byte("vm")),
				},
			}}

			if _, err := DiagnoseGraphQL(context.Background(), "proxy-1", nil, nil, f.fetch, platformType); err != nil {
				t.Fatalf("DiagnoseGraphQL: %v", err)
			}
			if f.query != generateDiagnoseBundleQuery || f.variables["includeContent"] != true {
				t.Errorf("sent %q with %v, want the agent mutation", f.query, f.variables)
			}
			if _, filename := cachedDiagnoseBundle(); filename != "vm.tar.gz" {
				t.Errorf("cached filename %q, want vm.tar.gz", filename)
			}
		})
	}
}

func TestDiagnoseK8sErrors(t *testing.T) {
	cases := []struct {
		name    string
		message string
		want    string
	}{
		{"cluster too old for the mutation", `Cannot query field "generateDiagnoseBundle" on type "Mutation".`, "Upgrade Odigos in the cluster"},
		{"cluster without diagnose at all", `Unknown type "DiagnoseInput".`, "Upgrade Odigos in the cluster"},
		{"read-only cluster UI", "cannot execute this mutation in readonly mode", "read-only mode"},
		{"proxy deadline", `GraphQL request failed: Post "http://ui:3000/graphql": context deadline exceeded`, "didn't finish collecting diagnose data in time"},
		{"archive over the cap", "the diagnose archive is over the 24.0 MB limit for this download", "over the 24.0 MB limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetDiagnoseBundle(t)
			f := &fakeRemoteFetch{payload: map[string]any{"errors": []map[string]any{{"message": tc.message}}}}

			_, err := DiagnoseGraphQL(context.Background(), "proxy-1", nil, nil, f.fetch, consts.PlatformTypeK8s)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if content, _ := cachedDiagnoseBundle(); content != nil {
				t.Errorf("a failed diagnose left a bundle in the cache")
			}
		})
	}
}

func TestDiagnoseDryRunDoesNotReachTheCluster(t *testing.T) {
	dryRun := true
	called := false
	fetch := func(context.Context, string, string, map[string]any) (string, error) {
		called = true
		return "", nil
	}
	if _, err := DiagnoseGraphQL(context.Background(), "proxy-1", nil, &dryRun, fetch, consts.PlatformTypeK8s); err != nil {
		t.Fatalf("DiagnoseGraphQL: %v", err)
	}
	if called {
		t.Error("a dry run sent a request to the cluster")
	}
}

// The cluster's whole response, with the archive base64 encoded, must fit the
// websocket message Central reads, or Central drops the cluster's connection.
func TestDiagnoseBundleMaxBytesFitsOneMessage(t *testing.T) {
	for _, maxMessageSize := range []int{websocketserver.DefaultMaxMessageSize, 10 << 20, 64 << 20} {
		limit := diagnoseBundleMaxBytes(maxMessageSize)
		encoded := base64.StdEncoding.EncodedLen(limit)
		if encoded+diagnoseBundleEnvelopeBytes > maxMessageSize {
			t.Errorf("maxMessageSize %d: an archive at the %d byte limit encodes to %d bytes, leaving no room for the envelope", maxMessageSize, limit, encoded)
		}
		if limit < maxMessageSize/2 {
			t.Errorf("maxMessageSize %d: limit %d wastes more than half the message", maxMessageSize, limit)
		}
	}
	if got := diagnoseBundleMaxBytes(1024); got != 1 {
		t.Errorf("a message smaller than the envelope gives limit %d, want 1 so every archive fails cleanly", got)
	}
}
