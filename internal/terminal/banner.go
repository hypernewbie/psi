package terminal

import (
	"os"
	"runtime"

	"github.com/hypernewbie/psi/internal/theme"
)

// Fixed brand colors for the startup mark. Pi's logo (pi-logo.ts) stays
// constant across themes and only follows the terminal color mode; psi's mark
// does the same with its own trio: violet left arm, amber stem, teal right
// arm.
var (
	psiViolet = theme.RGBColor(172, 140, 250)
	psiAmber  = theme.RGBColor(240, 190, 105)
	psiTeal   = theme.RGBColor(84, 196, 176)
)

// ansiReset closes each painted logo run, like Pi's RESET in pi-logo.ts.
const ansiReset = "\x1b[0m"

// The psi logo is 5 cells wide and 2 lines tall, packed from a 5x4 pixel grid
// the way Pi packs its 4x4 grid with half blocks (pi-logo.ts): each cell shows
// two vertical pixels, "▀" for an upper fill over a lower fill, "█" for a full
// fill, " " for empty. Pi's comment documents its grid; here is psi's:
//
//	violet .     .     .     teal    arms rise above the stem
//	violet .     amber .     teal    stem starts below the arm tops
//	.      violet amber teal .       arms curve in and merge with the stem
//	.      .     amber .     .       bare stem to the baseline
//
// Every packed cell holds at most one painted pixel, so foreground fills
// suffice — except the stem's top cell (empty over amber), which needs the
// lower-half "▄". Pi's grid never stacks empty over filled, so its three
// glyphs are enough there; "▄" is the same half-block mechanism.
func psiLogoLines(mode theme.ColorMode, noColor bool) (top, bottom string) {
	fg := func(color theme.Color) string {
		if noColor {
			return ""
		}
		seq, err := theme.ForegroundANSI(color, mode)
		if err != nil {
			return ""
		}
		return seq
	}
	reset := ansiReset
	if noColor {
		reset = ""
	}
	top = fg(psiViolet) + "█" + reset +
		" " +
		fg(psiAmber) + "▄" + reset +
		" " +
		fg(psiTeal) + "█" + reset
	bottom = " " +
		fg(psiViolet) + "▀" + reset +
		fg(psiAmber) + "█" + reset +
		fg(psiTeal) + "▀" + reset +
		" "
	return top, bottom
}

// psiWordmark is the text fallback for the logo, like Pi's piWordmark: the
// name in the brand colors, one per letter.
func psiWordmark(mode theme.ColorMode, noColor bool) string {
	if noColor {
		return "Psi"
	}
	paint := func(letter string, color theme.Color) string {
		seq, err := theme.ForegroundANSI(color, mode)
		if err != nil {
			return letter
		}
		return seq + letter + ansiReset
	}
	return paint("P", psiViolet) + paint("s", psiAmber) + paint("i", psiTeal)
}

// appleTerminalSession ports Pi's isAppleTerminalSession (tui/terminal.ts):
// Apple Terminal draws gaps between rows and misaligns the half blocks, so it
// gets the text wordmark instead.
func appleTerminalSession(termProgram, goos string) bool {
	return goos == "darwin" && termProgram == "Apple_Terminal"
}

func supportsPsiLogo() bool {
	return !appleTerminalSession(os.Getenv("TERM_PROGRAM"), runtime.GOOS)
}

// PsiBanner renders the two startup header lines. The assembly mirrors Pi's
// withLogo in interactive-mode.ts: the logo's first line carries the dim
// version beside it, its second line the key hints; terminals that cannot
// render the logo get the wordmark with the version instead, hints below.
// Narrow terminals get the plain text fallback.
func PsiBanner(version, hints string, width int, tm *theme.Theme, noColor bool) []string {
	return psiBannerWithLogo(version, hints, width, tm, noColor, supportsPsiLogo())
}

func psiBannerWithLogo(version, hints string, width int, tm *theme.Theme, noColor bool, showLogo bool) []string {
	// Single-row values: a newline in either field must never become extra
	// physical rows in the header.
	versionText := "v" + SanitizeStatusRow(version)
	hints = SanitizeStatusRow(hints)
	if width < 5+1+max(CellWidth(versionText), CellWidth(hints)) {
		return []string{Sanitize("psi v" + version), hints}
	}
	mode := theme.ColorMode256
	if tm != nil && tm.Mode != "" {
		mode = tm.Mode
	}
	if !showLogo {
		return []string{psiWordmark(mode, noColor) + " " + bannerStyle(versionText, "dim", tm, noColor), hints}
	}
	top, bottom := psiLogoLines(mode, noColor)
	return []string{
		top + " " + bannerStyle(versionText, "dim", tm, noColor),
		bottom + " " + hints,
	}
}

func bannerStyle(text, token string, tm *theme.Theme, noColor bool) string {
	if noColor || tm == nil || text == "" {
		return text
	}
	styled, err := tm.Style(text, token, "", theme.TextStyle{})
	if err != nil {
		return text
	}
	return styled
}
