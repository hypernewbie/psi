package agent

import (
	"strconv"
	"strings"
	"testing"
)

func TestMiniKeepBudgetHalvesLargeContexts(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		estimated, window, reserve, keep int
		want                             int
	}{
		{"three hundred k to one-fifty", 300_000, 1_000_000, 16384, 20000, 150_000},
		{"two hundred k to one hundred", 200_000, 1_000_000, 16384, 20000, 100_000},
		{"small session degrades to the normal budget", 30_000, 1_000_000, 16384, 20000, 20000},
		{"unknown window applies no cap", 300_000, 0, 16384, 20000, 150_000},
		{"cap binds before half", 190_000, 50_000, 16384, 20000, 50_000 - 16384 - 8192},
		{"degenerate window behaves like compact", 190_000, 30_000, 16384, 20000, 20000},
		{"negative keep clamps to zero", 100_000, 0, 0, -5, 50_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MiniKeepBudget(tc.estimated, tc.window, tc.reserve, tc.keep); got != tc.want {
				t.Fatalf("MiniKeepBudget(%d, %d, %d, %d) = %d, want %d",
					tc.estimated, tc.window, tc.reserve, tc.keep, got, tc.want)
			}
		})
	}
}

func TestPrepareCompactionWithMiniBudgetKeepsNewestHalf(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	const turns = 6
	for i := 0; i < turns; i++ {
		if _, err := store.AppendMessage(userMsg("request" + strconv.Itoa(i) + strings.Repeat(" old", 800))); err != nil {
			t.Fatal(err)
		}
		appendAssistantText(t, store, "answer"+strconv.Itoa(i)+strings.Repeat(" done", 800))
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	proj, err := store.Projection()
	if err != nil {
		t.Fatal(err)
	}
	estimated := ProjectedContextTokens(proj, Config{}, 0, "", false)
	budget := MiniKeepBudget(estimated, 1_000_000, 16384, 50)
	if budget >= estimated {
		t.Fatalf("mini budget %d must leave older history to summarize (estimated %d)", budget, estimated)
	}
	prepared, err := PrepareCompaction(path, proj, budget)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Disposition != CompactionEligible {
		t.Fatalf("preparation = %+v, want an eligible older half", prepared)
	}
	history := summaryTranscript(prepared.Messages)
	if !strings.Contains(history, "request0") {
		t.Fatalf("older half was not summarized: %q", history)
	}
	if strings.Contains(history, "request5") {
		t.Fatalf("newest turn leaked into the summary: %q", history)
	}
	var keptIndex = -1
	for i, entry := range path {
		if entry.ID() == prepared.FirstKeptEntryID {
			keptIndex = i
			break
		}
	}
	if keptIndex < 0 {
		t.Fatalf("first-kept entry %q is not on the active path", prepared.FirstKeptEntryID)
	}
	// Six user/assistant turn pairs: the cut must land at or after the third
	// turn's user entry, so at most the oldest two turns are summarized and
	// the newest half stays verbatim.
	if keptIndex < 4 {
		t.Fatalf("cut at entry %d keeps too little; mini must retain the newest half", keptIndex)
	}
}
