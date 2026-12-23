package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testMitigation = `apiVersion: mitigation.odigos.io/v1alpha1
kind: Mitigation
metadata:
  name: %NAME%
spec:
  match:
    - binaryPath: /usr/local/bin/app
`

// publish lays dir out as the kubelet lays out a ConfigMap volume: the files
// are links into a ..data link, which is switched to a new directory when the
// ConfigMap changes.
func publish(t *testing.T, dir, version string, files map[string]string) {
	t.Helper()
	target := filepath.Join(dir, ".."+version)
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(target, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, name)
		if _, err := os.Lstat(link); err != nil {
			if err := os.Symlink(filepath.Join("..data", name), link); err != nil {
				t.Fatal(err)
			}
		}
	}
	tmp := filepath.Join(dir, "..data_tmp")
	if err := os.Symlink(".."+version, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
}

func mitigationNamed(name string) string {
	return strings.ReplaceAll(testMitigation, "%NAME%", name)
}

func TestFingerprintFollowsConfigMapUpdates(t *testing.T) {
	dir := t.TempDir()
	paths := []string{dir}
	publish(t, dir, "v1", map[string]string{"a.yaml": mitigationNamed("a")})

	first, err := fingerprint(paths)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := fingerprint(paths); again != first {
		t.Fatal("the fingerprint of unchanged files changed")
	}
	ms, err := loadMitigations(paths)
	if err != nil || len(ms) != 1 || ms[0].Name != "a" {
		t.Fatalf("loaded %v, %v; want the Mitigation a", ms, err)
	}

	publish(t, dir, "v2", map[string]string{"a.yaml": mitigationNamed("b")})
	second, err := fingerprint(paths)
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("the fingerprint did not change with the file's content")
	}
	ms, err = loadMitigations(paths)
	if err != nil || len(ms) != 1 || ms[0].Name != "b" {
		t.Fatalf("loaded %v, %v; want the Mitigation b", ms, err)
	}

	publish(t, dir, "v3", map[string]string{"a.yaml": mitigationNamed("b"), "c.yaml": mitigationNamed("c")})
	third, err := fingerprint(paths)
	if err != nil {
		t.Fatal(err)
	}
	if third == second {
		t.Fatal("the fingerprint did not change with a new file")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadCatalog(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, catalogIndex), `{"schema": 1, "commit": "abc", "created": "2026-12-08T00:00:00Z",
 "worker_image": null,
 "cves": [{"id": "CVE-2023-49569", "mitigations": ["go-git-v5.yaml"], "uncovered": true},
          {"id": "CVE-2025-30204", "mitigations": [], "uncovered": true}]}`)
	writeFile(t, filepath.Join(dir, "CVE-2023-49569", "go-git-v5.yaml"), mitigationNamed("go-git-v5"))
	// Not Mitigations: the agent must not read them.
	writeFile(t, filepath.Join(dir, "CVE-2023-49569", "overview.yaml"), "title: go-git\n")
	writeFile(t, filepath.Join(dir, "CVE-2023-49569", "uncovered.yaml"), "modules: []\n")
	writeFile(t, filepath.Join(dir, "CVE-2025-30204", "uncovered.yaml"), "modules: []\n")

	ms, err := loadMitigations([]string{dir})
	if err != nil || len(ms) != 1 || ms[0].Name != "go-git-v5" {
		t.Fatalf("loaded %v, %v; want the Mitigation go-git-v5", ms, err)
	}

	copied := filepath.Join(t.TempDir(), "catalog")
	if code := runCopy([]string{dir, copied}); code != 0 {
		t.Fatalf("copy exited %d", code)
	}
	ms, err = loadMitigations([]string{copied})
	if err != nil || len(ms) != 1 || ms[0].Name != "go-git-v5" {
		t.Fatalf("loaded %v, %v from the copy; want the Mitigation go-git-v5", ms, err)
	}
}

func TestCatalogRefused(t *testing.T) {
	for name, index := range map[string]string{
		"another schema":     `{"schema": 2, "cves": []}`,
		"a path that leaves": `{"schema": 1, "cves": [{"id": "..", "mitigations": ["../etc/passwd"]}]}`,
		"not JSON":           `schema: 1`,
	} {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, catalogIndex), index)
		if ms, err := loadMitigations([]string{dir}); err == nil {
			t.Errorf("%s: loaded %v, want an error", name, ms)
		}
	}
}
