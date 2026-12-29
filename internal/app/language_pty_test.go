//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

func TestChineseHelpDocsBinary(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary")
	}
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	settings := filepath.Join(agentDir, "settings.json")
	writeAppFile(t, settings, `{"language":"zh"}`)
	writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{"language":"en"}`)

	run := func(wantCode int, args ...string) (string, string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), *reviewBinary, args...)
		cmd.Dir = work
		cmd.Env = append(appTestEnv(home, agentDir), "USERPROFILE="+home)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode {
			t.Fatalf("%v: want exit %d, got %v; stderr: %q", args, wantCode, err, stderr.String())
		}
		if (wantCode == 0 && stderr.Len() != 0) || (wantCode != 0 && stdout.Len() != 0) {
			t.Fatalf("%v: unexpected output stream: stdout=%q stderr=%q", args, stdout.String(), stderr.String())
		}
		return stdout.String(), stderr.String()
	}

	out, _ := run(0, "--approve", "--help")
	if !strings.Contains(out, "49,983 字节") || !strings.Contains(out, "/reload 会中断") {
		t.Fatal("Chinese help lacks preview limits or active reload guidance")
	}
	if !strings.Contains(out, "用法：psi [options] [messages...]") || !strings.Contains(out, "--docs [topic]             输出 psi 文档") {
		t.Fatalf("help omitted Chinese usage or changed flag syntax: %q", out)
	}
	if out, _ := run(0, "--language", "en", "--help"); !strings.Contains(out, "Usage: psi [options] [messages...]") {
		t.Fatal("explicit English did not override saved Chinese help")
	}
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
		{[]string{"--mode", "rpc", "--resume"}, `psi --resume 需要终端；在 RPC 模式下请使用 --session、--session-id 或 --continue`},
	} {
		if _, stderr := run(1, tc.args...); stderr != "psi: "+tc.want+"\n" {
			t.Fatalf("%v: unexpected startup error: %q", tc.args, stderr)
		}
	}
	writeAppFile(t, settings, `{"language":`)
	if _, stderr := run(1, "--language", "invalid-fixture"); !strings.Contains(stderr, `--language must be "en" or "zh"`) {
		t.Fatalf("invalid language lost its English parser error: %q", stderr)
	}
	if out, _ := run(0, "--help"); !strings.Contains(out, "Usage: psi [options] [messages...]") {
		t.Fatal("invalid user settings did not fall back to English help")
	}
}

func waitLanguageScreenMatch(t *testing.T, q *reviewPTY, pattern *regexp.Regexp) {
	t.Helper()
	q.waitScreenMatch(pattern.String(), pattern.MatchString)
}

func waitLanguageEditorReady(t *testing.T, q *reviewPTY) {
	t.Helper()
	waitScreenState(q, "editor ready", semanticEditorReady)
}

// TestActualAppLanguageMVP proves the shipped app sends the Chinese built-in
// prompt from settings in its first provider request.
func TestActualAppLanguageMVP(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var mu sync.Mutex
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"lang-mvp\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"LANGUAGE_MVP_DONE\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\nevent: message_stop\ndata: {}\n\n")
	}))
	t.Cleanup(server.Close)
	reviewSettings(t, agentDir, server.URL)
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","defaultThinkingLevel":"off","defaultTools":["read","bash"],"language":"zh","compaction":{"enabled":false},"outputPad":0}`)
	writeAppFile(t, filepath.Join(agentDir, "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: Demo skill for prompt shape\n---\nSKILL_BODY\n")
	writeAppFile(t, filepath.Join(work, "AGENTS.md"), "PROJECT_CONTEXT_MARKER")
	writeAppFile(t, filepath.Join(agentDir, "APPEND_SYSTEM.md"), "APPEND_SYSTEM_MARKER")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project")
	waitLanguageEditorReady(t, q)
	q.write("hello\r")
	q.wait("LANGUAGE_MVP_DONE")
	waitLanguageEditorReady(t, q)
	q.write("/quit\r")
	q.finish()
	server.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("provider requests = %d, want exactly 1", len(bodies))
	}
	first := bodies[0]
	var request map[string]any
	if err := json.Unmarshal(first, &request); err != nil {
		t.Fatal(err)
	}
	system := anthropicSystemText(t, request)
	var shellTool struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(first, &shellTool); err != nil {
		t.Fatal(err)
	}
	foundBash := false
	for _, tool := range shellTool.Tools {
		if tool.Name != "bash" {
			continue
		}
		foundBash = true
		if !strings.Contains(tool.Description, "工具名不保证使用 Bash 语法") || tool.InputSchema.Properties["timeout"].Description != "可选超时，单位为秒" {
			t.Fatalf("expected Chinese Bash description and timeout prose, got %+v", tool)
		}
	}
	if !foundBash {
		t.Fatal("no Bash tool declared in the request")
	}
	assertChinesePromptGuidance(t, system, true)
	for _, want := range []string{
		"你是 psi，一个极简的 Go 编程智能体。使用已声明的工具检查和修改工作区。",
		"<tools>\n- read: 读取文件内容\n- bash: 在选定的 shell 中执行命令（工具名不保证使用 Bash 语法）\n- read_session: 从较早的原始会话历史中读取一小段摘录\n</tools>",
		"默认使用简体中文回复，除非用户明确要求使用其他语言。代码、命令、路径和标识符保持原样。",
		"<docs>\nPsi 文档：",
		"运行 `psi --docs` 列出主题。",
		"<project_context>\n项目专用指令与指南：",
		"PROJECT_CONTEXT_MARKER",
		"APPEND_SYSTEM_MARKER",
		"Demo skill for prompt shape",
		"<available_skills>",
		"<cwd>",
	} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q:\n%s", want, system)
		}
	}
	for _, absent := range []string{
		"You are psi, a minimal Go coding agent.",
		"Be concise in your responses",
		"Use bash for file operations like ls, rg, find",
		"The following skills provide specialized instructions",
		"SKILL_BODY",
	} {
		if strings.Contains(system, absent) {
			t.Fatalf("system prompt contains English/leaked text %q:\n%s", absent, system)
		}
	}
	matches, err := filepath.Glob(filepath.Join(agentDir, "sessions", "*", "*.jsonl"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("session files in %s = %v (%v)", agentDir, matches, err)
	}
	records := sessionSystems(t, matches[0])
	if len(records) != 1 {
		t.Fatalf("system records = %d, want 1", len(records))
	}
	keys, values := sectionBodies(t, records[0])
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, values[key])
	}
	if rendered := strings.Join(parts, "\n\n"); rendered != system {
		t.Fatalf("request system differs from stored sections:\n got %q\nwant %q", system, rendered)
	}
	if got, want := strings.Join(keys, " "), "preamble tools rules docs addendum project_context skills cwd"; got != want {
		t.Fatalf("stored section order = %q, want %q", got, want)
	}
}

