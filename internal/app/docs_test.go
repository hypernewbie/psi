package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/docs"
	"github.com/hypernewbie/psi/internal/testutil"
)

func TestParseDocsFlag(t *testing.T) {
	testutil.IsolatedEnv(t)
	cases := []struct {
		args  []string
		topic string
	}{
		{[]string{"--docs"}, ""},
		{[]string{"--docs", "config"}, "config"},
		{[]string{"--docs=config"}, "config"},
		{[]string{"--docs", "config", "hello"}, "config"},
	}
	for _, tc := range cases {
		o, _, err := Parse(tc.args)
		if err != nil {
			t.Fatalf("Parse(%v): %v", tc.args, err)
		}
		if !o.Docs || o.DocsTopic != tc.topic {
			t.Errorf("Parse(%v) docs=%v topic=%q, want true %q", tc.args, o.Docs, o.DocsTopic, tc.topic)
		}
	}
}

func TestHelpLanguage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings string
		isDir    bool
		override string
		want     string
	}{
		{name: "saved user wins over project", settings: `{"language":"zh"}`, want: "用法："},
		{name: "CLI overrides saved user", settings: `{"language":"zh"}`, override: "en", want: "Usage: "},
		{name: "missing settings", want: "Usage: "},
		{name: "invalid settings", settings: `{"language":`, want: "Usage: "},
		{name: "directory instead of settings", isDir: true, want: "Usage: "},
		{name: "explicit Chinese with invalid settings", settings: `{"language":`, override: "zh", want: "用法："},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, agentDir := languageTestEnv(t)
			t.Chdir(work)
			writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"en"}`)
			path := filepath.Join(agentDir, "settings.json")
			if tc.isDir {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if tc.settings != "" {
				writeAppFile(t, path, tc.settings)
			}
			args := []string{"--help", "--approve"}
			if tc.override != "" {
				args = append(args, "--language", tc.override)
			}
			options, _, err := Parse(args)
			if err != nil {
				t.Fatal(err)
			}
			output := localizedHelpText("test", offlineOutputLanguage(options.Language))
			if !strings.Contains(output, tc.want+"psi [options] [messages...]") {
				t.Fatalf("help lacks the requested language (%s):\n%s", tc.want, output)
			}
			for _, syntax := range []string{
				"--language <en|zh>", "--docs [topic]", "--list-models [search]", "--name=--version",
				"psi usage --provider <id> [--json] [--help]", "/loop [items]", "loop_next", "loop_pause",
				"read_session", "entryId", "nextOffset", "--docs sessions", "--docs compaction",
				"providers.<provider>.compat.supportsCacheControlOnTools",
			} {
				if !strings.Contains(output, syntax) {
					t.Errorf("help omits syntax %q", syntax)
				}
			}
		})
	}
}

func TestPrintDocs(t *testing.T) {
	var output bytes.Buffer
	for _, topic := range []string{"", "list"} {
		output.Reset()
		if err := printDocs(&output, topic); err != nil {
			t.Fatalf("printDocs(%q): %v", topic, err)
		}
		lines := strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n")
		if len(lines) != len(docs.Topics) {
			t.Fatalf("printDocs(%q) lines = %d, want %d:\n%s", topic, len(lines), len(docs.Topics), output.String())
		}
	}

	output.Reset()
	if err := printDocs(&output, "config"); err != nil {
		t.Fatal(err)
	}
	want, _ := docs.Get("config")
	if output.String() != want {
		t.Fatalf("printed config differs from the embedded topic: %q", output.String())
	}

	output.Reset()
	err := printDocs(&output, "nope")
	if err == nil || !strings.Contains(err.Error(), "unknown docs topic") {
		t.Fatalf("unknown topic error = %v", err)
	}
	if !strings.Contains(err.Error(), "quickstart") {
		t.Fatalf("unknown topic error does not list topics: %v", err)
	}
}
