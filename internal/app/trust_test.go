package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
)

func savedTrust(t *testing.T, store *projectTrustStore, cwd string) (bool, string, bool) {
	t.Helper()
	data, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	return findNearestTrustEntryWithPath(data, cwd)
}

// Pi asks about a folder with trust-requiring project resources. The user
// skills directory in the home directory is a user resource and never asks.
func TestHasTrustRequiringProjectResources(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()

	if hasTrustRequiringProjectResources(work) {
		t.Fatal("plain folder asked for trust")
	}
	if hasTrustRequiringProjectResources(home) {
		t.Fatal("home folder with user skills asked for trust")
	}
	for _, name := range trustRequiringProjectResources {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".pi", name), 0o755); err != nil {
			t.Fatal(err)
		}
		if !hasTrustRequiringProjectResources(dir) {
			t.Fatalf("%s did not ask for trust", name)
		}
	}
	packages := t.TempDir()
	if err := os.MkdirAll(filepath.Join(packages, ".pi", "packages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if hasTrustRequiringProjectResources(packages) {
		t.Fatal("project packages are not a trust-requiring resource")
	}
	project := filepath.Join(work, "project")
	if err := os.MkdirAll(filepath.Join(project, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !hasTrustRequiringProjectResources(project) {
		t.Fatal("project skills did not ask for trust")
	}
	nested := filepath.Join(project, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if !hasTrustRequiringProjectResources(nested) {
		t.Fatal("ancestor project skills did not ask for trust")
	}
}

// The decision for a folder is stored once and the nearest ancestor entry
// decides, like pi's trust store.
func TestProjectTrustStoreRemembersDecision(t *testing.T) {
	agentDir := filepath.Join(t.TempDir(), "agent")
	store := newProjectTrustStore(agentDir)
	work := t.TempDir()
	nested := filepath.Join(work, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := savedTrust(t, store, work); ok {
		t.Fatal("empty store returned a decision")
	}
	trusted := true
	if err := store.setMany([]projectTrustUpdate{{path: work, decision: &trusted}}); err != nil {
		t.Fatal(err)
	}
	if decision, _, ok := savedTrust(t, store, work); !ok || !decision {
		t.Fatalf("stored decision = %v, %v", decision, ok)
	}
	if decision, _, ok := savedTrust(t, store, nested); !ok || !decision {
		t.Fatalf("ancestor decision = %v, %v", decision, ok)
	}
	untrusted := false
	if err := store.setMany([]projectTrustUpdate{{path: work, decision: &untrusted}}); err != nil {
		t.Fatal(err)
	}
	if decision, _, ok := savedTrust(t, store, work); !ok || decision {
		t.Fatalf("replaced decision = %v, %v", decision, ok)
	}
	raw, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "}\n") {
		t.Fatalf("trust store format: %q", raw)
	}
	if !strings.Contains(string(raw), "\n  \"") {
		t.Fatalf("trust store is not indented: %q", raw)
	}
	// A null decision removes the entry for the path.
	if err := store.setMany([]projectTrustUpdate{{path: work, decision: nil}}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := savedTrust(t, store, work); ok {
		t.Fatal("removed decision was returned")
	}
}

func TestTrustSavePreservesOtherWriterFiles(t *testing.T) {
	store := newProjectTrustStore(t.TempDir())
	otherStage := store.path + ".tmp"
	writeAppFile(t, otherStage, "pending")
	work := t.TempDir()
	if err := store.setMany(projectTrustOptions(work, "en", false)[0].updates); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(otherStage); err != nil || string(raw) != "pending" {
		t.Errorf("save disturbed another stage: %q, %v", raw, err)
	}

	lockPath := store.path + ".lock"
	lock, err := acquireTrustLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a stale-lock handoff without waiting for a real timeout.
	if err := os.Rename(lockPath, lockPath+".old"); err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, lockPath, "new owner")
	if err := store.write(map[string]*bool{}, lock); err == nil {
		t.Error("old owner replaced saved decisions after losing its lock")
	}
	lock.release()
	if trusted, _, found := savedTrust(t, store, work); !found || !trusted {
		t.Error("aborted save lost the existing decision")
	}
	entries, err := os.ReadDir(filepath.Dir(store.path))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".psi-trust-") {
			t.Errorf("aborted save left stage %q", entry.Name())
		}
	}
	if raw, err := os.ReadFile(lockPath); err != nil || string(raw) != "new owner" {
		t.Fatalf("old owner removed the replacement lock: %q, %v", raw, err)
	}
}

// Trusting the parent folder stores the parent decision and drops the
// decision for the folder itself.
func TestProjectTrustParentFolderDecision(t *testing.T) {
	agentDir := filepath.Join(t.TempDir(), "agent")
	store := newProjectTrustStore(agentDir)
	work := canonicalTrustPath(t.TempDir())
	parent := filepath.Dir(work)
	options := projectTrustOptions(work, "en", true)
	labels := []string{"Trust", "Trust parent folder (" + parent + ")", "Trust (this session only)", "Do not trust", "Do not trust (this session only)"}
	if len(options) != len(labels) {
		t.Fatalf("trust options = %+v", options)
	}
	for i, option := range options {
		if option.label != labels[i] {
			t.Fatalf("option %d = %q, want %q", i, option.label, labels[i])
		}
	}
	denied := false
	if err := store.setMany([]projectTrustUpdate{{path: work, decision: &denied}}); err != nil {
		t.Fatal(err)
	}
	if err := store.setMany(options[1].updates); err != nil {
		t.Fatal(err)
	}
	if trusted, path, ok := savedTrust(t, store, work); !ok || !trusted || !trustPathsEqual(path, parent) {
		t.Fatalf("want inherited trust from %q, got trusted=%v, path=%q, found=%v", parent, trusted, path, ok)
	}
}

func TestTrustStoreRequiresLosslessPaths(t *testing.T) {
	store := newProjectTrustStore(t.TempDir())
	work := t.TempDir()
	// JSON replaces malformed UTF-8 with the Unicode replacement character.
	// Never change a decision for a real folder containing that character.
	valid := filepath.Join(work, "项目\uFFFD")
	if err := os.Mkdir(valid, 0o700); err != nil {
		t.Fatal(err)
	}
	denied := false
	if err := store.setMany([]projectTrustUpdate{{path: valid, decision: &denied}}); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(work, "项目\xff")
	allow := projectTrustOptions(invalid, config.LanguageChinese, false)[0]
	if err := store.saveChoice(allow, config.LanguageChinese); err == nil || !strings.Contains(err.Error(), "无法保存信任决定") {
		t.Errorf("expected a Chinese save error for a non-UTF-8 folder, got %v", err)
	}
	if trusted, _, found := savedTrust(t, store, valid); !found || trusted {
		t.Fatal("lost the saved denial for the valid Unicode folder")
	}
}

func TestInvalidTrustStoreStopsProjectLoading(t *testing.T) {
	work, agentDir := t.TempDir(), t.TempDir()
	store := newProjectTrustStore(agentDir)
	for _, raw := range []string{`{"unfinished":`, "{\"bad\xff\":true}", `{} {"second":false}`} {
		writeAppFile(t, store.path, raw)
		decision, err := resolveProjectTrust(Options{}, work, agentDir, config.Settings{DefaultProjectTrust: "always"}, nil, nil)
		if err == nil || decision.allowsResources() || !strings.Contains(err.Error(), "trust.json") {
			t.Errorf("invalid store %q: decision=%v, err=%v", raw, decision, err)
		}
		// The store can change between opening the picker and saving.
		if err := store.setMany(projectTrustOptions(work, "en", false)[0].updates); err == nil {
			t.Error("saved trust over an invalid store")
		}
		if after, err := os.ReadFile(store.path); err != nil || string(after) != raw {
			t.Fatalf("failed save changed invalid store: got %q, %v; want %q", after, err, raw)
		}
	}
}

// The startup decision follows pi: an override wins, then the stored
// decision, then the defaultProjectTrust setting, then no trust without a
// prompt.
func TestResolveProjectTrustOrder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	agentDir := filepath.Join(home, "agent")
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, ".pi", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	ask := config.Settings{DefaultProjectTrust: "ask"}
	always := config.Settings{DefaultProjectTrust: "always"}
	never := config.Settings{DefaultProjectTrust: "never"}
	if trusted, err := resolveProjectTrust(Options{}, work, agentDir, ask, nil, nil); err != nil || trusted != projectUntrusted {
		t.Fatalf("undecided folder = %v, %v", trusted, err)
	}
	if trusted, err := resolveProjectTrust(Options{AllowProj: true}, work, agentDir, never, nil, nil); err != nil || trusted != projectTrusted {
		t.Fatalf("approved folder = %v, %v", trusted, err)
	}
	if trusted, err := resolveProjectTrust(Options{DenyProj: true}, work, agentDir, always, nil, nil); err != nil || trusted != projectUntrusted {
		t.Fatalf("denied folder = %v, %v", trusted, err)
	}
	if trusted, err := resolveProjectTrust(Options{}, work, agentDir, always, nil, nil); err != nil || trusted != projectTrusted {
		t.Fatalf("always setting = %v, %v", trusted, err)
	}
	if trusted, err := resolveProjectTrust(Options{}, work, agentDir, never, nil, nil); err != nil || trusted != projectUntrusted {
		t.Fatalf("never setting = %v, %v", trusted, err)
	}
	store := newProjectTrustStore(agentDir)
	trusted := true
	if err := store.setMany([]projectTrustUpdate{{path: work, decision: &trusted}}); err != nil {
		t.Fatal(err)
	}
	if decision, err := resolveProjectTrust(Options{}, work, agentDir, never, nil, nil); err != nil || decision != projectTrusted {
		t.Fatalf("stored decision = %v, %v", decision, err)
	}
	plain := t.TempDir()
	if decision, err := resolveProjectTrust(Options{}, plain, agentDir, never, nil, nil); err != nil || decision != projectPromptSkipped {
		t.Fatalf("folder without project resources = %v, %v", decision, err)
	}
}
