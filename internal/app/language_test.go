package app

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/loop"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/webaccess"
)

func languageTestEnv(t *testing.T) (work, agentDir string) {
	t.Helper()
	home, work := t.TempDir(), t.TempDir()
	agentDir = filepath.Join(home, "agent")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PSI_CODING_AGENT_DIR", agentDir)
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("PSI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-language-key")
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"http://127.0.0.1:1/v1","models":[{"id":"m","api":"anthropic-messages","maxTokens":4096,"contextWindow":8192}]}}}`)
	return work, agentDir
}

func assertPromptLanguage(t *testing.T, prompt, language string) {
	t.Helper()
	if language == config.LanguageChinese {
		for _, want := range []string{"你是 psi，一个极简的 Go 编程智能体。", "默认使用简体中文回复，除非用户明确要求使用其他语言。代码、命令、路径和标识符保持原样。"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("prompt is not Chinese: missing %q:\n%s", want, prompt)
			}
		}
		if strings.Contains(prompt, "You are psi, a minimal Go coding agent.") {
			t.Fatalf("Chinese prompt kept the English preamble:\n%s", prompt)
		}
		return
	}
	if !strings.Contains(prompt, "You are psi, a minimal Go coding agent.") {
		t.Fatalf("prompt is not English:\n%s", prompt)
	}
	if strings.Contains(prompt, "默认使用简体中文回复") {
		t.Fatalf("English prompt kept the Chinese reply rule:\n%s", prompt)
	}
}

func TestParseLanguage(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		language string
		messages []string
		wantErr  bool
	}{
		{name: "omitted", args: []string{"hello"}, messages: []string{"hello"}},
		{name: "separate value", args: []string{"--language", "zh"}, language: "zh"},
		{name: "equals value", args: []string{"--language=zh"}, language: "zh"},
		{name: "interspersed", args: []string{"hello", "--language", "zh", "world"}, language: "zh", messages: []string{"hello", "world"}},
		{name: "message boundary", args: []string{"--language", "zh", "--", "--language=en"}, language: "zh", messages: []string{"--language=en"}},
		{name: "missing value", args: []string{"--language"}, wantErr: true},
		{name: "empty value", args: []string{"--language="}, wantErr: true},
		{name: "unsupported value", args: []string{"--language", "fr"}, wantErr: true},
		{name: "last valid wins", args: []string{"--language", "en", "--language", "zh"}, language: "zh"},
		{name: "invalid earlier still fails", args: []string{"--language", "fr", "--language", "zh"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			options, _, err := Parse(tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Parse(%v) accepted", tt.args)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if options.Language != tt.language {
				t.Fatalf("language = %q, want %q", options.Language, tt.language)
			}
			if strings.Join(options.Messages, "|") != strings.Join(tt.messages, "|") {
				t.Fatalf("messages = %v, want %v", options.Messages, tt.messages)
			}
		})
	}
}

func TestLanguageStartupPrecedence(t *testing.T) {
	const base = `"defaultProvider":"anthropic","defaultModel":"m","defaultTools":["read"]`
	tests := []struct {
		name    string
		user    string
		project string
		consent bool
		cli     string
		want    string
		wantErr bool
	}{
		{name: "default", user: `{` + base + `}`, want: config.LanguageEnglish},
		{name: "user", user: `{` + base + `,"language":"zh"}`, want: config.LanguageChinese},
		{name: "project overrides user", user: `{` + base + `,"language":"zh"}`, project: `{"language":"en"}`, consent: true, want: config.LanguageEnglish},
		{name: "user wins when project declined", user: `{` + base + `,"language":"zh"}`, project: `{"language":"en"}`, consent: false, want: config.LanguageChinese},
		{name: "cli overrides user and project", user: `{` + base + `,"language":"zh"}`, project: `{"language":"zh"}`, consent: true, cli: "en", want: config.LanguageEnglish},
		{name: "cli selects Chinese", user: `{` + base + `,"language":"en"}`, cli: "zh", want: config.LanguageChinese},
		{name: "invalid user fails despite cli", user: `{` + base + `,"language":"fr"}`, cli: "en", wantErr: true},
		{name: "invalid consented project fails despite cli", user: `{` + base + `,"language":"en"}`, project: `{"language":"fr"}`, consent: true, cli: "zh", wantErr: true},
		{name: "declined invalid project stays unread", user: `{` + base + `,"language":"en"}`, project: `{"language":"fr"}`, consent: false, cli: "zh", want: config.LanguageChinese},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work, agentDir := languageTestEnv(t)
			userPath := filepath.Join(agentDir, "settings.json")
			projectPath := filepath.Join(work, ".pi", "settings.json")
			writeAppFile(t, userPath, tt.user)
			if tt.project != "" {
				writeAppFile(t, projectPath, tt.project)
			}
			loaded, err := config.LoadSettings(userPath, projectPath, tt.consent)
			if err != nil {
				if tt.wantErr {
					return
				}
				t.Fatal(err)
			}
			if tt.wantErr {
				t.Fatal("invalid settings loaded")
			}
			st := loaded.Settings
			prompt, sections, store, err := activateForLanguageTest(t, Options{Language: tt.cli}, work, agentDir, &st, tt.consent)
			if err != nil {
				t.Fatal(err)
			}
			store.Unlock()
			if len(sections) == 0 {
				t.Fatal("activation returned no prompt sections")
			}
			assertPromptLanguage(t, prompt, tt.want)
		})
	}
}

func activateForLanguageTest(t *testing.T, options Options, work, agentDir string, st *config.Settings, consent bool) (string, []config.PromptSection, *session.Store, error) {
	t.Helper()
	_, _, resources, store, err := activateSessionWithStore(options, work, agentDir, st, consent, nil, nil, nil, nil)
	return resources.prompt, resources.sections, store, err
}

func TestLanguageResourceBoundaries(t *testing.T) {
	t.Run("declined project resources stay out", func(t *testing.T) {
		work, agentDir := languageTestEnv(t)
		ancestor := t.TempDir()
		work = filepath.Join(ancestor, "workspace")
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		writeAppFile(t, filepath.Join(ancestor, "AGENTS.md"), "ANCESTOR_CONTEXT")
		writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"en","defaultTools":["read"]}`)
		writeAppFile(t, filepath.Join(work, "AGENTS.md"), "ORDINARY_CONTEXT")
		writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"zh"}`)
		writeAppFile(t, filepath.Join(work, ".pi", "SYSTEM.md"), "PROTECTED_SYSTEM")
		writeAppFile(t, filepath.Join(work, ".pi", "skills", "protected", "SKILL.md"), "---\nname: protected\ndescription: PROTECTED_SKILL\n---\nbody\n")
		userPath := filepath.Join(agentDir, "settings.json")
		loaded, err := config.LoadSettings(userPath, filepath.Join(work, ".pi", "settings.json"), false)
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := preparePromptResources(Options{}, work, agentDir, loaded.Settings, loaded.Settings.DefaultTools, false)
		if err != nil {
			t.Fatal(err)
		}
		assertPromptLanguage(t, prepared.prompt, config.LanguageEnglish)
		for _, want := range []string{"ORDINARY_CONTEXT", "ANCESTOR_CONTEXT"} {
			if !strings.Contains(prepared.prompt, want) {
				t.Fatalf("ordinary context file %q was suppressed:\n%s", want, prepared.prompt)
			}
		}
		for _, absent := range []string{"PROTECTED_SYSTEM", "PROTECTED_SKILL"} {
			if strings.Contains(prepared.prompt, absent) {
				t.Fatalf("declined protected resource %q leaked:\n%s", absent, prepared.prompt)
			}
		}
		if len(prepared.skills) != 0 {
			t.Fatalf("declined project skills loaded: %v", prepared.skills)
		}
	})

	t.Run("consented project resources load", func(t *testing.T) {
		work, agentDir := languageTestEnv(t)
		writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"en","defaultTools":["read"]}`)
		writeAppFile(t, filepath.Join(work, "AGENTS.md"), "ORDINARY_CONTEXT")
		writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"zh"}`)
		writeAppFile(t, filepath.Join(work, ".pi", "SYSTEM.md"), "PROTECTED_SYSTEM")
		writeAppFile(t, filepath.Join(work, ".pi", "skills", "protected", "SKILL.md"), "---\nname: protected\ndescription: PROTECTED_SKILL\n---\nbody\n")
		userPath := filepath.Join(agentDir, "settings.json")
		userSettings, err := config.LoadSettings(userPath, "", false)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := config.LoadProjectSettings(userSettings, filepath.Join(work, ".pi", "settings.json"))
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := preparePromptResources(Options{}, work, agentDir, loaded.Settings, loaded.Settings.DefaultTools, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"项目专用指令与指南：", "以下技能为特定任务提供专用指令。", "PROTECTED_SYSTEM", "PROTECTED_SKILL", "ORDINARY_CONTEXT"} {
			if !strings.Contains(prepared.prompt, want) {
				t.Fatalf("consented prompt missing %q:\n%s", want, prepared.prompt)
			}
		}
		if strings.Contains(prepared.prompt, "<tools>") || strings.Contains(prepared.prompt, "默认使用简体中文回复") {
			t.Fatalf("project SYSTEM.md did not suppress built-in tools/rules:\n%s", prepared.prompt)
		}
	})

	t.Run("disabled resources", func(t *testing.T) {
		work, agentDir := languageTestEnv(t)
		writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"zh","defaultTools":["read"]}`)
		writeAppFile(t, filepath.Join(work, "AGENTS.md"), "ORDINARY_CONTEXT")
		writeAppFile(t, filepath.Join(agentDir, "skills", "local", "SKILL.md"), "---\nname: local\ndescription: LOCAL_SKILL\n---\nbody\n")
		userPath := filepath.Join(agentDir, "settings.json")
		loaded, err := config.LoadSettings(userPath, "", false)
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := preparePromptResources(Options{NoSkills: true, NoContextFiles: true}, work, agentDir, loaded.Settings, loaded.Settings.DefaultTools, false)
		if err != nil {
			t.Fatal(err)
		}
		assertPromptLanguage(t, prepared.prompt, config.LanguageChinese)
		for _, absent := range []string{"ORDINARY_CONTEXT", "LOCAL_SKILL", "<skills>"} {
			if strings.Contains(prepared.prompt, absent) {
				t.Fatalf("disabled resource %q leaked:\n%s", absent, prepared.prompt)
			}
		}
	})

	t.Run("custom and append prompts keep their contract", func(t *testing.T) {
		work, agentDir := languageTestEnv(t)
		writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"zh","defaultTools":["read"]}`)
		writeAppFile(t, filepath.Join(work, "AGENTS.md"), "ORDINARY_CONTEXT")
		userPath := filepath.Join(agentDir, "settings.json")
		loaded, err := config.LoadSettings(userPath, "", false)
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := preparePromptResources(Options{SystemPrompt: "CUSTOM_BASE", AppendSystemPrompts: []string{"APPENDED_TEXT"}}, work, agentDir, loaded.Settings, loaded.Settings.DefaultTools, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(prepared.prompt, "CUSTOM_BASE\n\n") {
			t.Fatalf("custom base is not the preamble:\n%s", prepared.prompt)
		}
		for _, absent := range []string{"<tools>", "<rules>", "<docs>", "默认使用简体中文回复"} {
			if strings.Contains(prepared.prompt, absent) {
				t.Fatalf("custom prompt kept %q:\n%s", absent, prepared.prompt)
			}
		}
		for _, want := range []string{"APPENDED_TEXT", "<project_context>\n项目专用指令与指南：", "ORDINARY_CONTEXT"} {
			if !strings.Contains(prepared.prompt, want) {
				t.Fatalf("custom prompt missing %q:\n%s", want, prepared.prompt)
			}
		}
	})

	t.Run("cli tools reach the prompt", func(t *testing.T) {
		work, agentDir := languageTestEnv(t)
		writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"language":"zh","defaultProvider":"anthropic","defaultModel":"m","defaultTools":["read","bash"]}`)
		userPath := filepath.Join(agentDir, "settings.json")
		loaded, err := config.LoadSettings(userPath, "", false)
		if err != nil {
			t.Fatal(err)
		}
		st := loaded.Settings
		prompt, _, store, err := activateForLanguageTest(t, Options{Tools: "read"}, work, agentDir, &st, false)
		if err != nil {
			t.Fatal(err)
		}
		store.Unlock()
		assertPromptLanguage(t, prompt, config.LanguageChinese)
		if !strings.Contains(prompt, "- read: 读取文件内容") || strings.Contains(prompt, "- bash:") {
			t.Fatalf("cli tool selection not applied to the prompt:\n%s", prompt)
		}
	})
}

