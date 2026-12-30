package app

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/fileutil"
	"github.com/hypernewbie/psi/internal/terminal"
)

// Project trust follows pi's project-trust contract:
//
//   - Project resource checks use pi's list of protected paths.
//   - The decision for a folder is stored in <agentDir>/trust.json and the
//     nearest ancestor entry decides, so a folder is asked about once.
//   - The startup prompt offers pi's option set, and only saved options
//     write to the trust store.
//
// A folder with no protected resources skips the prompt only when discovery
// can establish their absence. User skills in the home directory never need trust.

// trustRequiringProjectResources lists the project entries that trust gates.
// It mirrors pi's TRUST_REQUIRING_PROJECT_CONFIG_RESOURCES.
var trustRequiringProjectResources = []string{
	"settings.json",
	"mcp.json",
	"extensions",
	"skills",
	"prompts",
	"themes",
	"SYSTEM.md",
	"APPEND_SYSTEM.md",
}

// hasTrustRequiringProjectResources reports whether cwd may hold project-local
// resources that trust gates: trust-requiring entries under cwd/.pi, or
// .agents/skills in cwd or one of its ancestors. The user/global
// ~/.agents/skills directory is always a trusted user resource and is
// ignored here, even when cwd is $HOME.
func hasTrustRequiringProjectResources(cwd string) bool {
	home := os.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	userAgentsSkills := filepath.Join(canonicalTrustPath(home), ".agents", "skills")
	current := canonicalTrustPath(cwd)
	// A transient lookup failure must not let a later read bypass consent.
	for _, name := range trustRequiringProjectResources {
		if _, err := os.Stat(filepath.Join(current, ".pi", name)); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	for {
		agentsSkills := filepath.Join(current, ".agents", "skills")
		if !trustPathsEqual(agentsSkills, userAgentsSkills) {
			if _, err := os.Stat(agentsSkills); !errors.Is(err, os.ErrNotExist) {
				return true
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false
		}
		current = parent
	}
}

// Resource discovery and MCP preferences can use a best-effort path for a
// missing entry. Never use this fallback to grant or save project trust.
func canonicalTrustPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

// A trust decision belongs to the resolved folder, not to a symlink that
// can be redirected while the picker is open. Track identity as well as the
// path so a different directory at the same path cannot inherit the answer.
type trustFolder struct {
	cwd, path string
	info      os.FileInfo
}

func snapshotTrustFolder(cwd, language string) (trustFolder, error) {
	path, err := filepath.Abs(cwd)
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	var info os.FileInfo
	if err == nil {
		info, err = fileutil.SnapshotDir(path)
	}
	if err != nil {
		return trustFolder{}, cliDisplayError{text: startupText(language, "trust.folder-error"), cause: err}
	}
	return trustFolder{cwd: cwd, path: path, info: info}, nil
}

func (folder trustFolder) matches(current trustFolder) bool {
	return trustPathsEqual(folder.path, current.path) && os.SameFile(folder.info, current.info)
}

func (folder trustFolder) pick(console *terminal.Console, lifecycle *terminalLifecycle, picker *terminal.ChoicePicker) (int, bool, error) {
	index, cancelled, err := runChoicePicker(console, lifecycle, picker)
	if err != nil || cancelled {
		return -1, true, err
	}
	current, err := snapshotTrustFolder(folder.cwd, picker.Language)
	if err != nil {
		return -1, true, err
	}
	if !folder.matches(current) {
		return -1, true, startupError(picker.Language, "trust.folder-changed")
	}
	return index, false, nil
}

// trustPathsEqual reports whether both paths name the same location. Windows
// paths compare case-insensitively.
func trustPathsEqual(left, right string) bool {
	l, r := filepath.Clean(left), filepath.Clean(right)
	if goruntime.GOOS == "windows" {
		return strings.EqualFold(l, r)
	}
	return l == r
}

// projectTrustUpdate is one write to the trust store. A nil decision removes
// the entry for the path.
type projectTrustUpdate struct {
	path     string
	decision *bool
}

// projectTrustStore is pi's ProjectTrustStore: one JSON object in
// <agentDir>/trust.json that maps folder paths to a trust decision.
type projectTrustStore struct {
	path string
}

func newProjectTrustStore(agentDir string) *projectTrustStore {
	return &projectTrustStore{path: filepath.Join(agentDir, "trust.json")}
}

var (
	errTrustPathEncoding = errors.New("cannot save trust for a folder path that is not valid UTF-8")
	errTrustStoreChanged = errors.New("trust store changed; refusing to save")
)

// Lock only for publication. Use the snapshot that supplied the prompt,
// not a fresh set of decisions that the user never saw.
func (before trustSnapshot) setMany(updates []projectTrustUpdate) error {
	s := before.store
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	lock, err := acquireTrustLock(s.path + ".lock")
	if err != nil {
		return err
	}
	defer lock.release()
	return before.write(updates, lock)
}

// An external editor need not honor the lock. Retain both the identity and
// the bytes to detect replacements as well as edits to the same file.
type trustSnapshot struct {
	store     *projectTrustStore
	info      os.FileInfo
	raw       []byte
	decisions map[string]*bool
}

func (s *projectTrustStore) snapshot() (trustSnapshot, error) {
	info, err := os.Stat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		// A dangling link also reports not-exist. Only an absent entry
		// permits automatic trust or creation of a new store.
		if _, statErr := os.Lstat(s.path); errors.Is(statErr, os.ErrNotExist) {
			return trustSnapshot{store: s}, nil
		}
	}
	if err != nil {
		return trustSnapshot{}, err
	}
	// Do not block on a pipe. Unlike MCP management files, a trust store
	// may be read through a symlink to a regular file.
	if !info.Mode().IsRegular() {
		return trustSnapshot{}, errors.New("trust.json is not a regular file")
	}
	file, err := os.Open(s.path)
	if err != nil {
		return trustSnapshot{}, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return trustSnapshot{}, errTrustStoreChanged
	}
	raw, err := io.ReadAll(file)
	return trustSnapshot{store: s, info: opened, raw: raw}, err
}

func (s *projectTrustStore) read() (trustSnapshot, error) {
	before, err := s.snapshot()
	if err != nil {
		return trustSnapshot{}, err
	}
	if before.info == nil {
		before.decisions = make(map[string]*bool)
		return before, nil
	}
	// The strict decoder rejects duplicate keys and invalid Unicode instead
	// of silently replacing a denial or mapping a key to a different folder.
	if err := jsonv2.Unmarshal(stripTrustBOM(before.raw), &before.decisions); err != nil {
		return trustSnapshot{}, fmt.Errorf("failed to read trust.json: %w", err)
	}
	if before.decisions == nil {
		return trustSnapshot{}, errors.New("invalid trust.json: expected an object")
	}
	return before, nil
}

func (before trustSnapshot) write(updates []projectTrustUpdate, lock *trustLock) (err error) {
	s := before.store
	data := maps.Clone(before.decisions)
	for _, update := range updates {
		// The picker supplied the canonical path. Resolving it again could
		// redirect a save to a different folder after confirmation.
		key := update.path
		if !utf8.ValidString(key) {
			return errTrustPathEncoding
		}
		for existing := range data {
			if trustPathsEqual(existing, key) {
				delete(data, existing)
			}
		}
		if update.decision != nil {
			data[key] = update.decision
		}
	}
	// Owned-stage cleanup deliberately leaves a replacement directory alone.
	// Refuse to put a copy of the user's decisions there in the first place.
	if !lock.valid(s.path + ".lock") {
		return errTrustStoreChanged
	}
	temp, err := os.CreateTemp(filepath.Dir(lock.path), ".psi-trust-*")
	if err != nil {
		return err
	}
	stage, err := temp.Stat()
	if err != nil {
		temp.Close()
		return err
	}
	defer func() {
		if err != nil {
			fileutil.RemoveOwnedStage(temp.Name(), lock.parent, stage)
		}
	}()
	// encoding/json sorts map keys, matching Pi's file format.
	encoder := json.NewEncoder(temp)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	// Recheck after staging. The checks and rename are separate operations,
	// not an atomic guard against changes after the checks.
	if before.info != nil {
		after, err := s.snapshot()
		if err != nil || after.info == nil || !os.SameFile(before.info, after.info) || !bytes.Equal(before.raw, after.raw) {
			return errTrustStoreChanged
		}
	}
	current, err := os.Lstat(temp.Name())
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(stage, current) {
		return errors.New("trust store staging file changed")
	}
	if !lock.valid(s.path + ".lock") {
		return errTrustStoreChanged
	}
	if before.info == nil {
		err = fileutil.RenameNoReplace(temp.Name(), s.path)
		if errors.Is(err, os.ErrExist) {
			return errTrustStoreChanged
		}
	} else {
		err = os.Rename(temp.Name(), s.path)
	}
	if err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(lock.path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// Pi's trust lock is an exclusive regular file, not a lockfile directory lease.
type trustLock struct {
	path          string
	parent, owner os.FileInfo
}

func (l *trustLock) valid(path string) bool {
	parent, err := fileutil.SnapshotDir(filepath.Dir(l.path))
	if err != nil || !os.SameFile(l.parent, parent) {
		return false
	}
	// Stale recovery can free the old file ID for reuse by the next owner.
	current, err := os.Lstat(path)
	return err == nil && current.Mode().IsRegular() && os.SameFile(l.owner, current) && current.ModTime().Equal(l.owner.ModTime())
}

func (l *trustLock) release() {
	if l.valid(l.path) {
		fileutil.RemoveOwnedStage(l.path, l.parent, l.owner)
	}
}

func acquireTrustLock(lockPath string) (*trustLock, error) {
	dir, err := filepath.EvalSymlinks(filepath.Dir(lockPath))
	if err != nil {
		return nil, err
	}
	parent, err := fileutil.SnapshotDir(dir)
	if err != nil {
		return nil, err
	}
	lockPath = filepath.Join(dir, filepath.Base(lockPath))
	const maxAttempts = 10
	const delay = 20 * time.Millisecond
	const staleAfter = 10 * time.Second
	for attempt := 0; attempt < maxAttempts; attempt++ {
		file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			owner, statErr := file.Stat()
			closeErr := file.Close()
			if statErr != nil {
				return nil, statErr
			}
			lock := &trustLock{path: lockPath, parent: parent, owner: owner}
			if closeErr != nil {
				lock.release()
				return nil, closeErr
			}
			return lock, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if info, statErr := fileutil.StatIdentity(lockPath); statErr == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > staleAfter {
			fileutil.RemoveOwnedStage(lockPath, parent, info)
			continue
		}
		time.Sleep(delay)
	}
	return nil, fmt.Errorf("failed to acquire trust store lock")
}

// findNearestTrustEntry returns the nearest saved decision and its folder.
// Start with the resolved project path. Skip entries without a decision.
func findNearestTrustEntry(data map[string]*bool, current string) (bool, string, bool) {
	keys := make([]string, 0, len(data))
	for key := range data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for {
		// Equivalent spellings can disagree. A denial wins only at this
		// depth; a more distant ancestor cannot override a nearer approval.
		var approval string
		for _, key := range keys {
			decision := data[key]
			if decision == nil || !trustPathsEqual(key, current) {
				continue
			}
			if !*decision {
				return false, key, true
			}
			if approval == "" {
				approval = key
			}
		}
		if approval != "" {
			return true, approval, true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false, "", false
		}
		current = parent
	}
}

// projectTrustOption is one choice of the trust prompt.
type projectTrustOption struct {
	label     string
	trusted   bool
	savedPath string // Empty for session-only choices.
	clearPath string // Trusting the parent clears the local override.
}

// Only startup can change trust for the current session. /trust saves
// decisions for future sessions. Both use the same canonical folder path.
func projectTrustOptions(trustPath, language string, atStartup bool) []projectTrustOption {
	options := []projectTrustOption{
		{label: startupText(language, "trust.allow"), trusted: true, savedPath: trustPath},
	}
	if parent := filepath.Dir(trustPath); parent != trustPath {
		options = append(options, projectTrustOption{
			label:     startupText(language, "trust.parent", consentPath(parent)),
			trusted:   true,
			savedPath: parent,
			clearPath: trustPath,
		})
	}
	if atStartup {
		options = append(options, projectTrustOption{label: startupText(language, "trust.allow-once"), trusted: true})
	}
	options = append(options, projectTrustOption{label: startupText(language, "trust.deny"), savedPath: trustPath})
	if atStartup {
		options = append(options, projectTrustOption{label: startupText(language, "trust.deny-once")})
	}
	return options
}

func (before trustSnapshot) saveChoice(option projectTrustOption, language string) error {
	if option.savedPath == "" {
		return nil
	}
	updates := []projectTrustUpdate{{path: option.savedPath, decision: &option.trusted}}
	if option.clearPath != "" {
		updates = append(updates, projectTrustUpdate{path: option.clearPath})
	}
	err := before.setMany(updates)
	if errors.Is(err, errTrustStoreChanged) {
		return cliDisplayError{text: startupText(language, "trust.changed"), cause: err}
	}
	if errors.Is(err, errTrustPathEncoding) {
		return cliDisplayError{text: startupText(language, "trust.path-encoding"), cause: err}
	}
	return err
}

// Approval applies to the folder seen at startup, not to its replacement.
// The zero value denies access. A skipped prompt only changes the MCP notice.
type projectTrustDecision struct {
	approved *trustFolder
	skipped  bool
}

func (d projectTrustDecision) allowsResources() bool {
	if d.approved == nil {
		return false
	}
	// Reload and MCP reconnect must not inherit approval after a directory
	// replacement or symlink redirect. This check does not pin later reads.
	current, err := snapshotTrustFolder(d.approved.cwd, "")
	return err == nil && d.approved.matches(current)
}

// resolveProjectTrust checks the explicit override, stored decision, and
// defaultProjectTrust setting before considering an interactive prompt.
func resolveProjectTrust(o Options, cwd, agentDir string, user config.Settings, console *terminal.Console, lifecycle *terminalLifecycle) (projectTrustDecision, error) {
	var denied projectTrustDecision
	if o.DenyProj {
		return denied, nil
	}
	language := effectivePromptLanguage(o, user)
	folder, err := snapshotTrustFolder(cwd, language)
	if err != nil {
		return denied, err
	}
	approved := projectTrustDecision{approved: &folder}
	if o.AllowProj {
		return approved, nil
	}
	before, err := newProjectTrustStore(agentDir).read()
	if err != nil {
		// An unknown saved decision must not fall through to automatic trust.
		return denied, cliDisplayError{text: startupText(language, "trust.read-error"), cause: err}
	}
	if trusted, _, ok := findNearestTrustEntry(before.decisions, folder.path); ok {
		if trusted {
			return approved, nil
		}
		return denied, nil
	}
	if user.DefaultProjectTrust == "always" {
		return approved, nil
	}
	if !hasTrustRequiringProjectResources(cwd) {
		return projectTrustDecision{skipped: true}, nil
	}
	// Headless startup cannot ask for approval.
	if user.DefaultProjectTrust == "never" || console == nil || lifecycle == nil {
		return denied, nil
	}
	language = console.GetPresentation().Language
	options := projectTrustOptions(folder.path, language, true)
	choices := make([]terminal.ChoiceOption, 0, len(options))
	for _, option := range options {
		choices = append(choices, terminal.ChoiceOption{Label: option.label})
	}
	picker := &terminal.ChoicePicker{
		RequireFullLabel: true,
		Language:         language,
		Title:            startupText(language, "trust.title"),
		Context:          consentPath(folder.path) + "\n\n" + startupText(language, "trust.context"),
		Hint:             startupText(language, "choice.confirm"),
		Options:          choices,
		Selected:         0,
	}
	selected, cancelled, err := folder.pick(console, lifecycle, picker)
	if err != nil || cancelled || selected < 0 || selected >= len(options) {
		return denied, err
	}
	option := options[selected]
	if err := before.saveChoice(option, language); err != nil {
		return denied, err
	}
	if option.trusted {
		return approved, nil
	}
	return denied, nil
}

// stripTrustBOM removes the optional UTF-8 byte order mark before JSON decoding.
func stripTrustBOM(raw []byte) []byte {
	return bytes.TrimPrefix(raw, []byte("\uFEFF"))
}
