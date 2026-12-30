//go:build unix

package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

func TestTrustCommandKeepsEquivalentSavedDenial(t *testing.T) {
	for _, scope := range []string{"folder", "parent"} {
		t.Run(scope, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			reviewSettings(t, agentDir, "http://127.0.0.1:1")
			store := newProjectTrustStore(agentDir)
			// A saved path can have a trailing separator even if the current path does not.
			folder := canonicalTrustPath(work)
			path := folder + string(filepath.Separator)
			selection := "→ ✓ Do not trust"
			if scope == "parent" {
				path = filepath.Dir(folder)
				// No check mark: an inherited denial is not a local override.
				selection = "→   Do not trust"
			}
			data, err := json.Marshal(map[string]bool{path: false})
			if err != nil {
				t.Fatal(err)
			}
			writeAppFile(t, store.path, string(data))
			q := startReviewPTY(t, home, work, agentDir)
			waitLanguageEditorReady(t, q)
			q.write("/trust\r")
			q.waitScreen(selection)
			q.write("\r")
			q.wait("Saved trust decision:")
			q.write("/quit\r")
			q.finish()
			if trusted, savedPath, ok := savedTrust(t, store, work); !ok || trusted || !trustPathsEqual(savedPath, folder) {
				t.Fatalf("Enter did not save a folder denial: trusted=%v, path=%q, found=%v", trusted, savedPath, ok)
			}
		})
	}
}

func TestTrustPickerRejectsChangedFolder(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		link, command, sessionOnly bool
	}{
		{name: "replace folder"},
		{name: "redirect session-only approval", link: true, sessionOnly: true},
		{name: "redirect trust command", link: true, command: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			reviewSettings(t, agentDir, "http://127.0.0.1:1")
			folder := filepath.Join(home, "project")
			writeAppFile(t, filepath.Join(folder, ".pi", "settings.json"), `{}`)
			cwd := folder
			if tc.link {
				cwd = filepath.Join(home, "link")
				if err := os.Symlink(folder, cwd); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(home, "session.jsonl")
			writePickerSessionHeader(t, path, session.SessionHeader{
				Type: "session", Version: new(session.CurrentSessionVersion), ID: "original",
				Timestamp: "2026-01-01T00:00:00Z", Cwd: cwd,
			})
			args := []string{"--session", path, "--no-session"}
			if tc.command {
				args = append(args, "--deny-project")
			}
			q := startReviewPTY(t, home, work, agentDir, args...)
			if tc.command {
				waitLanguageEditorReady(t, q)
				q.write("/trust\r")
				q.waitScreen("Enter save")
			} else {
				q.waitScreen("Enter confirm")
				if tc.sessionOnly {
					q.write("\x1b[B\x1b[B")
					q.waitScreen("→   Trust (this session only)")
				}
			}
			if err := os.Rename(cwd, cwd+".old"); err != nil {
				t.Fatal(err)
			}
			if !tc.link {
				if err := os.Mkdir(cwd, 0o700); err != nil {
					t.Fatal(err)
				}
			} else {
				target := work
				if tc.command {
					// Keep the directory identity but change its canonical path.
					// Saving the old path would trust a future occupant.
					target = folder + ".moved"
					if err := os.Rename(folder, target); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, cwd); err != nil {
					t.Fatal(err)
				}
			}
			q.write("\r")
			q.wait("Project folder changed")
			if tc.command {
				q.write("/quit\r")
				q.finish()
			} else {
				q.finishExitCode(1)
			}
			if _, err := os.Lstat(newProjectTrustStore(agentDir).path); !os.IsNotExist(err) {
				t.Fatalf("saved trust after folder change: %v", err)
			}
		})
	}
}

func TestTrustPickerPreservesConcurrentDenial(t *testing.T) {
	for _, entry := range []string{"startup", "/trust"} {
		t.Run(entry, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			agentDir := filepath.Join(home, "agent")
			reviewSettings(t, agentDir, "http://127.0.0.1:1")
			store := newProjectTrustStore(agentDir)
			if entry == "startup" {
				writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{}`)
			} else {
				writeAppFile(t, store.path, `{}`)
			}
			q := startReviewPTY(t, home, work, agentDir, "--no-session")
			if entry == "startup" {
				q.waitScreen("Enter confirm")
			} else {
				waitLanguageEditorReady(t, q)
				q.write("/trust\r")
				q.waitScreen("Enter save")
			}
			// Another writer must be able to save while the user decides.
			if err := store.snapshotForTest(t).saveChoice(projectTrustOption{savedPath: canonicalTrustPath(work), trusted: false}, "en"); err != nil {
				t.Fatal(err)
			}
			q.write("\r")
			q.wait("Cannot save trust")
			if entry == "startup" {
				q.finishExitCode(1)
			} else {
				q.write("/quit\r")
				q.finish()
			}
			if trusted, _, ok := savedTrust(t, store, work); !ok || trusted {
				t.Fatal("stale approval overwrote the concurrent denial")
			}
		})
	}
}

func TestTrustCommandRejectsInvalidStore(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	writeAppFile(t, filepath.Join(agentDir, "trust.json"), `{`)
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--language", "zh")
	waitLanguageEditorReady(t, q)
	q.write("/trust\r")
	q.wait("无法读取 trust.json")
	q.write("/quit\r")
	q.finish()
}

func TestActualTrustCommandSavesDecision(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	writeAppFile(t, filepath.Join(work, ".pi", "settings.json"), `{}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project")
	waitLanguageEditorReady(t, q)
	q.write("/trust\r")
	q.waitScreen("Enter save")
	q.write("\r")
	q.wait("Saved trust decision: trusted")
	store := newProjectTrustStore(agentDir)
	if trusted, _, ok := savedTrust(t, store, work); !ok || !trusted {
		t.Fatalf("saved trust decision = %v, %v", trusted, ok)
	}

	// /trust offers only persistent choices: folder, parent, then denial.
	q.write("/trust\r")
	q.wait("Project trust")
	q.write("\x1b[B\x1b[B\r")
	q.wait("Saved trust decision:")
	q.write("/quit\r")
	q.finish()
	if trusted, _, ok := savedTrust(t, store, work); !ok || trusted {
		t.Fatalf("second save did not replace trust with denial: trusted=%v, found=%v", trusted, ok)
	}
}
