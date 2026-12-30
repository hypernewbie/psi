package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
)

func (s *projectTrustStore) snapshotForTest(t *testing.T) trustSnapshot {
	t.Helper()
	before, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	return before
}

func approvedProject(t *testing.T, cwd string) projectTrustDecision {
	t.Helper()
	folder, err := snapshotTrustFolder(cwd, config.LanguageEnglish)
	if err != nil {
		t.Fatal(err)
	}
	return projectTrustDecision{approved: &folder}
}

func savedTrust(t *testing.T, store *projectTrustStore, cwd string) (bool, string, bool) {
	t.Helper()
	return findNearestTrustEntry(store.snapshotForTest(t).decisions, canonicalTrustPath(cwd))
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
	work := canonicalTrustPath(t.TempDir())
	nested := filepath.Join(work, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := savedTrust(t, store, work); ok {
		t.Fatal("empty store returned a decision")
	}
	trusted := true
	if err := store.snapshotForTest(t).setMany([]projectTrustUpdate{{path: work, decision: &trusted}}); err != nil {
		t.Fatal(err)
	}
	if decision, _, ok := savedTrust(t, store, work); !ok || !decision {
		t.Fatalf("stored decision = %v, %v", decision, ok)
	}
	if decision, _, ok := savedTrust(t, store, nested); !ok || !decision {
		t.Fatalf("ancestor decision = %v, %v", decision, ok)
	}
	untrusted := false
	if err := store.snapshotForTest(t).setMany([]projectTrustUpdate{{path: work, decision: &untrusted}}); err != nil {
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
	if err := store.snapshotForTest(t).setMany([]projectTrustUpdate{{path: work, decision: nil}}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := savedTrust(t, store, work); ok {
		t.Fatal("removed decision was returned")
	}
}

func TestTrustSavePreservesConcurrentChanges(t *testing.T) {
	const original = `{"other":true}`
	const denied = `{"other":false}`
	for _, tc := range []struct {
		name, before, after string
		moveOriginal        bool
	}{
		{"create", "", denied, false},
		{"edit", original, denied, false},
		{"malformed edit", original, "{\"bad\xff\":true}", false},
		{"replace with identical bytes", original, original, true},
		{"delete", original, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newProjectTrustStore(t.TempDir())
			if tc.before != "" {
				writeAppFile(t, store.path, tc.before)
			}
			lock, err := acquireTrustLock(store.path + ".lock")
			if err != nil {
				t.Fatal(err)
			}
			defer lock.release()
			before := store.snapshotForTest(t)
			// Model an external editor that does not take the lock. Keep the
			// old file on replacement so the file system cannot reuse its ID.
			if tc.moveOriginal {
				if err := os.Rename(store.path, store.path+".old"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.after != "" {
				writeAppFile(t, store.path, tc.after)
			}
			trusted := true
			updates := []projectTrustUpdate{{path: t.TempDir(), decision: &trusted}}
			if err := before.write(updates, lock); !errors.Is(err, errTrustStoreChanged) {
				t.Errorf("wanted a concurrent change error, got %v", err)
			}
			// These conflicts are detected after staging. A failed save
			// must not leave a second copy of the decisions behind.
			entries, err := os.ReadDir(filepath.Dir(store.path))
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".psi-trust-") {
					t.Errorf("aborted save left stage %q", entry.Name())
				}
			}
			got, err := os.ReadFile(store.path)
			if tc.after == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("expected the store to remain absent, got %q, %v", got, err)
				}
				return
			}
			if err != nil || string(got) != tc.after {
				t.Fatalf("intervening store changed: %q, %v", got, err)
			}
		})
	}
}

