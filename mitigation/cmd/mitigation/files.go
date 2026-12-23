package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"go.yaml.in/yaml/v3"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

// The mitigation catalog (odigos-io/security-mitigations) is released as an
// image whose /catalog directory holds this index and, for each CVE, a
// directory with its Mitigations next to files that are not Mitigations
// (overview.yaml, uncovered.yaml). The index names the Mitigations.
const (
	catalogIndex  = "CATALOG.json"
	catalogSchema = 1
)

type catalog struct {
	Schema int `json:"schema"`
	CVEs   []struct {
		ID          string   `json:"id"`
		Mitigations []string `json:"mitigations"`
	} `json:"cves"`
}

// catalogFiles lists the Mitigation files the index of the catalog in dir names.
func catalogFiles(dir string, index []byte) ([]string, error) {
	var c catalog
	if err := json.Unmarshal(index, &c); err != nil {
		return nil, err
	}
	if c.Schema != catalogSchema {
		return nil, fmt.Errorf("catalog schema %d, this agent reads schema %d", c.Schema, catalogSchema)
	}
	var files []string
	for _, cve := range c.CVEs {
		for _, name := range cve.Mitigations {
			// The index is data from an image: a name must not lead out of the catalog.
			if !filepath.IsLocal(filepath.Join(cve.ID, name)) {
				return nil, fmt.Errorf("%s/%s is not a path inside the catalog", cve.ID, name)
			}
			files = append(files, filepath.Join(dir, cve.ID, name))
		}
	}
	return files, nil
}

// mitigationFiles lists the YAML files paths name: the files themselves, the
// Mitigations of a directory that is a catalog, and the .yaml and .yml files
// in any other directory.
func mitigationFiles(paths []string) ([]string, error) {
	var files []string
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			files = append(files, p)
			continue
		}
		index, err := os.ReadFile(filepath.Join(p, catalogIndex))
		if err == nil {
			listed, err := catalogFiles(p, index)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filepath.Join(p, catalogIndex), err)
			}
			files = append(files, listed...)
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, pattern := range []string{"*.yaml", "*.yml"} {
			found, _ := filepath.Glob(filepath.Join(p, pattern))
			files = append(files, found...)
		}
	}
	sort.Strings(files)
	return files, nil
}

// fingerprint changes when a file under paths is added, removed or edited.
func fingerprint(paths []string) (string, error) {
	files, err := mitigationFiles(paths)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\n%d\n", f, len(data))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// loadMitigations reads Mitigation objects from YAML files, and from the
// .yaml and .yml files in directories. A file may hold several documents.
func loadMitigations(paths []string) ([]v1alpha1.Mitigation, error) {
	files, err := mitigationFiles(paths)
	if err != nil {
		return nil, err
	}

	var ms []v1alpha1.Mitigation
	seen := map[string]string{}
	for _, f := range files {
		docs, err := readMitigations(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		for _, m := range docs {
			if prev, ok := seen[m.Name]; ok {
				return nil, fmt.Errorf("%s: Mitigation %q is also in %s", f, m.Name, prev)
			}
			seen[m.Name] = f
			ms = append(ms, m)
		}
	}
	return ms, nil
}

func readMitigations(path string) ([]v1alpha1.Mitigation, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ms []v1alpha1.Mitigation
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return ms, nil
		}
		if err != nil {
			return nil, err
		}
		if doc == nil {
			continue
		}
		js, err := json.Marshal(doc)
		if err != nil {
			return nil, err
		}
		jd := json.NewDecoder(bytes.NewReader(js))
		jd.DisallowUnknownFields()
		var m v1alpha1.Mitigation
		if err := jd.Decode(&m); err != nil {
			return nil, err
		}
		if m.Kind != "Mitigation" || m.APIVersion != v1alpha1.SchemeGroupVersion.String() {
			return nil, fmt.Errorf("want a %s Mitigation, found %s %s", v1alpha1.SchemeGroupVersion, m.APIVersion, m.Kind)
		}
		if m.Name == "" {
			return nil, errors.New("a Mitigation has no name")
		}
		ms = append(ms, m)
	}
}
