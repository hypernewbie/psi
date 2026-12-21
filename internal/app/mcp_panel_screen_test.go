package app

import (
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/testutil"
)

// mcpPanelScreen consumes only newly appended bytes from startBumpREPL's
// notifyingBuffer into a VT model so assertions use the current frame.
type mcpPanelScreen struct {
	out      *notifyingBuffer
	consumed int
	model    *testutil.VTModel
}

func newMCPPanelScreen(out *notifyingBuffer) *mcpPanelScreen {
	return &mcpPanelScreen{out: out, model: testutil.NewVTModel(80, 24)}
}

func (s *mcpPanelScreen) feed() {
	data := []byte(s.out.String())
	if len(data) > s.consumed {
		s.model.Feed(data[s.consumed:])
		s.consumed = len(data)
	}
}

func (s *mcpPanelScreen) text() string {
	s.feed()
	return s.model.Text()
}

func mcpPanelSelectedLine(text, name string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "→") && strings.Contains(line, name) {
			return line, true
		}
	}
	return "", false
}

func mcpPanelSelectedOption(text, option string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "→") && strings.Contains(line, option) {
			return true
		}
	}
	return false
}

func mcpPanelTextHasRow(text, row string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, row) {
			return true
		}
	}
	return false
}

func mcpPanelTextLineHas(text string, parts ...string) bool {
	for _, line := range strings.Split(text, "\n") {
		all := true
		for _, part := range parts {
			if !strings.Contains(line, part) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

func waitMCPPanelScreenSelected(t *testing.T, screen *mcpPanelScreen, description, name string) {
	t.Helper()
	waitMCPPanelScreen(t, screen, description, func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		_, ok := mcpPanelSelectedLine(text, name)
		return ok
	})
}

func waitMCPPanelScreenOptionSelected(t *testing.T, screen *mcpPanelScreen, description, option string) {
	t.Helper()
	waitMCPPanelScreen(t, screen, description, func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && mcpPanelSelectedOption(text, option)
	})
}

func waitMCPPanelScreenEditor(t *testing.T, screen *mcpPanelScreen, description string) {
	t.Helper()
	waitMCPPanelScreen(t, screen, description, func(string) bool {
		return semanticEditorReady(screen.model)
	})
}

func waitMCPPanelScreen(t *testing.T, screen *mcpPanelScreen, description string, match func(string) bool) {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		screen.feed()
		if match(screen.model.Text()) {
			return
		}
		select {
		case <-screen.out.notify:
		case <-timer.C:
			t.Fatalf("timeout waiting for %s: %q", description, screen.model.Text())
		}
	}
}
