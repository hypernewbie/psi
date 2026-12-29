package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hypernewbie/psi/internal/fileutil"
	"github.com/hypernewbie/psi/internal/lockfile"
	"github.com/hypernewbie/psi/internal/secretmem"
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
	assertFileBytes(t, projectPath, projectBefore)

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
	assertFileBytes(t, userPath, userAfter)
	if got := configServer(t, cfg, "extra"); got.Command != "fixture" || len(got.Args) != 1 || got.Args[0] != "literal arg" {
		t.Fatalf("added stdio definition = %+v", got)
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

	t.Run("colliding partial project entry", func(t *testing.T) {
		// An overlay can be valid only after merging with its user entry.
		const before = `{"mcpServers":{"local-api":{"enabled":false}}}`
		path := writeTestFile(t, t.TempDir(), "mcp.json", before)
		err := AddServer(t.Context(), path, Server{Name: "local_api", Transport: TransportStdio, Command: "fixture"})
		if ErrorClass(err) != "collision" {
			t.Fatalf("colliding add returned %v, want collision", err)
		}
		assertFileBytes(t, path, []byte(before))
	})

	t.Run("overlapping writer lease", func(t *testing.T) {
		path := writeTestFile(t, t.TempDir(), "mcp.json", `{"mcpServers":{}}`)
		before, _ := os.ReadFile(path)
		unlock, _, err := lockfile.Acquire(context.Background(), path+".lock", lockfile.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		entry, err := editableServerEntry(Server{Name: "new", Transport: TransportStdio, Command: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			// Advance the lease wait on the fake clock only after an attempt
			// to take the directory held by the competing writer.
			err := editServerConfigWithOptions(t.Context(), path, "new", entry, false, lockfile.Options{Wait: time.Millisecond})
			if ErrorClass(err) != "busy" {
				t.Fatalf("edit error = %v, want busy lock", err)
			}
		})
		assertFileBytes(t, path, before)
	})

	t.Run("unsafe target", func(t *testing.T) {
		dir := t.TempDir()
		target := writeTestFile(t, dir, "actual.json", `{"mcpServers":{"fixture":{"command":"fixture"}}}`)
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
		if names, err := ConfigServerNames(link); err == nil || len(names) != 0 {
			t.Fatalf("removal picker read a symlinked file: names=%v err=%v", names, err)
		}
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

func TestMCPConfigEditLeaseLossCleanup(t *testing.T) {
	scenarios := []string{"owned", "swap", "parentSwap"}
	if runtime.GOOS != "windows" { // Windows can require a privilege to create symlinks.
		scenarios = append(scenarios, "symlink")
	}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "config")
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			const original = `{"mcpServers":{}}`
			path := writeTestFile(t, parent, "mcp.json", original)
			parentInfo, err := fileutil.SnapshotDir(parent)
			if err != nil {
				t.Fatal(err)
			}
			before, err := readEditTarget(path, true)
			if err != nil || before.info == nil {
				t.Fatalf("read original config: %v", err)
			}
			defer secretmem.Wipe(before.data)

			output := []byte(`{"mcpServers":{"new":{"command":"fixture"}}}`)
			replacement := []byte("unrelated file")
			movedParent := filepath.Join(root, "moved-config")
			movedStage := filepath.Join(parent, "moved-stage")
			var stage string
			var leaseRefused bool
			stageAccess := func(file *os.File, _ os.FileInfo, prepare bool) error {
				if !prepare {
					stage = file.Name()
				}
				return nil
			}
			valid := func() bool {
				if stage == "" {
					return true
				}
				// The writer has closed the stage before its final lease check.
				switch scenario {
				case "swap", "symlink":
					if err := os.Rename(stage, movedStage); err != nil {
						t.Fatal(err)
					}
					if scenario == "symlink" {
						// Following this link would match the original stage identity.
						if err := os.Symlink(movedStage, stage); err != nil {
							t.Fatal(err)
						}
					} else if err := os.WriteFile(stage, replacement, 0o600); err != nil {
						t.Fatal(err)
					}
				case "parentSwap":
					if err := os.Rename(parent, movedParent); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(parent, 0o700); err != nil {
						t.Fatal(err)
					}
					// Keep the stage identity but put it under a different parent.
					if err := os.Rename(filepath.Join(movedParent, filepath.Base(stage)), stage); err != nil {
						t.Fatal(err)
					}
				}
				leaseRefused = true
				return false
			}
			err = writeEditedConfigWithStage(path, parent, parentInfo, before, output, valid, stageAccess, os.Rename)
			if !leaseRefused || ErrorClass(err) != "lock" {
				t.Fatalf("write returned %v, want final lease refusal", err)
			}
			if scenario == "parentSwap" {
				assertFileBytes(t, filepath.Join(movedParent, filepath.Base(path)), []byte(original))
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("config unexpectedly present in replacement parent: %v", err)
				}
				assertFileBytes(t, stage, output)
				return
			}
			assertFileBytes(t, path, []byte(original))
			switch scenario {
			case "swap":
				assertFileBytes(t, movedStage, output)
				assertFileBytes(t, stage, replacement)
			case "symlink":
				assertFileBytes(t, movedStage, output)
				if target, err := os.Readlink(stage); err != nil || target != movedStage {
					t.Fatalf("replacement link changed: target %q, error %v", target, err)
				}
			case "owned":
				if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("owned stage was not removed: %v", err)
				}
			}
		})
	}
}

