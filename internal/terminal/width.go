package terminal

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// Use one Unicode width policy for editing, wrapping, clipping, and cursor moves.
func Graphemes(s string) []string {
	var out []string
	gr := uniseg.NewGraphemes(s)
	for gr.Next() {
		out = append(out, gr.Str())
	}
	return out
}

func GraphemeWidth(s string) int {
	// UTS #51 keycap sequences occupy two terminal cells. uniseg v0.4.7
	// measures their ASCII base as one cell, even with emoji presentation.
	if isKeycapCluster(s) {
		return 2
	}
	return uniseg.StringWidth(s)
}

// secretGraphemeWidth applies the same keycap width exception to a byte
// grapheme. It avoids converting a secret draft to a Go string.
func secretGraphemeWidth(cluster []byte, width int) int {
	// U+20E3 COMBINING ENCLOSING KEYCAP. uniseg v0.4.7 reports the ASCII base
	// as one cell, but terminals render the combined keycap in two cells.
	if len(cluster) > 0 && bytes.HasSuffix(cluster, []byte("\u20e3")) && isKeycapBase(cluster[0]) {
		return 2
	}
	return width
}

func isKeycapCluster(cluster string) bool {
	// U+20E3 COMBINING ENCLOSING KEYCAP follows the ASCII base.
	return len(cluster) > 0 && isKeycapBase(cluster[0]) && strings.HasSuffix(cluster, "\u20e3")
}

func graphemeCellWidth(cluster string, measured int) int {
	if isKeycapCluster(cluster) {
		return 2
	}
	return measured
}

func isKeycapBase(b byte) bool {
	return b == '#' || b == '*' || (b >= '0' && b <= '9')
}

func CellWidth(s string) int {
	cells := 0
	state := -1
	for len(s) > 0 {
		ascii := 0
		for ascii < len(s) && printableASCII(s[ascii]) {
			ascii++
		}
		if ascii == len(s) {
			return cells + ascii
		}
		// A non-ASCII mark can join the last printable ASCII base.
		if ascii > 0 && s[ascii] >= utf8.RuneSelf {
			ascii--
		}
		if ascii > 0 {
			cells += ascii
			s = s[ascii:]
			state = -1 // Start the Unicode walk at the next known boundary.
		}
		cluster, rest, width, next := uniseg.FirstGraphemeClusterInString(s, state)
		if cluster == "\t" {
			cells += 8 - cells%8
		} else {
			cells += graphemeCellWidth(cluster, width)
		}
		s, state = rest, next
	}
	return cells
}

func RuneWidth(r rune) int { return GraphemeWidth(string(r)) }

// SliceCells returns the part of s that starts at startCells and spans at most
// maxCells cells. It uses the same grapheme and width policy as the editor so
// a picker query and its cursor column always agree.
func SliceCells(s string, startCells, maxCells int) string {
	if maxCells <= 0 {
		return ""
	}
	if startCells <= 0 {
		return TruncateToWidth(s, maxCells)
	}
	cells := 0
	var out strings.Builder
	gr := uniseg.NewGraphemes(s)
	for gr.Next() {
		w := GraphemeWidth(gr.Str())
		if cells+w <= startCells {
			cells += w
			continue
		}
		if cells+w > startCells+maxCells {
			break
		}
		out.WriteString(gr.Str())
		cells += w
	}
	return out.String()
}

func TruncateToWidth(s string, maxCells int) string {
	var out strings.Builder
	cells := 0
	gr := uniseg.NewGraphemes(s)
	for gr.Next() {
		width := GraphemeWidth(gr.Str())
		if gr.Str() == "\t" {
			width = 8 - cells%8
		}
		if cells+width > maxCells {
			break
		}
		out.WriteString(gr.Str())
		cells += width
	}
	return out.String()
}
