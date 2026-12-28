package crd_test

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

// The CRDs in this directory are generated (make manifests) from the Go types in lego-ebpf. These tests
// check them against the Go constants the controller and the agent use: the size caps are literals in
// kubebuilder markers, so nothing else keeps the two in step.

var plurals = []string{"mitigations", "binaryprofiles", "mitigationbuilds", "mitigationattachments"}

// crdSchema returns the openAPIV3Schema of a generated CRD.
func crdSchema(t *testing.T, plural string) map[string]any {
	t.Helper()
	path := v1alpha1.GroupName + "_" + plural + ".yaml"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run make manifests)", err)
	}
	var crd struct {
		Spec struct {
			Group string `yaml:"group"`
			Scope string `yaml:"scope"`
			Names struct {
				Kind   string `yaml:"kind"`
				Plural string `yaml:"plural"`
			} `yaml:"names"`
			Versions []struct {
				Name    string `yaml:"name"`
				Served  bool   `yaml:"served"`
				Storage bool   `yaml:"storage"`
				Schema  struct {
					OpenAPIV3Schema map[string]any `yaml:"openAPIV3Schema"`
				} `yaml:"schema"`
			} `yaml:"versions"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if crd.Spec.Group != v1alpha1.GroupName || crd.Spec.Scope != "Cluster" {
		t.Errorf("%s: group %s, scope %s", path, crd.Spec.Group, crd.Spec.Scope)
	}
	if crd.Spec.Names.Plural != plural {
		t.Errorf("%s: plural %s", path, crd.Spec.Names.Plural)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if !scheme.Recognizes(v1alpha1.SchemeGroupVersion.WithKind(crd.Spec.Names.Kind)) {
		t.Errorf("%s: kind %s is not a Go type of %s", path, crd.Spec.Names.Kind, v1alpha1.SchemeGroupVersion)
	}
	if len(crd.Spec.Versions) != 1 || crd.Spec.Versions[0].Name != "v1alpha1" || !crd.Spec.Versions[0].Served || !crd.Spec.Versions[0].Storage {
		t.Fatalf("%s: want one served, stored version v1alpha1", path)
	}
	return crd.Spec.Versions[0].Schema.OpenAPIV3Schema
}

// field walks a schema down its properties.
func field(t *testing.T, schema map[string]any, path ...string) map[string]any {
	t.Helper()
	s := schema
	for _, p := range path {
		props, _ := s["properties"].(map[string]any)
		next, ok := props[p].(map[string]any)
		if !ok {
			t.Fatalf("schema has no field %s", strings.Join(path, "."))
		}
		s = next
	}
	return s
}

func TestCRDsAreClusterScoped(t *testing.T) {
	for _, plural := range plurals {
		crdSchema(t, plural)
	}
	files, _ := filepath.Glob("*.yaml")
	if len(files) != len(plurals) {
		t.Errorf("found %d CRDs, want %d: %v", len(files), len(plurals), files)
	}
}

func TestArtifactCapsMatchCRD(t *testing.T) {
	schema := crdSchema(t, "mitigationbuilds")
	data := field(t, schema, "spec", "artifact", "data")
	if got, want := data["maxLength"], base64.StdEncoding.EncodedLen(v1alpha1.MaxArtifactBytes); got != want {
		t.Errorf("artifact data maxLength = %v, want %d (base64 of MaxArtifactBytes)", got, want)
	}
	size := field(t, schema, "spec", "artifact", "size")
	if got := size["maximum"]; got != v1alpha1.MaxArtifactUncompressedBytes {
		t.Errorf("artifact size maximum = %v, want %d", got, v1alpha1.MaxArtifactUncompressedBytes)
	}
	profile := crdSchema(t, "binaryprofiles")
	items := func(path ...string) any {
		s := field(t, profile, path[:len(path)-1]...)
		if path[len(path)-1] == "[]" {
			return s["maxItems"]
		}
		return field(t, s, path[len(path)-1])["maxItems"]
	}
	for _, c := range []struct {
		path []string
		want int
	}{
		{[]string{"spec", "functions"}, v1alpha1.MaxProfileFunctions},
		{[]string{"spec", "types"}, v1alpha1.MaxProfileTypes},
		{[]string{"spec", "constants"}, v1alpha1.MaxProfileConstants},
		{[]string{"spec", "globals"}, v1alpha1.MaxProfileGlobals},
	} {
		if got := items(c.path...); got != c.want {
			t.Errorf("%v maxItems = %v, want %d", c.path, got, c.want)
		}
	}
	fn, _ := field(t, profile, "spec", "functions")["items"].(map[string]any)
	ty, _ := field(t, profile, "spec", "types")["items"].(map[string]any)
	for _, c := range []struct {
		s    map[string]any
		name string
		want int
	}{{fn, "params", v1alpha1.MaxParams}, {fn, "results", v1alpha1.MaxResults}, {ty, "fields", v1alpha1.MaxFields}} {
		if got := field(t, c.s, c.name)["maxItems"]; got != c.want {
			t.Errorf("%s maxItems = %v, want %d", c.name, got, c.want)
		}
	}
}

func TestWorkloadKindsMatchCRD(t *testing.T) {
	match := field(t, crdSchema(t, "mitigations"), "spec", "match")
	items, _ := match["items"].(map[string]any)
	enum, _ := field(t, items, "workload", "kind")["enum"].([]any)
	var got []v1alpha1.WorkloadKind
	for _, k := range enum {
		got = append(got, v1alpha1.WorkloadKind(k.(string)))
	}
	if !slices.Equal(got, v1alpha1.WorkloadKinds) {
		t.Errorf("workload kinds = %v, want %v", got, v1alpha1.WorkloadKinds)
	}
}

// With format "byte", the API server's CEL decodes data as URL-safe base64
// and the immutability rule on the build spec fails on any update of a build
// whose data holds "/" or "+" (found by tests/local/kind-crds.sh).
func TestArtifactDataIsPlainString(t *testing.T) {
	data := field(t, crdSchema(t, "mitigationbuilds"), "spec", "artifact", "data")
	if f, ok := data["format"]; ok {
		t.Errorf("artifact data has format %v; it must be a plain string", f)
	}
}
