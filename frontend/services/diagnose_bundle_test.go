package services

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func writeDiagnoseFixture(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func readTarGz(t *testing.T, archive []byte) map[string][]byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("archive is not gzip: %v", err)
	}
	files := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatalf("archive is not a complete tar: %v", err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = content
	}
}

func TestWriteTarGzToWriter_RoundTrip(t *testing.T) {
	want := map[string][]byte{
		"odigos_debug_1/logs/odiglet.log":          []byte("log line\n"),
		"odigos_debug_1/profiles/cpu_profile.prof": randomBytes(t, 4096),
	}
	dir := writeDiagnoseFixture(t, want)

	var archive bytes.Buffer
	if err := writeTarGzToWriter(dir, &cappedWriter{w: &archive, remaining: 1 << 20}); err != nil {
		t.Fatalf("writeTarGzToWriter: %v", err)
	}

	got := readTarGz(t, archive.Bytes())
	if len(got) != len(want) {
		t.Fatalf("archive has %d files, want %d", len(got), len(want))
	}
	for name, content := range want {
		if !bytes.Equal(got[name], content) {
			t.Errorf("%s differs after the round trip", name)
		}
	}
}

func TestWriteTarGzToWriter_OverTheCap(t *testing.T) {
	// Random bytes don't compress, so the archive is larger than the file.
	dir := writeDiagnoseFixture(t, map[string][]byte{"odigos_debug_1/big.bin": randomBytes(t, 256<<10)})

	var archive bytes.Buffer
	err := writeTarGzToWriter(dir, &cappedWriter{w: &archive, remaining: 64 << 10})
	if !errors.Is(err, errDiagnoseBundleTooLarge) {
		t.Fatalf("err = %v, want errDiagnoseBundleTooLarge", err)
	}
	if archive.Len() > 64<<10 {
		t.Errorf("wrote %d bytes past a 64KiB cap", archive.Len())
	}
}

// The last bytes of a tar.gz are written when the writers close. A cap that
// only those bytes cross must still fail, never return a truncated archive.
func TestWriteTarGzToWriter_CapCrossedWhileClosing(t *testing.T) {
	dir := writeDiagnoseFixture(t, map[string][]byte{"odigos_debug_1/small.txt": []byte("small")})

	var full bytes.Buffer
	if err := writeTarGzToWriter(dir, &full); err != nil {
		t.Fatalf("writeTarGzToWriter: %v", err)
	}

	var archive bytes.Buffer
	err := writeTarGzToWriter(dir, &cappedWriter{w: &archive, remaining: full.Len() - 1})
	if !errors.Is(err, errDiagnoseBundleTooLarge) {
		t.Fatalf("err = %v, want errDiagnoseBundleTooLarge for a cap one byte short", err)
	}
}

func TestWriteTarGzToWriter_ExactlyAtTheCap(t *testing.T) {
	dir := writeDiagnoseFixture(t, map[string][]byte{"odigos_debug_1/small.txt": []byte("small")})

	var full bytes.Buffer
	if err := writeTarGzToWriter(dir, &full); err != nil {
		t.Fatalf("writeTarGzToWriter: %v", err)
	}

	var archive bytes.Buffer
	if err := writeTarGzToWriter(dir, &cappedWriter{w: &archive, remaining: full.Len()}); err != nil {
		t.Fatalf("an archive exactly at the cap failed: %v", err)
	}
	if got := readTarGz(t, archive.Bytes()); string(got["odigos_debug_1/small.txt"]) != "small" {
		t.Errorf("archive content = %q, want %q", got["odigos_debug_1/small.txt"], "small")
	}
}
