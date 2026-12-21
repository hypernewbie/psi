package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/lockfile"
)

const (
	// maxMCPDisabledBytes bounds the preference file read and its replacement,
	// matching one MCP config file.
	maxMCPDisabledBytes = 1 << 20
	mcpDisabledFileName = "mcp-disabled.json"
	// mcpDisabledLockWait limits lease contention on the preference lock.
	// Filesystem I/O is not bounded by this value.
	mcpDisabledLockWait = 200 * time.Millisecond
)

// mcpDisabledNamePattern is the MCP server name grammar. Names are
// case-sensitive.
var mcpDisabledNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

var (
	errMCPDisabledPath  = errors.New("invalid MCP disabled store path")
	errMCPDisabledData  = errors.New("invalid MCP disabled store data")
	errMCPDisabledState = errors.New("MCP disabled store changed during update")
	errMCPDisabledLock  = errors.New("cannot lock MCP disabled store")
)

// mcpDisabledStore holds user-local server names disabled for each exact
// project directory. The zero path means the store is unavailable; operations
// fail instead of using the process directory.
type mcpDisabledStore struct {
	path string
}

// newMCPDisabledStore locates <agentDir>/mcp-disabled.json. An empty agent
// directory produces an unusable store.
func newMCPDisabledStore(agentDir string) *mcpDisabledStore {
	if agentDir == "" {
		return &mcpDisabledStore{}
	}
	absolute, err := filepath.Abs(agentDir)
	if err != nil {
		return &mcpDisabledStore{}
	}
	return &mcpDisabledStore{path: filepath.Join(absolute, mcpDisabledFileName)}
}

func validMCPDisabledProjectKey(key string) bool {
	return key != "" && filepath.IsAbs(key) && utf8.ValidString(key) && !strings.ContainsRune(key, 0)
}

// mcpDisabledProjectKey canonicalizes cwd and validates both the input and
// the resolved path before use. EvalSymlinks can reveal a non-UTF-8 target.
func mcpDisabledProjectKey(cwd string) (string, error) {
	if !validMCPDisabledProjectKey(cwd) {
		return "", errMCPDisabledPath
	}
	canonical := canonicalTrustPath(cwd)
	if !validMCPDisabledProjectKey(canonical) {
		return "", errMCPDisabledPath
	}
	return canonical, nil
}

// readMCPDisabledFile returns the regular file's identity and data. A missing
// file returns a nil identity. A symlink or other non-regular target is
// refused before opening, and the opened file must be the same one.
func readMCPDisabledFile(path string) (os.FileInfo, []byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, errMCPDisabledState
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, errMCPDisabledState
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, nil, errMCPDisabledState
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(maxMCPDisabledBytes)+1))
	if err != nil || len(data) > maxMCPDisabledBytes {
		return nil, nil, errMCPDisabledData
	}
	return info, data, nil
}

// parseMCPDisabledFile validates the complete JSON object with a token
// decoder. It rejects raw invalid UTF-8, duplicate keys, trailing data, null,
// wrong types, nonabsolute or NUL-containing keys, and invalid server names.
func parseMCPDisabledFile(data []byte) (map[string][]string, error) {
	if !utf8.Valid(data) {
		return nil, errMCPDisabledData
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return nil, errMCPDisabledData
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, errMCPDisabledData
	}
	entries := map[string][]string{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, errMCPDisabledData
		}
		key, ok := keyToken.(string)
		if _, duplicate := entries[key]; !ok || duplicate || !validMCPDisabledProjectKey(key) {
			return nil, errMCPDisabledData
		}
		valueToken, err := decoder.Token()
		if err != nil {
			return nil, errMCPDisabledData
		}
		if delim, ok := valueToken.(json.Delim); !ok || delim != '[' {
			return nil, errMCPDisabledData
		}
		var names []string
		seenNames := map[string]bool{}
		for decoder.More() {
			nameToken, err := decoder.Token()
			if err != nil {
				return nil, errMCPDisabledData
			}
			name, ok := nameToken.(string)
			if !ok || !mcpDisabledNamePattern.MatchString(name) {
				return nil, errMCPDisabledData
			}
			if !seenNames[name] {
				seenNames[name] = true
				names = append(names, name)
			}
		}
		endToken, err := decoder.Token()
		if err != nil {
			return nil, errMCPDisabledData
		}
		if delim, ok := endToken.(json.Delim); !ok || delim != ']' {
			return nil, errMCPDisabledData
		}
		sort.Strings(names)
		entries[key] = names
	}
	endToken, err := decoder.Token()
	if err != nil {
		return nil, errMCPDisabledData
	}
	if delim, ok := endToken.(json.Delim); !ok || delim != '}' {
		return nil, errMCPDisabledData
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errMCPDisabledData
	}
	return entries, nil
}

func encodeMCPDisabledFile(entries map[string][]string) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(entries); err != nil {
		return nil, errMCPDisabledData
	}
	return buffer.Bytes(), nil
}

// list returns the disabled server names for the exact canonical project
// directory. Equivalent stored keys are unioned on read.
func (s *mcpDisabledStore) list(cwd string) (map[string]bool, error) {
	if s == nil || s.path == "" {
		return nil, errMCPDisabledPath
	}
	key, err := mcpDisabledProjectKey(cwd)
	if err != nil {
		return nil, err
	}
	info, data, err := readMCPDisabledFile(s.path)
	if err != nil {
		return nil, err
	}
	disabled := map[string]bool{}
	if info == nil {
		return disabled, nil
	}
	entries, err := parseMCPDisabledFile(data)
	if err != nil {
		return nil, err
	}
	for stored, names := range entries {
		if !trustPathsEqual(stored, key) {
			continue
		}
		for _, name := range names {
			disabled[name] = true
		}
	}
	return disabled, nil
}

