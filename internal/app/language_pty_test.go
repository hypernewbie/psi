//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/session"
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
	if !strings.Contains(out, "用法：psi [options] [messages...]") || !strings.Contains(out, "--docs [topic]             输出 psi 文档") {
		t.Fatalf("help omitted Chinese usage or changed flag syntax: %q", out)
	}
	const list = `index - psi 文档索引
quickstart - 首次运行：配置提供商并发送第一条提示词
usage - 终端使用指南：提示词、引导和命令
cli - 命令行选项和不受支持的用法
config - settings.json、models.json 和配置优先级
web - 内置网页抓取、配置和网络防护
mcp - MCP 服务器、工具、公开范围、限制和安全
providers - 受支持的提供商、凭据和模型
sessions - 会话文件、继续会话、克隆和存储
compaction - 自动和手动上下文压缩
skills - 按需加载的说明文件和 /skill 命令
security - 项目信任、权限和发送到进程外的数据
env - 提供商密钥、目录和 shell 覆盖设置
how-psi-works - 智能体循环、上下文组装和会话
keyboard - 按键、前缀和斜杠命令
limitations - 不受支持的 Pi 功能和已知限制
recovery - 中断或崩溃后的恢复方法
bridge - Phi 桥接协议和功能
`
	for _, args := range [][]string{{"--approve", "--docs"}, {"--docs=list"}} {
		if out, _ := run(0, args...); out != list {
			t.Fatalf("%v: Chinese topic list differs from expected list:\n%s", args, out)
		}
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(list, "\n"), "\n") {
		id, _, _ := strings.Cut(line, " - ")
		t.Run(id, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("..", "..", "docs", "zh", id+".md"))
			if err != nil {
				t.Fatal(err)
			}
			if out, _ := run(0, "--docs="+id); out != string(want) {
				t.Fatalf("--docs=%s differs from the Chinese source file", id)
			}
		})
	}
	if out, _ := run(0, "--language", "en", "--docs", "security"); !strings.HasPrefix(out, "# Security\n") {
		t.Fatal("explicit English did not override saved Chinese")
	}
	if out, _ := run(0, "--language", "en", "--help"); !strings.Contains(out, "Usage: psi [options] [messages...]") {
		t.Fatal("explicit English did not override saved Chinese help")
	}
	if _, stderr := run(1, "--docs", "no-such-topic"); stderr != "psi: 未知文档主题 \"no-such-topic\"\n"+list+"\n" {
		t.Fatalf("unknown topic error differs from the Chinese guidance: %q", stderr)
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
	if out, _ := run(0, "--docs", "security"); !strings.HasPrefix(out, "# Security\n") {
		t.Fatal("invalid user settings did not fall back to English docs")
	}
	if out, _ := run(0, "--help"); !strings.Contains(out, "Usage: psi [options] [messages...]") {
		t.Fatal("invalid user settings did not fall back to English help")
	}
	if out, _ := run(0, "--language", "zh", "--docs", "security"); !strings.HasPrefix(out, "# 安全\n") {
		t.Fatal("invalid user settings overrode the explicit language")
	}
}

func waitLanguageScreenMatch(t *testing.T, q *reviewPTY, pattern *regexp.Regexp) {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		if pattern.MatchString(q.screen.Text()) {
			return
		}
		select {
		case chunk, ok := <-q.chunks:
			if !ok {
				t.Fatalf("process exited waiting for screen %q: %q", pattern, q.screen.Text())
			}
			q.pending += string(chunk)
			q.raw.Write(chunk)
			q.screen.Feed(chunk)
		case <-timer.C:
			t.Fatalf("timeout waiting for screen %q: %q", pattern, q.screen.Text())
		}
	}
}

func waitLanguageScreenAbsent(t *testing.T, q *reviewPTY, text string) {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		if !strings.Contains(q.screen.Text(), text) {
			return
		}
		select {
		case chunk, ok := <-q.chunks:
			if !ok {
				t.Fatalf("process exited waiting for %q to disappear: %q", text, q.screen.Text())
			}
			q.pending += string(chunk)
			q.raw.Write(chunk)
			q.screen.Feed(chunk)
		case <-timer.C:
			t.Fatalf("timeout waiting for %q to disappear: %q", text, q.screen.Text())
		}
	}
}

