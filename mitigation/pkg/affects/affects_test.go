package affects

import (
	"errors"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

const mod = "example.com/m"

func built(version string, replace *debug.Module) *debug.BuildInfo {
	return &debug.BuildInfo{
		Main: debug.Module{Path: "example.com/app", Version: "(devel)"},
		Deps: []*debug.Module{{Path: "example.com/m/v2", Version: "v2.0.0"}, {Path: mod, Version: version, Replace: replace}},
	}
}

func annotated(annotation string) *v1alpha1.Mitigation {
	m := &v1alpha1.Mitigation{}
	m.Annotations = map[string]string{Annotation: annotation}
	return m
}

func TestCheckVersions(t *testing.T) {
	const (
		fixed    = `{"introduced":"1.1.0","fixed":"1.2.3"}`
		noFix    = `{"introduced":"1.1.0"}`
		untagged = `{"introduced":"0","fixed":"0.0.0-20240601000000-aaaaaaaaaaaa"}`
	)
	for _, c := range []struct {
		name, ranges, version string
		want                  error
	}{
		{"in the range", fixed, "v1.2.2", nil},
		{"the first affected", fixed, "v1.1.0", nil},
		{"the fix", fixed, "v1.2.3", ErrNotAffected},
		{"after the fix", fixed, "v1.10.0", ErrNotAffected},
		{"before the flaw", fixed, "v1.0.9", ErrNotAffected},
		{"no fix", noFix, "v1.99.0", nil},
		{"no fix, before the flaw", noFix, "v1.0.0", ErrNotAffected},
		{"introduced 0", `{"introduced":"0","fixed":"1.2.3"}`, "v0.0.1", nil},
		{"introduced 0, a pre-release", `{"introduced":"0","fixed":"1.2.3"}`, "v0.0.0-alpha", nil},
		{"no introduced", `{"fixed":"1.2.3"}`, "v0.1.0", nil},
		{"bounds with a v", `{"introduced":"v1.1.0","fixed":"v1.2.3"}`, "v1.2.3", ErrNotAffected},
		{"in the second of two ranges", fixed + `,{"introduced":"1.4.0","fixed":"1.4.2"}`, "v1.4.1", nil},
		{"between two ranges", fixed + `,{"introduced":"1.4.0","fixed":"1.4.2"}`, "v1.3.0", ErrNotAffected},
		{"incompatible, in the range", `{"introduced":"1.1.0","fixed":"3.2.1"}`, "v3.2.0+incompatible", nil},
		{"incompatible, the fix", `{"introduced":"1.1.0","fixed":"3.2.1"}`, "v3.2.1+incompatible", ErrNotAffected},

		{"pre-release of the fix", fixed, "v1.2.3-rc.1", nil},
		{"pre-release after the fix", fixed, "v1.2.4-rc.1", ErrNotAffected},
		{"pre-release of the first affected", fixed, "v1.1.0-rc.1", ErrNotAffected},
		{"fixed in a pre-release, before it", `{"fixed":"1.2.3-rc.2"}`, "v1.2.3-rc.1", nil},
		{"fixed in a pre-release, it", `{"fixed":"1.2.3-rc.2"}`, "v1.2.3-rc.2", ErrNotAffected},

		{"commit between affected releases", fixed, "v1.2.2-0.20240101000000-abcdefabcdef", nil},
		{"commit after the last affected release", fixed, "v1.2.3-0.20240101000000-abcdefabcdef", ErrUnknown},
		{"commit after a pre-release of the fix", fixed, "v1.2.3-rc.1.0.20240101000000-abcdefabcdef", ErrUnknown},
		{"commit after the fix", fixed, "v1.2.4-0.20240101000000-abcdefabcdef", ErrNotAffected},
		{"commit before the first affected", fixed, "v1.1.0-0.20240101000000-abcdefabcdef", ErrUnknown},
		{"commit long before the flaw", fixed, "v1.0.5-0.20240101000000-abcdefabcdef", ErrNotAffected},
		{"commit after the flaw, no fix", noFix, "v1.1.1-0.20240101000000-abcdefabcdef", nil},
		{"commit without a release", fixed, "v0.0.0-20240101000000-abcdefabcdef", ErrUnknown},
		{"commit without a release, no bounds", `{"introduced":"0"}`, "v0.0.0-20240101000000-abcdefabcdef", nil},
		{"commit before the fixing commit", untagged, "v0.0.0-20240101000000-abcdefabcdef", nil},
		{"the fixing commit", untagged, "v0.0.0-20240601000000-aaaaaaaaaaaa", ErrNotAffected},
		{"commit after the fixing commit", untagged, "v0.0.0-20250101000000-abcdefabcdef", ErrNotAffected},

		{"no version", fixed, "", ErrUnknown},
		{"devel", fixed, "(devel)", ErrUnknown},
		{"uncommitted changes", fixed, "v1.2.2+dirty", ErrUnknown},
		{"uncommitted changes, incompatible", fixed, "v1.2.2+incompatible.dirty", ErrUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := Check(annotated(`{"module":"`+mod+`","versions":[`+c.ranges+`]}`), built(c.version, nil))
			if !errors.Is(err, c.want) {
				t.Fatalf("%q: got %v, want %v", c.version, err, c.want)
			}
			if err != nil && c.version != "" && !strings.Contains(err.Error(), c.version) {
				t.Errorf("the reason does not name version %s: %v", c.version, err)
			}
		})
	}
}

