package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/terminal"
	pitheme "github.com/hypernewbie/psi/internal/theme"
)

func testSettingsRuntime(t *testing.T) *runtime {
	t.Helper()
	r := testRuntime(t)
	// Mirror the defaults LoadSettings installs.
	r.settings.OutputPad = 0
	r.settings.AutocompleteMaxVisible = 5
	r.settings.MarkdownCodeBlockIndent = "  "
	r.settings.Compaction.Enabled = true
	return r
}

// testContextUsageRuntime primes one completed 79k/1k provider response on a
// 200k window so the footer has an exact 80k context anchor to display.
func testContextUsageRuntime(t *testing.T, mode string) (*runtime, *terminal.Console) {
	t.Helper()
	r := testRuntime(t)
	r.settings.ContextUsageDisplay = mode
	r.cfg.Model.ContextWindow = 200000
	r.cfg.AutoCompact = false
	fake := &provider.Fake{Responses: []*provider.Response{{
		Text:       "context usage answer",
		Usage:      provider.Usage{Input: 79000, Output: 1000, TotalTokens: 80000},
		StopReason: "end_turn",
	}}}
	if err := agent.New(r.store, r.reg, fake, nil).Submit(context.Background(), "show context usage", r.cfg); err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	console := terminal.NewConsole(input, io.Discard)
	t.Cleanup(func() {
		console.Close()
		input.Close()
	})
	r.refreshPresentation(console)
	return r, console
}

func TestSettingsCommandListsCurrentValues(t *testing.T) {
	r := testSettingsRuntime(t)
	var out bytes.Buffer
	quit, err := r.command(&terminal.Command{Name: "settings"}, &out)
	if err != nil || quit {
		t.Fatalf("quit=%v err=%v", quit, err)
	}
	got := out.String()
	for _, want := range []string{
		"Auto-compact: on",
		"Editor padding: 0",
		"Output padding: 0",
		"Autocomplete max items: 5",
		"Code block indent: 2",
		"Quiet startup: off",
		"Theme: system",
		"Color mode: auto",
		"Context usage: percent",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
}

func TestSettingsCommandRejectsArguments(t *testing.T) {
	r := testRuntime(t)
	if _, err := r.command(&terminal.Command{Name: "settings", Arg: "theme"}, &bytes.Buffer{}); err == nil {
		t.Fatal("argument accepted")
	}
}

func TestSettingsPickerRows(t *testing.T) {
	r := testSettingsRuntime(t)
	picker := r.newSettingsPicker()
	labels := make([]string, len(picker.Items))
	for i, item := range picker.Items {
		labels[i] = item.Label
	}
	want := []string{"Auto-compact", "Editor padding", "Output padding", "Hide thinking", "Soft wrap", "Autocomplete max items", "Code block indent", "Quiet startup", "Theme", "Color mode", "Context usage", "Language", "Default thinking level per model"}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Fatalf("labels = %v", labels)
	}
	last := picker.Items[len(picker.Items)-1]
	if last.ID != "model-thinking" || last.Values[last.Selected].Label != "none" {
		t.Fatalf("model thinking row = %+v", last)
	}
	if last.Description != "Override the default thinking level for specific models" {
		t.Fatalf("model thinking description = %q", last.Description)
	}
	language := picker.Items[len(picker.Items)-2]
	if language.ID != "language" {
		t.Fatalf("language item ID = %q", language.ID)
	}
	wantValues := []terminal.SettingsValue{{Label: "English", Value: "en"}, {Label: "简体中文", Value: "zh"}}
	if !reflect.DeepEqual(language.Values, wantValues) {
		t.Fatalf("language values = %v, want %v", language.Values, wantValues)
	}
}

func settingsItemsByID(picker *terminal.SettingsPicker) map[string]terminal.SettingsItem {
	items := make(map[string]terminal.SettingsItem, len(picker.Items))
	for _, item := range picker.Items {
		items[item.ID] = item
	}
	return items
}

func TestSettingsEntriesUseStoredLanguage(t *testing.T) {
	r := testSettingsRuntime(t)
	r.settings.Language = config.LanguageChinese
	picker := r.newSettingsPicker()
	items := settingsItemsByID(picker)

	if got := items["auto-compact"].Label; got != "自动压缩" {
		t.Fatalf("auto-compact label = %q", got)
	}
	if got := items["auto-compact"].Description; got != "上下文将满时自动压缩。" {
		t.Fatalf("auto-compact description = %q", got)
	}
	if got := items["auto-compact"].Values[0].Label; got != "关" {
		t.Fatalf("off label = %q", got)
	}
	if got := items["auto-compact"].Values[1].Label; got != "开" {
		t.Fatalf("on label = %q", got)
	}
	if got := items["context-usage"].Values[0].Label; got != "百分比" {
		t.Fatalf("percent label = %q", got)
	}
	if got := items["model-thinking"].Values[0].Label; got != "未设置" {
		t.Fatalf("model thinking summary = %q", got)
	}
	if got := items["language"].Description; got != "界面语言立即更改，提示词和工具描述从下次运行起更改。" {
		t.Fatalf("language description = %q", got)
	}
	for width, want := range map[int]string{80: "Enter/空格 更改 · Esc 关闭", 20: "Enter 更改 · Esc"} {
		rows := picker.Rows(width, 8, true)
		if got := rows[len(rows)-1]; !strings.Contains(got, want) {
			t.Errorf("hint at width %d = %q, want %q", width, got, want)
		}
	}

	// A CLI override changes the UI language, not the stored default.
	r.options.Language = config.LanguageEnglish
	items = settingsItemsByID(r.newSettingsPicker())
	if got := items["auto-compact"].Label; got != "Auto-compact" {
		t.Fatalf("CLI override label = %q", got)
	}
	if got := items["language"].Description; got != "Only the default changes. --language stays active for this session." {
		t.Fatalf("CLI override description = %q", got)
	}
	if current, ok := items["language"].Current(); !ok || current.Value != config.LanguageChinese {
		t.Fatalf("language row shows %v instead of the stored default", current)
	}
}

