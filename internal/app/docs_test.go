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

func TestOfflineOutputLanguage(t *testing.T) {
	t.Chdir(t.TempDir())
	// With no usable user setting, even a Chinese project must leave
	// offline output in the default language.
	writeAppFile(t, filepath.Join(".pi", "settings.json"), `{"language":"zh"}`)
	for _, tc := range []struct {
		name     string
		settings string
		isDir    bool
		override string
		want     string
	}{
		{name: "saved user wins over project", settings: `{"language":"en"}`, want: "en"},
		{name: "saved Chinese", settings: `{"language":"zh"}`, want: "zh"},
		{name: "CLI overrides saved user", settings: `{"language":"zh"}`, override: "en", want: "en"},
		{name: "missing settings", want: "en"},
		{name: "invalid settings", settings: `{"language":`, want: "en"},
		{name: "directory instead of settings", isDir: true, want: "en"},
		{name: "explicit Chinese with invalid settings", settings: `{"language":`, override: "zh", want: "zh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agentDir := t.TempDir()
			t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
			path := filepath.Join(agentDir, "settings.json")
			if tc.isDir {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if tc.settings != "" {
				writeAppFile(t, path, tc.settings)
			}
			if got := offlineOutputLanguage(tc.override); got != tc.want {
				t.Fatalf("offline language = %q, want %q", got, tc.want)
			}
		})
	}
}

// Exercise Run, not just Parse: display errors use the saved language and
// must not repeat the invalid value from the parser diagnostic.
func TestStartupErrorLanguage(t *testing.T) {
	work, agentDir := languageTestEnv(t)
	t.Chdir(work)
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"zh"}`)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--docs", "--language", "invalid-fixture"}, `--language 必须为 "en" 或 "zh"`},
		{[]string{"--unknown=invalid-fixture"}, `未知选项 "--unknown"`},
		{[]string{"-docs", "security"}, `选项 -docs 需要显式的 =value，或改用 --docs`},
		{[]string{"-n", "--"}, `选项 -n 需要一个值`},
		{[]string{"--no-mcp=invalid-fixture"}, `选项的值无效。请查看 --help。`},
		{[]string{"--mode", "invalid-fixture"}, `psi 只支持 --mode text 和 --mode rpc，不支持打印或 JSON 模式`},
		{[]string{"--mode", "invalid-fixture", "--language", "en"}, `psi supports only --mode text and --mode rpc; print and JSON modes are not supported`},
	} {
		if err := Run(tc.args, "test"); err == nil || err.Error() != tc.want {
			t.Errorf("Run(%q): got %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestHelpLanguage(t *testing.T) {
	for _, tc := range []struct{ language, usage, traceWarning, consentLabel string }{
		{"en", "Usage: ", "--no-session does not disable tracing", "Send once"},
		{"zh", "用法：", "--no-session 不会关闭跟踪", "仅发送一次"},
	} {
		t.Run(tc.language, func(t *testing.T) {
			output := localizedHelpText("test", tc.language)
			if !strings.Contains(output, tc.usage+"psi [options] [messages...]") {
				t.Errorf("help lacks the %s usage line", tc.language)
			}
			for _, notice := range []string{tc.traceWarning, "psi-profile-*", "/heap"} {
				if strings.Contains(output, notice) != (profileHelp != "") {
					t.Errorf("help does not match the build for %q", notice)
				}
			}
			// A saved checkpoint does not imply that editing tool results
			// succeeded. Both languages must describe the recovery boundary.
			if tc.language == "zh" && !strings.Contains(output, "不会重放本轮") {
				t.Error("Chinese help omits the post-checkpoint replay policy")
			}
			for _, syntax := range []string{
				"--language <en|zh>", "--docs [topic]", "--list-models [search]", "--name=--version",
				"psi usage --provider <id> [--json] [--allow-custom-endpoint] [--help]", tc.consentLabel,
				"/loop [items]", "loop_next", "loop_pause",
				"read_session", "entryId", "nextOffset", "--docs sessions", "--docs compaction",
				"providers.<provider>.compat.supportsCacheControlOnTools",
				"compaction.evictToolResults=false", "compaction_end", "extension_error", "agent_settled",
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
		if err := printDocs(&output, topic, "en"); err != nil {
			t.Fatalf("printDocs(%q): %v", topic, err)
		}
		lines := strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n")
		if len(lines) != len(docs.Topics) {
			t.Fatalf("printDocs(%q) lines = %d, want %d:\n%s", topic, len(lines), len(docs.Topics), output.String())
		}
	}

	output.Reset()
	if err := printDocs(&output, "config", "en"); err != nil {
		t.Fatal(err)
	}
	want, _ := docs.Get("config")
	if output.String() != want {
		t.Fatalf("printed config differs from the embedded topic: %q", output.String())
	}

	output.Reset()
	err := printDocs(&output, "nope", "en")
	if err == nil || !strings.Contains(err.Error(), "unknown docs topic") {
		t.Fatalf("unknown topic error = %v", err)
	}
	if !strings.Contains(err.Error(), "quickstart") {
		t.Fatalf("unknown topic error does not list topics: %v", err)
	}
}
