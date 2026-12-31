package skills

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExpandSkillAnnotations(t *testing.T) {
	dir := t.TempDir()
	fixture := func(name, body string) Skill {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Skill{Name: name, FilePath: path, BaseDir: dir}
	}
	list := []Skill{
		fixture("demo", "DEMO /skill:third"),
		fixture("other", "OTHER"),
		fixture("third", "THIRD"),
		{Name: "removed", FilePath: filepath.Join(dir, "secret-missing-path")},
		fixture("oversized", strings.Repeat("x", 256*1024+1)),
	}
	demo, _ := Invoke(list, "demo", "")
	other, _ := Invoke(list, "other", "")
	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{"deduplicated and not recursive", "/skill:demo then (/skill:other), /skill:demo", []string{demo, other}},
		{"delimiters", "[/skill:demo] {/skill:other}", []string{demo, other}},
		{"punctuation", "/skill:demo.: /skill:other,", []string{demo, other}},
		{"url or path", "https://host/skill:demo /skill:demo/path /skill:demo.txt /skill:demo://host /skill:demo?query /skill:demo\\path", nil},
		{"invalid name", "/skill: /skill:demo_Name /skill:demoName /skill:demo汉 /skill:demo--other /skill:demo- /skill:-demo /skill:" + strings.Repeat("d", 65), nil},
		{"left boundary", "x/skill:demo </skill:demo> \\/skill:demo", nil},
		{"quoted examples", "'don't run /skill:demo' \"run /skill:other\" ‘run /skill:third’ 「 不要用 /skill:other 」 don’t skip /skill:demo", []string{demo}},
		{"inline code", "`` ` /skill:demo ` `` then ` /skill:other `", nil},
		{"line-start inline code", "``` /skill:other ``` /skill:demo", []string{demo}},
		{"fences", "  ~~~text\n/skill:demo\n~~~~\n```\n/skill:third\n```\n/skill:other", []string{other}},
		{"unclosed fence", "/skill:demo\n```\n/skill:other", []string{demo}},
		{"quoted tilde fence", "> ~~~text /skill:third\n> /skill:other\n> ~~~\n/skill:demo", []string{demo}},
		{"list tilde fence", "10. ~~~text\n    /skill:other\n    ~~~\n/skill:demo", []string{demo}},
		{"unclosed fence ends with its container", "> ```\n> /skill:other\n\n/skill:demo", []string{demo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blocks, warnings := ExpandAnnotations(t.Context(), list, tc.text)
			if !reflect.DeepEqual(blocks, tc.want) || len(warnings) > 0 {
				t.Fatalf("blocks = %q, warnings = %q; want %q and no warnings", blocks, warnings, tc.want)
			}
		})
	}
	blocks, warnings := ExpandAnnotations(t.Context(), list, "(/skill:unknown), /skill:demo. /skill:removed /skill:oversized /skill:unknown /skill:other")
	wantWarnings := []string{`Skill "unknown" unavailable; skipped.`, `Skill "removed" unavailable; skipped.`, `Skill "oversized" unavailable; skipped.`}
	if !reflect.DeepEqual(blocks, []string{demo, other}) || !reflect.DeepEqual(warnings, wantWarnings) {
		t.Fatalf("blocks = %q, warnings = %q; want both available blocks and %q", blocks, warnings, wantWarnings)
	}
}
