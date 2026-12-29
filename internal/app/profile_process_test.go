//go:build unix || windows

package app

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/testutil"
)

func runProfileProcess(t *testing.T, stderr io.Writer, args ...string) (string, *rpcLog, error) {
	t.Helper()
	binary := rpcTestBinary()
	if binary == "" {
		t.Skip("requires -psi-test-binary")
	}
	// The child reports its physical cwd. macOS TMPDIR can be a symlink.
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	agent := filepath.Join(home, "agent")
	if err := os.Mkdir(filepath.Join(home, "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, filepath.Join(agent, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m"}`)
	writeAppFile(t, filepath.Join(agent, "models.json"), `{"providers":{"anthropic":{"baseUrl":"http://127.0.0.1:1/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":100000}]}}}`)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = work
	cmd.Env = append(appTestEnv(home, agent), "USERPROFILE="+home, "APPDATA="+home)
	cmd.Stdin = strings.NewReader(`{"id":"proof","type":"get_state"}` + "\n")
	out := new(rpcLog)
	cmd.Stdout, cmd.Stderr = out, stderr
	return work, out, cmd.Run()
}

func checkProfileRPC(t *testing.T, stderr io.Writer) string {
	t.Helper()
	work, out, err := runProfileProcess(t, stderr, "--mode", "rpc", "--deny-project", "--no-session", "--no-tools")
	if err != nil {
		t.Fatalf("rpc: %v", err)
	}
	objects := out.objects(t)
	if !strings.HasSuffix(out.buf.String(), "\n") || len(objects) != 1 || objects[0]["type"] != "response" || objects[0]["id"] != "proof" || objects[0]["command"] != "get_state" || objects[0]["success"] != true {
		t.Fatalf("unexpected response: %q", out.buf.String())
	}
	return checkCaptures(t, work, expectProfile, nil)
}

func TestProfileRPC(t *testing.T) {
	var log bytes.Buffer
	dir := checkProfileRPC(t, &log)
	stderr := log.String()
	if !expectProfile {
		checkNoNotice(t, stderr)
	} else if strings.Contains(stderr, "Profiling error:") || !strings.Contains(stderr, "Profiling directory: "+strconv.Quote(dir)) {
		t.Fatalf("missing directory: %q", stderr)
	}
	log.Reset()
	work, out, err := runProfileProcess(t, &log, "--help")
	if err != nil || !strings.Contains(out.buf.String(), "Usage: psi") || strings.Contains(out.buf.String(), "/heap") != expectProfile {
		t.Fatalf("help does not match build: %v %s", err, log.String())
	}
	checkNoNotice(t, log.String())
	checkCaptures(t, work, false, nil)
	if !expectProfile {
		return
	}
	for _, tc := range []struct {
		args string
		want string
	}{
		{"mcp add", "MCP server name is required"},
		{"--mode rpc --resume", "--resume needs a terminal"},
		{"--mode rpc message", "positional messages are not supported"},
		{"", "noninteractive input"},
	} {
		log.Reset()
		work, _, err := runProfileProcess(t, &log, strings.Fields(tc.args)...)
		stderr := log.String()
		if err == nil || !strings.Contains(stderr, tc.want) {
			t.Fatalf("%s: %v %s", tc.args, err, stderr)
		}
		checkNoNotice(t, stderr)
		checkCaptures(t, work, false, nil)
	}
}

func checkNoNotice(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, "Profiling directory:") || strings.Contains(text, "Profiling error:") {
		t.Fatalf("unexpected profiling notice: %q", text)
	}
}

// Do not glob the parent path: temp directories can contain pattern characters.
func profilePaths(t *testing.T, dir, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	return paths
}

func checkCaptures(t *testing.T, work string, enabled bool, heaps []string) string {
	t.Helper()
	dirs := profilePaths(t, work, "psi-profile-")
	if (!enabled && len(dirs) != 0) || (enabled && len(dirs) != 1) {
		t.Fatalf("capture directories: %v", dirs)
	}
	if !enabled {
		return ""
	}
	dir := dirs[0]
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1+len(heaps) {
		t.Fatalf("capture files: %v %v", files, err)
	}
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range heaps {
		if filepath.Dir(path) != physical {
			t.Fatalf("wrong heap directory: %q, want %q", path, physical)
		}
		profileTool(t, "pprof", "-top", "-inuse_space", rpcTestBinary(), path)
	}
	checkTrace(t, filepath.Join(dir, "trace.out"))
	return dir
}

func checkTrace(t *testing.T, path string) {
	t.Helper()
	data := profileTool(t, "trace", "-pprof=sched", path)
	sched := filepath.Join(t.TempDir(), "sched.pprof")
	if err := os.WriteFile(sched, data, 0600); err != nil {
		t.Fatal(err)
	}
	profileTool(t, "pprof", "-top", sched)
}

func profileTool(t *testing.T, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", append([]string{"tool"}, args...)...)
	// Both tools read local files. Do not inherit the developer's profile
	// or let Go select and download another toolchain for the repository.
	home := t.TempDir()
	// Go can build trace and pprof on demand. Reuse the build cache rather
	// than recompiling the tools for each capture in a fresh home.
	cache := os.Getenv("GOCACHE")
	if cache == "" {
		if dir, err := os.UserCacheDir(); err == nil {
			cache = filepath.Join(dir, "go-build")
		}
	}
	cmd.Env = testutil.ChildEnv(home, map[string]string{
		"GOCACHE": cache, "GOENV": "off", "GOWORK": "off",
		"GOPROXY": "off", "GOTOOLCHAIN": "local",
		"TMPDIR": home, "TMP": home, "TEMP": home,
	})
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	// A scheduler profile converted from a trace has no binary mapping.
	missingMapping := len(args) == 3 && args[0] == "pprof" && filepath.Base(args[2]) == "sched.pprof" && strings.TrimSpace(stderr.String()) == "Main binary filename not available."
	if err != nil || len(data) == 0 || stderr.Len() != 0 && !missingMapping {
		t.Fatalf("go tool %v: %v: %s", args, err, stderr.String())
	}
	return data
}