func waitLanguageScreenGone(t *testing.T, q *reviewPTY, pattern *regexp.Regexp) {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		if !pattern.MatchString(q.screen.Text()) {
			return
		}
		select {
		case chunk, ok := <-q.chunks:
			if !ok {
				t.Fatalf("process exited waiting for %q to disappear: %q", pattern, q.screen.Text())
			}
			q.pending += string(chunk)
			q.raw.Write(chunk)
			q.screen.Feed(chunk)
		case <-timer.C:
			t.Fatalf("timeout waiting for %q to disappear: %q", pattern, q.screen.Text())
		}
	}
}

func waitLanguageEditorReady(t *testing.T, q *reviewPTY) {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for !semanticEditorReady(q.screen) {
		select {
		case chunk, ok := <-q.chunks:
			if !ok {
				t.Fatalf("process exited before editor became ready: %q", q.raw.String())
			}
			q.pending += string(chunk)
			q.raw.Write(chunk)
			q.screen.Feed(chunk)
		case <-timer.C:
			t.Fatalf("timeout waiting for editor: %q", q.raw.String())
		}
	}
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
	system, _ := request["system"].(string)
	if system == "" {
		t.Fatalf("request has no system prompt: %s", first)
	}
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
	const usageGuidance = "要查看提供商账户用量，请引导用户在交互式编辑器中使用 /usage [provider]。详情下方的 Accounts 区域列出符合条件的 Z.AI 和 DeepSeek 直连账户。按上键或下键高亮账户，按 Enter 加载详情，不会切换当前模型。面板不会将用量数据发送给模型；不要索要凭据或账户用量数值。"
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

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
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
	system, _ := request["system"].(string)
	if system == "" {
		t.Fatalf("provider request %d has no system prompt", index+1)
	}
	return system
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

func TestActualAppLanguageControls(t *testing.T) {
	t.Run("cli override survives reload", func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		agentDir := filepath.Join(home, "agent")
		server, requests := newLanguageProvider(t)
		reviewSettings(t, agentDir, server.URL)
		q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--language", "zh", "--tools", "read,bash")
		waitLanguageEditorReady(t, q)

		q.write("first\r")
		q.wait("LANG_DONE_1")
		waitLanguageEditorReady(t, q)
		first := requests.system(t, 0)
		assertPromptLanguage(t, first, config.LanguageChinese)
		assertChinesePromptGuidance(t, first, true)

		q.write("/reload\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`已\s*重\s*新\s*加\s*载\s*主\s*题`))
		waitLanguageEditorReady(t, q)
		q.write("second\r")
		q.wait("LANG_DONE_2")
		waitLanguageEditorReady(t, q)
		second := requests.system(t, 1)
		assertPromptLanguage(t, second, config.LanguageChinese)
		assertChinesePromptGuidance(t, second, true)

		q.write("/quit\r")
		q.finish()
		server.Close()
		if got := requests.count(); got != 2 {
			t.Fatalf("provider requests = %d, want 2", got)
		}
	})

	t.Run("settings reload changes the next request", func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		agentDir := filepath.Join(home, "agent")
		server, requests := newLanguageProvider(t)
		reviewSettings(t, agentDir, server.URL)
		q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--tools", "read")
		waitLanguageEditorReady(t, q)

		q.write("first\r")
		q.wait("LANG_DONE_1")
		waitLanguageEditorReady(t, q)
		assertPromptLanguage(t, requests.system(t, 0), config.LanguageEnglish)

		writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","language":"zh","compaction":{"enabled":false}}`)
		q.write("/reload\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`已\s*重\s*新\s*加\s*载\s*主\s*题`))
		waitLanguageEditorReady(t, q)
		q.write("second\r")
		q.wait("LANG_DONE_2")
		waitLanguageEditorReady(t, q)
		second := requests.system(t, 1)
		assertPromptLanguage(t, second, config.LanguageChinese)
		assertChinesePromptGuidance(t, second, false)

		q.write("/quit\r")
		q.finish()
		server.Close()
		if got := requests.count(); got != 2 {
			t.Fatalf("provider requests = %d, want 2", got)
		}
	})

	t.Run("resume ignores the stored prompt language", func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		agentDir := filepath.Join(home, "agent")
		server, requests := newLanguageProvider(t)
		reviewSettings(t, agentDir, server.URL)
		store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
		if err != nil {
			t.Fatal(err)
		}
		stored := "You are psi, a minimal Go coding agent. Stored English prompt."
		if _, err := store.AppendMessage(session.AgentMessage{Role: "system", System: &session.SystemMessage{Role: "system", Content: "", Sections: map[string]*string{"preamble": &stored}, Timestamp: 1}}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendMessage(agentMessageUser("old question")); err != nil {
			t.Fatal(err)
		}
		q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--language", "zh", "--session", store.File())
		q.waitScreen("old question")
		waitLanguageEditorReady(t, q)
		q.write("new question\r")
		q.wait("LANG_DONE_1")
		waitLanguageEditorReady(t, q)
		system := requests.system(t, 0)
		assertPromptLanguage(t, system, config.LanguageChinese)
		if strings.Contains(system, "Stored English prompt") {
			t.Fatalf("resume replayed the stored English prompt:\n%s", system)
		}
		q.write("/quit\r")
		q.finish()
		server.Close()
		if got := requests.count(); got != 1 {
			t.Fatalf("provider requests = %d, want 1", got)
		}
	})
}

func openLanguageRow(t *testing.T, q *reviewPTY, language string) {
	t.Helper()
	first, target := `Auto-compact`, `^Language\b`
	if language == config.LanguageChinese {
		first, target = `自\s*动\s*压\s*缩`, `^语\s*言\s`
	}
	q.write("/settings\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`→ `+first))
	rowPattern := regexp.MustCompile(`(?m)^ *→ +([^\n]+)$`)
	targetPattern := regexp.MustCompile(target)
	selectedRow := func(screen string) string {
		match := rowPattern.FindStringSubmatch(screen)
		if len(match) != 2 {
			return ""
		}
		return strings.TrimSpace(match[1])
	}
	seen := map[string]bool{}
	for row := selectedRow(q.screen.Text()); !targetPattern.MatchString(row); row = selectedRow(q.screen.Text()) {
		if row == "" || seen[row] {
			t.Fatalf("could not reach language row; last selection %q", row)
		}
		seen[row] = true
		q.write("\x1b[B")
		q.waitScreenMatch("next settings selection after "+row, func(screen string) bool {
			selected := selectedRow(screen)
			return selected != "" && selected != row
		})
	}
}

func closeLanguageRow(t *testing.T, q *reviewPTY, language string) {
	t.Helper()
	hint := `Enter/Space change`
	if language == config.LanguageChinese {
		hint = `Enter/空\s*格`
	}
	q.write("\x03")
	waitLanguageScreenGone(t, q, regexp.MustCompile(hint))
	waitLanguageEditorReady(t, q)
}

func readStoredLanguage(t *testing.T, agentDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	language, _ := stored["language"].(string)
	return language
}

func TestActualAppLanguageSettings(t *testing.T) {
	t.Run("menu switches and persists", func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		agentDir := filepath.Join(home, "agent")
		server, requests := newLanguageProvider(t)
		reviewSettings(t, agentDir, server.URL)
		first := startReviewPTY(t, home, work, agentDir, "--deny-project")
		waitLanguageEditorReady(t, first)
		openLanguageRow(t, first, config.LanguageEnglish)
		first.write("\r")
		waitLanguageScreenMatch(t, first, regexp.MustCompile(`→ 语\s*言\s+简\s*体\s*中\s*文`))
		closeLanguageRow(t, first, config.LanguageChinese)
		first.write("/set")
		waitLanguageScreenMatch(t, first, regexp.MustCompile(`/settings\s+打\s*开\s*设\s*置\s*菜\s*单`))
		first.write("\x03")
		waitLanguageScreenGone(t, first, regexp.MustCompile(`打\s*开\s*设\s*置\s*菜\s*单`))
		waitLanguageEditorReady(t, first)
		if got := readStoredLanguage(t, agentDir); got != config.LanguageChinese {
			t.Fatalf("stored language = %q, want zh", got)
		}
		first.write("hello\r")
		first.wait("LANG_DONE_1")
		waitLanguageEditorReady(t, first)
		assertPromptLanguage(t, requests.system(t, 0), config.LanguageChinese)
		first.write("/quit\r")
		first.finish()

		second := startReviewPTY(t, home, work, agentDir, "--deny-project")
		waitLanguageEditorReady(t, second)
		openLanguageRow(t, second, config.LanguageChinese)
		waitLanguageScreenMatch(t, second, regexp.MustCompile(`→ 语\s*言\s+简\s*体\s*中\s*文`))
		closeLanguageRow(t, second, config.LanguageChinese)
		second.write("/quit\r")
		second.finish()
		server.Close()
		if got := requests.count(); got != 1 {
			t.Fatalf("provider requests = %d, want 1", got)
		}
	})

	t.Run("menu follows the stored language", func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		agentDir := filepath.Join(home, "agent")
		reviewSettings(t, agentDir, "http://127.0.0.1:9")
		writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","language":"zh","compaction":{"enabled":false}}`)
		q := startReviewPTY(t, home, work, agentDir, "--deny-project")
		waitLanguageEditorReady(t, q)
		q.write("/settings\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`→ 自\s*动\s*压\s*缩`))
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`Enter/空\s*格`))
		if strings.Contains(q.screen.Text(), "Enter/Space change") {
			t.Fatalf("English settings hint kept in Chinese mode:\n%s", q.screen.Text())
		}
		q.write("\x03")
		waitLanguageEditorReady(t, q)
		q.write("/quit\r")
		q.finish()
	})

	t.Run("cli override notice", func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		agentDir := filepath.Join(home, "agent")
		server, requests := newLanguageProvider(t)
		reviewSettings(t, agentDir, server.URL)
		writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","language":"zh","compaction":{"enabled":false}}`)
		q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--language", "zh")
		waitLanguageEditorReady(t, q)
		openLanguageRow(t, q, config.LanguageChinese)
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`→ 语\s*言\s+简\s*体\s*中\s*文`))
		q.write("\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`已\s*保\s*存\s*默\s*认\s*语\s*言`))
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`→ 语\s*言\s+English`))
		if regexp.MustCompile(`Saved for this session only|仅\s*本\s*会\s*话\s*有\s*效`).MatchString(q.screen.Text()) {
			t.Fatalf("stored-default notice was replaced by session-only:\n%s", q.screen.Text())
		}
		closeLanguageRow(t, q, config.LanguageChinese)
		if got := readStoredLanguage(t, agentDir); got != config.LanguageEnglish {
			t.Fatalf("stored language = %q, want en", got)
		}
		q.write("after saving the default\r")
		q.wait("LANG_DONE_1")
		waitLanguageEditorReady(t, q)
		q.write("/quit\r")
		q.finish()
		server.Close()
		if got := requests.count(); got != 1 {
			t.Fatalf("provider requests = %d, want 1", got)
		}
		assertPromptLanguage(t, requests.system(t, 0), config.LanguageChinese)
	})

	t.Run("corrupt file stays session only", func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		agentDir := filepath.Join(home, "agent")
		reviewSettings(t, agentDir, "http://127.0.0.1:9")
		settingsPath := filepath.Join(agentDir, "settings.json")
		corrupt := []byte(`{"broken":`)
		q := startReviewPTY(t, home, work, agentDir, "--deny-project")
		waitLanguageEditorReady(t, q)
		if err := os.WriteFile(settingsPath, corrupt, 0o600); err != nil {
			t.Fatal(err)
		}
		openLanguageRow(t, q, config.LanguageEnglish)
		q.write("\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`仅\s*本\s*会\s*话\s*有\s*效`))
		if regexp.MustCompile(`Stored the default language|已\s*保\s*存\s*默\s*认\s*语\s*言`).MatchString(q.screen.Text()) {
			t.Fatalf("false stored-default notice:\n%s", q.screen.Text())
		}
		closeLanguageRow(t, q, config.LanguageChinese)
		after, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(corrupt) {
			t.Fatalf("corrupt file changed: %q", after)
		}
		q.write("/quit\r")
		q.finish()
	})

	t.Run("cli override with corrupt file shows only session-only", func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		agentDir := filepath.Join(home, "agent")
		reviewSettings(t, agentDir, "http://127.0.0.1:9")
		settingsPath := filepath.Join(agentDir, "settings.json")
		corrupt := []byte(`{"broken":`)
		q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--language", "zh")
		waitLanguageEditorReady(t, q)
		if err := os.WriteFile(settingsPath, corrupt, 0o600); err != nil {
			t.Fatal(err)
		}
		openLanguageRow(t, q, config.LanguageChinese)
		q.write("\r")
		waitLanguageScreenMatch(t, q, regexp.MustCompile(`仅\s*本\s*会\s*话\s*有\s*效`))
		if regexp.MustCompile(`Stored the default language|已\s*保\s*存\s*默\s*认\s*语\s*言`).MatchString(q.screen.Text()) {
			t.Fatalf("false stored-default notice with corrupt settings:\n%s", q.screen.Text())
		}
		closeLanguageRow(t, q, config.LanguageChinese)
		after, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(corrupt) {
			t.Fatalf("corrupt file changed: %q", after)
		}
		q.write("/quit\r")
		q.finish()
	})
}

