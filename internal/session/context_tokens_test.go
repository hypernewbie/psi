package session

import (
	"math"
	"testing"
)

func appendUsageMessage(t *testing.T, store *Store, usage Usage, stop string) string {
	t.Helper()
	id, err := store.AppendMessage(AgentMessage{Role: "assistant", Assistant: &AssistantMessage{
		Role: "assistant", StopReason: stop, Usage: usage,
		Content: []ContentBlock{{Type: "text", Text: &TextContent{Type: "text", Text: "ok"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestContextSnapshotKeepsOversizedUsageAnchor(t *testing.T) {
	store, err := New(OpenOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	appendUsageMessage(t, store, Usage{TotalTokens: 42}, "stop")
	// A provider's maximum int64 rounds up to 2^63 in session storage.
	for _, usage := range []Usage{
		{TotalTokens: float64(math.MaxInt64)},
		{Input: 1 << 62, Output: 1 << 62},
	} {
		id := appendUsageMessage(t, store, usage, "stop")
		snap, err := store.ContextSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		if !snap.HasUsage || snap.UsageEntryID != id || snap.UsageTokens != math.MaxInt {
			t.Fatalf("usage %+v: got anchor %q with %d tokens, want %q with %d", usage, snap.UsageEntryID, snap.UsageTokens, id, math.MaxInt)
		}
	}
}

func TestLastContextTokens(t *testing.T) {
	t.Run("no assistant", func(t *testing.T) {
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := store.LastContextTokens(); ok {
			t.Fatal("empty store returned usage")
		}
	})

	t.Run("assistant usage", func(t *testing.T) {
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		appendUsageMessage(t, store, Usage{TotalTokens: 42}, "stop")
		tokens, ok := store.LastContextTokens()
		if !ok || tokens != 42 {
			t.Fatalf("tokens=%d ok=%v", tokens, ok)
		}
	})

	t.Run("before compaction ignored", func(t *testing.T) {
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		userID, err := store.AppendMessage(AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: "hi"}})
		if err != nil {
			t.Fatal(err)
		}
		appendUsageMessage(t, store, Usage{TotalTokens: 42}, "stop")
		if _, err := store.AppendCompaction("summary", userID, 100, nil); err != nil {
			t.Fatal(err)
		}
		if tokens, ok := store.LastContextTokens(); ok {
			t.Fatalf("pre-compaction usage returned: %d", tokens)
		}
	})

	t.Run("after compaction accepted", func(t *testing.T) {
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		userID, err := store.AppendMessage(AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: "hi"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendCompaction("summary", userID, 100, nil); err != nil {
			t.Fatal(err)
		}
		appendUsageMessage(t, store, Usage{TotalTokens: 77}, "stop")
		tokens, ok := store.LastContextTokens()
		if !ok || tokens != 77 {
			t.Fatalf("tokens=%d ok=%v", tokens, ok)
		}
	})

	t.Run("aborted skipped", func(t *testing.T) {
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		appendUsageMessage(t, store, Usage{TotalTokens: 10}, "stop")
		appendUsageMessage(t, store, Usage{TotalTokens: 99}, "aborted")
		tokens, ok := store.LastContextTokens()
		if !ok || tokens != 10 {
			t.Fatalf("tokens=%d ok=%v", tokens, ok)
		}
	})

	t.Run("zero usage skipped", func(t *testing.T) {
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		appendUsageMessage(t, store, Usage{}, "stop")
		if tokens, ok := store.LastContextTokens(); ok {
			t.Fatalf("zero usage returned: %d", tokens)
		}
	})

	t.Run("total tokens wins", func(t *testing.T) {
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		appendUsageMessage(t, store, Usage{TotalTokens: 42, Input: 100}, "stop")
		tokens, ok := store.LastContextTokens()
		if !ok || tokens != 42 {
			t.Fatalf("tokens=%d ok=%v", tokens, ok)
		}
	})

	t.Run("usage before context edit is untrusted", func(t *testing.T) {
		// Pi's estimateProjectedContextTokens refuses usage captured before a
		// later edit or compaction. A null edit still moves the boundary, so
		// earlier usage must not anchor the next estimate.
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		appendUsageMessage(t, store, Usage{TotalTokens: 50}, "stop")
		dropped := appendUsageMessage(t, store, Usage{TotalTokens: 90}, "stop")
		if _, err := store.AppendContextEdit(dropped, nil); err != nil {
			t.Fatal(err)
		}
		if tokens, ok := store.LastContextTokens(); ok {
			t.Fatalf("pre-edit usage trusted: %d", tokens)
		}
		appendUsageMessage(t, store, Usage{TotalTokens: 77}, "stop")
		tokens, ok := store.LastContextTokens()
		if !ok || tokens != 77 {
			t.Fatalf("tokens=%d ok=%v", tokens, ok)
		}
	})

	t.Run("component sum", func(t *testing.T) {
		store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
		if err != nil {
			t.Fatal(err)
		}
		appendUsageMessage(t, store, Usage{Input: 10, Output: 5, CacheRead: 3, CacheWrite: 2}, "stop")
		tokens, ok := store.LastContextTokens()
		if !ok || tokens != 20 {
			t.Fatalf("tokens=%d ok=%v", tokens, ok)
		}
	})
}

func TestContextSnapshotMissingLeafReturnsNoSnapshot(t *testing.T) {
	store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.leafID = "missing-leaf-id"
	store.mu.Unlock()
	snapshot, err := store.ContextSnapshot()
	if err == nil {
		t.Fatal("ContextSnapshot succeeded with a missing leaf")
	}
	if snapshot != nil {
		t.Fatalf("ContextSnapshot returned a partial snapshot: %+v", snapshot)
	}
}

func TestContextSnapshotEntryIDsIncludeInactiveBranches(t *testing.T) {
	store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
	if err != nil {
		t.Fatal(err)
	}
	root, err := store.AppendMessage(AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: "root"}})
	if err != nil {
		t.Fatal(err)
	}
	mainLeaf, err := store.AppendMessage(AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: "main"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Branch(root); err != nil {
		t.Fatal(err)
	}
	sibling, err := store.AppendMessage(AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: "sibling"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Branch(mainLeaf); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.ContextSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	active := map[string]bool{}
	for _, entry := range snapshot.Path {
		active[entry.ID()] = true
	}
	all := map[string]bool{}
	for _, id := range snapshot.EntryIDs {
		all[id] = true
	}
	if !active[root] || !active[mainLeaf] || active[sibling] {
		t.Fatalf("active=%v root=%s main=%s sibling=%s", active, root, mainLeaf, sibling)
	}
	if !all[root] || !all[mainLeaf] || !all[sibling] {
		t.Fatalf("EntryIDs=%v missing inactive branch", snapshot.EntryIDs)
	}
}
