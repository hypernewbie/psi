//go:build unix

package app

import (
	"encoding/json"
	"path/filepath"
	"testing"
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
	q.wait("Project trust")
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
