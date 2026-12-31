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

func TestLastContextUsageRejectsBrokenAncestry(t *testing.T) {
	cases := []struct {
		name         string
		brokenParent func(rootID, editID string) *string
	}{
		{
			name: "missing parent",
			brokenParent: func(string, string) *string {
				return strPtr("missing")
			},
		},
		{
			name: "parent cycle",
			brokenParent: func(_ string, editID string) *string {
				return strPtr(editID)
			},
		},
		{name: "valid ancestry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
			if err != nil {
				t.Fatal(err)
			}
			rootID := appendUsageMessage(t, store, Usage{TotalTokens: 90}, "stop")
			editID, err := store.AppendContextEdit(rootID, nil)
			if err != nil {
				t.Fatal(err)
			}
			leafID := appendUsageMessage(t, store, Usage{TotalTokens: 42}, "stop")
			if tc.brokenParent != nil {
				store.mu.Lock()
				store.byID[rootID].Base.ParentID = tc.brokenParent(rootID, editID)
				store.mu.Unlock()
				if tokens, id, ok := store.LastContextUsage(); tokens != 0 || id != "" || ok {
					t.Fatalf("LastContextUsage = (%d, %q, %t), want zero usage", tokens, id, ok)
				}
				if projection, tokens, id, ok := store.CachedContextUsage(); projection != nil || tokens != 0 || id != "" || ok {
					t.Fatalf("CachedContextUsage = (%v, %d, %q, %t), want no projection or usage", projection, tokens, id, ok)
				}
				return
			}
			if tokens, id, ok := store.LastContextUsage(); tokens != 42 || id != leafID || !ok {
				t.Fatalf("LastContextUsage = (%d, %q, %t), want (%d, %q, true)", tokens, id, ok, 42, leafID)
			}
			if projection, tokens, id, ok := store.CachedContextUsage(); projection != nil || tokens != 42 || id != leafID || !ok {
				t.Fatalf("CachedContextUsage = (%v, %d, %q, %t), want nil projection and (%d, %q, true)", projection, tokens, id, ok, 42, leafID)
			}
			if err := store.Branch(rootID); err != nil {
				t.Fatal(err)
			}
			appendUsageMessage(t, store, Usage{TotalTokens: 99}, "stop")
			if err := store.Branch(leafID); err != nil {
				t.Fatal(err)
			}
			if tokens, id, ok := store.LastContextUsage(); tokens != 42 || id != leafID || !ok {
				t.Fatalf("LastContextUsage after branching = (%d, %q, %t), want (%d, %q, true)", tokens, id, ok, 42, leafID)
			}
			if projection, tokens, id, ok := store.CachedContextUsage(); projection != nil || tokens != 42 || id != leafID || !ok {
				t.Fatalf("CachedContextUsage after branching = (%v, %d, %q, %t), want nil projection and (%d, %q, true)", projection, tokens, id, ok, 42, leafID)
			}
		})
	}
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

func TestCachedContextUsageAcrossToolCompletion(t *testing.T) {
	store, err := New(OpenOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	first := appendUsageMessage(t, store, Usage{TotalTokens: 42000}, "toolUse")
	if _, err := store.Projection(); err != nil {
		t.Fatal(err)
	}
	// Complete the run between the footer cache check and measurement.
	// The new usage anchor must be in the projection used to compute its tail.
	leaf, count, cached := store.ContextRevision()
	last := appendUsageMessage(t, store, Usage{TotalTokens: 51000}, "stop")
	projection, tokens, id, ok := store.CachedContextUsage()
	if !ok || tokens != 51000 || id != last || projection == nil || len(projection.Entries) != 2 || projection.Entries[1].ID() != id {
		t.Fatalf("final usage = %d at %q, projection = %+v", tokens, id, projection)
	}
	newLeaf, newCount, stillCached := store.ContextRevision()
	if !cached || !stillCached || leaf != first || newLeaf != last || newCount != count+1 {
		t.Fatalf("footer revision before and after completion: (%q, %d, %t) → (%q, %d, %t)", leaf, count, cached, newLeaf, newCount, stillCached)
	}
}
