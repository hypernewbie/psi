//go:build unix

package app

import (
	"path/filepath"
	"regexp"
	"testing"
)

func TestActualAppChineseEditorNotices(t *testing.T) {
	f := newQuitFixture(t)
	q := startReviewPTY(t, f.home, f.work, f.agentDir, "--deny-project", "--no-tools", "--language", "zh")
	waitLanguageEditorReady(t, q)
	q.write("\x0f")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`Shell\s*、\s*技\s*能\s*和\s*网\s*页\s*输\s*出\s*：\s*已\s*展\s*开`))
	q.write("quit\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`再\s*次\s*输\s*入\s+quit\s+或\s+exit\s+退\s*出`))
	q.write("exit\r")
	q.finish()
	if n := f.requests.Load(); n != 0 {
		t.Fatalf("provider requests = %d, want 0", n)
	}
}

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
