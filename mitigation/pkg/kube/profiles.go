package kube

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

// ErrNameCollision means a BinaryProfile with the wanted name holds another
// digest. Names carry 128 bits of the digest, so this is a forged or broken
// object, never a real collision.
var ErrNameCollision = errors.New("profile name collision")

// ProfilePublisher makes sure BinaryProfiles exist with at least the facts
// and owners this agent found. Agents on several nodes write the same
// profile; each only adds, and optimistic concurrency keeps their writes
// from overwriting each other.
type ProfilePublisher struct {
	c   *Client
	log *slog.Logger

	mu   sync.Mutex
	done map[string]string // profile name -> fingerprint of what this agent made sure of
}

// NewProfilePublisher writes through c.
func NewProfilePublisher(c *Client, log *slog.Logger) *ProfilePublisher {
	if log == nil {
		log = slog.Default()
	}
	return &ProfilePublisher{c: c, log: log, done: map[string]string{}}
}

// Publish creates the profile, or adds want's functions and owners to the
// one there. owners must carry their UIDs.
func (p *ProfilePublisher) Publish(ctx context.Context, want *v1alpha1.BinaryProfile, owners []v1alpha1.Mitigation) error {
	want = want.DeepCopy()
	want.TypeMeta = metav1.TypeMeta{APIVersion: v1alpha1.SchemeGroupVersion.String(), Kind: "BinaryProfile"}
	want.OwnerReferences = OwnerReferences(owners)
	fp := fingerprint(want)
	p.mu.Lock()
	seen := p.done[want.Name] == fp
	p.mu.Unlock()
	if seen {
		return nil
	}

	for range 5 {
		var cur v1alpha1.BinaryProfile
		err := p.c.rest.Get().Resource("binaryprofiles").Name(want.Name).Do(ctx).Into(&cur)
		switch {
		case apierrors.IsNotFound(err):
			err = p.c.rest.Post().Resource("binaryprofiles").Body(want).Do(ctx).Error()
			if apierrors.IsAlreadyExists(err) {
				continue // another node's agent was first: merge into its profile
			}
			if err == nil {
				p.log.Info("profile created", "profile", want.Name, "functions", len(want.Spec.Functions), "owners", len(want.OwnerReferences))
			}
		case err != nil:
			return fmt.Errorf("get profile %s: %w", want.Name, err)
		default:
			changed, dropped, merr := Merge(&cur, want)
			if merr != nil {
				return merr
			}
			if len(dropped) > 0 {
				p.log.Warn("profile is full; functions left out", "profile", want.Name, "limit", v1alpha1.MaxProfileFunctions, "dropped", dropped)
			}
			if !changed {
				break
			}
			cur.TypeMeta = want.TypeMeta
			err = p.c.rest.Put().Resource("binaryprofiles").Name(want.Name).Body(&cur).Do(ctx).Error()
			if apierrors.IsConflict(err) {
				continue // someone else wrote it since the read: read again
			}
			if err == nil {
				p.log.Info("profile updated", "profile", want.Name, "functions", len(cur.Spec.Functions), "owners", len(cur.OwnerReferences))
			}
		}
		if err != nil {
			return fmt.Errorf("write profile %s: %w", want.Name, err)
		}
		p.mu.Lock()
		p.done[want.Name] = fp
		p.mu.Unlock()
		return nil
	}
	return fmt.Errorf("write profile %s: still conflicting after 5 attempts", want.Name)
}

