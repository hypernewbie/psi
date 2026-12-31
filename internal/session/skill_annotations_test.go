package session

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestSkillGroupSurvivesReopenAndContextEdits(t *testing.T) {
	const prompt = "before (/skill:demo) after"
	const block = "<skill name=\"demo\" location=\"/unused/SKILL.md\">\nSNAPSHOT_BODY\n</skill>"
	work := t.TempDir()
	store, err := New(OpenOptions{Cwd: work, SessionDir: t.TempDir(), AgentDir: t.TempDir(), Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	verify := func(s *Store, want ...string) {
		t.Helper()
		proj, err := s.Projection()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, msg := range ConvertToLLM(proj.Flat) {
			if msg.User == nil || msg.User.Timestamp != 123 || msg.Raw != nil || msg.User.Raw != nil || len(msg.User.SkillBlocks) != 0 {
				t.Fatalf("unexpected projected message: %+v", msg)
			}
			text, _ := msg.User.Content.(string)
			got = append(got, text)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("projected user text = %q, want %q", got, want)
		}
	}
	verify(store) // Start with a live cached projection before appending.
	id, err := store.AppendMessage(AgentMessage{Role: "user", User: &UserMessage{Role: "user", Timestamp: 123, Content: prompt, SkillBlocks: []string{block}}})
	if err != nil {
		t.Fatal(err)
	}
	verify(store, prompt, block)
	reopened, err := OpenFile(store.File(), work, true)
	if err != nil {
		t.Fatal(err)
	}
	verify(reopened, prompt, block)
	if recall, err := reopened.Recall(); err != nil || !slices.Equal(recall, []string{prompt}) {
		t.Fatalf("recall = %q, err = %v", recall, err)
	}
	var transcript []string
	if _, err := reopened.Timeline(false, 10, func(item TranscriptItem) bool {
		if item.Kind == KindUser {
			transcript = append(transcript, item.Text)
		}
		return true
	}); err != nil || !slices.Equal(transcript, []string{prompt, block}) {
		t.Fatalf("transcript users = %q, err = %v", transcript, err)
	}
	page, err := reopened.SearchVisible(t.Context(), SearchOptions{Query: prompt})
	if err != nil || !page.Complete || len(page.Matches) != 1 || page.Matches[0].EntryID != id {
		t.Fatalf("authored prompt search = %+v, err = %v", page, err)
	}
	page, err = reopened.SearchVisible(t.Context(), SearchOptions{Query: "SNAPSHOT_BODY"})
	if err != nil || !page.Complete || len(page.Matches) != 0 {
		t.Fatalf("skill body search = %+v, err = %v", page, err)
	}
	for _, tc := range []struct {
		replacement string
		want        []string
	}{
		{`null`, nil}, // Omit the original group, not a prior replacement.
		{`{"content":{"not":"user content"}}`, []string{prompt, block}},
		{`{"content":"edited"}`, []string{"edited"}},
	} {
		if _, err := reopened.AppendContextEdit(id, json.RawMessage(tc.replacement)); err != nil {
			t.Fatal(err)
		}
		verify(reopened, tc.want...)
	}
}

func TestSkillSnapshotsUseExactKeyAndRejectInvalidShapes(t *testing.T) {
	for _, member := range []string{`"psiSkills":null`, `"psiSkills":"block"`, `"psiSkills":[null]`, `"psiSkills":[1]`, `"psiSkills":[""]`} {
		var message AgentMessage
		if err := json.Unmarshal([]byte(`{"role":"user","content":"prompt",`+member+`}`), &message); err == nil {
			t.Errorf("decoded invalid snapshot shape: %s", member)
		}
	}
	var message AgentMessage
	if err := json.Unmarshal([]byte(`{"role":"user","content":"prompt","PsiSkills":["not an exact key"]}`), &message); err != nil || message.User == nil || len(message.User.SkillBlocks) != 0 {
		t.Fatalf("alias key affected the user message: %+v, err = %v", message, err)
	}
}
