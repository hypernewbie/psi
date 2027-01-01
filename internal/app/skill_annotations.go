package app

import (
	"context"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/skills"
)

// prepareSkillAnnotations attaches snapshots without modifying the authored
// text or replacing structured content such as verified attachments.
func prepareSkillAnnotations(ctx context.Context, catalog []skills.Skill, text string, input agent.UserInput) (agent.UserInput, []string) {
	blocks, warnings := skills.ExpandAnnotations(ctx, catalog, text)
	if len(blocks) > 0 {
		input.SkillBlocks, input.Invocation, input.Source = blocks, text, "skill"
	}
	return input, warnings
}
