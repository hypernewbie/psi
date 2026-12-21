package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

func TestMCPDisabledRoundTrip(t *testing.T) {
	agentDir := filepath.Join(t.TempDir(), "agent")
	work := t.TempDir()
	store := newMCPDisabledStore(agentDir)
	path := filepath.Join(agentDir, "mcp-disabled.json")
	missing, err := store.list(work)
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing store list = %#v, err %v; want empty", missing, err)
	}

	if err := store.set(work, "alpha", true); err != nil {
		t.Fatalf("disable alpha: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	if goruntime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("store mode = %v, err %v; want 0600", info, err)
		}
	}
	var decoded map[string][]string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode store: %v", err)
	}
	canonical := canonicalTrustPath(work)
	names := decoded[canonical]
	if len(decoded) != 1 || len(names) != 1 || names[0] != "alpha" {
		t.Fatalf("stored entries = %#v, want %q -> [alpha]", decoded, canonical)
	}
	disabled, err := store.list(work)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(disabled) != 1 || !disabled["alpha"] {
		t.Fatalf("list = %#v, want alpha", disabled)
	}

	if err := store.set(work, "alpha", false); err != nil {
		t.Fatalf("enable alpha: %v", err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read cleared store: %v", err)
	}
	if strings.TrimSpace(string(raw)) != "{}" {
		t.Fatalf("cleared store = %q, want {}", raw)
	}

	before := mcpTestFileIdentity(t, path)
	if err := store.set(work, "alpha", false); err != nil {
		t.Fatalf("second clear: %v", err)
	}
	mcpDisabledAssertUnchanged(t, path, before, raw)
}

func TestMCPDisabledStoreEmptyAndEquivalentKeys(t *testing.T) {
	store := newMCPDisabledStore(t.TempDir())
	work := t.TempDir()
	alias := canonicalTrustPath(work) + string(filepath.Separator)
	other := filepath.Join(work, "other")
	data := fmt.Sprintf(`{%s:["alpha"],%s:[]}`, mcpDisabledJSONKey(t, alias), mcpDisabledJSONKey(t, other))
	writeMCPDisabledRaw(t, store.path, []byte(data))
	before := mcpTestFileIdentity(t, store.path)
	if err := store.set(work, "beta", false); err != nil {
		t.Fatal(err)
	}
	mcpDisabledAssertUnchanged(t, store.path, before, []byte(data))

	if err := store.set(work, "beta", true); err != nil {
		t.Fatal(err)
	}
	listed, err := store.list(work)
	if err != nil || len(listed) != 2 || !listed["alpha"] || !listed["beta"] {
		t.Fatalf("preferences after updating alongside an empty project = %#v, %v", listed, err)
	}
	if entries := readMCPDisabledEntries(t, store.path); len(entries) != 1 || len(entries[canonicalTrustPath(work)]) != 2 {
		t.Fatalf("expected only the canonical project after pruning: %#v", entries)
	}
}

func mcpTestFileIdentity(t *testing.T, path string) os.FileInfo {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func writeMCPDisabledRaw(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readMCPDisabledEntries(t *testing.T, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read preference store: %v", err)
	}
	var entries map[string][]string
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		t.Fatalf("decode preference store %q: %v", raw, err)
	}
	return entries
}

