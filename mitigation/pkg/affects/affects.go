// Package affects tells whether a Go binary runs a version of a module that a
// Mitigation is for, from the binary's build information.
package affects

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

// Annotation says which versions of which module a Mitigation is for:
//
//	{"module": "example.com/m", "versions": [{"introduced": "1.0.0", "fixed": "1.2.3"}]}
//
// A range holds introduced and everything after it, up to but not including
// fixed, in semantic version order: a pre-release of fixed is in it. Without
// introduced, or with "0", it starts at the first version; without fixed it
// has no end.
const Annotation = v1alpha1.GroupName + "/affects"

var (
	// ErrNotAffected means the binary runs a version outside every range:
	// one that is already fixed, or from before the flaw.
	ErrNotAffected = errors.New("not affected")
	// ErrUnknown means it cannot be told whether the binary runs an affected
	// version.
	ErrUnknown = errors.New("cannot tell whether it is affected")
)

type affected struct {
	Module   string         `json:"module"`
	Versions []versionRange `json:"versions"`
}

// versionRange's bounds are canonical versions once parsed, empty where the
// range is open.
type versionRange struct {
	Introduced string `json:"introduced"`
	Fixed      string `json:"fixed"`
}

func (r versionRange) String() string {
	switch {
	case r.Introduced == "" && r.Fixed == "":
		return "every version"
	case r.Introduced == "":
		return "before " + r.Fixed
	case r.Fixed == "":
		return "from " + r.Introduced
	}
	return "from " + r.Introduced + " and before " + r.Fixed
}

func (a *affected) String() string {
	var rs []string
	for _, r := range a.Versions {
		rs = append(rs, r.String())
	}
	return strings.Join(rs, "; ")
}

// Check returns nil when the binary built as bi says runs a version m is for,
// and when m does not say which versions it is for. Otherwise the error is
// ErrNotAffected or ErrUnknown, with the reason. bi is nil for a binary
// without build information.
func Check(m *v1alpha1.Mitigation, bi *debug.BuildInfo) error {
	raw, ok := m.Annotations[Annotation]
	if !ok {
		return nil
	}
	a, err := parse(raw)
	if err != nil {
		return fmt.Errorf("%w: annotation %s: %w", ErrUnknown, Annotation, err)
	}
	v, err := versionOf(bi, a.Module)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}

	unknown := false
	for _, r := range a.Versions {
		started, startKnown := true, true
		if r.Introduced != "" {
			started, startKnown = reached(v, r.Introduced)
		}
		ended, endKnown := false, true
		if r.Fixed != "" {
			ended, endKnown = reached(v, r.Fixed)
		}
		switch {
		case startKnown && !started, endKnown && ended:
		case startKnown && endKnown:
			return nil
		default:
			unknown = true
		}
	}
	if unknown {
		return fmt.Errorf("%w: %s %s is a commit between releases, which may or may not have the fix; affected: %s", ErrUnknown, a.Module, v, a)
	}
	return fmt.Errorf("%w: it runs %s %s; affected: %s", ErrNotAffected, a.Module, v, a)
}

func parse(raw string) (*affected, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	// A field this agent does not know may narrow the versions.
	dec.DisallowUnknownFields()
	var a affected
	if err := dec.Decode(&a); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	if a.Module == "" {
		return nil, errors.New("no module")
	}
	if len(a.Versions) == 0 {
		return nil, errors.New("no versions")
	}
	for i := range a.Versions {
		r := &a.Versions[i]
		if r.Introduced == "0" {
			r.Introduced = ""
		}
		for _, b := range []*string{&r.Introduced, &r.Fixed} {
			if *b == "" {
				continue
			}
			v := "v" + strings.TrimPrefix(*b, "v")
			if !semver.IsValid(v) {
				return nil, fmt.Errorf("%q is not a version", *b)
			}
			*b = semver.Canonical(v)
		}
		if r.Introduced != "" && r.Fixed != "" && semver.Compare(r.Introduced, r.Fixed) >= 0 {
			return nil, fmt.Errorf("fixed %s does not come after introduced %s", r.Fixed, r.Introduced)
		}
	}
	return &a, nil
}

// versionOf is the version of module path the binary was built with, or an
// error when its build information does not name one.
func versionOf(bi *debug.BuildInfo, path string) (string, error) {
	if bi == nil {
		return "", errors.New("the binary has no Go build information")
	}
	var mod *debug.Module
	for _, m := range append([]*debug.Module{&bi.Main}, bi.Deps...) {
		if m.Path == path {
			mod = m
			break
		}
	}
	if mod == nil {
		return "", fmt.Errorf("the binary's build information does not list module %s", path)
	}
	version := mod.Version
	if r := mod.Replace; r != nil {
		// Another module or a directory has versions of its own, if any.
		if r.Path != path {
			return "", fmt.Errorf("%s %s is replaced by %s", path, mod.Version, strings.TrimSpace(r.Path+" "+r.Version))
		}
		version = r.Version
	}
	if !semver.IsValid(version) {
		return "", fmt.Errorf("%s has version %q, which is not a released version", path, version)
	}
	// Go marks a main module built from a checkout with uncommitted changes.
	if strings.Contains(semver.Build(version), "dirty") {
		return "", fmt.Errorf("%s %s was built with uncommitted changes", path, version)
	}
	return version, nil
}

// reached reports whether version v is bound or comes after it, and whether
// that is known. Go names a commit without a tag after the release before it
// (v1.2.4-0.<time>-<commit> comes after v1.2.3), and that name sorts before
// v1.2.4 whether or not the commit has what v1.2.4 brought. So its place is
// known only when the releases on both sides of it agree. A commit with no
// release before it (v0.0.0-<time>-<commit>) has no known place among
// releases.
func reached(v, bound string) (yes, known bool) {
	if !module.IsPseudoVersion(v) {
		return semver.Compare(v, bound) >= 0, true
	}
	base, err := module.PseudoVersionBase(v)
	if err != nil {
		return false, false
	}
	// Advisories name an untagged fix this way too: two commits after the same
	// release compare by time.
	if module.IsPseudoVersion(bound) && release(bound) == release(v) {
		if b, err := module.PseudoVersionBase(bound); err == nil && semver.Compare(b, base) == 0 {
			return semver.Compare(v, bound) >= 0, true
		}
	}
	switch {
	case base == "":
		return false, false
	case semver.Compare(base, bound) >= 0:
		return true, true
	case semver.Compare(release(v), bound) < 0:
		return false, true
	}
	return false, false
}

// release is v without its pre-release and build parts.
func release(v string) string {
	r, _, _ := strings.Cut(semver.Canonical(v), "-")
	return r
}