func assertChinesePromptGuidance(t *testing.T, system string, bashEnabled bool) {
	t.Helper()
	const shellGuidance = "使用选定 shell 的语法和与之匹配的 shellCommandPrefix；如果命令需要 sh 或 Bash 语法，请显式调用可用的 sh 或 bash。"
	const usageGuidance = "要查看提供商账户用量，请引导用户在交互式编辑器中使用 /usage [provider]。详情下方的 Accounts 区域列出符合条件的 Z.AI 和 DeepSeek 直连账户。按上键或下键高亮账户。按 Enter 加载完整可见的选项，不会切换当前模型。面板不会将用量数据发送给模型。只有用户本人可以实时查询账户用量。要查询 zai，用户可以运行 psi usage --provider <id> [--json]。不要索要凭据或账户用量数值。"
	if !strings.Contains(system, usageGuidance) {
		t.Fatal("request is missing the Chinese account-usage rule")
	}
	if bashEnabled && !strings.Contains(system, shellGuidance) {
		t.Fatal("request is missing the Chinese selected-shell guideline")
	}
	if !bashEnabled && strings.Contains(system, "shellCommandPrefix") {
		t.Fatal("request contains selected-shell guidance with bash disabled")
	}
}

type languageRequestLog struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (l *languageRequestLog) add(body []byte) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bodies = append(l.bodies, body)
	return len(l.bodies)
}

func (l *languageRequestLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.bodies)
}

func (l *languageRequestLog) system(t *testing.T, index int) string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if index >= len(l.bodies) {
		t.Fatalf("provider request %d missing; got %d", index+1, len(l.bodies))
	}
	var request map[string]any
	if err := json.Unmarshal(l.bodies[index], &request); err != nil {
		t.Fatal(err)
	}
	return anthropicSystemText(t, request)
}

func newLanguageProvider(t *testing.T) (*httptest.Server, *languageRequestLog) {
	t.Helper()
	log := &languageRequestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		turn := log.add(body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message_start\ndata: {\"message\":{\"id\":\"lang-%d\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n", turn)
		fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprintf(w, "event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"LANG_DONE_%d\"}}\n\n", turn)
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\nevent: message_stop\ndata: {}\n\n")
	}))
	t.Cleanup(server.Close)
	return server, log
}
