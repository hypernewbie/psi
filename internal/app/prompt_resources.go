package app

import (
	"fmt"
	"io"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/skills"
	"github.com/hypernewbie/psi/internal/terminal"
)

func writeSkillDiagnostics(out io.Writer, language string, diagnostics []skills.Diagnostic) {
	counts := make(map[string]int)
	for _, diagnostic := range diagnostics {
		counts[diagnostic.Message]++
	}
	for _, diagnostic := range diagnostics {
		count := counts[diagnostic.Message]
		if count == 0 {
			continue
		}
		delete(counts, diagnostic.Message)
		var text string
		if count == 1 {
			text = startupText(language, "skill.note", diagnostic.Path, diagnostic.Message)
		} else {
			text = startupText(language, "skill.repeated-note", diagnostic.Message, count)
		}
		fmt.Fprintln(out, terminal.Sanitize(text))
	}
}

func effectivePromptLanguage(o Options, st config.Settings) string {
	if o.Language != "" {
		return o.Language
	}
	if st.Language != "" {
		return st.Language
	}
	return config.LanguageEnglish
}

// preparedPromptResources is the outcome of one prompt discovery and assembly
// pass. Nothing here mutates runtime state, so callers can install it only
// after every required read succeeds.
type preparedPromptResources struct {
	prompt       string
	sections     []config.PromptSection
	instructions []subagentContextFile
	skills       []skills.Skill
	diagnostics  []skills.Diagnostic
}

// preparePromptResources discovers instructions and skills, then assembles the
// prompt. tools is the effective list for this run, including web tools that
// settings and the web client enable together.
func preparePromptResources(o Options, cwd, agentDir string, st config.Settings, tools []string, consent bool) (preparedPromptResources, error) {
	var instructions []config.InstructionFile
	var err error
	if !o.NoContextFiles {
		instructions, err = config.DiscoverInstructions(cwd, agentDir, consent)
		if err != nil {
			return preparedPromptResources{}, err
		}
	}
	var sk []skills.Skill
	var diagnostics []skills.Diagnostic
	if !o.NoSkills {
		sk, diagnostics = skills.Discover(cwd, agentDir, st.Skills, consent)
	}
	var appendSystemPrompts []string
	for _, source := range o.AppendSystemPrompts {
		appendSystemPrompts = append(appendSystemPrompts, resolveCLIPrompt(source))
	}
	language := effectivePromptLanguage(o, st)
	sections := config.BuildPromptSections(cwd, instructions, []string{skills.FormatForPrompt(sk, language)}, tools, resolveCLIPrompt(o.SystemPrompt), o.SystemPrompt != "", appendSystemPrompts, language)
	var approved []subagentContextFile
	for _, file := range instructions {
		if file.Kind == "agents" || file.Kind == "agents-override" {
			approved = append(approved, subagentContextFile{Path: file.Path, Kind: file.Kind, Content: file.Content})
		}
	}
	return preparedPromptResources{
		instructions: approved,
		prompt:       config.RenderSections(sections),
		sections:     sections,
		skills:       sk,
		diagnostics:  diagnostics,
	}, nil
}
