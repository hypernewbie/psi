package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/lockfile"
)

func TestMCPConfigEditPreservesScope(t *testing.T) {
	dir := t.TempDir()
	userDir := filepath.Join(dir, "user")
	projectDir := filepath.Join(dir, "project", ".pi")
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	userPath := writeTestFile(t, userDir, "mcp.json", `{
  "unknownSibling": {"keep": true},
  "mcpServers": {
    "demo": {"command":"user-server","toolExposure":{"*":"hidden","read_*":"direct"}},
    "other": {"command":"other-server"}
  }
}`)
	projectPath := writeTestFile(t, projectDir, "mcp.json", `{
  "mcpServers": {"demo": {"command":"project-server","toolExposure":{"read_*":"hidden","*":"direct"}}},
  "projectSibling": [3, 2, 1]
}`)
	projectBefore, err := os.ReadFile(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	userBefore, err := os.ReadFile(userPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := AddServer(context.Background(), userPath, Server{Name: "extra", Transport: TransportStdio, Command: "fixture", Args: []string{"literal arg"}}); err != nil {
		t.Fatal(err)
	}
	userAfter, err := os.ReadFile(userPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Index(string(userAfter), `"*":"hidden"`) > strings.Index(string(userAfter), `"read_*":"direct"`) {
		t.Fatalf("user toolExposure rule order changed: %s", userAfter)
	}
	if !strings.Contains(string(userAfter), `"unknownSibling":{"keep":true}`) || !strings.Contains(string(userAfter), `"other":{"command":"other-server"}`) {
		t.Fatalf("user sibling data was not preserved: %s", userAfter)
	}
	if bytesEqual, _ := sameBytes(projectPath, projectBefore); !bytesEqual {
		t.Fatal("user edit changed project file")
	}

	cfg, err := LoadConfig(userPath, projectPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := configServer(t, cfg, "demo").Command; got != "project-server" {
		t.Fatalf("effective project override = %q", got)
	}
	if err := RemoveServer(context.Background(), projectPath, "demo"); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfig(userPath, projectPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := configServer(t, cfg, "demo").Command; got != "user-server" {
		t.Fatalf("effective user definition after project removal = %q", got)
	}
	if bytesEqual, _ := sameBytes(projectPath, projectBefore); bytesEqual {
		t.Fatal("project removal did not change project file")
	}
	userFinal, err := os.ReadFile(userPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(userFinal), `"extra":{"args":["literal arg"],"command":"fixture","type":"stdio"}`) {
		t.Fatalf("added stdio definition missing: %s", userFinal)
	}
	if _, err := os.Stat(userPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(projectPath); err != nil {
		t.Fatal(err)
	}
	if len(userBefore) == 0 {
		t.Fatal("test setup did not create the user config")
	}
}

func TestMCPConfigEditFailurePreservesFile(t *testing.T) {
	t.Run("malformed target", func(t *testing.T) {
		path := writeTestFile(t, t.TempDir(), "mcp.json", `{"mcpServers":`)
		before, _ := os.ReadFile(path)
		err := AddServer(context.Background(), path, Server{Name: "new", Transport: TransportStdio, Command: "fixture"})
		if err == nil {
			t.Fatal("malformed config accepted")
		}
		assertFileBytes(t, path, before)
	})

	t.Run("duplicate unknown nested key", func(t *testing.T) {
		path := writeTestFile(t, t.TempDir(), "mcp.json", `{"unknown":{"same":1,"same":2},"mcpServers":{}}`)
		before, _ := os.ReadFile(path)
		err := AddServer(context.Background(), path, Server{Name: "new", Transport: TransportStdio, Command: "fixture"})
		if err == nil {
			t.Fatal("duplicate nested key accepted")
		}
		assertFileBytes(t, path, before)
	})

	t.Run("duplicate add", func(t *testing.T) {
		path := writeTestFile(t, t.TempDir(), "mcp.json", `{"mcpServers":{"demo":{"command":"old"}}}`)
		before, _ := os.ReadFile(path)
		err := AddServer(context.Background(), path, Server{Name: "demo", Transport: TransportStdio, Command: "new"})
		if err == nil {
			t.Fatal("duplicate add accepted")
		}
		assertFileBytes(t, path, before)
	})

	t.Run("overlapping writer lease", func(t *testing.T) {
		path := writeTestFile(t, t.TempDir(), "mcp.json", `{"mcpServers":{}}`)
		before, _ := os.ReadFile(path)
		unlock, _, err := lockfile.Acquire(context.Background(), path+".lock", lockfile.Options{})
		if err != nil {
			t.Fatal(err)
		}
		err = editServerConfigWithLockOptions(context.Background(), path, "new", []byte(`{"type":"stdio","command":"fixture","args":[]}`), false, lockfile.Options{Wait: time.Nanosecond})
		unlock()
		if err == nil || ErrorClass(err) != "busy" {
			t.Fatalf("edit error = %v, want busy lock", err)
		}
		assertFileBytes(t, path, before)
	})

	t.Run("unsafe target", func(t *testing.T) {
		dir := t.TempDir()
		target := writeTestFile(t, dir, "actual.json", `{"mcpServers":{}}`)
		link := filepath.Join(dir, "mcp.json")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		before, _ := os.ReadFile(target)
		err := AddServer(context.Background(), link, Server{Name: "new", Transport: TransportStdio, Command: "fixture"})
		if err == nil {
			t.Fatal("symlinked target accepted")
		}
		assertFileBytes(t, target, before)
	})

	t.Run("cancel before commit", func(t *testing.T) {
		path := writeTestFile(t, t.TempDir(), "mcp.json", `{"mcpServers":{}}`)
		before, _ := os.ReadFile(path)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := AddServer(ctx, path, Server{Name: "new", Transport: TransportStdio, Command: "fixture"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("edit error = %v, want context cancellation", err)
		}
		assertFileBytes(t, path, before)
	})
}

func configServer(t *testing.T, config *Config, name string) Server {
	t.Helper()
	for _, server := range config.Servers {
		if server.Name == name {
			return server
		}
	}
	t.Fatalf("server %q is missing from %+v", name, config.Servers)
	return Server{}
}

func assertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("file bytes changed on failed edit:\n got %q\nwant %q", got, want)
	}
}

func sameBytes(path string, want []byte) (bool, error) {
	got, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return string(got) == string(want), nil
}

func editServerConfigWithLockOptions(ctx context.Context, path, name string, entry []byte, remove bool, lockOptions lockfile.Options) error {
	return editServerConfigWithOptions(ctx, path, name, entry, remove, lockOptions)
}