func checkMCPDisabledParent(parent string, expected os.FileInfo) error {
	current, err := os.Lstat(parent)
	if err != nil || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(expected, current) {
		return errMCPDisabledState
	}
	return nil
}

func recheckMCPDisabledTarget(path string, beforeInfo os.FileInfo, beforeData []byte) error {
	currentInfo, currentData, err := readMCPDisabledFile(path)
	if err != nil {
		return err
	}
	if (beforeInfo == nil) != (currentInfo == nil) {
		return errMCPDisabledState
	}
	if beforeInfo == nil {
		return nil
	}
	if !os.SameFile(beforeInfo, currentInfo) || !bytes.Equal(beforeData, currentData) {
		return errMCPDisabledState
	}
	return nil
}

// set updates one server name for the exact canonical project directory. It
// never rewrites invalid or unreadable data, and it does not create a file
// when clearing an absent choice.
func (s *mcpDisabledStore) set(cwd, name string, disabled bool) error {
	if s == nil || s.path == "" {
		return errMCPDisabledPath
	}
	key, err := mcpDisabledProjectKey(cwd)
	if err != nil {
		return err
	}
	if !mcpDisabledNamePattern.MatchString(name) {
		return errMCPDisabledData
	}
	parent := filepath.Dir(s.path)
	parentInfo, err := os.Lstat(parent)
	if errors.Is(err, os.ErrNotExist) {
		if !disabled {
			return nil
		}
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return errMCPDisabledPath
		}
		parentInfo, err = os.Lstat(parent)
	}
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode()&os.ModeSymlink != 0 {
		return errMCPDisabledPath
	}

	unlock, valid, err := lockfile.Acquire(context.Background(), s.path+".lock", lockfile.Options{Wait: mcpDisabledLockWait})
	if err != nil {
		return errMCPDisabledLock
	}
	defer unlock()

	if err := checkMCPDisabledParent(parent, parentInfo); err != nil {
		return err
	}
	beforeInfo, beforeData, err := readMCPDisabledFile(s.path)
	if err != nil {
		return err
	}
	entries := map[string][]string{}
	if beforeInfo != nil {
		entries, err = parseMCPDisabledFile(beforeData)
		if err != nil {
			return err
		}
	}

	matches := 0
	canonicalMatch := false
	union := map[string]bool{}
	for stored, names := range entries {
		if !trustPathsEqual(stored, key) {
			continue
		}
		matches++
		if stored == key {
			canonicalMatch = true
		}
		for _, storedName := range names {
			union[storedName] = true
		}
	}
	// Clearing an absent choice must not rewrite even an aliased key.
	if !disabled && !union[name] {
		return nil
	}
	if disabled && union[name] && matches == 1 && canonicalMatch {
		return nil
	}

	next := make(map[string][]string, len(entries)+1)
	for stored, names := range entries {
		// Prune empty projects rather than encoding a nil slice as JSON null.
		if len(names) > 0 && !trustPathsEqual(stored, key) {
			next[stored] = names
		}
	}
	if disabled {
		union[name] = true
	} else {
		delete(union, name)
	}
	if len(union) > 0 {
		names := make([]string, 0, len(union))
		for storedName := range union {
			names = append(names, storedName)
		}
		sort.Strings(names)
		next[key] = names
	}
	output, err := encodeMCPDisabledFile(next)
	if err != nil {
		return err
	}
	if len(output) > maxMCPDisabledBytes {
		return errMCPDisabledData
	}

	if err := checkMCPDisabledParent(parent, parentInfo); err != nil {
		return err
	}
	if !valid() {
		return errMCPDisabledLock
	}
	if err := recheckMCPDisabledTarget(s.path, beforeInfo, beforeData); err != nil {
		return err
	}

	temp, err := os.CreateTemp(parent, ".psi-mcp-disabled-*")
	if err != nil {
		return errMCPDisabledState
	}
	tempName := temp.Name()
	stageInfo, err := temp.Stat()
	if err != nil {
		temp.Close()
		_ = os.Remove(tempName)
		return errMCPDisabledState
	}
	owned := true
	defer func() {
		if owned {
			if info, err := os.Lstat(tempName); err == nil && os.SameFile(stageInfo, info) {
				_ = os.Remove(tempName)
			}
		}
	}()
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return errMCPDisabledState
	}
	if _, err := temp.Write(output); err != nil {
		temp.Close()
		return errMCPDisabledState
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return errMCPDisabledState
	}
	if err := temp.Close(); err != nil {
		return errMCPDisabledState
	}

	if err := checkMCPDisabledParent(parent, parentInfo); err != nil {
		return err
	}
	if !valid() {
		return errMCPDisabledLock
	}
	currentStage, err := os.Lstat(tempName)
	if err != nil || !os.SameFile(stageInfo, currentStage) {
		return errMCPDisabledState
	}
	if err := recheckMCPDisabledTarget(s.path, beforeInfo, beforeData); err != nil {
		return err
	}
	if err := os.Rename(tempName, s.path); err != nil {
		return errMCPDisabledState
	}
	owned = false
	if directory, err := os.Open(parent); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}