func mcpDisabledJSONKey(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestMCPDisabledStoreInterleaving(t *testing.T) {
	base := t.TempDir()
	agentDir := filepath.Join(base, "agent")
	work := filepath.Join(base, "project")
	other := filepath.Join(base, "other")
	child := filepath.Join(work, "child")
	for _, dir := range []string{work, other, child} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	canonicalWork := canonicalTrustPath(work)
	canonicalOther := canonicalTrustPath(other)
	storeA := newMCPDisabledStore(agentDir)
	storeB := newMCPDisabledStore(agentDir)
	path := filepath.Join(agentDir, "mcp-disabled.json")

	if err := storeA.set(work, "alpha", true); err != nil {
		t.Fatalf("store A disable alpha: %v", err)
	}
	first := mcpTestFileIdentity(t, path)
	if err := storeB.set(other, "omega", true); err != nil {
		t.Fatalf("store B disable omega: %v", err)
	}
	second := mcpTestFileIdentity(t, path)
	if os.SameFile(first, second) {
		t.Fatal("store B did not replace the existing preference file")
	}
	if err := storeA.set(work, "beta", true); err != nil {
		t.Fatalf("store A disable beta: %v", err)
	}
	third := mcpTestFileIdentity(t, path)
	if os.SameFile(second, third) {
		t.Fatal("store A did not replace the existing preference file")
	}
	entries := readMCPDisabledEntries(t, path)
	if names := entries[canonicalWork]; len(names) != 2 || names[0] != "alpha" || names[1] != "beta" {
		t.Fatalf("stored names for work = %#v, want sorted [alpha beta]", names)
	}

	listed, err := storeB.list(work)
	if err != nil || len(listed) != 2 || !listed["alpha"] || !listed["beta"] {
		t.Fatalf("work choices = %#v, err %v; want alpha and beta", listed, err)
	}
	listed, err = storeA.list(other)
	if err != nil || len(listed) != 1 || !listed["omega"] {
		t.Fatalf("other choices = %#v, err %v; want omega", listed, err)
	}
	listed, err = storeA.list(child)
	if err != nil || len(listed) != 0 {
		t.Fatalf("child inherited choices = %#v, err %v", listed, err)
	}

	if goruntime.GOOS != "windows" {
		alias := filepath.Join(base, "alias")
		if err := os.Symlink(work, alias); err != nil {
			t.Fatal(err)
		}
		if err := storeB.set(alias, "gamma", true); err != nil {
			t.Fatalf("disable through symlink alias: %v", err)
		}
		listed, err = storeA.list(work)
		if err != nil || len(listed) != 3 || !listed["gamma"] {
			t.Fatalf("real path missed symlink choice: %#v, err %v", listed, err)
		}
		entries = readMCPDisabledEntries(t, path)
		if names := entries[canonicalWork]; len(names) != 3 {
			t.Fatalf("store key for symlink alias = %#v, want canonical key %q", entries, canonicalWork)
		}
	}

	if goruntime.GOOS == "windows" {
		variant := strings.ToUpper(canonicalWork)
		if variant == canonicalWork {
			variant = strings.ToLower(canonicalWork)
		}
		if variant == canonicalWork {
			t.Fatal("fixture path has no case variant")
		}
		raw := fmt.Sprintf("{\n  %s: [\"folded\"],\n  %s: [\"omega\"]\n}\n", mcpDisabledJSONKey(t, variant), mcpDisabledJSONKey(t, canonicalOther))
		writeMCPDisabledRaw(t, path, []byte(raw))
		listed, err = storeA.list(work)
		if err != nil || len(listed) != 1 || !listed["folded"] {
			t.Fatalf("case-folded stored key was not read: %#v, err %v", listed, err)
		}
		if err := storeA.set(work, "folded", false); err != nil {
			t.Fatalf("clear folded name: %v", err)
		}
		entries := readMCPDisabledEntries(t, path)
		for stored := range entries {
			if trustPathsEqual(stored, canonicalWork) {
				t.Fatalf("pruned project kept key %q", stored)
			}
		}
		if names := entries[canonicalOther]; len(names) != 1 || names[0] != "omega" {
			t.Fatalf("unrelated project after case-fold cleanup = %#v", entries)
		}

		raw = fmt.Sprintf("{\n  %s: [\"one\"],\n  %s: [\"two\"],\n  %s: [\"omega\"]\n}\n",
			mcpDisabledJSONKey(t, canonicalWork), mcpDisabledJSONKey(t, variant), mcpDisabledJSONKey(t, canonicalOther))
		writeMCPDisabledRaw(t, path, []byte(raw))
		listed, err = storeA.list(work)
		if err != nil || len(listed) != 2 || !listed["one"] || !listed["two"] {
			t.Fatalf("equivalent keys were not unioned: %#v, err %v", listed, err)
		}
		if err := storeA.set(work, "one", false); err != nil {
			t.Fatalf("remove one folded name: %v", err)
		}
		entries = readMCPDisabledEntries(t, path)
		if names := entries[canonicalWork]; len(names) != 1 || names[0] != "two" {
			t.Fatalf("collapsed project = %#v, want canonical key with two", entries)
		}
		if _, stillVariant := entries[variant]; stillVariant {
			t.Fatalf("case-variant key survived update: %#v", entries)
		}
		if names := entries[canonicalOther]; len(names) != 1 || names[0] != "omega" {
			t.Fatalf("unrelated entry lost during collapse: %#v", entries)
		}
	}
}

func TestMCPDisabledStoreRejectsReplacementWithSameBytes(t *testing.T) {
	path := newMCPDisabledStore(t.TempDir()).path
	contents := []byte("{}\n")
	writeMCPDisabledRaw(t, path, contents)
	beforeInfo, beforeData, err := readMCPDisabledFile(path)
	if err != nil || beforeInfo == nil || !bytes.Equal(beforeData, contents) {
		t.Fatalf("initial preference read: info=%v, bytes=%q, err=%v", beforeInfo, beforeData, err)
	}

	// Keep the old file so the replacement must have a different identity.
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	writeMCPDisabledRaw(t, path, contents)
	if err := recheckMCPDisabledTarget(path, beforeInfo, beforeData); !errors.Is(err, errMCPDisabledState) {
		t.Fatalf("recheck = %v, want refusal despite identical bytes", err)
	}
}

func TestMCPDisabledStoreRefusesInvalidData(t *testing.T) {
	cases := []struct {
		name    string
		content func(canonicalWork, canonicalOther string) []byte
	}{
		{"duplicate key", func(work, _ string) []byte {
			return []byte(fmt.Sprintf(`{%s:["a"],%s:["b"]}`, mcpDisabledJSONKey(t, work), mcpDisabledJSONKey(t, work)))
		}},
		{"invalid utf8", func(work, _ string) []byte {
			return append(append([]byte(`{`+mcpDisabledJSONKey(t, work)+`:["`), 0xff), []byte(`"]}`)...)
		}},
		{"null other cwd", func(_, other string) []byte {
			return []byte(fmt.Sprintf(`{%s:null}`, mcpDisabledJSONKey(t, other)))
		}},
		{"invalid name", func(work, _ string) []byte {
			return []byte(fmt.Sprintf(`{%s:["bad name"]}`, mcpDisabledJSONKey(t, work)))
		}},
		{"relative key", func(_, _ string) []byte { return []byte(`{"relative":["a"]}`) }},
		{"null root", func(_, _ string) []byte { return []byte(`null`) }},
		{"trailing value", func(work, _ string) []byte {
			return []byte(fmt.Sprintf(`{%s:["a"]} extra`, mcpDisabledJSONKey(t, work)))
		}},
		{"wrong type", func(work, _ string) []byte {
			return []byte(fmt.Sprintf(`{%s:"a"}`, mcpDisabledJSONKey(t, work)))
		}},
		{"empty file", func(_, _ string) []byte { return nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			agentDir := filepath.Join(base, "agent")
			work := filepath.Join(base, "project")
			other := filepath.Join(base, "other")
			path := filepath.Join(agentDir, "mcp-disabled.json")
			data := tc.content(canonicalTrustPath(work), canonicalTrustPath(other))
			writeMCPDisabledRaw(t, path, data)
			beforeInfo := mcpTestFileIdentity(t, path)
			store := newMCPDisabledStore(agentDir)
			if _, err := store.list(work); err == nil {
				t.Fatal("list accepted invalid store data")
			}
			if err := store.set(work, "new", true); err == nil {
				t.Fatal("disable overwrote invalid store data")
			}
			if err := store.set(work, "new", false); err == nil {
				t.Fatal("enable overwrote invalid store data")
			}
			mcpDisabledAssertUnchanged(t, path, beforeInfo, data)
		})
	}
}

func mcpDisabledAssertUnchanged(t *testing.T, path string, beforeInfo os.FileInfo, before []byte) {
	t.Helper()
	afterInfo := mcpTestFileIdentity(t, path)
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("refusal replaced the store file")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after refusal: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("store bytes changed: got %q, want %q", after, before)
	}
}

