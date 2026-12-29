package interrogation

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool/skilltoolset"
	"google.golang.org/adk/v2/tool/skilltoolset/skill"
)

// skillFiles are the skills the analyze agent may load: a directory per
// skill, named as its SKILL.md's frontmatter names it.
//
//go:embed skills
var skillFiles embed.FS

const (
	toolLoadSkill  = "load_skill"
	toolListSkills = "list_skills"
)

// skillToolNames are the skill toolset's tools. They read skills and make no
// change.
var skillToolNames = []string{toolListSkills, toolLoadSkill, "load_skill_resource"}

const skillInstruction = `Skills are instructions for a specific part of your task. Before your first change or your reply, load every skill listed below whose description matches the question or the evidence: call load_skill with each name, all in one turn of their own, and follow their instructions, also when you then make no change. You cannot load skills after that turn. Make your changes, or reply, in the turn after it.`

// skillToolHint ends the description of each change tool.
const skillToolHint = "If a skill listed in your instructions applies to this change, load it with load_skill before calling this tool."

func isSkillTool(name string) bool { return slices.Contains(skillToolNames, name) }

// skills are the embedded skills: the toolset the model loads them with, and
// their source, from which later rounds read the instructions of the skills
// a run loaded.
type skills struct {
	toolset *skilltoolset.SkillToolset
	source  skill.Source
}

// newSkills reads the embedded skills once.
func newSkills() (*skills, error) {
	root, err := fs.Sub(skillFiles, "skills")
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	src, _, err := skill.WithCompletePreloadSource(ctx, skill.NewFileSystemSource(root))
	if err != nil {
		return nil, err
	}
	ts, err := skilltoolset.New(ctx, skilltoolset.Config{Name: "interrogation_skills", Source: src, SystemInstruction: skillInstruction})
	if err != nil {
		return nil, err
	}
	return &skills{toolset: ts, source: src}, nil
}

// loadedInstructions are the instructions of the skills named, for the
// system instruction of a later call. A skill no longer embedded is left out.
func (s *skills) loadedInstructions(ctx context.Context, names []string) string {
	if s == nil || len(names) == 0 {
		return ""
	}
	var b strings.Builder
	for _, name := range names {
		text, err := s.source.LoadInstructions(ctx, name)
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n<skill name=%q>\n%s\n</skill>\n", name, strings.TrimSpace(text))
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n\nSkills you loaded earlier in this interrogation. Follow them in this round too; do not load them again.\n" + b.String()
}

// noteSkills records the skills an analyze run loaded: each load_skill call
// whose result carries the skill's instructions.
func (st *State) noteSkills(evs []*session.Event) {
	for _, ev := range evs {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p == nil || p.FunctionResponse == nil || p.FunctionResponse.Name != toolLoadSkill {
				continue
			}
			resp := p.FunctionResponse.Response
			name, _ := resp["skill_name"].(string)
			if _, ok := resp["instructions"].(string); ok && name != "" && !slices.Contains(st.Skills, name) {
				st.Skills = append(st.Skills, name)
			}
		}
	}
}
