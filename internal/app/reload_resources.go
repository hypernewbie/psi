package app

import (
	"path/filepath"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/skills"
)

// reloadResources refreshes the prompt inputs, skill catalog, and queue modes
// without changing session identity, model selection, or project trust. Prepare
// the new values before installing them so a read failure leaves the old prompt
// and the old queue modes.
func (r *runtime) reloadResources() error {
	cwd := r.store.Cwd()
	consent := r.projectTrust.allowsResources()
	loaded, err := config.LoadSettings(filepath.Join(r.agentDir, "settings.json"), filepath.Join(cwd, ".pi", "settings.json"), consent)
	if err != nil {
		return err
	}
	var instructions []config.InstructionFile
	if !r.options.NoContextFiles {
		var err error
		instructions, err = config.DiscoverInstructions(cwd, r.agentDir, consent)
		if err != nil {
			return err
		}
	}
	var sk []skills.Skill
	if !r.options.NoSkills {
		sk, _ = skills.Discover(cwd, r.agentDir, loaded.Settings.Skills, consent)
	}
	var appendPrompts []string
	for _, source := range r.options.AppendSystemPrompts {
		appendPrompts = append(appendPrompts, resolveCLIPrompt(source))
	}
	sections := config.BuildPromptSections(cwd, instructions, []string{skills.FormatForPrompt(sk, config.LanguageEnglish)}, promptToolNames(r.settings.DefaultTools, r.web), resolveCLIPrompt(r.options.SystemPrompt), r.options.SystemPrompt != "", appendPrompts, config.LanguageEnglish)
	prompt := config.RenderSections(sections)
	r.skills, r.prompt, r.sections = sk, prompt, sections
	r.settings.Skills = loaded.Settings.Skills
	// newLoop applies these to every loop built after the reload.
	r.settings.SteeringMode = loaded.Settings.SteeringMode
	r.settings.FollowUpMode = loaded.Settings.FollowUpMode
	r.settings.MCPAllowProjectCommands = loaded.Settings.MCPAllowProjectCommands
	r.settings.MCPOAuthTimeouts = loaded.Settings.MCPOAuthTimeouts
	r.cfg.System = prompt
	r.cfg.Sections = sections
	r.syncBridge()
	r.reloadMCP()
	return nil
}

// reloadModels re-reads models.json and installs the result. A malformed file
// keeps the current model configuration, so the session stays usable and the
// caller reports the error.
func (r *runtime) reloadModels() error {
	models, err := config.LoadModels(filepath.Join(r.agentDir, "models.json"))
	if err != nil {
		return err
	}
	r.models = models
	if r.live != nil {
		r.live.publishModels(models)
	}
	return nil
}
