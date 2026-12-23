package kube

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/types"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

const digest v1alpha1.Digest = "sha256:fca420239638cc8bfa899a549b6eb1759f5a7b4c8bb0fe308bda0df3a9b12db7"

func mitigation(name string) v1alpha1.Mitigation {
	m := v1alpha1.Mitigation{}
	m.Name, m.UID = name, types.UID("uid-"+name)
	return m
}

func profile(functions []string, owners ...string) *v1alpha1.BinaryProfile {
	p := &v1alpha1.BinaryProfile{Spec: v1alpha1.BinaryProfileSpec{Digest: digest, Architecture: v1alpha1.ArchARM64}}
	p.Name = "sha256-fca420239638cc8bfa899a549b6eb175"
	for _, f := range functions {
		p.Spec.Functions = append(p.Spec.Functions, v1alpha1.FunctionFacts{Name: f, Present: true})
	}
	var ms []v1alpha1.Mitigation
	for _, o := range owners {
		ms = append(ms, mitigation(o))
	}
	p.OwnerReferences = OwnerReferences(ms)
	return p
}

func names(p *v1alpha1.BinaryProfile) (fns, owners []string) {
	for _, f := range p.Spec.Functions {
		fns = append(fns, f.Name)
	}
	for _, r := range p.OwnerReferences {
		owners = append(owners, r.Name)
	}
	return fns, owners
}

func TestMergeOnlyAdds(t *testing.T) {
	// Another node published main.decode for upload-template; this one
	// found main.runTool for tool-injection.
	cur := profile([]string{"main.decode"}, "upload-template")
	want := profile([]string{"main.runTool", "main.decode"}, "tool-injection")
	want.Spec.BuildID, want.Spec.GoVersion = "go-build-id", "go1.26.10"

	changed, dropped, err := Merge(cur, want)
	if err != nil || !changed || dropped != nil {
		t.Fatalf("Merge = %v, %v, %v", changed, dropped, err)
	}
	fns, owners := names(cur)
	if !slices.Equal(fns, []string{"main.decode", "main.runTool"}) || !slices.Equal(owners, []string{"upload-template", "tool-injection"}) {
		t.Errorf("functions %v, owners %v", fns, owners)
	}
	if cur.Spec.BuildID != "go-build-id" || cur.Spec.GoVersion != "go1.26.10" {
		t.Errorf("build ID %q, Go %q", cur.Spec.BuildID, cur.Spec.GoVersion)
	}
	if ref := cur.OwnerReferences[1]; ref.Controller != nil || ref.BlockOwnerDeletion != nil || ref.Kind != "Mitigation" || ref.UID != "uid-tool-injection" {
		t.Errorf("owner reference %+v: want a plain owner, not a controller", ref)
	}

	// The same again, or less, changes nothing.
	if changed, _, _ := Merge(cur, profile([]string{"main.runTool"}, "tool-injection")); changed {
		t.Error("merging what is already there changed the profile")
	}
}

func TestMergeRefusesAnotherDigest(t *testing.T) {
	other := profile(nil)
	other.Spec.Digest = "sha256:" + v1alpha1.Digest(fmt.Sprintf("%064d", 7))
	if _, _, err := Merge(profile(nil), other); !errors.Is(err, ErrNameCollision) {
		t.Errorf("Merge = %v, want ErrNameCollision", err)
	}
}

func TestMergeStopsAtTheCap(t *testing.T) {
	var full, more []string
	for i := range v1alpha1.MaxProfileFunctions {
		full = append(full, fmt.Sprintf("main.f%03d", i))
	}
	more = append(more, "main.zzz", "main.f000")
	cur := profile(full)
	changed, dropped, err := Merge(cur, profile(more))
	if err != nil || changed || !slices.Equal(dropped, []string{"main.zzz"}) {
		t.Errorf("Merge = %v, %v, %v; want unchanged, main.zzz dropped", changed, dropped, err)
	}
	if len(cur.Spec.Functions) != v1alpha1.MaxProfileFunctions {
		t.Errorf("%d functions, cap %d", len(cur.Spec.Functions), v1alpha1.MaxProfileFunctions)
	}
}

func TestOwnerReferencesSkipMitigationsWithoutUID(t *testing.T) {
	local := v1alpha1.Mitigation{}
	local.Name = "from-a-file"
	refs := OwnerReferences([]v1alpha1.Mitigation{mitigation("b"), local, mitigation("a")})
	if len(refs) != 2 || refs[0].Name != "a" || refs[1].Name != "b" || refs[0].APIVersion != "mitigation.odigos.io/v1alpha1" {
		t.Errorf("refs = %+v", refs)
	}
}

func TestMergeAddsDWARFFacts(t *testing.T) {
	// A profile written before signatures were read.
	cur := profile([]string{"main.authorize"}, "role-escalation")
	want := profile([]string{"main.authorize"}, "role-escalation")
	want.Spec.DebugInfo = v1alpha1.DebugInfoDWARF
	want.Spec.Functions[0].Line = 116
	want.Spec.Functions[0].Params = []v1alpha1.VariableFacts{{Name: "s", Type: "*main.Session"}, {Name: "need", Type: "int64"}}
	want.Spec.Functions[0].Results = []v1alpha1.VariableFacts{{Type: "bool"}}
	want.Spec.Types = []v1alpha1.TypeFacts{{Name: "main.Session", Kind: "struct", Size: 24}, {Name: "*main.Session", Kind: "ptr", Size: 8, Elem: "main.Session"}}
	want.Spec.Constants = []v1alpha1.ConstantFacts{{Name: "main.RoleAdmin", Type: "int64", Value: 2}}
	want.Spec.Globals = []v1alpha1.GlobalFacts{{Name: "main.ErrForbidden", Present: true, Type: "error"}}

	changed, dropped, err := Merge(cur, want)
	if err != nil || !changed || dropped != nil {
		t.Fatalf("Merge = %v, %v, %v", changed, dropped, err)
	}
	fn := cur.Spec.Functions[0]
	if cur.Spec.DebugInfo != v1alpha1.DebugInfoDWARF || fn.Line != 116 || len(fn.Params) != 2 || len(fn.Results) != 1 {
		t.Errorf("function %+v, debug info %s", fn, cur.Spec.DebugInfo)
	}
	if len(cur.Spec.Types) != 2 || cur.Spec.Types[0].Name != "*main.Session" || len(cur.Spec.Constants) != 1 || len(cur.Spec.Globals) != 1 {
		t.Errorf("types %+v, constants %+v, globals %+v", cur.Spec.Types, cur.Spec.Constants, cur.Spec.Globals)
	}
	if changed, _, _ := Merge(cur, want); changed {
		t.Error("merging the same facts again changed the profile")
	}
}