func TestMCPDisabledStoreRejectsInvalidPathsAndTargets(t *testing.T) {
	work := t.TempDir()
	if _, err := newMCPDisabledStore("").list(work); err == nil {
		t.Fatal("empty agent directory listed preferences")
	}
	if err := newMCPDisabledStore("").set(work, "alpha", true); err == nil {
		t.Fatal("empty agent directory wrote preferences")
	}

	agentDir := filepath.Join(t.TempDir(), "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store := newMCPDisabledStore(agentDir)
	path := filepath.Join(agentDir, "mcp-disabled.json")
	for _, cwd := range []string{"", "relative/path", work + "\x00tail", work + string([]byte{0xff})} {
		if _, err := store.list(cwd); err == nil {
			t.Fatalf("list accepted cwd %q", cwd)
		}
		if err := store.set(cwd, "alpha", true); err == nil {
			t.Fatalf("set accepted cwd %q", cwd)
		}
	}
	for _, badName := range []string{"", "bad name", "a/b", "a\nb", "a\x00b"} {
		if err := store.set(work, badName, true); err == nil {
			t.Fatalf("set accepted invalid server name %q", badName)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid cwd or name created store: %v", err)
	}

	if goruntime.GOOS != "windows" {
		realPath := filepath.Join(agentDir, "real.json")
		realData := []byte(`{"stored":["real"]}`)
		if err := os.WriteFile(realPath, realData, 0o600); err != nil {
			t.Fatal(err)
		}
		realInfo := mcpTestFileIdentity(t, realPath)
		if err := os.Symlink(realPath, path); err != nil {
			t.Fatal(err)
		}
		linkTarget, err := os.Readlink(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.list(work); err == nil {
			t.Fatal("list followed a symlinked store")
		}
		if err := store.set(work, "alpha", true); err == nil {
			t.Fatal("set replaced a symlinked store")
		}
		linkInfo, err := os.Lstat(path)
		if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlinked store changed type: %v %v", linkInfo, err)
		}
		if gotTarget, err := os.Readlink(path); err != nil || gotTarget != linkTarget {
			t.Fatalf("symlink target changed: %q, %v", gotTarget, err)
		}
		mcpDisabledAssertUnchanged(t, realPath, realInfo, realData)
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := store.set(work, "alpha", true); err != nil {
		t.Fatal(err)
	}
	beforeInfo := mcpTestFileIdentity(t, path)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := path + ".lock"
	if err := os.WriteFile(lockPath, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.set(work, "beta", true); err == nil {
		t.Fatal("set succeeded with a regular file at the lease path")
	}
	mcpDisabledAssertUnchanged(t, path, beforeInfo, before)
	lockInfo, err := os.Lstat(lockPath)
	if err != nil || !lockInfo.Mode().IsRegular() {
		t.Fatalf("foreign lease path was removed or changed: %v, %v", lockInfo, err)
	}
	if lockData, err := os.ReadFile(lockPath); err != nil || string(lockData) != "foreign" {
		t.Fatalf("foreign lease contents changed: %q, %v", lockData, err)
	}
}

func TestMCPDisabledStoreSizeLimits(t *testing.T) {
	base := t.TempDir()
	agentDir := filepath.Join(base, "agent")
	work := filepath.Join(base, "project")
	path := filepath.Join(agentDir, "mcp-disabled.json")
	store := newMCPDisabledStore(agentDir)
	valid := []byte(`{` + mcpDisabledJSONKey(t, canonicalTrustPath(work)) + `:["a"]}`)
	if len(valid) > maxMCPDisabledBytes {
		t.Fatal("fixture JSON exceeds the size limit")
	}
	padded := append(append([]byte{}, valid...), bytes.Repeat([]byte(" "), maxMCPDisabledBytes-len(valid))...)
	if len(padded) != maxMCPDisabledBytes {
		t.Fatalf("padded fixture length = %d", len(padded))
	}
	writeMCPDisabledRaw(t, path, padded)
	listed, err := store.list(work)
	if err != nil || len(listed) != 1 || !listed["a"] {
		t.Fatalf("1 MiB store was not accepted: %#v, %v", listed, err)
	}

	over := append(append([]byte{}, padded...), ' ')
	writeMCPDisabledRaw(t, path, over)
	beforeInfo := mcpTestFileIdentity(t, path)
	if _, err := store.list(work); err == nil {
		t.Fatal("store over 1 MiB was accepted")
	}
	if err := store.set(work, "b", true); err == nil {
		t.Fatal("write accepted a store over 1 MiB")
	}
	mcpDisabledAssertUnchanged(t, path, beforeInfo, over)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	hugeName := strings.Repeat("a", maxMCPDisabledBytes)
	if err := store.set(work, hugeName, true); err == nil {
		t.Fatal("write accepted an over-limit encoded store")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("over-limit write created a store: %v", err)
	}

	freshAgent := filepath.Join(base, "fresh-agent")
	if err := os.MkdirAll(freshAgent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := newMCPDisabledStore(freshAgent).set(work, "a", false); err != nil {
		t.Fatalf("clearing an absent choice: %v", err)
	}
	if _, err := os.Stat(filepath.Join(freshAgent, "mcp-disabled.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clearing an absent choice created a store: %v", err)
	}
}