func TestCheckReplacedModules(t *testing.T) {
	m := annotated(`{"module":"` + mod + `","versions":[{"fixed":"1.2.3"}]}`)
	for _, c := range []struct {
		name    string
		replace debug.Module
		want    error
	}{
		{"by its fixed version", debug.Module{Path: mod, Version: "v1.2.3"}, ErrNotAffected},
		{"by an affected version", debug.Module{Path: mod, Version: "v1.2.0"}, nil},
		{"by a fork", debug.Module{Path: "example.com/fork", Version: "v1.2.3"}, ErrUnknown},
		{"by a directory", debug.Module{Path: "../m"}, ErrUnknown},
	} {
		// The version required is on the other side of the fix.
		required := "v1.2.2"
		if c.want == nil {
			required = "v1.2.3"
		}
		if err := Check(m, built(required, &c.replace)); !errors.Is(err, c.want) {
			t.Errorf("replaced %s: got %v, want %v", c.name, err, c.want)
		}
	}
}

func TestCheckBuildInfo(t *testing.T) {
	m := annotated(`{"module":"` + mod + `","versions":[{"fixed":"1.2.3"}]}`)
	if err := Check(m, nil); !errors.Is(err, ErrUnknown) {
		t.Errorf("no build information: got %v, want %v", err, ErrUnknown)
	}
	if err := Check(m, &debug.BuildInfo{}); !errors.Is(err, ErrUnknown) || !strings.Contains(err.Error(), mod) {
		t.Errorf("module not listed: got %v, want %v naming %s", err, ErrUnknown, mod)
	}
	// The flaw may be in the main module itself.
	if err := Check(m, &debug.BuildInfo{Main: debug.Module{Path: mod, Version: "v1.2.0"}}); err != nil {
		t.Errorf("main module: got %v, want affected", err)
	}
	if err := Check(&v1alpha1.Mitigation{}, nil); err != nil {
		t.Errorf("no annotation: got %v, want nil", err)
	}
}

func TestCheckRefusesABadAnnotation(t *testing.T) {
	for _, a := range []string{
		``,
		`v1.2.3`,
		`{"module":"example.com/m"}`,
		`{"module":"example.com/m","versions":[]}`,
		`{"versions":[{"fixed":"1.2.3"}]}`,
		`{"module":"example.com/m","versions":[{"fixed":"latest"}]}`,
		`{"module":"example.com/m","versions":[{"introduced":"1.2.3","fixed":"1.2.3"}]}`,
		`{"module":"example.com/m","versions":[{"last_affected":"1.2.3"}]}`,
		`{"module":"example.com/m","versions":[{"fixed":"1.2.3"}]} {}`,
	} {
		if err := Check(annotated(a), built("v1.0.0", nil)); !errors.Is(err, ErrUnknown) || !strings.Contains(err.Error(), Annotation) {
			t.Errorf("%s: got %v, want %v naming the annotation", a, err, ErrUnknown)
		}
	}
}