func TestActualAppLanguageStreamFailure(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	requests := &languageRequestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		turn := requests.add(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if turn == 1 {
			fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"partial\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"PARTIAL_OUTPUT\"}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n")
			return
		}
		fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"complete\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprintf(w, "event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"LANG_DONE_%d\"}}\n\n", turn)
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\nevent: message_stop\ndata: {}\n\n")
	}))
	t.Cleanup(server.Close)
	reviewSettings(t, agentDir, server.URL)
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","language":"zh","compaction":{"enabled":false},"retry":{"enabled":false}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project")
	waitLanguageEditorReady(t, q)
	q.write("partial\r")
	q.wait("PARTIAL_OUTPUT")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`提\s*供\s*方\s*响\s*应\s*不\s*完\s*整\s*：\s*缺\s*少[\s\S]*message_stop`))
	waitLanguageEditorReady(t, q)
	assertPromptLanguage(t, requests.system(t, 0), config.LanguageChinese)

	openLanguageRow(t, q, config.LanguageChinese)
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`→ 语\s*言\s+简\s*体\s*中\s*文`))
	q.write("\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`→ Language\s+English`))
	closeLanguageRow(t, q, config.LanguageEnglish)
	q.write("second\r")
	q.wait("LANG_DONE_2")
	waitLanguageEditorReady(t, q)
	assertPromptLanguage(t, requests.system(t, 1), config.LanguageEnglish)

	q.write("/quit\r")
	q.finish()
	server.Close()
	if got := requests.count(); got != 2 {
		t.Fatalf("provider requests = %d, want exactly 2", got)
	}
}

