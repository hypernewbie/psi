//go:build localperf

package app

import (
	"fmt"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

func BenchmarkReadSessionPage(b *testing.B) {
	for _, depth := range []int{16, 512} {
		for _, mode := range []string{"Cold", "Warm"} {
			b.Run(fmt.Sprintf("Depth%d/%s", depth, mode), func(b *testing.B) {
				dir := b.TempDir()
				store, err := session.New(session.OpenOptions{Cwd: dir, AgentDir: dir, SessionDir: dir, Persist: false})
				if err != nil {
					b.Fatal(err)
				}
				const payload = "short page"
				var parent, leaf string
				for range depth {
					parent = leaf
					leaf, err = store.AppendMessage(agentMessageUser(payload))
					if err != nil {
						b.Fatal(err)
					}
				}
				r := &runtime{store: store}
				invocation := tools.Invocation{Arguments: map[string]any{"action": "page", "entryId": parent, "offset": 0}}
				page := session.HistoryPage{EntryID: parent, Total: len(payload)}
				want := page.Header() + payload
				check := func(result tools.Result) {
					if result.IsError || len(result.Content) != 1 || result.Content[0].Text != want {
						b.Fatalf("unexpected page: %+v", result)
					}
				}
				if mode == "Warm" {
					check(r.readSessionHandler(b.Context(), invocation))
				}
				b.ReportAllocs()
				b.StopTimer()
				b.ResetTimer()
				for range b.N {
					if mode == "Cold" {
						if err := store.Branch(parent); err != nil {
							b.Fatal(err)
						}
						if err := store.Branch(leaf); err != nil {
							b.Fatal(err)
						}
					}
					b.StartTimer()
					result := r.readSessionHandler(b.Context(), invocation)
					b.StopTimer()
					check(result)
				}
			})
		}
	}
}
