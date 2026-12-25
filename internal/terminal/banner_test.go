package terminal

import (
	"regexp"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/theme"
)

const bannerHints = "esc interrupt · ctrl+c/ctrl+d clear/exit · / commands"

func TestPsiBannerRendersTwoLineMarkWithVersionAndHints(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "") // Apple Terminal uses the wordmark instead of block art.
	lines := PsiBanner("1.2.3", bannerHints, 80, nil, true)
	if len(lines) != 2 {
		t.Fatalf("banner lines = %d, want 2: %q", len(lines), lines)
	}
	if lines[0] != "█ ▄ █ v1.2.3" {
		t.Fatalf("logo line = %q", lines[0])
	}
	if lines[1] != " ▀█▀  "+bannerHints {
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

func TestPsiBannerLogoMatchesPsiPixelMap(t *testing.T) {
	top, bottom := psiLogoLines(theme.ColorMode256, true)
	// The 5x4 grid packed into half blocks: arms outside, stem middle.
	if top != "█ ▄ █" {
		t.Fatalf("logo top = %q, want the arm/stem/arm row", top)
	}
	if bottom != " ▀█▀ " {
		t.Fatalf("logo bottom = %q, want the merge row", bottom)
	}
	// Five cells per row: the mark keeps Pi's 4-cell anatomy, one wider.
	if CellWidth(top) != 5 || CellWidth(bottom) != 5 {
		t.Fatalf("logo rows must be 5 cells wide: %q %q", top, bottom)
	}
}

func TestPsiBannerNarrowTerminalsGetPlainTextFallback(t *testing.T) {
	lines := PsiBanner("0.1.0-dev", bannerHints, 20, nil, true)
	if len(lines) != 2 || lines[0] != "psi v0.1.0-dev" || lines[1] != bannerHints {
		t.Fatalf("fallback banner = %q, want version line then hints", lines)
	}
}

func TestPsiBannerFallbackThresholdFitsBothLines(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "")
	versionText := "v1.2.3"
	threshold := 5 + 1 + max(CellWidth(versionText), CellWidth(bannerHints))
	if got := PsiBanner("1.2.3", bannerHints, threshold, nil, true); len(got) != 2 || got[0] != "█ ▄ █ v1.2.3" {
		t.Fatalf("width %d must still fit the mark: %q", threshold, got)
	}
	if got := PsiBanner("1.2.3", bannerHints, threshold-1, nil, true); len(got) != 2 || got[0] != "psi v1.2.3" {
		t.Fatalf("width %d must fall back to plain text: %q", threshold-1, got)
	}
}

func TestPsiBannerPaintsMarkInFixedBrandColors(t *testing.T) {
	generated := theme.GenerateSystemThemeColors(theme.SystemThemeInput{AppearanceHint: "light"})
	tm, err := theme.NewResolvedTheme("system", generated.Appearance, generated.Colors, theme.ColorMode256, generated.Dim)
	if err != nil {
		t.Fatal(err)
	}
	lines := psiBannerWithLogo("1.2.3", bannerHints, 80, tm, false, true)
	violet, err := theme.ForegroundANSI(psiViolet, tm.Mode)
	if err != nil {
		t.Fatal(err)
	}
	amber, err := theme.ForegroundANSI(psiAmber, tm.Mode)
	if err != nil {
		t.Fatal(err)
	}
	teal, err := theme.ForegroundANSI(psiTeal, tm.Mode)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lines[0], violet+"█") || !strings.Contains(lines[0], amber+"▄") || !strings.Contains(lines[0], teal+"█") {
		t.Fatalf("mark lost its brand colors: %q", lines[0])
	}
	if !strings.Contains(lines[0], "v1.2.3") {
		t.Fatalf("logo line lost the version: %q", lines[0])
	}
	// The header assembles Pi's way: logo run, space, dim version.
	top, _ := psiLogoLines(tm.Mode, false)
	if !strings.HasPrefix(lines[0], top+" ") {
		t.Fatalf("logo line must start with the painted logo run: %q", lines[0])
	}
	// Pi closes each painted logo run with a full reset, not a color reset.
	if strings.Contains(top, "\x1b[39m") || strings.Count(top, ansiReset) != 3 {
		t.Fatalf("logo runs must close with Pi's reset: %q", top)
	}
	if plain := stripEscapes(lines[1]); !strings.Contains(plain, " ▀█▀ ") {
		t.Fatalf("hints line lost the mark: %q", plain)
	}
}

func TestPsiBannerWordmarkFallbackHasNoHalfBlocks(t *testing.T) {
	lines := psiBannerWithLogo("1.2.3", bannerHints, 80, nil, true, false)
	if len(lines) != 2 {
		t.Fatalf("wordmark banner lines = %d, want 2: %q", len(lines), lines)
	}
	if lines[0] != "Psi v1.2.3" {
		t.Fatalf("wordmark line = %q", lines[0])
	}
	if lines[1] != bannerHints {
		t.Fatalf("hints line = %q", lines[1])
	}
	for i, line := range lines {
		if strings.ContainsAny(line, "▀▄█") {
			t.Fatalf("wordmark banner line %d must not use block art: %q", i, line)
		}
	}
}

var ansiPattern = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripEscapes(s string) string {
	return ansiPattern.ReplaceAllString(s, "")
}

func TestAppleTerminalSessionMatchesPiRule(t *testing.T) {
	if !appleTerminalSession("Apple_Terminal", "darwin") {
		t.Fatal("darwin Apple_Terminal must take the wordmark")
	}
	for _, tc := range [][2]string{
		{"Apple_Terminal", "linux"},
		{"Apple_Terminal", "windows"},
		{"iTerm.app", "darwin"},
		{"vscode", "darwin"},
		{"", "darwin"},
		{"Apple_Terminal ", "darwin"},
	} {
		if appleTerminalSession(tc[0], tc[1]) {
			t.Fatalf("(%q, %q) must keep the logo", tc[0], tc[1])
		}
	}
}