// TestChineseCommandErrorNotice proves that a command usage error is rendered
// in Simplified Chinese when the language setting is zh. The test also runs
// against a real binary through -reviewBinary.
func TestChineseCommandErrorNotice(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:9")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--language", "zh")
	waitLanguageEditorReady(t, q)
	q.write("/thinking nope\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`错\s*误\s*：\s*未\s*知\s*思\s*考\s*级\s*别`))
	q.write("/fast unsupported\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`用\s*法\s*：\s*/fast \[on\|off\|status\]`))
	q.write("/ac end-turn unsupported\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`用\s*法\s*：\s*/ac end-turn <default\|off\|token-count\|percent%>`))
	q.write("/quit\r")
	q.finish()
}

// TestChineseLoginPicker proves the sign-in picker uses Chinese provider
// methods and chrome. Run it against a real binary with -psi-test-binary.
func TestChineseLoginPicker(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:9")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--language", "zh")
	waitLanguageEditorReady(t, q)
	q.write("/login\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`提\s*供\s*方`))
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`ChatGPT\s*浏\s*览\s*器\s*登\s*录`))
	q.write("\x03")
	waitLanguageScreenGone(t, q, regexp.MustCompile(`提\s*供\s*方`))
	q.write("/quit\r")
	q.finish()
}

// TestChineseLogoutEmptyStatus proves an empty credential store is reported
// in Chinese instead of English.
func TestChineseLogoutEmptyStatus(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","compaction":{"enabled":false}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"http://127.0.0.1:9/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":100000}]}}}`)
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--language", "zh")
	waitLanguageEditorReady(t, q)
	q.write("/logout\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(`没\s*有\s*可\s*移\s*除\s*的\s*已\s*存\s*凭\s*据`))
	q.write("/quit\r")
	q.finish()
}
