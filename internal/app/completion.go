package app

import (
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/terminal"
)

// refreshCompletion refreshes prose and skill names without changing how the
// editor matches or inserts commands. Skill descriptions are passed through.
func (r *runtime) refreshCompletion(console *terminal.Console) {
	language := effectivePromptLanguage(r.options, r.settings)
	descriptions := terminal.CommandDescriptionsForLanguage(language)
	for _, command := range []string{"help", "status", "compact", "threshold", "end-turn", "end-turn-delay", "compactor", "enable", "disable"} {
		descriptions[command] = startupText(language, i18n.Key("completion."+command))
	}
	names := make([]string, len(r.skills))
	for i, skill := range r.skills {
		names[i] = skill.Name
		descriptions["/skill:"+skill.Name] = skill.Description
	}
	console.SetCompletionCatalog(names, descriptions)
}
