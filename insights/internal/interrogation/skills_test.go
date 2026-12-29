package interrogation

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/adk/v2/tool/skilltoolset/skill"
	"google.golang.org/genai"

	apmodel "github.com/odigos-io/odigos/insights/internal/interrogation/model"
)

// The skills are listed in the instructions of a call that offers the change
// tools. A model that loads one in a turn of its own keeps the change tools,
// not the skill tools, for its next turn, and replies after its changes.
func TestRun_LoadSkillThenChange(t *testing.T) {
	h := newHarness(t)
	first := replyJSON(t, nil)
	first.calls = []*genai.FunctionCall{{Name: "load_skill", Args: map[string]any{"name": "client-network-latency"}}}
	first.then = []*genai.FunctionCall{probeCall("com.claims.IntakeService", "validate")}
	h.reply(first, replyJSON(t, done(70)))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)

	if !strings.Contains(h.model.instructions[0], "client-network-latency") {
		t.Fatalf("instructions of the first call do not list the skill:\n%s", h.model.instructions[0])
	}
	got := h.model.followUpDeclared
	if len(got) < 2 || !slices.Contains(got[0], toolAddCustomInstrumentation) || slices.ContainsFunc(got[0], isSkillTool) || len(got[1]) != 0 {
		t.Fatalf("tools after the skill's result, then after the change's: %v; want the change tools without the skill tools, then none", got)
	}
	if !loadedSkill(h, "client-network-latency", "trace_verbosity_dns") {
		t.Fatal("no load_skill result with the skill's instructions in the session")
	}
	if len(st.Changes) != 1 || st.Changes[0].Target != "com.claims.IntakeService.validate" {
		t.Fatalf("changes %+v, want the probe made after the skill", st.Changes)
	}
	// The skill loaded in round 1 is carried into round 2, which does not
	// load it again; round 1's instructions only list it.
	if !slices.Equal(st.Skills, []string{"client-network-latency"}) {
		t.Fatalf("skills %v, want the one loaded", st.Skills)
	}
	if strings.Contains(h.model.instructions[0], "trace_verbosity_dns") {
		t.Fatal("round 1's instructions carry the skill's text before it was loaded")
	}
	if len(h.model.instructions) < 2 || !strings.Contains(h.model.instructions[1], "trace_verbosity_dns") {
		t.Fatal("round 2's instructions do not carry the skill loaded in round 1")
	}
	if slices.Contains(h.model.tools[0], toolListSkills) {
		t.Fatalf("tools %v offer list_skills; the instructions list the skills", h.model.tools[0])
	}
	// The routing call, round 1's skill, change and reply, and round 2's call.
	if st.ModelCalls != 5 {
		t.Fatalf("%d model calls, want 5", st.ModelCalls)
	}
}

// A skill loaded in an attempt whose reply call failed, after its change was
// made, is still the run's: the retry, which has no tools to load it again,
// and the next round get its instructions.
func TestRun_SkillKeptAfterFailedReply(t *testing.T) {
	h := newHarness(t, withGateway())
	first := replyJSON(t, nil)
	first.calls = []*genai.FunctionCall{{Name: "load_skill", Args: map[string]any{"name": "client-network-latency"}}}
	first.then = []*genai.FunctionCall{probeCall("com.claims.IntakeService", "validate")}
	first.thenErr = &apmodel.HTTPError{StatusCode: 429, Body: "rate limited", RetryAfter: 10 * time.Minute}
	h.reply(first, replyJSON(t, nil), replyJSON(t, done(70)))
	st := h.run()
	h.checkEnded(st, StatusCompleted, EndDone)

	if !slices.Equal(st.Skills, []string{"client-network-latency"}) {
		t.Fatalf("skills %v, want the one loaded before the reply call failed", st.Skills)
	}
	if len(st.Changes) != 1 || st.Changes[0].Target != "com.claims.IntakeService.validate" {
		t.Fatalf("changes %+v, want the probe made before the reply call failed", st.Changes)
	}
	// The first call, its retry and round 2's call.
	if len(h.model.instructions) < 3 {
		t.Fatalf("%d calls, want the first, its retry and round 2's", len(h.model.instructions))
	}
	if slices.ContainsFunc(h.model.tools[1], isSkillTool) {
		t.Fatalf("the retry's tools %v offer a skill tool", h.model.tools[1])
	}
	for i, name := range []string{"the retry", "round 2's call"} {
		if !strings.Contains(h.model.instructions[i+1], "trace_verbosity_dns") {
			t.Errorf("%s's instructions do not carry the skill loaded before the failure", name)
		}
	}
}

// Every embedded skill loads: ADK skips a skill directory whose SKILL.md it
// cannot read without an error.
func TestSkills_AllLoad(t *testing.T) {
	root, err := fs.Sub(skillFiles, "skills")
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := fs.ReadDir(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	fms, err := skill.NewFileSystemSource(root).ListFrontmatters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var loaded []string
	for _, fm := range fms {
		loaded = append(loaded, fm.Name)
	}
	for _, d := range dirs {
		if d.IsDir() && !slices.Contains(loaded, d.Name()) {
			t.Errorf("skill %s did not load; loaded %v", d.Name(), loaded)
		}
	}
}

// loadedSkill reports whether the run's session has a load_skill result for
// name whose instructions contain text.
func loadedSkill(h *harness, name, text string) bool {
	for ev := range h.session().Events().All() {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p == nil || p.FunctionResponse == nil || p.FunctionResponse.Name != "load_skill" {
				continue
			}
			r := p.FunctionResponse.Response
			instructions, _ := r["instructions"].(string)
			if r["skill_name"] == name && strings.Contains(instructions, text) {
				return true
			}
		}
	}
	return false
}