// OwnerReferences makes each Mitigation with a UID an owner, but not the
// controller: a profile has as many owners as Mitigations matched its
// binary, and Kubernetes deletes it when the last one is gone.
func OwnerReferences(owners []v1alpha1.Mitigation) []metav1.OwnerReference {
	var refs []metav1.OwnerReference
	for _, m := range owners {
		if m.UID == "" {
			continue
		}
		refs = append(refs, metav1.OwnerReference{
			APIVersion: v1alpha1.SchemeGroupVersion.String(),
			Kind:       "Mitigation",
			Name:       m.Name,
			UID:        m.UID,
		})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	return refs
}

// Merge adds want's function facts and owners to cur. It never removes
// anything: another node may have found functions and owners this one did
// not, and owners go when Kubernetes collects their Mitigations. It returns
// whether cur changed, and the functions left out because the profile is
// full.
func Merge(cur, want *v1alpha1.BinaryProfile) (changed bool, dropped []string, err error) {
	if cur.Spec.Digest != want.Spec.Digest {
		return false, nil, fmt.Errorf("%w: %s holds %s, not %s", ErrNameCollision, cur.Name, cur.Spec.Digest, want.Spec.Digest)
	}
	if cur.Spec.BuildID == "" && want.Spec.BuildID != "" {
		cur.Spec.BuildID, changed = want.Spec.BuildID, true
	}
	if cur.Spec.GoVersion == "" && want.Spec.GoVersion != "" {
		cur.Spec.GoVersion, changed = want.Spec.GoVersion, true
	}
	if cur.Spec.DebugInfo == "" && want.Spec.DebugInfo != "" {
		cur.Spec.DebugInfo, changed = want.Spec.DebugInfo, true
	}

	at := map[string]int{}
	for i, f := range cur.Spec.Functions {
		at[f.Name] = i
	}
	for _, f := range want.Spec.Functions {
		i, ok := at[f.Name]
		switch {
		case ok:
			// A profile written before signatures were read gets them now.
			c := &cur.Spec.Functions[i]
			if len(c.Params) == 0 && len(c.Results) == 0 && c.Line == 0 && (len(f.Params) > 0 || len(f.Results) > 0 || f.Line > 0) {
				c.Line, c.Params, c.Results = f.Line, f.Params, f.Results
				changed = true
			}
		case len(cur.Spec.Functions) >= v1alpha1.MaxProfileFunctions:
			dropped = append(dropped, f.Name)
		default:
			cur.Spec.Functions = append(cur.Spec.Functions, f)
			at[f.Name], changed = len(cur.Spec.Functions)-1, true
		}
	}
	sort.Slice(cur.Spec.Functions, func(i, j int) bool { return cur.Spec.Functions[i].Name < cur.Spec.Functions[j].Name })

	var d []string
	cur.Spec.Types, d = mergeByName(cur.Spec.Types, want.Spec.Types, v1alpha1.MaxProfileTypes, func(t v1alpha1.TypeFacts) string { return t.Name }, &changed)
	dropped = append(dropped, d...)
	cur.Spec.Constants, d = mergeByName(cur.Spec.Constants, want.Spec.Constants, v1alpha1.MaxProfileConstants, func(c v1alpha1.ConstantFacts) string { return c.Name }, &changed)
	dropped = append(dropped, d...)
	cur.Spec.Globals, d = mergeByName(cur.Spec.Globals, want.Spec.Globals, v1alpha1.MaxProfileGlobals, func(g v1alpha1.GlobalFacts) string { return g.Name }, &changed)
	dropped = append(dropped, d...)

	for _, ref := range want.OwnerReferences {
		if !slices.ContainsFunc(cur.OwnerReferences, func(r metav1.OwnerReference) bool { return r.UID == ref.UID }) {
			cur.OwnerReferences = append(cur.OwnerReferences, ref)
			changed = true
		}
	}
	return changed, dropped, nil
}

// mergeByName adds to cur the items of want it does not have, by name, up to
// limit, sorted by name. It returns the names left out.
func mergeByName[T any](cur, want []T, limit int, name func(T) string, changed *bool) ([]T, []string) {
	have := map[string]bool{}
	for _, c := range cur {
		have[name(c)] = true
	}
	var dropped []string
	for _, w := range want {
		switch n := name(w); {
		case have[n]:
		case len(cur) >= limit:
			dropped = append(dropped, n)
		default:
			cur = append(cur, w)
			have[n], *changed = true, true
		}
	}
	sort.Slice(cur, func(i, j int) bool { return name(cur[i]) < name(cur[j]) })
	return cur, dropped
}

func fingerprint(p *v1alpha1.BinaryProfile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s", p.Spec.Digest, p.Spec.DebugInfo)
	for _, f := range p.Spec.Functions {
		fmt.Fprintf(&b, "|%s/%d/%d", f.Name, len(f.Params), len(f.Results))
	}
	for _, t := range p.Spec.Types {
		fmt.Fprintf(&b, "|t:%s", t.Name)
	}
	for _, c := range p.Spec.Constants {
		fmt.Fprintf(&b, "|c:%s", c.Name)
	}
	for _, g := range p.Spec.Globals {
		fmt.Fprintf(&b, "|g:%s", g.Name)
	}
	for _, r := range p.OwnerReferences {
		fmt.Fprintf(&b, "|%s", r.UID)
	}
	return b.String()
}