func TestMCPConfigEditReleasesStageAfterRename(t *testing.T) {
	parent := t.TempDir()
	parentInfo, err := fileutil.SnapshotDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "mcp.json")
	output := []byte(`{"mcpServers":{}}`)
	var stage string
	replace := func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
		// Another writer reuses the name after publication. A hard link
		// matches both snapshots, but the editor no longer owns this entry.
		stage = from
		if err := os.Link(to, stage); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	if err := writeEditedConfigWithStage(path, parent, parentInfo, configEditTarget{}, output, func() bool { return true }, nil, replace); err != nil {
		t.Fatal(err)
	}
	assertFileBytes(t, path, output)
	assertFileBytes(t, stage, output)
}

func TestMCPConfigEditLostRenameReply(t *testing.T) {
	parent := t.TempDir()
	parentInfo, err := fileutil.SnapshotDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "mcp.json")
	output := []byte(`{"mcpServers":{}}`)
	replacement := []byte("unrelated file")
	var stage string
	replace := func(from, to string) error {
		if stage != "" {
			t.Fatal("retried a rename with an unknown outcome")
		}
		// A remote filesystem applied the move, but the reply was lost.
		// Another writer reused the stage name before the timeout surfaced.
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
		stage = from
		if err := os.WriteFile(stage, replacement, 0o600); err != nil {
			t.Fatal(err)
		}
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: context.DeadlineExceeded}
	}
	err = writeEditedConfigWithStage(path, parent, parentInfo, configEditTarget{}, output, func() bool { return true }, nil, replace)
	if ErrorClass(err) != "io" || err.Error() != "cannot replace MCP config" {
		t.Fatalf("write returned %v, want a path-free replacement error", err)
	}
	assertFileBytes(t, path, output)
	assertFileBytes(t, stage, replacement)
}

func TestMCPConfigEditReplacedParent(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "config")
	moved := filepath.Join(root, "moved-config")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	parentInfo, err := fileutil.SnapshotDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	// Do not compare parentInfo until the writer sees the replacement.
	if err := os.Rename(parent, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(parent, "mcp.json")
	err = writeEditedConfig(path, parent, parentInfo, configEditTarget{}, []byte(`{"mcpServers":{}}`), func() bool { return true })
	if ErrorClass(err) != "io" || err.Error() != "MCP config directory changed; refusing to write" {
		t.Errorf("write returned %v, want directory replacement refusal", err)
	}
	for _, dir := range []string{parent, moved} {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Errorf("directory %s must remain empty, got %v, %v", dir, entries, err)
		}
	}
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
		t.Fatalf("file bytes changed:\n got %q\nwant %q", got, want)
	}
}