func TestTrustSaveDoesNotStageInReplacementDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	store := newProjectTrustStore(dir)
	writeAppFile(t, store.path, `{"other":false}`)
	before := store.snapshotForTest(t)
	lock, err := acquireTrustLock(store.path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	// A directory replacement moves both the original store and its lock.
	// Cleanup must not need to remove files in the new, unowned directory.
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := before.write([]projectTrustUpdate{{path: t.TempDir()}}, lock); err == nil {
		t.Error("saved after the agent directory changed")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("replacement directory should be empty: %v, %v", entries, err)
	}
}

func TestTrustSavePreservesOtherWriterFiles(t *testing.T) {
	store := newProjectTrustStore(t.TempDir())
	// An existing empty store is an update, not a first save.
	writeAppFile(t, store.path, `{}`)
	otherStage := store.path + ".tmp"
	writeAppFile(t, otherStage, "pending")
	work := canonicalTrustPath(t.TempDir())
	if err := store.snapshotForTest(t).saveChoice(projectTrustOption{savedPath: work, trusted: true}, "en"); err != nil {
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
	before := store.snapshotForTest(t)
	// Simulate a stale-lock handoff without waiting for a real timeout.
	if err := os.Rename(lockPath, lockPath+".old"); err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, lockPath, "new owner")
	if err := before.write([]projectTrustUpdate{{path: work, decision: nil}}, lock); err == nil {
		t.Error("old owner replaced saved decisions after losing its lock")
	}
	lock.release()
	if trusted, _, found := savedTrust(t, store, work); !found || !trusted {
		t.Error("aborted save lost the existing decision")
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
	if len(options) != 5 || options[1].label != "Trust parent folder ("+consentPath(parent)+")" || options[3].label != "Do not trust" {
		t.Fatalf("unexpected startup choices: %+v", options)
	}
	trustParent, deny := options[1], options[3]
	if err := store.snapshotForTest(t).saveChoice(deny, "en"); err != nil {
		t.Fatal(err)
	}
	if trusted, path, ok := savedTrust(t, store, work); !ok || trusted || !trustPathsEqual(path, work) {
		t.Fatalf("expected a local denial before trusting the parent: trusted=%v, path=%q, found=%v", trusted, path, ok)
	}
	if err := store.snapshotForTest(t).saveChoice(trustParent, "en"); err != nil {
		t.Fatal(err)
	}
	if trusted, path, ok := savedTrust(t, store, work); !ok || !trusted || !trustPathsEqual(path, parent) {
		t.Fatalf("want inherited trust from %q, got trusted=%v, path=%q, found=%v", parent, trusted, path, ok)
	}
}

func TestUnresolvedFolderCannotInheritTrust(t *testing.T) {
	parent, agentDir := canonicalTrustPath(t.TempDir()), t.TempDir()
	store := newProjectTrustStore(agentDir)
	if err := store.snapshotForTest(t).saveChoice(projectTrustOption{savedPath: parent, trusted: true}, "en"); err != nil {
		t.Fatal(err)
	}
	// Simulate a workspace disappearing after the session directory check.
	cwd := filepath.Join(parent, "missing")
	user := config.Settings{Language: config.LanguageChinese}
	for _, opts := range []Options{{}, {AllowProj: true}} {
		decision, err := resolveProjectTrust(opts, cwd, agentDir, user, nil, nil)
		if err == nil || decision.allowsResources() || !strings.Contains(err.Error(), "项目文件夹") {
			t.Errorf("unresolved folder with --approve=%v: decision=%v err=%v", opts.AllowProj, decision, err)
		}
	}
	if denied, err := resolveProjectTrust(Options{DenyProj: true}, cwd, agentDir, user, nil, nil); err != nil || denied.allowsResources() {
		t.Errorf("explicit denial should not need a folder lookup: %v, %v", denied, err)
	}
}

func TestTrustConflictAtNearestFolder(t *testing.T) {
	agentDir := t.TempDir()
	store := newProjectTrustStore(agentDir)
	folder := canonicalTrustPath(t.TempDir())
	child := filepath.Join(folder, "child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	// The shorter spelling sorts first. It must not hide a denial for
	// the same folder, even when the project inherits that decision.
	raw, err := json.Marshal(map[string]bool{folder: true, folder + string(filepath.Separator): false})
	if err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, store.path, string(raw))
	for _, cwd := range []string{folder, child} {
		decision, err := resolveProjectTrust(Options{}, cwd, agentDir, config.Settings{DefaultProjectTrust: "always"}, nil, nil)
		if err != nil || decision.allowsResources() || decision.skipped {
			t.Errorf("conflicting decisions: got %v, %v; want denial", decision, err)
		}
	}
	// A nearer, explicit decision still overrides the parent.
	if err := store.snapshotForTest(t).saveChoice(projectTrustOption{savedPath: child, trusted: true}, "en"); err != nil {
		t.Fatal(err)
	}
	if trusted, path, ok := savedTrust(t, store, child); !ok || !trusted || !trustPathsEqual(path, child) {
		t.Error("conflicting ancestor decisions overrode the child approval")
	}
}

func TestTrustStoreRequiresLosslessPaths(t *testing.T) {
	store := newProjectTrustStore(t.TempDir())
	work := canonicalTrustPath(t.TempDir())
	// JSON replaces malformed UTF-8 with the Unicode replacement character.
	// Never change a decision for a real folder containing that character.
	valid := filepath.Join(work, "项目\uFFFD")
	if err := os.Mkdir(valid, 0o700); err != nil {
		t.Fatal(err)
	}
	denied := false
	if err := store.snapshotForTest(t).setMany([]projectTrustUpdate{{path: valid, decision: &denied}}); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(work, "项目\xff")
	allow := projectTrustOptions(invalid, config.LanguageChinese, false)[0]
	if err := store.snapshotForTest(t).saveChoice(allow, config.LanguageChinese); err == nil || !strings.Contains(err.Error(), "无法保存信任决定") {
		t.Errorf("expected a Chinese save error for a non-UTF-8 folder, got %v", err)
	}
	if trusted, _, found := savedTrust(t, store, valid); !found || trusted {
		t.Fatal("lost the saved denial for the valid Unicode folder")
	}
	// A UTF-8 BOM and a valid surrogate pair (U+20000, a CJK ideograph)
	// must still round-trip through a save for another folder.
	writeAppFile(t, store.path, "\uFEFF"+`{"\ud840\udc00":false,"unset":null}`)
	if err := store.snapshotForTest(t).setMany([]projectTrustUpdate{{path: work, decision: &denied}}); err != nil {
		t.Fatal(err)
	}
	data := store.snapshotForTest(t).decisions
	unset, found := data["unset"]
	if !found || unset != nil || data["\U00020000"] == nil || *data["\U00020000"] {
		t.Fatalf("save lost a valid escaped denial or null entry: %v", data)
	}
}

func TestBrokenTrustLinkIsNotAnEmptyStore(t *testing.T) {
	work, agentDir := t.TempDir(), t.TempDir()
	store := newProjectTrustStore(agentDir)
	before := store.snapshotForTest(t)
	target := filepath.Join(agentDir, "unavailable.json")
	if err := os.Symlink(target, store.path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	user := config.Settings{DefaultProjectTrust: "always", Language: config.LanguageChinese}
	decision, err := resolveProjectTrust(Options{}, work, agentDir, user, nil, nil)
	if err == nil || decision.allowsResources() || !strings.Contains(err.Error(), "无法读取 trust.json") {
		t.Errorf("broken trust link: decision=%v, err=%v", decision, err)
	}
	if err := before.saveChoice(projectTrustOption{savedPath: work, trusted: true}, "en"); err == nil {
		t.Error("saved over an unavailable trust store")
	}
	if got, err := os.Readlink(store.path); err != nil || got != target {
		t.Fatalf("save changed the trust link: got %q, %v; want %q", got, err, target)
	}
}

func TestInvalidTrustStoreStopsProjectLoading(t *testing.T) {
	work, agentDir := t.TempDir(), t.TempDir()
	store := newProjectTrustStore(agentDir)
	for _, raw := range []string{
		`null`, `{"folder":"false"}`, `{"unfinished":`, "{\"bad\xff\":true}", `{} {"second":false}`,
		// A lone surrogate must not become a decision for a folder named
		// with the replacement character. Escapes can also hide duplicate keys.
		`{"项目\ud800":true}`, `{"项目":false,"\u9879目":true}`,
	} {
		writeAppFile(t, store.path, raw)
		decision, err := resolveProjectTrust(Options{}, work, agentDir, config.Settings{DefaultProjectTrust: "always"}, nil, nil)
		if err == nil || decision.allowsResources() || !strings.Contains(err.Error(), "trust.json") {
			t.Errorf("invalid store %q: decision=%v, err=%v", raw, decision, err)
		}
	}
	// Explicit overrides must still work without reading a damaged store.
	if got, err := resolveProjectTrust(Options{DenyProj: true}, work, agentDir, config.Settings{}, nil, nil); err != nil || got.allowsResources() {
		t.Errorf("explicit denial with invalid store: %v, %v", got, err)
	}
	if got, err := resolveProjectTrust(Options{AllowProj: true}, work, agentDir, config.Settings{}, nil, nil); err != nil || !got.allowsResources() {
		t.Errorf("explicit approval with invalid store: %v, %v", got, err)
	}
}

// The startup decision follows pi: an override wins, then the stored
// decision, then the defaultProjectTrust setting, then no trust without a
// prompt.
func TestResolveProjectTrustOrder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	agentDir := filepath.Join(home, "agent")
	work := canonicalTrustPath(t.TempDir())
	if err := os.MkdirAll(filepath.Join(work, ".pi", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	ask := config.Settings{DefaultProjectTrust: "ask"}
	always := config.Settings{DefaultProjectTrust: "always"}
	never := config.Settings{DefaultProjectTrust: "never"}
	if trusted, err := resolveProjectTrust(Options{}, work, agentDir, ask, nil, nil); err != nil || trusted.allowsResources() || trusted.skipped {
		t.Fatalf("undecided folder = %v, %v", trusted, err)
	}
	if trusted, err := resolveProjectTrust(Options{AllowProj: true}, work, agentDir, never, nil, nil); err != nil || !trusted.allowsResources() {
		t.Fatalf("approved folder = %v, %v", trusted, err)
	}
	if trusted, err := resolveProjectTrust(Options{DenyProj: true}, work, agentDir, always, nil, nil); err != nil || trusted.allowsResources() {
		t.Fatalf("denied folder = %v, %v", trusted, err)
	}
	if trusted, err := resolveProjectTrust(Options{}, work, agentDir, always, nil, nil); err != nil || !trusted.allowsResources() {
		t.Fatalf("always setting = %v, %v", trusted, err)
	}
	if trusted, err := resolveProjectTrust(Options{}, work, agentDir, never, nil, nil); err != nil || trusted.allowsResources() || trusted.skipped {
		t.Fatalf("never setting = %v, %v", trusted, err)
	}
	store := newProjectTrustStore(agentDir)
	trusted := true
	if err := store.snapshotForTest(t).setMany([]projectTrustUpdate{{path: work, decision: &trusted}}); err != nil {
		t.Fatal(err)
	}
	if decision, err := resolveProjectTrust(Options{}, work, agentDir, never, nil, nil); err != nil || !decision.allowsResources() {
		t.Fatalf("stored decision = %v, %v", decision, err)
	}
	plain := t.TempDir()
	if decision, err := resolveProjectTrust(Options{}, plain, agentDir, never, nil, nil); err != nil || !decision.skipped || decision.allowsResources() {
		t.Fatalf("folder without project resources = %v, %v", decision, err)
	}
}
