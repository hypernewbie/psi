//go:build unix

package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

func TestProfileSession(t *testing.T) {
	binary := rpcTestBinary()
	if binary == "" {
		t.Skip("requires -psi-test-binary")
	}
	home := t.TempDir()
	work := filepath.Join(t.TempDir(), `[test]"`+strings.Repeat("long-path-", 8))
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	agent := filepath.Join(home, "agent")
	reviewSettings(t, agent, server.URL)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agent, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("seed message")); err != nil {
		t.Fatal(err)
	}
	// Compare two disk reads so serialization defaults are identical.
	seed, err := session.OpenFile(store.File(), work, false)
	if err != nil {
		t.Fatal(err)
	}
	before, err := seed.Projection()
	if err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agent, "--deny-project", "--no-tools", "--session", store.File())
	waitScreenState(q, "ready", semanticEditorReady)
	var heaps []string
	if expectProfile {
		heaps = append(heaps, saveProfileHeap(q, heaps))
		heaps = append(heaps, saveProfileHeap(q, heaps))
		q.pending = ""
		webCardResize(t, q, 48, 40)
		q.wait("\x1b[2J\x1b[H\x1b[3J")
		q.waitScreenMatch("both paths on redraw", func(text string) bool {
			flat := strings.ReplaceAll(text, "\n", "")
			_, tail, ok := strings.Cut(flat, strconv.Quote(heaps[0]))
			return ok && strings.Contains(tail, strconv.Quote(heaps[1]))
		})
		q.write("/new\r")
		q.waitScreen("New session started")
		heaps = append(heaps, saveProfileHeap(q, heaps))
	}
	q.write("/quit\r")
	q.finish()
	raw := q.drainOutputAfterExit()
	if !strings.HasSuffix(raw, quitReleaseMarker) || requests.Load() != 0 {
		t.Fatalf("release or request mismatch: requests=%d", requests.Load())
	}
	loaded, err := session.OpenFile(store.File(), work, false)
	if err != nil {
		t.Fatal(err)
	}
	after, err := loaded.Projection()
	if err != nil || !reflect.DeepEqual(before.Flat, after.Flat) {
		t.Fatalf("session messages changed: %v", err)
	}
	checkCaptures(t, work, expectProfile, heaps)
	if !expectProfile {
		checkNoNotice(t, raw)
		return
	}
	for _, view := range [][]string{{"-top", "-inuse_space"}, {"-top", "-alloc_space"}, {"-tree", "-inuse_space"}} {
		// checkCaptures already verified the individual -top live reports.
		if view[0] != "-top" || view[1] != "-inuse_space" {
			for _, path := range heaps[:2] {
				profileTool(t, "pprof", view[0], view[1], binary, path)
			}
		}
		profileTool(t, "pprof", view[0], view[1], "-base="+heaps[0], binary, heaps[1])
	}
}

func saveProfileHeap(q *reviewPTY, previous []string) string {
	q.t.Helper()
	q.write("/heap\r")
	saved := regexp.MustCompile(`Heap saved: ("(?:[^"\\]|\\.)+/heap-[0-9]+\.pprof")`)
	var path string
	q.waitScreenMatch("new heap filename", func(text string) bool {
		for _, match := range saved.FindAllStringSubmatch(strings.ReplaceAll(text, "\n", ""), -1) {
			name, err := strconv.Unquote(match[1])
			if err == nil && !slices.Contains(previous, name) {
				path = name
				return true
			}
		}
		return false
	})
	return path
}
