package app

import (
	"reflect"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/skills"
)

func TestSkillAnnotationsIgnoreGeneratedAttachmentText(t *testing.T) {
	const label = "Generated attachment label (/skill:label)"
	input := agent.UserInput{
		Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: label}}},
		Display: label,
	}
	catalog := []skills.Skill{rpcSkill(t, "label", "NOT_AUTHORED")}
	prepared, warnings := prepareSkillAnnotations(t.Context(), catalog, "", input)
	if len(warnings) != 0 || !reflect.DeepEqual(prepared, input) {
		t.Fatalf("generated label changed preparation: %+v, warnings = %q", prepared, warnings)
	}
}
