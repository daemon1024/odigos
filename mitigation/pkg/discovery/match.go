package discovery

import (
	"slices"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

// Classifiers are the classifiers of every Mitigation, by Mitigation name.
type Classifiers map[string][]v1alpha1.Classifier

// FromMitigations collects the classifiers of the given Mitigations.
func FromMitigations(ms ...v1alpha1.Mitigation) Classifiers {
	c := make(Classifiers, len(ms))
	for _, m := range ms {
		c[m.Name] = append(c[m.Name], m.Spec.Match...)
	}
	return c
}

// matcher maps an executable path, as the process sees it, to the sorted
// names of the Mitigations that match it.
type matcher map[string][]string

func newMatcher(c Classifiers) matcher {
	m := matcher{}
	for name, classifiers := range c {
		for _, cl := range classifiers {
			if cl.BinaryPath == "" || slices.Contains(m[cl.BinaryPath], name) {
				continue
			}
			m[cl.BinaryPath] = append(m[cl.BinaryPath], name)
		}
	}
	for path := range m {
		slices.Sort(m[path])
	}
	return m
}

// match returns the Mitigations whose classifiers match the image, or nil.
func (m matcher) match(img Image) []string {
	return slices.Clone(m[img.ExePath])
}
