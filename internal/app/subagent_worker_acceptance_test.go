//go:build acceptance

package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
)

const subagentAcceptanceAuthSentinel = `{"local-openai":{"key":"synthetic-host-secret"}}`

type subagentAcceptanceDirs struct {
	home     string
	work     string
	agentDir string
	session  string
	config   string
}

func subagentAcceptanceBinary(t *testing.T) string {
	t.Helper()
	binary := rpcTestBinary()
	if binary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	absolute, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		t.Fatalf("delivered executable: %v", err)
	}
	if info.IsDir() {
		t.Fatalf("delivered executable is a directory: %s", absolute)
	}
	return absolute
}

func subagentAcceptanceSetup(t *testing.T) subagentAcceptanceDirs {
	t.Helper()
	root := t.TempDir()
	dirs := subagentAcceptanceDirs{
		home:     filepath.Join(root, "home"),
		work:     filepath.Join(root, "work"),
		agentDir: filepath.Join(root, "agent"),
		session:  filepath.Join(root, "sessions"),
		config:   filepath.Join(root, "config"),
	}
	for _, dir := range []string{dirs.home, filepath.Join(dirs.home, "tmp"), dirs.work, dirs.agentDir, dirs.session, dirs.config} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dirs.agentDir, "auth.json"), []byte(subagentAcceptanceAuthSentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dirs.home)
	t.Setenv("PI_CODING_AGENT_DIR", dirs.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", dirs.agentDir)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", dirs.session)
	t.Setenv("TMPDIR", filepath.Join(dirs.home, "tmp"))
	t.Setenv("TMP", filepath.Join(dirs.home, "tmp"))
	t.Setenv("TEMP", filepath.Join(dirs.home, "tmp"))
	t.Setenv("OPENAI_API_KEY", "synthetic-host-secret")
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-host-secret")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	return dirs
}

func subagentAcceptanceStart(t *testing.T, dirs subagentAcceptanceDirs, baseURL, id string) subagentStart {
	t.Helper()
	raw := `{"providers":{"local-openai":{"api":"openai-completions","baseUrl":"` + baseURL + `","models":[{"id":"qwen2.5-coder","contextWindow":32000,"maxTokens":4096}]}}}`
	modelsPath := filepath.Join(dirs.config, "models.json")
	if err := os.WriteFile(modelsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	models, err := config.LoadModels(modelsPath)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := models.SelectModel("local-openai", "qwen2.5-coder")
	if err != nil {
		t.Fatal(err)
	}
	startModel, err := subagentStartModelFrom("local-openai", meta, models.Providers["local-openai"])
	if err != nil {
		t.Fatalf("host model route rejected: %v", err)
	}
	// The watchdog bounds the test, not the behavior under test.
	start := subagentTestStart(baseURL, id, subagentMaxDeadline.Milliseconds())
	start.Model = startModel
	return start
}

func subagentAcceptanceAssertEmpty(t *testing.T, dirs subagentAcceptanceDirs) {
	t.Helper()
	entries, err := os.ReadDir(dirs.work)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("worker workspace gained files: %v", entries)
	}
	sessionEntries, err := os.ReadDir(dirs.session)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessionEntries) != 0 {
		t.Fatalf("worker session directory is not empty: %v", sessionEntries)
	}
	agentEntries, err := os.ReadDir(dirs.agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(agentEntries) != 1 || agentEntries[0].Name() != "auth.json" {
		t.Fatalf("worker changed agent directory: %v", agentEntries)
	}
	authData, err := os.ReadFile(filepath.Join(dirs.agentDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(authData) != subagentAcceptanceAuthSentinel {
		t.Fatal("worker changed host credentials")
	}
}

func TestSubagentCorruptProductFrame(t *testing.T) {
	binary := subagentAcceptanceBinary(t)
	dirs := subagentAcceptanceSetup(t)
	start := subagentAcceptanceStart(t, dirs, "http://127.0.0.1:1/v1", "worker-corrupt")
	valid := mustEncode(t, start)
	input := strings.Replace(string(valid), `"task":`, `"apiKey":"secret-sentinel","task":`, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "--mode", "worker")
	command.Dir = dirs.work
	command.Env = appTestEnv(dirs.home, dirs.agentDir)
	command.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	var exitErr *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("corrupt worker input exit = %v, want exit 1", err)
	}
	frames, decodeErr := decodeSubagentOutput(t, stdout.Bytes())
	if decodeErr != nil {
		t.Fatal("worker stdout was not protocol-only")
	}
	if len(frames) != 1 || frames[0].Type != subagentFrameReady {
		t.Fatalf("corrupt worker frames = %+v", frames)
	}
	if strings.Contains(stdout.String(), "secret-sentinel") || strings.Contains(stderr.String(), "secret-sentinel") {
		t.Fatal("worker echoed secret input")
	}
	subagentAcceptanceAssertEmpty(t, dirs)
}
