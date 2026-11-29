package terminal

import (
	"github.com/hypernewbie/psi/internal/theme"
)

// psiViolet is the fixed brand color of the startup mark. Like Pi's logo
// (pi-logo.ts), it stays constant across themes and only follows the terminal
// color mode.
var psiViolet = theme.RGBColor(172, 140, 250)

// The startup mark is psi's namesake letter: one Ψ glyph beside the dim
// version, with the key hints on the line below (Pi's header anatomy in
// pi-logo.ts: logo with version beside it, hints underneath).
//
// A single glyph is deliberate. The previous mark packed a Ψ out of half
// blocks ("█ ▄ █" over " ▀█▀ "), which only reads as one letter while its two
// rows stay pixel-adjacent. Any gap between the rows — Apple Terminal draws
// one and misaligns the halves, which is why Pi gates its half-block logo
// behind supportsPiLogo — splits the letter apart. One glyph has no
// inter-row alignment to break, in any terminal.
func PsiBanner(version, hints string, width int, tm *theme.Theme, noColor bool) []string {
	// Single-row values: a newline in either field must never become extra
	// physical rows in the header.
	versionText := "v" + SanitizeStatusRow(version)
	hints = SanitizeStatusRow(hints)
	if width < 2+max(CellWidth(versionText), CellWidth(hints)) {
		// Pi's wordmark fallback: the version line first, key hints below.
		return []string{Sanitize("psi v" + version), hints}
	}
	mode := theme.ColorMode256
	if tm != nil && tm.Mode != "" {
		mode = tm.Mode
	}
	mark := "Ψ"
	if !noColor {
		if seq, err := theme.ForegroundANSI(psiViolet, mode); err == nil {
			mark = seq + mark + "\x1b[39m"
		}
	}
	top := mark + " " + bannerStyle(versionText, "dim", tm, noColor)
	return []string{top, hints}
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