// TestSettingsLocalizationCoversEveryRow fails when a settings row is added
// without a Chinese label or description, or when a catalog key is missing.
func TestSettingsLocalizationCoversEveryRow(t *testing.T) {
	r := testSettingsRuntime(t)
	english := settingsItemsByID(r.newSettingsPicker())
	r.settings.Language = config.LanguageChinese
	chinese := settingsItemsByID(r.newSettingsPicker())
	for id, en := range english {
		zh, ok := chinese[id]
		if !ok {
			t.Fatalf("row %q missing in Chinese entries", id)
		}
		for _, text := range []string{en.Label, en.Description, zh.Label, zh.Description} {
			if text == "" || strings.Contains(text, "settings.") {
				t.Errorf("row %q has missing text: %q", id, text)
			}
		}
		if zh.Label == en.Label {
			t.Errorf("row %q label is not translated", id)
		}
		if zh.Description == en.Description {
			t.Errorf("row %q description is not translated", id)
		}
	}
}

func TestApplySettingRows(t *testing.T) {
	r := testSettingsRuntime(t)
	r.themeCatalog = pitheme.LoadCatalog(pitheme.CatalogOptions{Mode: pitheme.ColorModeTruecolor})
	r.themeSetting = "dark"
	r.themeMode = pitheme.ColorModeTruecolor

	cases := []struct {
		id    string
		value terminal.SettingsValue
		path  []string
		want  string
	}{
		{id: "editor-padding", value: terminal.SettingsValue{Label: "2", Value: 2}, path: []string{"editorPaddingX"}, want: "2"},
		{id: "output-padding", value: terminal.SettingsValue{Label: "1", Value: 1}, path: []string{"outputPad"}, want: "1"},
		{id: "autocomplete-max", value: terminal.SettingsValue{Label: "7", Value: 7}, path: []string{"autocompleteMaxVisible"}, want: "7"},
		{id: "code-indent", value: terminal.SettingsValue{Label: "4", Value: "    "}, path: []string{"markdown", "codeBlockIndent"}, want: `"    "`},
		{id: "soft-wrap", value: terminal.SettingsValue{Label: "off", Value: false}, path: []string{"softWrap"}, want: "false"},
		{id: "quiet-startup", value: terminal.SettingsValue{Label: "on", Value: true}, path: []string{"quietStartup"}, want: "true"},
		{id: "theme", value: terminal.SettingsValue{Label: "light", Value: "light"}, path: []string{"theme"}, want: `"light"`},
		{id: "color-mode", value: terminal.SettingsValue{Label: "false", Value: false}, path: []string{"terminal", "trueColor"}, want: "false"},
		{id: "context-usage", value: terminal.SettingsValue{Label: "tokens", Value: "tokens"}, path: []string{"contextUsageDisplay"}, want: `"tokens"`},
	}
	for _, c := range cases {
		path, err := r.applySetting(c.id, c.value, nil)
		if err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		if strings.Join(path, ".") != strings.Join(c.path, ".") {
			t.Fatalf("%s path = %v", c.id, path)
		}
		if err := r.persistSettingsValue(path, c.value.Value); err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
	}

	if r.settings.EditorPaddingX != 2 || r.settings.OutputPad != 1 || r.settings.AutocompleteMaxVisible != 7 ||
		r.settings.MarkdownCodeBlockIndent != "    " || !r.settings.QuietStartup || r.settings.Theme != "light" ||
		r.settings.TerminalTrueColor != "false" || r.settings.ContextUsageDisplay != "tokens" || r.settings.SoftWrap {
		t.Fatalf("settings = %+v", r.settings)
	}
	if r.themeMode != pitheme.ColorMode256 {
		t.Fatalf("mode = %v", r.themeMode)
	}

	data, err := os.ReadFile(filepath.Join(r.agentDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	lookup := func(path ...string) string {
		raw := document[path[0]]
		for _, part := range path[1:] {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(raw, &nested); err != nil {
				t.Fatalf("%v: %v", path, err)
			}
			raw = nested[part]
		}
		return string(raw)
	}
	for _, c := range cases {
		if got := lookup(c.path...); got != c.want {
			t.Fatalf("%s = %s, want %s\n%s", strings.Join(c.path, "."), got, c.want, data)
		}
	}
}

func TestApplyAutoCompactIsSessionOnly(t *testing.T) {
	r := testRuntime(t)
	path, err := r.applySetting("auto-compact", terminal.SettingsValue{Label: "on", Value: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != nil {
		t.Fatalf("path = %v, want session-only", path)
	}
	if !r.settings.Compaction.Enabled || !r.cfg.AutoCompact {
		t.Fatalf("settings=%v cfg=%v", r.settings.Compaction.Enabled, r.cfg.AutoCompact)
	}
	if _, err := os.Stat(filepath.Join(r.agentDir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("auto-compact wrote a file: %v", err)
	}
}

func TestApplyThemeWithCLIOverrideKeepsDisplay(t *testing.T) {
	r := testRuntime(t)
	r.options.UseTheme = "dark"
	r.themeSetting = "dark"
	r.themeCatalog = pitheme.LoadCatalog(pitheme.CatalogOptions{Mode: pitheme.ColorModeTruecolor})
	r.settings.Theme = "dark"
	path, err := r.applySetting("theme", terminal.SettingsValue{Label: "light", Value: "light"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(path, ".") != "theme" {
		t.Fatalf("path = %v", path)
	}
	if r.settings.Theme != "light" {
		t.Fatalf("stored theme = %q", r.settings.Theme)
	}
	if r.themeSetting != "dark" {
		t.Fatalf("display override changed: %q", r.themeSetting)
	}
}

func TestThemeValuesIncludePair(t *testing.T) {
	r := testRuntime(t)
	r.settings.Theme = "light/dark"
	values, selected := r.themeSettingValues()
	if values[selected].Value != "light/dark" {
		t.Fatalf("selected = %v", values[selected])
	}
}

func TestApplySettingOutputPadding(t *testing.T) {
	r := testRuntime(t)
	path, err := r.applySetting("output-padding", terminal.SettingsValue{Label: "1", Value: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.settings.OutputPad != 1 {
		t.Fatalf("outputPad = %d", r.settings.OutputPad)
	}
	if strings.Join(path, ".") != "outputPad" {
		t.Fatalf("path = %v", path)
	}
	if _, err := r.applySetting("missing", terminal.SettingsValue{Value: 1}, nil); err == nil {
		t.Fatal("unknown setting accepted")
	}
}

func TestApplyContextUsageRejectsInvalidPickerValues(t *testing.T) {
	r := testSettingsRuntime(t)
	settingsPath := filepath.Join(r.agentDir, "settings.json")
	original := []byte(`{"unknown":{"keep":true},"outputPad":0}`)
	if err := os.WriteFile(settingsPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, value := range []terminal.SettingsValue{
		{Label: "", Value: ""},
		{Label: "bogus", Value: "bogus"},
		{Label: "tokens", Value: 1},
	} {
		path, err := r.applySetting("context-usage", value, nil)
		if err == nil {
			t.Errorf("accepted invalid context usage value %#v", value)
			continue
		}
		if path != nil {
			t.Errorf("invalid context usage value %#v returned persistence path %v", value, path)
		}
		if r.settings.ContextUsageDisplay != "" {
			t.Errorf("invalid context usage value %#v changed memory to %q", value, r.settings.ContextUsageDisplay)
		}
		data, readErr := os.ReadFile(settingsPath)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !bytes.Equal(data, original) {
			t.Errorf("invalid context usage value %#v changed the settings file: %s", value, data)
		}
	}
}

func TestContextUsageDisplaySaveFailureKeepsSessionChange(t *testing.T) {
	r, console := testContextUsageRuntime(t, "")
	settingsPath := filepath.Join(r.agentDir, "settings.json")
	malformed := []byte(`{"broken":`)
	if err := os.WriteFile(settingsPath, malformed, 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := r.applySetting("context-usage", terminal.SettingsValue{Label: "tokens", Value: "tokens"}, console)
	if err != nil {
		t.Fatal(err)
	}
	if r.settings.ContextUsageDisplay != "tokens" {
		t.Fatalf("session display = %q, want tokens", r.settings.ContextUsageDisplay)
	}
	if err := r.persistSettingsValue(path, "tokens"); err == nil {
		t.Fatal("malformed settings file accepted a save")
	}
	r.refreshPresentation(console)
	if got := r.footerSnapshot.ContextUsageLabel; got != "80k" {
		t.Fatalf("session caption after save failure = %q, want 80k", got)
	}
	if got := r.footerSnapshot.ContextEstimate; got != "80k/200k" {
		t.Fatalf("session estimate after save failure = %q, want 80k/200k", got)
	}
	if r.footerSnapshot.ContextPercent != 40 || r.contextTokens != 80000 || r.contextWindow != 200000 {
		t.Fatalf("save failure changed context telemetry: percent=%v tokens=%v window=%v",
			r.footerSnapshot.ContextPercent, r.contextTokens, r.contextWindow)
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, malformed) {
		t.Fatalf("failed save changed the malformed file: %q", data)
	}
}

func TestPersistSettingsValueWritesAgentFile(t *testing.T) {
	r := testRuntime(t)
	path := filepath.Join(r.agentDir, "settings.json")
	if err := os.WriteFile(path, []byte(`{"keep":true,"outputPad":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.persistSettingsValue([]string{"outputPad"}, 1); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["outputPad"] != float64(1) {
		t.Fatalf("outputPad = %v", decoded["outputPad"])
	}
	if decoded["keep"] != true {
		t.Fatalf("unknown key lost: %s", data)
	}
	loaded, err := config.LoadSettings(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Settings.OutputPad != 1 {
		t.Fatalf("loaded outputPad = %d", loaded.Settings.OutputPad)
	}
}

func TestApplyThemeChangesDisplay(t *testing.T) {
	r := testSettingsRuntime(t)
	r.themeCatalog = pitheme.LoadCatalog(pitheme.CatalogOptions{Mode: pitheme.ColorModeTruecolor})
	r.themeMode = pitheme.ColorModeTruecolor
	r.themeSetting = "dark"
	r.settings.Theme = "dark"
	r.footerKey = "stale"
	if err := r.applyThemeSetting(nil, "light"); err != nil {
		t.Fatal(err)
	}
	if r.settings.Theme != "light" || r.themeSetting != "light" || r.themeName != "light" || r.theme == nil {
		t.Fatalf("settings=%q setting=%q name=%q", r.settings.Theme, r.themeSetting, r.themeName)
	}
	if r.footerKey != "" {
		t.Fatal("footer cache not invalidated")
	}
}

func TestApplyThemeFailureKeepsState(t *testing.T) {
	r := testSettingsRuntime(t)
	r.themeCatalog = pitheme.LoadCatalog(pitheme.CatalogOptions{Mode: pitheme.ColorModeTruecolor})
	r.themeMode = pitheme.ColorModeTruecolor
	r.themeSetting = "dark"
	r.settings.Theme = "dark"
	if err := r.applyThemeSetting(nil, "missing-theme"); err == nil {
		t.Fatal("unknown theme applied")
	}
	if r.settings.Theme != "dark" || r.themeSetting != "dark" {
		t.Fatalf("state changed: settings=%q setting=%q", r.settings.Theme, r.themeSetting)
	}
}

func TestApplyColorModeRebuildsCatalog(t *testing.T) {
	r := testSettingsRuntime(t)
	r.settings.Theme = "system"
	r.themeSetting = "system"
	r.themeCatalog = pitheme.LoadCatalog(pitheme.CatalogOptions{Mode: pitheme.ColorModeTruecolor})
	r.themeMode = pitheme.ColorModeTruecolor
	if err := r.applyColorMode(nil, "false"); err != nil {
		t.Fatal(err)
	}
	if r.settings.TerminalTrueColor != "false" || r.themeMode != pitheme.ColorMode256 {
		t.Fatalf("trueColor=%q mode=%v", r.settings.TerminalTrueColor, r.themeMode)
	}
}

func TestOutputPaddingRefreshesPresentation(t *testing.T) {
	r := testSettingsRuntime(t)
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	var out bytes.Buffer
	console := terminal.NewConsole(input, &out)
	defer console.Close()
	r.refreshPresentation(console)
	if r.footerSnapshot.Display.OutputPad != 0 {
		t.Fatalf("initial padding = %d", r.footerSnapshot.Display.OutputPad)
	}
	if _, err := r.applySetting("output-padding", terminal.SettingsValue{Label: "1", Value: 1}, console); err != nil {
		t.Fatal(err)
	}
	r.footerKey = ""
	r.refreshPresentation(console)
	if r.footerSnapshot.Display.OutputPad != 1 {
		t.Fatalf("refreshed padding = %d", r.footerSnapshot.Display.OutputPad)
	}
}

func addSettingsModel(r *runtime) {
	meta := r.models.Providers["anthropic"]
	meta.Models = append(meta.Models, config.ModelMeta{ID: "m2", Reasoning: true, MaxTokens: 16384})
	r.models.Providers["anthropic"] = meta
}

func readModelThinkingLevels(t *testing.T, r *runtime) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.agentDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Levels map[string]string `json:"modelThinkingLevels"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	return raw.Levels
}

func TestApplyModelThinkingLevelWritesOverride(t *testing.T) {
	r := testRuntime(t)
	if err := r.applyModelThinkingLevel("anthropic/m", "high", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := readModelThinkingLevels(t, r)["anthropic/m"]; got != "high" {
		t.Fatalf("stored level = %q, want high", got)
	}
	if got := r.settings.ModelThinkingLevels["anthropic/m"]; got != "high" {
		t.Fatalf("in-memory level = %q, want high", got)
	}
}

func TestApplyModelThinkingLevelClearsOverride(t *testing.T) {
	t.Run("configured global default", func(t *testing.T) {
		r := testRuntime(t)
		r.settings.DefaultThinking = "low"
		r.settings.DefaultThinkingSet = true
		if err := r.applyModelThinkingLevel("anthropic/m", "high", &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if err := r.applyModelThinkingLevel("anthropic/m", modelThinkingClearChoice, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if _, exists := readModelThinkingLevels(t, r)["anthropic/m"]; exists {
			t.Fatal("override remains in the file")
		}
		if len(r.settings.ModelThinkingLevels) != 0 {
			t.Fatalf("in-memory overrides remain: %v", r.settings.ModelThinkingLevels)
		}
		if r.ov.Thinking != "low" {
			t.Fatalf("session thinking = %q, want global low", r.ov.Thinking)
		}
	})

	t.Run("unset global default", func(t *testing.T) {
		r := testRuntime(t)
		if err := r.applyModelThinkingLevel("anthropic/m", "high", &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if err := r.applyModelThinkingLevel("anthropic/m", modelThinkingClearChoice, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if _, exists := readModelThinkingLevels(t, r)["anthropic/m"]; exists {
			t.Fatal("override remains in the file")
		}
		if r.ov.Thinking != "off" {
			t.Fatalf("session thinking = %q, want off", r.ov.Thinking)
		}
	})

	t.Run("empty configured global default", func(t *testing.T) {
		r := testRuntime(t)
		r.settings.DefaultThinking = ""
		r.settings.DefaultThinkingSet = true
		if err := r.applyModelThinkingLevel("anthropic/m", "high", &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if err := r.applyModelThinkingLevel("anthropic/m", modelThinkingClearChoice, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if r.ov.Thinking != "off" {
			t.Fatalf("session thinking = %q, want off", r.ov.Thinking)
		}
	})
}

func TestApplyModelThinkingLevelAppliesToCurrentModelOnly(t *testing.T) {
	r := testRuntime(t)
	addSettingsModel(r)
	before := r.ov.Thinking
	if err := r.applyModelThinkingLevel("anthropic/m2", "high", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if r.ov.Thinking != before {
		t.Fatalf("other-model override changed session thinking to %q", r.ov.Thinking)
	}
	if got := r.settings.ModelThinkingLevels["anthropic/m2"]; got != "high" {
		t.Fatalf("other-model override = %q, want high", got)
	}
	if err := r.applyModelThinkingLevel("anthropic/m", "medium", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if r.ov.Thinking != "medium" {
		t.Fatalf("current-model override left session thinking at %q", r.ov.Thinking)
	}
}

func TestApplyModelThinkingLevelKeepsSessionChangeWhenWriteFails(t *testing.T) {
	writeMalformed := func(t *testing.T, r *runtime) string {
		t.Helper()
		path := filepath.Join(r.agentDir, "settings.json")
		content := `{"modelThinkingLevels":`
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return content
	}

	t.Run("set current model", func(t *testing.T) {
		r := testRuntime(t)
		content := writeMalformed(t, r)
		err := r.applyModelThinkingLevel("anthropic/m", "high", &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "Saved for this session only") {
			t.Fatalf("error = %v", err)
		}
		if r.ov.Thinking != "high" {
			t.Fatalf("session thinking = %q, want high", r.ov.Thinking)
		}
		if len(r.settings.ModelThinkingLevels) != 0 {
			t.Fatalf("failed write changed the map: %v", r.settings.ModelThinkingLevels)
		}
		data, readErr := os.ReadFile(filepath.Join(r.agentDir, "settings.json"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(data) != content {
			t.Fatalf("malformed file changed: %q", data)
		}
	})

	t.Run("clear current model", func(t *testing.T) {
		r := testRuntime(t)
		r.settings.ModelThinkingLevels = map[string]string{"anthropic/m": "high"}
		content := writeMalformed(t, r)
		err := r.applyModelThinkingLevel("anthropic/m", modelThinkingClearChoice, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "Saved for this session only") {
			t.Fatalf("error = %v", err)
		}
		if r.ov.Thinking != "off" {
			t.Fatalf("session thinking = %q, want off", r.ov.Thinking)
		}
		if r.settings.ModelThinkingLevels["anthropic/m"] != "high" {
			t.Fatalf("failed clear changed the map: %v", r.settings.ModelThinkingLevels)
		}
		data, readErr := os.ReadFile(filepath.Join(r.agentDir, "settings.json"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(data) != content {
			t.Fatalf("malformed file changed: %q", data)
		}
	})

	t.Run("other model", func(t *testing.T) {
		r := testRuntime(t)
		addSettingsModel(r)
		before := r.ov.Thinking
		writeMalformed(t, r)
		err := r.applyModelThinkingLevel("anthropic/m2", "high", &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "Failed to save model thinking default") {
			t.Fatalf("error = %v", err)
		}
		if strings.Contains(err.Error(), "Saved for this session only") {
			t.Fatalf("other-model failure claimed a session save: %v", err)
		}
		if r.ov.Thinking != before {
			t.Fatalf("other-model failure changed session thinking to %q", r.ov.Thinking)
		}
		if len(r.settings.ModelThinkingLevels) != 0 {
			t.Fatalf("failed write changed the map: %v", r.settings.ModelThinkingLevels)
		}
	})
}

func TestApplyModelThinkingLevelRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
		level  string
	}{
		{"empty target", "", "high"},
		{"missing model", "anthropic/", "high"},
		{"missing provider", "/m", "high"},
		{"no separator", "m", "high"},
		{"unknown model", "anthropic/missing", "high"},
		{"unsupported level", "anthropic/m", "turbo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRuntime(t)
			before := r.ov.Thinking
			if err := r.applyModelThinkingLevel(tc.target, tc.level, &bytes.Buffer{}); err == nil {
				t.Fatal("invalid input was accepted")
			}
			if r.ov.Thinking != before {
				t.Fatalf("invalid input changed session thinking to %q", r.ov.Thinking)
			}
			if len(r.settings.ModelThinkingLevels) != 0 {
				t.Fatalf("invalid input changed the map: %v", r.settings.ModelThinkingLevels)
			}
			if _, err := os.Stat(filepath.Join(r.agentDir, "settings.json")); !os.IsNotExist(err) {
				t.Fatalf("invalid input wrote settings: %v", err)
			}
		})
	}
}

func TestWriteUserSettingsRequiresAgentDirectory(t *testing.T) {
	r := testRuntime(t)
	r.agentDir = ""
	t.Chdir(t.TempDir())
	err := r.writeUserSettings([]config.SettingsUpdate{{Path: []string{"theme"}, Value: json.RawMessage(`"dark"`)}})
	if err == nil || !strings.Contains(err.Error(), "agent directory is unavailable") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat("settings.json"); !os.IsNotExist(statErr) {
		t.Fatalf("relative settings file was written: %v", statErr)
	}
}

func TestModelThinkingRowIsInert(t *testing.T) {
	r := testRuntime(t)
	path, err := r.applySetting("model-thinking", terminal.SettingsValue{Label: "none", Value: "none"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != nil {
		t.Fatalf("path = %v, want nil", path)
	}
	if _, err := os.Stat(filepath.Join(r.agentDir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("row apply wrote settings: %v", err)
	}
}

func TestApplyModelThinkingLevelWritesUserSettingsOnly(t *testing.T) {
	r := testRuntime(t)
	projectPath := filepath.Join(r.store.Cwd(), ".pi", "settings.json")
	const projectSettings = `{"modelThinkingLevels":{"anthropic/m":"off"},"theme":"dark"}`
	writeAppFile(t, projectPath, projectSettings)

	if err := r.applyModelThinkingLevel("anthropic/m", "high", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != projectSettings {
		t.Fatalf("project settings changed: %q", data)
	}
	if got := readModelThinkingLevels(t, r)["anthropic/m"]; got != "high" {
		t.Fatalf("user override = %q, want high", got)
	}
}

func TestApplyModelThinkingLevelClearKeepsOtherOverrides(t *testing.T) {
	r := testRuntime(t)
	addSettingsModel(r)
	if err := r.applyModelThinkingLevel("anthropic/m2", "medium", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := r.applyModelThinkingLevel("anthropic/m", "high", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := r.applyModelThinkingLevel("anthropic/m", modelThinkingClearChoice, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := r.settings.ModelThinkingLevels["anthropic/m2"]; got != "medium" {
		t.Fatalf("in-memory sibling = %q, want medium", got)
	}
	if got := readModelThinkingLevels(t, r)["anthropic/m2"]; got != "medium" {
		t.Fatalf("stored sibling = %q, want medium", got)
	}
	if _, exists := readModelThinkingLevels(t, r)["anthropic/m"]; exists {
		t.Fatal("cleared key remains in the file")
	}
}

func TestModelThinkingLevelItemsIncludeClearRow(t *testing.T) {
	r := testRuntime(t)
	meta, err := r.models.SelectModel("anthropic", "m")
	if err != nil {
		t.Fatal(err)
	}
	levels := provider.SupportedThinking(providerModel("anthropic", meta))
	if len(levels) == 0 {
		t.Fatal("fixture supports no thinking levels")
	}
	items := modelThinkingLevelItems(r, "anthropic", "m", meta)
	if len(items) != len(levels) {
		t.Fatalf("items without override = %d, want %d", len(items), len(levels))
	}
	for i, level := range levels {
		if items[i].ID != level {
			t.Fatalf("item %d = %q, want %q", i, items[i].ID, level)
		}
	}

	r.settings.DefaultThinking = "low"
	r.settings.DefaultThinkingSet = true
	r.settings.ModelThinkingLevels = map[string]string{"anthropic/m": "high"}
	items = modelThinkingLevelItems(r, "anthropic", "m", meta)
	if len(items) != len(levels)+1 {
		t.Fatalf("items with override = %d, want %d", len(items), len(levels)+1)
	}
	clear := items[len(items)-1]
	if clear.ID != modelThinkingClearChoice {
		t.Fatalf("clear ID = %q, want %q", clear.ID, modelThinkingClearChoice)
	}
	if clear.FirstMessage != "Revert to global default (low)" {
		t.Fatalf("clear description = %q", clear.FirstMessage)
	}

	r.settings.DefaultThinkingSet = false
	items = modelThinkingLevelItems(r, "anthropic", "m", meta)
	clear = items[len(items)-1]
	if clear.FirstMessage != "Revert to global default (off)" {
		t.Fatalf("unset clear description = %q", clear.FirstMessage)
	}

	r.settings.DefaultThinkingSet = true
	r.settings.DefaultThinking = ""
	items = modelThinkingLevelItems(r, "anthropic", "m", meta)
	clear = items[len(items)-1]
	if clear.FirstMessage != "Revert to global default (off)" {
		t.Fatalf("empty clear description = %q", clear.FirstMessage)
	}
}

func readStoredSettings(t *testing.T, agentDir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestApplyLanguageSetting(t *testing.T) {
	r := testSettingsRuntime(t)
	r.settings.Language = config.LanguageEnglish
	r.settings.DefaultTools = []string{"read"}
	r.prompt, r.sections = "OLD_PROMPT", []config.PromptSection{{Name: "old", Body: "OLD"}}
	r.cfg.System, r.cfg.Sections = "OLD_CFG", []config.PromptSection{{Name: "old-cfg", Body: "OLD_CFG"}}
	settingsPath := filepath.Join(r.agentDir, "settings.json")
	writeAppFile(t, settingsPath, `{"unknown":{"keep":true},"language":"en"}`)

	path, err := r.applySetting("language", terminal.SettingsValue{Label: "简体中文", Value: config.LanguageChinese}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(path, ".") != "language" {
		t.Fatalf("path = %v", path)
	}
	assertPromptLanguage(t, r.prompt, config.LanguageChinese)
	if r.cfg.System != r.prompt || !reflect.DeepEqual(r.cfg.Sections, r.sections) {
		t.Fatal("cfg prompt fields were not rebuilt with the prompt")
	}
	if strings.Join(r.settings.DefaultTools, ",") != "read" {
		t.Fatalf("tools changed: %v", r.settings.DefaultTools)
	}
	if err := r.persistSettingsValue(path, config.LanguageChinese); err != nil {
		t.Fatal(err)
	}
	stored := readStoredSettings(t, r.agentDir)
	if stored["language"] != config.LanguageChinese {
		t.Fatalf("language not persisted: %v", stored)
	}
	unknown, _ := stored["unknown"].(map[string]any)
	if unknown["keep"] != true {
		t.Fatalf("unknown key lost: %v", stored)
	}

	t.Run("consented project override returns after reload", func(t *testing.T) {
		r := testSettingsRuntime(t)
		r.projectTrust = approvedProject(t, r.store.Cwd())
		r.settings.Language = config.LanguageChinese
		r.settings.DefaultTools = []string{"read"}
		userPath := filepath.Join(r.agentDir, "settings.json")
		projectPath := filepath.Join(r.store.Cwd(), ".pi", "settings.json")
		writeAppFile(t, userPath, `{"language":"zh","defaultTools":["read"]}`)
		writeAppFile(t, projectPath, `{"language":"zh"}`)
		if err := r.reloadResources(); err != nil {
			t.Fatal(err)
		}
		assertPromptLanguage(t, r.prompt, config.LanguageChinese)

		path, err := r.applySetting("language", terminal.SettingsValue{Label: "English", Value: config.LanguageEnglish}, nil)
		if err != nil {
			t.Fatal(err)
		}
		assertPromptLanguage(t, r.prompt, config.LanguageEnglish)
		if err := r.persistSettingsValue(path, config.LanguageEnglish); err != nil {
			t.Fatal(err)
		}
		if got := readStoredSettings(t, r.agentDir)["language"]; got != config.LanguageEnglish {
			t.Fatalf("user language after menu change = %v, want en", got)
		}
		projectData, err := os.ReadFile(projectPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(projectData) != `{"language":"zh"}` {
			t.Fatalf("project file changed: %s", projectData)
		}
		if err := r.reloadResources(); err != nil {
			t.Fatal(err)
		}
		assertPromptLanguage(t, r.prompt, config.LanguageChinese)
	})

	t.Run("invalid values keep state", func(t *testing.T) {
		for _, override := range []string{"", config.LanguageChinese} {
			r := testSettingsRuntime(t)
			r.options.Language = override
			r.settings.Language = config.LanguageEnglish
			r.prompt, r.sections = "OLD_PROMPT", []config.PromptSection{{Name: "old", Body: "OLD"}}
			r.cfg.System, r.cfg.Sections = "OLD_CFG", []config.PromptSection{{Name: "old-cfg", Body: "OLD_CFG"}}
			before := r.settings
			for _, value := range []terminal.SettingsValue{{Label: "fr", Value: "fr"}, {Label: "true", Value: true}, {Label: "ZH", Value: "ZH"}} {
				path, err := r.applySetting("language", value, nil)
				if err == nil || path != nil {
					t.Fatalf("override %q accepted %v: path=%v err=%v", override, value, path, err)
				}
			}
			if r.prompt != "OLD_PROMPT" || r.cfg.System != "OLD_CFG" || !reflect.DeepEqual(r.settings, before) {
				t.Fatalf("invalid value changed state: %+v", r.settings)
			}
			if _, err := os.Stat(filepath.Join(r.agentDir, "settings.json")); !os.IsNotExist(err) {
				t.Fatalf("invalid value wrote a file: %v", err)
			}
		}
	})
}

func TestLanguageChangeDuringCompactorSelection(t *testing.T) {
	r := testSettingsRuntime(t)
	r.models = writeOptionalKeyModels(t, r.agentDir, "https://provider.example/v1", "")
	r.authErr = nil
	r.publishLive()
	// A separate compactor resolves its client on the agent goroutine while
	// the REPL replaces the prompt. Only the launch settings belong to it.
	settings := r.settings
	done := make(chan error, 1)
	go func() {
		_, model, cleanup, err := r.compactionProvider("local-openai/qwen2.5-coder", settings)
		if cleanup != nil {
			cleanup()
		}
		if err == nil && model.ID != "qwen2.5-coder" {
			err = fmt.Errorf("unexpected compactor %q", model.ID)
		}
		done <- err
	}()
	_, err := r.applySetting("language", terminal.SettingsValue{Value: config.LanguageChinese}, nil)
	if compactorErr := <-done; compactorErr != nil {
		t.Fatal(compactorErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	assertPromptLanguage(t, r.prompt, config.LanguageChinese)
}

func TestLanguageChangeKeepsResearcherProfileUntilNextRun(t *testing.T) {
	r := testRuntime(t)
	path := filepath.Join(r.agentDir, "AGENTS.md")
	writeAppFile(t, path, "first instructions")
	if err := r.reloadResources(); err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, path, "next instructions")
	if _, err := r.applySetting("language", terminal.SettingsValue{Value: config.LanguageChinese}, nil); err != nil {
		t.Fatal(err)
	}
	check := func(language, instructions string) {
		t.Helper()
		s := r.live.subagentSelection()
		if s.language != language || len(s.context) != 1 || !strings.Contains(s.context[0].Content, instructions) {
			t.Errorf("researcher language = %q, context = %v; want %q and %q", s.language, s.context, language, instructions)
		}
	}
	check(config.LanguageEnglish, "first instructions")
	before, _ := r.live.snapshot()
	if _, err := r.applySetting("auto-compact", terminal.SettingsValue{Value: !before.AutoCompact}, nil); err != nil {
		t.Fatal(err)
	}
	if live, _ := r.live.snapshot(); live.AutoCompact == before.AutoCompact {
		t.Fatal("auto-compact did not change for the current run")
	}
	check(config.LanguageEnglish, "first instructions")
	r.setServiceTier(provider.ServiceTierFast)
	check(config.LanguageEnglish, "first instructions")
	if live, _ := r.live.snapshot(); live.AutoCompact == before.AutoCompact || live.ServiceTier != provider.ServiceTierFast {
		t.Fatal("live controls did not reach the current run")
	}
	r.publishLive() // Next run starts.
	check(config.LanguageChinese, "next instructions")
}

func TestApplyLanguageFailureKeepsState(t *testing.T) {
	r := testSettingsRuntime(t)
	writeAppFile(t, filepath.Join(r.agentDir, "AGENTS.md"), "original instructions")
	settingsPath := filepath.Join(r.agentDir, "settings.json")
	writeAppFile(t, settingsPath, `{"language":"en","defaultTools":["read"]}`)
	if err := r.reloadResources(); err != nil {
		t.Fatal(err)
	}
	beforeSettingsData, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	beforePrompt, beforeSections, beforeSkills := r.prompt, r.sections, r.skills
	beforeConfig, beforeContext := r.cfg, r.subagentContext
	beforeSettings := r.settings

	if err := os.Mkdir(filepath.Join(r.agentDir, "AGENTS.override.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	path, err := r.applySetting("language", terminal.SettingsValue{Label: "简体中文", Value: config.LanguageChinese}, nil)
	if err == nil || path != nil {
		t.Fatalf("instruction read error accepted: path=%v err=%v", path, err)
	}
	afterSettingsData, readErr := os.ReadFile(settingsPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(afterSettingsData) != string(beforeSettingsData) {
		t.Fatalf("settings file changed on failure: %s", afterSettingsData)
	}
	if r.prompt != beforePrompt || !reflect.DeepEqual(r.sections, beforeSections) || !reflect.DeepEqual(r.skills, beforeSkills) ||
		r.cfg.System != beforeConfig.System || !reflect.DeepEqual(r.cfg.Sections, beforeConfig.Sections) || !reflect.DeepEqual(r.settings, beforeSettings) {
		t.Fatal("failed language change modified live state")
	}
	if r.cfg.Language != beforeConfig.Language || !reflect.DeepEqual(r.cfg.Tools, beforeConfig.Tools) || !reflect.DeepEqual(r.subagentContext, beforeContext) {
		t.Fatal("failed language change modified tools or researcher instructions")
	}
}

func TestApplyLanguageCLIOverride(t *testing.T) {
	r := testSettingsRuntime(t)
	r.settings.Language = config.LanguageEnglish
	r.options.Language = config.LanguageEnglish
	r.prompt, r.sections = "OLD_PROMPT", []config.PromptSection{{Name: "old", Body: "OLD"}}
	r.cfg.System = "OLD_CFG"
	if err := os.Mkdir(filepath.Join(r.agentDir, "AGENTS.override.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	path, err := r.applySetting("language", terminal.SettingsValue{Label: "简体中文", Value: config.LanguageChinese}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(path, ".") != "language" {
		t.Fatalf("path = %v", path)
	}
	if r.settings.Language != config.LanguageChinese {
		t.Fatalf("stored default = %q", r.settings.Language)
	}
	if r.prompt != "OLD_PROMPT" || r.cfg.System != "OLD_CFG" {
		t.Fatal("CLI override rebuilt the active prompt")
	}
	if effectivePromptLanguage(r.options, r.settings) != config.LanguageEnglish {
		t.Fatal("CLI override no longer effective")
	}
}

func TestLanguagePersistenceFailureKeepsSession(t *testing.T) {
	r := testSettingsRuntime(t)
	r.settings.DefaultTools = []string{"read"}
	settingsPath := filepath.Join(r.agentDir, "settings.json")
	writeAppFile(t, settingsPath, `{"language":"en","defaultTools":["read"]}`)
	if err := r.reloadResources(); err != nil {
		t.Fatal(err)
	}
	corrupt := []byte(`{"broken":`)
	if err := os.WriteFile(settingsPath, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := r.applySetting("language", terminal.SettingsValue{Label: "简体中文", Value: config.LanguageChinese}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.persistSettingsValue(path, config.LanguageChinese); err == nil {
		t.Fatal("corrupt settings file was overwritten")
	}
	after, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(corrupt) {
		t.Fatalf("corrupt file changed: %q", after)
	}
	assertPromptLanguage(t, r.prompt, config.LanguageChinese)
}
