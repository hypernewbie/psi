package app

import (
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/terminal"
)

// refreshCompletion refreshes prose and skill names without changing how the
// editor matches or inserts commands. Skill descriptions are passed through.
func (r *runtime) refreshCompletion(console *terminal.Console) {
	language := effectivePromptLanguage(r.options, r.settings)
	console.CompletionDescriptions = terminal.CommandDescriptionsForLanguage(language)
	for _, command := range []string{"help", "status", "compact", "threshold", "end-turn", "end-turn-delay", "compactor", "enable", "disable"} {
		console.CompletionDescriptions[command] = startupText(language, i18n.Key("completion."+command))
	}
	console.Skills = console.Skills[:0]
	for _, skill := range r.skills {
		console.Skills = append(console.Skills, skill.Name)
		console.CompletionDescriptions["/skill:"+skill.Name] = skill.Description
	}
}
