//go:build unix

package app

import (
	"path/filepath"
	"regexp"
	"testing"
)

func TestActualAppChineseStartupDiagnostics(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:9")
	writeAppFile(t, filepath.Join(agentDir, "web-search.json"), `{broken`)
	writeAppFile(t, filepath.Join(agentDir, "skills", "diagnostic-fixture", "SKILL.md"), "---\nname: diagnostic-fixture\n---\n")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--language", "zh", "--use-theme", "missing-fixture")
	waitLanguageEditorReady(t, q)
	for _, want := range []string{
		`主\s*题\s*回\s*退\s*：\s*theme "missing-fixture"`,
		`提\s*示\s*：\s*web access: web-search\.json`,
		`提\s*示\s*：\s*技\s*能`,
	} {
		waitLanguageScreenMatch(t, q, regexp.MustCompile(want))
	}
	q.write("/quit\r")
	q.finish()
}
