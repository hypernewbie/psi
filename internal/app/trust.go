package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

// canonicalTrustPath resolves a path to its canonical form, following
// symlinks. It falls back to the absolute path when resolution fails, so
// callers never fail on a missing entry.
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

var errTrustPathEncoding = errors.New("cannot save trust for a folder path that is not valid UTF-8")

// setMany applies the updates and rewrites the trust store.
func (s *projectTrustStore) setMany(updates []projectTrustUpdate) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	lock, err := acquireTrustLock(s.path + ".lock")
	if err != nil {
		return err
	}
	defer lock.release()
	data, err := s.read()
	if err != nil {
		return err
	}
	for _, update := range updates {
		key := canonicalTrustPath(update.path)
		// A symlink can introduce invalid bytes. JSON would replace them
		// and could apply this decision to a different folder.
		if !utf8.ValidString(update.path) || !utf8.ValidString(key) {
			return errTrustPathEncoding
		}
		for existing := range data {
			if trustPathsEqual(existing, key) {
				delete(data, existing)
			}
		}
		if update.decision != nil {
			decision := *update.decision
			data[key] = &decision
		}
	}
	return s.write(data, lock)
}

// read loads the trust store. A missing file is an empty store.
func (s *projectTrustStore) read() (map[string]*bool, error) {
	data := map[string]*bool{}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return data, nil
	}
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8 in trust.json")
	}
	var parsed map[string]any
	// Validate the entire file before using or replacing any decisions.
	if err := json.Unmarshal(stripTrustBOM(raw), &parsed); err != nil {
		return nil, fmt.Errorf("failed to read trust store %s: %w", s.path, err)
	}
	if parsed == nil {
		return nil, fmt.Errorf("invalid trust store %s: expected an object", s.path)
	}
	for key, value := range parsed {
		switch typed := value.(type) {
		case bool:
			decision := typed
			data[key] = &decision
		case nil:
			data[key] = nil
		default:
			return nil, fmt.Errorf("invalid trust store %s: value for %q must be true, false, or null", s.path, key)
		}
	}
	return data, nil
}

func (s *projectTrustStore) write(data map[string]*bool, lock *trustLock) (err error) {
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
	if err := temp.Close(); err != nil {
		return err
	}
	// Detect a stale-lock handoff before publishing. These checks and the
	// rename are separate filesystem operations, not an atomic guard.
	current, err := os.Lstat(temp.Name())
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(stage, current) {
		return errors.New("trust store staging file changed")
	}
	if !lock.valid(s.path + ".lock") {
		return errors.New("trust store lock changed; refusing to save")
	}
	return os.Rename(temp.Name(), s.path)
}

// Pi's trust lock is an exclusive regular file, not a lockfile directory lease.
type trustLock struct {
	path          string
	parent, owner os.FileInfo
}

