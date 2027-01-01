package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil/leakcheck"
)

func TestMain(m *testing.M) {
	leakcheck.VerifyTestMain(m)
}

func writeJSON(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestThemeSettingsMergeAndResourceBases(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	userDir := filepath.Join(home, ".pi", "agent")
	projectDir := filepath.Join(root, "workspace", ".pi")
	user := filepath.Join(userDir, "settings.json")
	project := filepath.Join(projectDir, "settings.json")
	writeJSON(t, user, `{"theme":"user-light/user-dark","themes":["themes/*.json","!themes/disabled.json","+~/shared.json"],"terminal":{"trueColor":false}}`)
	writeJSON(t, project, `{"theme":"project-light/project-dark","themes":["+local/theme.json"],"terminal":{"trueColor":"auto"}}`)
	loaded, err := LoadSettings(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Settings.Theme != "project-light/project-dark" || loaded.Settings.TerminalTrueColor != "auto" {
		t.Fatalf("project scalar precedence: %+v", loaded.Settings)
	}
	if len(loaded.Settings.UserThemePaths) != 3 || len(loaded.Settings.ProjectThemePaths) != 1 {
		t.Fatalf("theme path scopes user=%q project=%q", loaded.Settings.UserThemePaths, loaded.Settings.ProjectThemePaths)
	}
	wantPaths := []string{
		filepath.Join(userDir, "themes", "*.json"),
		"!" + filepath.Join(userDir, "themes", "disabled.json"),
		"+" + filepath.Join(home, "shared.json"),
		"+" + filepath.Join(projectDir, "local", "theme.json"),
	}
	if len(loaded.Settings.ThemePaths) != len(wantPaths) {
		t.Fatalf("theme paths=%q", loaded.Settings.ThemePaths)
	}
	for i := range wantPaths {
		if loaded.Settings.ThemePaths[i] != wantPaths[i] {
			t.Errorf("theme path %d=%q, want %q", i, loaded.Settings.ThemePaths[i], wantPaths[i])
		}
	}
	if loaded.Sources["theme"] != "project:"+project || loaded.Sources["terminal.trueColor"] != "project:"+project {
		t.Fatalf("theme setting sources=%v", loaded.Sources)
	}
	untrusted, err := LoadSettings(user, project, false)
	if err != nil {
		t.Fatal(err)
	}
	if untrusted.Settings.Theme != "user-light/user-dark" || len(untrusted.Settings.ThemePaths) != 3 || len(untrusted.Settings.ProjectThemePaths) != 0 || untrusted.Settings.TerminalTrueColor != "false" {
		t.Fatalf("untrusted project settings leaked: %+v", untrusted.Settings)
	}
}

func TestPiDisplaySettingsUseSourcePrecedenceAndClamp(t *testing.T) {
	dir := t.TempDir()
	user, project := filepath.Join(dir, "user.json"), filepath.Join(dir, ".pi", "settings.json")
	writeJSON(t, user, `{"editorPaddingX":2,"outputPad":0,"autocompleteMaxVisible":7,"markdown":{"codeBlockIndent":"··"}}`)
	writeJSON(t, project, `{"editorPaddingX":9,"autocompleteMaxVisible":100,"markdown":{"codeBlockIndent":"  > "}}`)
	trusted, err := LoadSettings(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if trusted.Settings.EditorPaddingX != 3 || trusted.Settings.OutputPad != 0 || trusted.Settings.AutocompleteMaxVisible != 20 || trusted.Settings.MarkdownCodeBlockIndent != "  > " {
		t.Fatalf("trusted display settings=%+v", trusted.Settings)
	}
	if trusted.Sources["editorPaddingX"] != "project:"+project || trusted.Sources["outputPad"] != "user:"+user || trusted.Sources["markdown.codeBlockIndent"] != "project:"+project {
		t.Fatalf("display setting sources=%v", trusted.Sources)
	}
	untrusted, err := LoadSettings(user, project, false)
	if err != nil {
		t.Fatal(err)
	}
	if untrusted.Settings.EditorPaddingX != 2 || untrusted.Settings.OutputPad != 0 || untrusted.Settings.AutocompleteMaxVisible != 7 || untrusted.Settings.MarkdownCodeBlockIndent != "··" {
		t.Fatalf("untrusted project display settings leaked: %+v", untrusted.Settings)
	}
	if defaults := defaultSettings(); defaults.AutocompleteMaxVisible != 5 || defaults.MarkdownCodeBlockIndent != "  " || defaults.RetryBaseDelayMs != 2000 || defaults.RetryMaxAgentDelayMs != 60000 {
		t.Fatalf("Pi display/retry defaults=%+v", defaults)
	}
}

func TestThemeSettingDefaultsAndRejectsInvalidShapes(t *testing.T) {
	defaults := defaultSettings()
	if defaults.Theme != "system" || defaults.TerminalTrueColor != "auto" {
		t.Fatalf("theme defaults=%+v", defaults)
	}
	for _, value := range []string{`{"theme":null}`, `{"themes":null}`, `{"terminal":null}`, `{"terminal":{"trueColor":null}}`, `{"terminal":{"trueColor":1}}`, `{"terminal":{"trueColor":"yes"}}`, `{"editorPaddingX":"two"}`, `{"outputPad":null}`, `{"autocompleteMaxVisible":[]}`, `{"markdown":null}`, `{"markdown":{"codeBlockIndent":null}}`} {
		path := filepath.Join(t.TempDir(), "settings.json")
		writeJSON(t, path, value)
		if _, err := LoadSettings(path, "", false); err == nil {
			t.Errorf("accepted invalid theme settings %s", value)
		}
	}
}

func TestContextUsageDisplaySettings(t *testing.T) {
	dir := t.TempDir()
	defaultUser := filepath.Join(dir, "default.json")
	writeJSON(t, defaultUser, `{}`)
	defaults, err := LoadSettings(defaultUser, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if defaults.Settings.ContextUsageDisplay != "percent" {
		t.Fatalf("missing key default = %q, want percent", defaults.Settings.ContextUsageDisplay)
	}
	if _, recorded := defaults.Sources["contextUsageDisplay"]; recorded {
		t.Fatalf("missing key recorded a source: %v", defaults.Sources)
	}

	user := filepath.Join(dir, "user.json")
	project := filepath.Join(dir, "workspace", ".pi", "settings.json")
	writeJSON(t, user, `{"contextUsageDisplay":"tokens"}`)
	writeJSON(t, project, `{"contextUsageDisplay":"percent"}`)
	trusted, err := LoadSettings(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if trusted.Settings.ContextUsageDisplay != "percent" {
		t.Fatalf("trusted project value = %q, want percent", trusted.Settings.ContextUsageDisplay)
	}
	if got := trusted.Sources["contextUsageDisplay"]; got != "project:"+project {
		t.Fatalf("trusted source = %q, want project file", got)
	}

	writeJSON(t, project, `{"theme":"dark"}`)
	inherited, err := LoadSettings(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	if inherited.Settings.ContextUsageDisplay != "tokens" {
		t.Fatalf("project without the key changed the user value: %q", inherited.Settings.ContextUsageDisplay)
	}
	if got := inherited.Sources["contextUsageDisplay"]; got != "user:"+user {
		t.Fatalf("inherited source = %q, want user file", got)
	}

	writeJSON(t, project, `{"contextUsageDisplay":"bogus"}`)
	denied, err := LoadSettings(user, project, false)
	if err != nil {
		t.Fatalf("denied invalid project setting caused a load error: %v", err)
	}
	if denied.Settings.ContextUsageDisplay != "tokens" {
		t.Fatalf("denied project changed the user value: %q", denied.Settings.ContextUsageDisplay)
	}
	if got := denied.Sources["contextUsageDisplay"]; got != "user:"+user {
		t.Fatalf("denied source = %q, want user file", got)
	}
}

func TestContextUsageDisplayRejectsInvalidValues(t *testing.T) {
	for _, value := range []string{
		`""`,
		`"bogus"`,
		`"Percent"`,
		`" tokens"`,
		`"tokens "`,
		`null`,
		`1`,
	} {
		path := filepath.Join(t.TempDir(), "settings.json")
		writeJSON(t, path, `{"contextUsageDisplay":`+value+`}`)
		_, err := LoadSettings(path, "", false)
		if err == nil {
			t.Errorf("accepted invalid contextUsageDisplay %s", value)
			continue
		}
		if !strings.Contains(err.Error(), "contextUsageDisplay") || !strings.Contains(err.Error(), path) {
			t.Errorf("error for %s does not name the setting and source file: %v", value, err)
		}
	}
}

func TestLoadMergePrecedence(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user.json")
	proj := filepath.Join(dir, "proj.json")
	writeJSON(t, user, `{"defaultProvider":"anthropic","defaultModel":"m1","defaultThinkingLevel":"low","sessionDir":"/tmp/u","compaction":{"enabled":true,"reserveTokens":100,"keepRecentTokens":200}}`)
	writeJSON(t, proj, `{"defaultModel":"m2","compaction":{"keepRecentTokens":999}}`)
	res, err := LoadSettings(user, proj, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Settings.DefaultProvider != "anthropic" || res.Settings.DefaultModel != "m2" {
		t.Errorf("merge wrong: %+v", res.Settings)
	}
	if res.Settings.Compaction.ReserveTokens != 100 || res.Settings.Compaction.KeepRecentTokens != 999 {
		t.Errorf("compaction merge wrong: %+v", res.Settings.Compaction)
	}
	// Declining project consent keeps user values.
	res2, err := LoadSettings(user, proj, false)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Settings.DefaultModel != "m1" {
		t.Errorf("consent deny should keep user model, got %q", res2.Settings.DefaultModel)
	}
}

func TestLoadProjectSettingsReusesUserLoad(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user.json")
	project := filepath.Join(dir, "project.json")
	writeJSON(t, user, `{"theme":"user-light/user-dark","defaultTools":["read","bash"],"defaultThinkingLevel":"low","compaction":{"enabled":true,"reserveTokens":100}}`)
	writeJSON(t, project, `{"theme":"project-light/project-dark","defaultTools":["-bash","edit"],"compaction":{"keepRecentTokens":999}}`)
	want, err := LoadSettings(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	userOnly, err := LoadSettings(user, "", false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := LoadProjectSettings(userOnly, project)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incremental project load drifted:\n got %+v\nwant %+v", got, want)
	}
	// The common startup path: consent granted but no project settings.json.
	// The base load must come back unchanged.
	missing, err := LoadProjectSettings(userOnly, filepath.Join(dir, "absent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(missing, userOnly) {
		t.Fatalf("absent project file changed the load:\n got %+v\nwant %+v", missing, userOnly)
	}
}

func TestLoadProjectSettingsRejectsInvalidProject(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user.json")
	project := filepath.Join(dir, "project.json")
	writeJSON(t, user, `{"defaultModel":"m1"}`)
	base, err := LoadSettings(user, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte(`{not valid json`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProjectSettings(base, project); err == nil {
		t.Fatal("malformed project settings must fail")
	}
	writeJSON(t, project, `{"defaultThinkingLevel":"bogus"}`)
	if _, err := LoadProjectSettings(base, project); err == nil {
		t.Fatal("invalid merged defaultThinkingLevel must fail")
	}
}

func TestCheckpointEvictionSettings(t *testing.T) {
	dir := t.TempDir()
	user, project := filepath.Join(dir, "user.json"), filepath.Join(dir, "project.json")
	writeJSON(t, user, `{"compaction":{"keepRecentToolResults":8}}`)
	writeJSON(t, project, `{"compaction":{"evictToolResults":false,"keepRecentToolResults":0}}`)
	for _, trusted := range []bool{false, true} {
		loaded, err := LoadSettings(user, project, trusted)
		if err != nil {
			t.Fatal(err)
		}
		c := loaded.Settings.Compaction
		if trusted && (c.EvictToolResults || c.KeepRecentToolResults != 0) || !trusted && (!c.EvictToolResults || c.KeepRecentToolResults != 8) {
			t.Fatalf("trusted=%v yielded eviction=%v count=%d", trusted, c.EvictToolResults, c.KeepRecentToolResults)
		}
	}
	for _, input := range []string{
		`"evictToolResults":null`, `"evictToolResults":"false"`, `"keepRecentToolResults":null`,
		`"keepRecentToolResults":-1`, `"keepRecentToolResults":1.5`, `"keepRecentToolResults":999999999999999999999`,
	} {
		writeJSON(t, user, `{"compaction":{`+input+`}}`)
		if _, err := LoadSettings(user, "", false); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestCompactionModelOverrideMergeAndValidation(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user.json")
	project := filepath.Join(dir, "project.json")
	writeJSON(t, user, `{"compaction":{"reserveTokens":100,"modelOverrides":{"anthropic/m":{"reserveTokens":300},"openai-codex/gpt-test":{"reserveTokens":900}}}}`)
	writeJSON(t, project, `{"compaction":{"modelOverrides":{"anthropic/m":{"reserveTokens":500}}}}`)
	loaded, err := LoadSettings(user, project, true)
	if err != nil {
		t.Fatal(err)
	}
	compaction := loaded.Settings.Compaction
	if got := compaction.ReserveForModel("anthropic", "m"); got != 500 {
		t.Fatalf("project override reserve = %d, want 500", got)
	}
	if got := compaction.ReserveForModel("openai-codex", "gpt-test"); got != 900 {
		t.Fatalf("unmodified model override reserve = %d, want 900", got)
	}
	if got := compaction.ReserveForModel("anthropic", "other"); got != 100 {
		t.Fatalf("global reserve fallback = %d, want 100", got)
	}

	for _, raw := range []string{
		`{"compaction":{"modelOverrides":{"bad-key":{"reserveTokens":10}}}}`,
		`{"compaction":{"modelOverrides":{"anthropic/m":{"reserveTokens":-1}}}}`,
	} {
		path := filepath.Join(dir, "invalid.json")
		writeJSON(t, path, raw)
		if _, err := LoadSettings(path, "", false); err == nil {
			t.Errorf("accepted invalid compaction override %s", raw)
		}
	}
}

func TestMalformedDiagnostics(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	writeJSON(t, bad, `{"defaultProvider":}`)
	if _, err := LoadSettings(bad, "", true); err == nil {
		t.Errorf("malformed should error with source file")
	} else if !contains(err.Error(), "bad.json") {
		t.Errorf("error must cite file: %v", err)
	}
}

func TestDefaultToolsSemantics(t *testing.T) {
	inherited := defaultSettings().DefaultTools
	tests := []struct {
		name string
		list []string
		want []string
	}{
		{"replace in default order", []string{"fetch_content", "read"}, []string{"read", "fetch_content"}},
		{"remove web tools", []string{"-web_search", "-fetch_content", "-get_search_content"}, []string{"read", "read_many", "bash", "edit", "write"}},
		{"add to plain selection", []string{"get_search_content", "+bash"}, []string{"bash", "get_search_content"}},
		{"swap bash for powershell", []string{"-bash", "+powershell", "-web_search", "-fetch_content", "-get_search_content"}, []string{"read", "read_many", "powershell", "edit", "write"}},
		{"read_many is a default tool", []string{"+bash"}, []string{"read", "read_many", "bash", "edit", "write", "web_search", "fetch_content", "get_search_content"}},
		{"remove read_many", []string{"-read_many"}, []string{"read", "bash", "edit", "write", "web_search", "fetch_content", "get_search_content"}},
		{"read_many needs read", []string{"-read", "+read_many"}, []string{"bash", "edit", "write", "web_search", "fetch_content", "get_search_content"}},
		{"read_many without read", []string{"read_many"}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := ResolveTools(tt.list, inherited); err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ResolveTools(%v) = %v, %v; want %v", tt.list, got, err, tt.want)
			}
		})
	}
	if _, err := ResolveTools([]string{"exec"}, inherited); err == nil {
		t.Error("unknown tool must fail")
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func TestUnsupportedProviderRejected(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.json")
	writeJSON(t, p, `{"defaultProvider":"not-a-provider"}`)
	loaded, err := LoadSettings(p, "", true)
	if err != nil {
		t.Fatal(err)
	}
	// Validate the selected provider after CLI/session overrides, not while
	// reading shared defaults that an explicit override can replace.
	if _, err := (&ModelsFile{}).SelectModel(loaded.Settings.DefaultProvider, "m"); err == nil || !contains(err.Error(), "anthropic") {
		t.Errorf("active unsupported provider must fail with actionable error, got %v", err)
	}
}

func TestCredentialResolution(t *testing.T) {
	t.Setenv("PSI_TEST_KEY", "secret123")
	got, err := ResolveCredential("$PSI_TEST_KEY")
	if err != nil || got != "secret123" {
		t.Errorf("env ref: %q %v", got, err)
	}
	got, err = ResolveCredential("prefix-${PSI_TEST_KEY}-suffix")
	if err != nil || got != "prefix-secret123-suffix" {
		t.Errorf("template: %q %v", got, err)
	}
	got, err = ResolveCredential("$$PSI_TEST_KEY")
	if err != nil || got != "$PSI_TEST_KEY" {
		t.Errorf("escape: %q %v", got, err)
	}
	if _, err := ResolveCredential("!echo hi"); err == nil {
		t.Errorf("command must be rejected, never executed")
	}
	if _, err := ResolveCredential("$DOES_NOT_EXIST_XYZ"); err == nil {
		t.Errorf("missing env must fail")
	}
	if r := RedactCredential("abcdef123"); r == "abcdef123" {
		t.Errorf("redaction must hide: %q", r)
	}
}

func TestStartupPrecedence(t *testing.T) {
	settings := defaultSettings()
	settings.DefaultProvider = "anthropic"
	settings.DefaultModel = "base"
	settings.DefaultThinking = "low"
	o := ResolveStartup("anthropic", "cli-model", "", "", false, "anthropic", "restored", "medium", settings, "")
	if o.Model != "cli-model" {
		t.Errorf("CLI model should win, got %q", o.Model)
	}
	if o.Explain == "" {
		t.Errorf("conflicting explicit value needs one concise explanation")
	}
	o2 := ResolveStartup("", "", "", "/flag", false, "", "", "", settings, "/env")
	if o2.SessionDir != "/flag" {
		t.Errorf("CLI session-dir wins, got %q", o2.SessionDir)
	}
}

func TestInstructionDiscovery(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	writeCfgFile(t, filepath.Join(ws, "AGENTS.md"), "workspace agents")
	writeCfgFile(t, filepath.Join(ws, "AGENTS.override.md"), "override wins")
	writeCfgFile(t, filepath.Join(home, "AGENTS.md"), "home agents")
	writeCfgFile(t, filepath.Join(ws, ".pi", "APPEND_SYSTEM.md"), "appendix")
	got, err := DiscoverInstructions(ws, home, true)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{}
	for _, f := range got {
		paths = append(paths, f.Path)
	}
	// Override replaces workspace AGENTS.md.
	for _, p := range paths {
		if p == filepath.Join(ws, "AGENTS.md") {
			t.Errorf("override should replace AGENTS.md: %v", paths)
		}
	}
	foundOverride, foundAppend := false, false
	for _, f := range got {
		if f.Kind == "agents-override" {
			foundOverride = true
		}
		if f.Kind == "append-system" {
			foundAppend = true
		}
	}
	if !foundOverride || !foundAppend {
		t.Errorf("missing override/append: %v", paths)
	}
	// No duplicates.
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			t.Errorf("duplicate %s", p)
		}
		seen[p] = true
	}
	// Consent deny excludes project files.
	got2, _ := DiscoverInstructions(ws, home, false)
	for _, f := range got2 {
		if f.Kind == "append-system" || f.Kind == "system" {
			t.Errorf("consent deny leaked project file %s", f.Path)
		}
	}
}

func writeCfgFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = t
}

func TestAssemblePromptDeterministic(t *testing.T) {
	ins := []InstructionFile{{Path: "/a", Content: "A", Kind: "agents"}, {Path: "/b", Content: "B", Kind: "agents"}}
	p1 := AssemblePrompt("/ws", ins, []string{"<skill>x</skill>"}, []string{"read", "bash"})
	p2 := AssemblePrompt("/ws", ins, []string{"<skill>x</skill>"}, []string{"read", "bash"})
	if p1 != p2 || p1 == "" {
		t.Errorf("prompt must be deterministic and non-empty")
	}
}

func TestEnvCharAndRedactCredential(t *testing.T) {
	// isEnvChar first char
	if !isEnvChar('_', true) || !isEnvChar('A', true) || !isEnvChar('z', true) {
		t.Errorf("isEnvChar first valid failed")
	}
	if isEnvChar('0', true) || isEnvChar('9', true) || isEnvChar('-', true) || isEnvChar('$', true) {
		t.Errorf("isEnvChar first invalid accepted")
	}

	// isEnvChar subsequent chars
	if !isEnvChar('0', false) || !isEnvChar('9', false) || !isEnvChar('_', false) || !isEnvChar('m', false) {
		t.Errorf("isEnvChar subsequent valid failed")
	}
	if isEnvChar('-', false) || isEnvChar('$', false) || isEnvChar(' ', false) {
		t.Errorf("isEnvChar subsequent invalid accepted")
	}

	// RedactCredential
	if got := RedactCredential(""); got != "****" {
		t.Errorf("RedactCredential(\"\") = %q, want ****", got)
	}
	if got := RedactCredential("key"); got != "****" {
		t.Errorf("RedactCredential(\"key\") = %q, want ****", got)
	}
	if got := RedactCredential("1234"); got != "****" {
		t.Errorf("RedactCredential(\"1234\") = %q, want ****", got)
	}
	if got := RedactCredential("sk-secret-key-12345"); got != "sk****45" {
		t.Errorf("RedactCredential long = %q, want sk****45", got)
	}

	// clampDisplaySetting
	if got := clampDisplaySetting(-5.0, 0, 100); got != 0 {
		t.Errorf("clampDisplaySetting below min = %d, want 0", got)
	}
	if got := clampDisplaySetting(150.0, 0, 100); got != 100 {
		t.Errorf("clampDisplaySetting above max = %d, want 100", got)
	}
	if got := clampDisplaySetting(42.8, 0, 100); got != 42 {
		t.Errorf("clampDisplaySetting in range = %d, want 42", got)
	}

	// containsString
	if !containsString([]string{"a", "b", "c"}, "b") {
		t.Errorf("containsString should find 'b'")
	}
	if containsString([]string{"a", "b"}, "z") {
		t.Errorf("containsString should not find 'z'")
	}
	if containsString(nil, "a") {
		t.Errorf("containsString(nil) should be false")
	}
}

func TestQueueModeSettings(t *testing.T) {
	root := t.TempDir()
	user := filepath.Join(root, "settings.json")

	defaults, err := LoadSettings(filepath.Join(root, "missing.json"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if defaults.Settings.SteeringMode != "one-at-a-time" || defaults.Settings.FollowUpMode != "one-at-a-time" {
		t.Fatalf("queue mode defaults = %q/%q", defaults.Settings.SteeringMode, defaults.Settings.FollowUpMode)
	}

	writeJSON(t, user, `{"steeringMode":"all","followUpMode":"one-at-a-time"}`)
	loaded, err := LoadSettings(user, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Settings.SteeringMode != "all" || loaded.Settings.FollowUpMode != "one-at-a-time" {
		t.Fatalf("queue modes = %q/%q", loaded.Settings.SteeringMode, loaded.Settings.FollowUpMode)
	}
	if loaded.Sources["steeringMode"] != "user:"+user {
		t.Fatalf("steeringMode source = %q", loaded.Sources["steeringMode"])
	}

	writeJSON(t, user, `{"steeringMode":"sometimes"}`)
	if _, err := LoadSettings(user, "", false); err == nil {
		t.Fatal("invalid steeringMode must be rejected")
	}
	writeJSON(t, user, `{"followUpMode":"sometimes"}`)
	if _, err := LoadSettings(user, "", false); err == nil {
		t.Fatal("invalid followUpMode must be rejected")
	}
}
