package terminal

import (
	"regexp"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/theme"
)

const bannerHints = "esc interrupt · ctrl+c/ctrl+d clear/exit · / commands"

func TestPsiBannerRendersTwoLineMarkWithVersionAndHints(t *testing.T) {
	lines := PsiBanner("1.2.3", bannerHints, 80, nil, true)
	if len(lines) != 2 {
		t.Fatalf("banner lines = %d, want 2: %q", len(lines), lines)
	}
	if lines[0] != "Ψ v1.2.3" {
		t.Fatalf("logo line = %q", lines[0])
	}
	if lines[1] != bannerHints {
		t.Fatalf("hints line = %q", lines[1])
	}
	for i, line := range lines {
		if strings.Contains(line, "\x1b") {
			t.Fatalf("no-color banner line %d carries escape codes: %q", i, line)
		}
		if strings.ContainsAny(line, "\r\n") {
			t.Fatalf("banner line %d spans rows: %q", i, line)
		}
	}
}

func TestPsiBannerMarkCannotSplitAcrossRows(t *testing.T) {
	lines := PsiBanner("1.2.3", bannerHints, 80, nil, true)
	if !strings.HasPrefix(lines[0], "Ψ ") {
		t.Fatalf("mark line must start with the single Ψ glyph: %q", lines[0])
	}
	for i, line := range lines {
		if strings.ContainsAny(line, "▀▄") {
			t.Fatalf("banner line %d still packs pixels across rows: %q", i, line)
		}
	}
	if strings.ContainsAny(lines[1], "Ψ█▀▄") {
		t.Fatalf("hints line must not carry a logo fragment: %q", lines[1])
	}
	if CellWidth("Ψ") != 1 {
		t.Fatal("Ψ must stay one cell wide or the header misaligns")
	}
}

func TestPsiBannerNarrowTerminalsGetPlainTextFallback(t *testing.T) {
	lines := PsiBanner("0.1.0-dev", bannerHints, 20, nil, true)
	if len(lines) != 2 || lines[0] != "psi v0.1.0-dev" || lines[1] != bannerHints {
		t.Fatalf("fallback banner = %q, want version line then hints", lines)
	}
}

func TestPsiBannerFallbackThresholdFitsBothLines(t *testing.T) {
	versionText := "v1.2.3"
	threshold := 2 + max(CellWidth(versionText), CellWidth(bannerHints))
	if got := PsiBanner("1.2.3", bannerHints, threshold, nil, true); len(got) != 2 || got[0] != "Ψ v1.2.3" {
		t.Fatalf("width %d must still fit the mark: %q", threshold, got)
	}
	if got := PsiBanner("1.2.3", bannerHints, threshold-1, nil, true); len(got) != 2 || got[0] != "psi v1.2.3" {
		t.Fatalf("width %d must fall back to plain text: %q", threshold-1, got)
	}
}

func TestPsiBannerPaintsMarkInFixedBrandColor(t *testing.T) {
	generated := theme.GenerateSystemThemeColors(theme.SystemThemeInput{AppearanceHint: "light"})
	tm, err := theme.NewResolvedTheme("system", generated.Appearance, generated.Colors, theme.ColorMode256, generated.Dim)
	if err != nil {
		t.Fatal(err)
	}
	lines := PsiBanner("1.2.3", bannerHints, 80, tm, false)
	violet, err := theme.ForegroundANSI(psiViolet, tm.Mode)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lines[0], violet+"Ψ") {
		t.Fatalf("mark lost its brand color: %q", lines[0])
	}
	if !strings.Contains(lines[0], "v1.2.3") {
		t.Fatalf("logo line lost the version: %q", lines[0])
	}
	if lines[1] != bannerHints {
		t.Fatalf("hints line must stay unstyled: %q", lines[1])
	}
	if plain := stripEscapes(lines[0]); plain != "Ψ v1.2.3" {
		t.Fatalf("styled mark must strip to the plain mark: %q", plain)
	}
}

var ansiPattern = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripEscapes(s string) string {
	return ansiPattern.ReplaceAllString(s, "")
}