func (l *trustLock) valid(path string) bool {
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

// findNearestTrustEntry returns the decision of the nearest ancestor of cwd
// that has one. Entries without a decision are skipped.
func findNearestTrustEntry(data map[string]*bool, cwd string) (bool, bool) {
	decision, _, ok := findNearestTrustEntryWithPath(data, cwd)
	return decision, ok
}

func findNearestTrustEntryWithPath(data map[string]*bool, cwd string) (bool, string, bool) {
	keys := make([]string, 0, len(data))
	for key := range data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	current := canonicalTrustPath(cwd)
	for {
		for _, key := range keys {
			if !trustPathsEqual(key, current) {
				continue
			}
			if decision := data[key]; decision != nil {
				return *decision, key, true
			}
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
	label   string
	trusted bool
	updates []projectTrustUpdate
	// savedPath names the trust-store entry the option writes.
	savedPath string
}

// Only startup can change trust for the current session. /trust saves
// decisions for future sessions. Both use the same canonical folder path.
func projectTrustOptions(trustPath, language string, atStartup bool) []projectTrustOption {
	trusted := true
	untrusted := false
	options := []projectTrustOption{
		{label: startupText(language, "trust.allow"), trusted: true, savedPath: trustPath, updates: []projectTrustUpdate{{path: trustPath, decision: &trusted}}},
	}
	if parent := filepath.Dir(trustPath); parent != trustPath {
		options = append(options, projectTrustOption{
			label:     startupText(language, "trust.parent", consentPath(parent)),
			trusted:   true,
			savedPath: parent,
			updates:   []projectTrustUpdate{{path: parent, decision: &trusted}, {path: trustPath, decision: nil}},
		})
	}
	if atStartup {
		options = append(options, projectTrustOption{label: startupText(language, "trust.allow-once"), trusted: true})
	}
	options = append(options, projectTrustOption{
		label:     startupText(language, "trust.deny"),
		savedPath: trustPath,
		updates:   []projectTrustUpdate{{path: trustPath, decision: &untrusted}},
	})
	if atStartup {
		options = append(options, projectTrustOption{label: startupText(language, "trust.deny-once")})
	}
	return options
}

func (s *projectTrustStore) saveChoice(option projectTrustOption, language string) error {
	if len(option.updates) == 0 {
		return nil // Session-only decision.
	}
	err := s.setMany(option.updates)
	if errors.Is(err, errTrustPathEncoding) {
		return cliDisplayError{text: startupText(language, "trust.path-encoding"), cause: err}
	}
	return err
}

type projectTrustDecision uint8

const (
	projectUntrusted projectTrustDecision = iota
	// A project with no protected resources need not prompt at startup.
	// Skipping the prompt does not approve resources discovered later.
	projectPromptSkipped
	projectTrusted
)

func (d projectTrustDecision) allowsResources() bool { return d == projectTrusted }

// resolveProjectTrust checks the explicit override, stored decision, and
// defaultProjectTrust setting before considering an interactive prompt.
func resolveProjectTrust(o Options, cwd, agentDir string, user config.Settings, console *terminal.Console, lifecycle *terminalLifecycle) (projectTrustDecision, error) {
	if o.DenyProj {
		return projectUntrusted, nil
	}
	if o.AllowProj {
		return projectTrusted, nil
	}
	store := newProjectTrustStore(agentDir)
	data, err := store.read()
	if err != nil {
		// An unknown saved decision must not fall through to automatic trust.
		return projectUntrusted, cliDisplayError{text: startupText(effectivePromptLanguage(o, user), "trust.read-error"), cause: err}
	}
	if trusted, ok := findNearestTrustEntry(data, cwd); ok {
		if trusted {
			return projectTrusted, nil
		}
		return projectUntrusted, nil
	}
	if user.DefaultProjectTrust == "always" {
		return projectTrusted, nil
	}
	if !hasTrustRequiringProjectResources(cwd) {
		return projectPromptSkipped, nil
	}
	if user.DefaultProjectTrust == "never" {
		return projectUntrusted, nil
	}
	// Pi has no UI outside the interactive mode, so the resources stay
	// untrusted instead of asking.
	if console == nil || lifecycle == nil {
		return projectUntrusted, nil
	}
	language := console.GetPresentation().Language
	options := projectTrustOptions(canonicalTrustPath(cwd), language, true)
	choices := make([]terminal.ChoiceOption, 0, len(options))
	for _, option := range options {
		choices = append(choices, terminal.ChoiceOption{Label: option.label})
	}
	picker := &terminal.ChoicePicker{
		RequireFullLabel: true,
		Language:         language,
		Title:            startupText(language, "trust.title"),
		Context:          consentPath(cwd) + "\n\n" + startupText(language, "trust.context"),
		Hint:             startupText(language, "choice.confirm"),
		Options:          choices,
		Selected:         0,
	}
	selected, cancelled, err := runChoicePicker(console, lifecycle, picker)
	if err != nil {
		return projectUntrusted, err
	}
	if cancelled || selected < 0 || selected >= len(options) {
		return projectUntrusted, nil
	}
	option := options[selected]
	if err := store.saveChoice(option, language); err != nil {
		return projectUntrusted, err
	}
	if option.trusted {
		return projectTrusted, nil
	}
	return projectUntrusted, nil
}

// stripTrustBOM removes a leading byte order mark.
func stripTrustBOM(raw []byte) []byte {
	return bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
}