func TestRPCLanguageStartup(t *testing.T) {
	work, agentDir := languageTestEnv(t)
	settingsPath := filepath.Join(agentDir, "settings.json")
	writeAppFile(t, settingsPath, `{"defaultProvider":"anthropic","defaultModel":"m","defaultTools":["read"],"language":"zh"}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-rpc-language-key"}}`)
	loaded, err := config.LoadSettings(settingsPath, "", false)
	if err != nil {
		t.Fatal(err)
	}
	st := loaded.Settings
	o, models, resources, store, err := activateSessionWithStore(Options{}, work, agentDir, &st, false, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TryLock(); err != nil {
		t.Fatal(err)
	}
	r := &runtime{store: store, options: o, settings: st, models: models, prompt: resources.prompt, sections: resources.sections, agentDir: agentDir}
	if err := r.restore(); err != nil {
		store.Unlock()
		t.Fatal(err)
	}
	defer func() {
		if r.prov != nil {
			r.prov.CloseIdle()
		}
		store.Unlock()
	}()
	assertPromptLanguage(t, r.cfg.System, config.LanguageChinese)
	const wantRead = "读取文件。文本最多 2000 行或 50 KiB。用 offset 和 limit 继续读取较大的文件。"
	if len(r.cfg.Tools) != 1 || r.cfg.Tools[0].Name != "read" || r.cfg.Tools[0].Description != wantRead {
		t.Fatalf("startup tools = %+v", r.cfg.Tools)
	}
	active := (&rpcRunner{r: r}).runConfig()
	if active.Language != config.LanguageChinese || r.cfg.Language != active.Language {
		t.Fatalf("startup language = %q, RPC request language = %q", r.cfg.Language, active.Language)
	}
	requestPrompt, _, definitions := active.DynamicConfig()
	assertPromptLanguage(t, requestPrompt, config.LanguageChinese)
	if !strings.Contains(requestPrompt, "工具结果引用中的 entryId") || !strings.Contains(requestPrompt, "不要重新运行原工具") {
		t.Fatal("RPC prompt lacks Chinese guidance for recovering recorded tool results")
	}
	if len(definitions) != 2 || definitions[0].Name != "read" || definitions[0].Description != wantRead || definitions[1].Name != readSessionToolName {
		t.Fatalf("RPC tools = %+v", definitions)
	}
	if strings.Join(sectionNames(r.cfg.Sections), " ") != strings.Join(sectionNames(resources.sections), " ") {
		t.Fatalf("runtime sections = %v, want %v", sectionNames(r.cfg.Sections), sectionNames(resources.sections))
	}
	for _, section := range r.cfg.Sections {
		if !strings.Contains(r.cfg.System, section.Body) {
			t.Fatalf("runtime system missing section %q:\n%s", section.Name, r.cfg.System)
		}
	}
}

func TestLanguageToolDefinitionsPreserveSchema(t *testing.T) {
	r := &runtime{
		web: webaccess.New(testWebConfig()),
		settings: config.Settings{DefaultTools: []string{
			"read", "write", "edit", "bash", "powershell", "web_search", "fetch_content", "get_search_content",
		}},
	}
	definitions := func(language string) []provider.ToolDef {
		defs := append(r.selectedToolDefinitions(language), readSessionToolDefinition(language), syncboardToolDefinition(language))
		defs = append(defs, loop.ToolDefinitions(loop.State{Active: true, MaxSteps: 3}, language)...)
		return append(defs, loop.ToolDefinitions(loop.State{Active: true, Evaluating: true}, language)...)
	}
	english, chinese := definitions("en"), definitions("zh")
	wantNames := []string{"read", "write", "edit", "bash", "powershell", "web_search", "fetch_content", "get_search_content", "read_session", "syncboard", "loop_next", "loop_done", "loop_approve"}
	if len(english) != len(wantNames) || len(chinese) != len(wantNames) {
		t.Fatalf("declaration counts: English=%d Chinese=%d, want %d", len(english), len(chinese), len(wantNames))
	}
	for i, name := range wantNames {
		en, zh := english[i], chinese[i]
		if en.Name != name || zh.Name != name || en.Description == "" || zh.Description == "" || en.Description == zh.Description {
			t.Fatalf("tool %d (%s) declarations lack paired descriptions: %+v, %+v", i, name, en, zh)
		}
		compareLocalizedToolSchema(t, name, en.Schema, zh.Schema)
	}
}

// compareLocalizedToolSchema compares descriptions separately, then compares
// the schema. The properties map is not itself a schema node: its keys are
// parameter names, including a possible parameter named "description".
func compareLocalizedToolSchema(t *testing.T, path string, english, chinese map[string]any) {
	t.Helper()
	enDescription, hasDescription := english["description"]
	if hasDescription {
		zhDescription, ok := chinese["description"].(string)
		if !ok || zhDescription == "" || enDescription == zhDescription {
			t.Errorf("%s: parameter description not translated: %q / %q", path, enDescription, zhDescription)
		}
		delete(english, "description")
		delete(chinese, "description")
	}
	if properties, ok := english["properties"].(map[string]any); ok {
		localizedProperties, _ := chinese["properties"].(map[string]any)
		for key, property := range properties {
			if en, ok := property.(map[string]any); ok {
				zh, _ := localizedProperties[key].(map[string]any)
				compareLocalizedToolSchema(t, path+"."+key, en, zh)
			}
		}
	}
	if en, ok := english["items"].(map[string]any); ok {
		zh, _ := chinese["items"].(map[string]any)
		compareLocalizedToolSchema(t, path+"[]", en, zh)
	}
	if !reflect.DeepEqual(english, chinese) {
		t.Errorf("%s: schema changed: English=%v Chinese=%v", path, english, chinese)
	}
}

func sectionNames(sections []config.PromptSection) []string {
	names := make([]string, 0, len(sections))
	for _, section := range sections {
		names = append(names, section.Name)
	}
	return names
}
