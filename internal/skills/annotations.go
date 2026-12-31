package skills

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ExpandAnnotations loads argument-free instruction snapshots from authored
// text. It does not rewrite the prompt or scan the snapshots.
func ExpandAnnotations(ctx context.Context, list []Skill, text string) (blocks, warnings []string) {
	if ctx.Err() != nil || !strings.Contains(text, "/skill:") {
		return nil, nil
	}
	seen := make(map[string]bool)
	for name := range annotationNames(text) {
		// A cancellation stops further file reads. Invoke bounds each read.
		if ctx.Err() != nil {
			break
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		block, err := Invoke(list, name, "")
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Skill %q unavailable; skipped.", name))
			continue
		}
		blocks = append(blocks, block)
	}
	return blocks, warnings
}

// LeadingAnnotation reports whether the first non-space text is a valid
// reference, independent of catalog availability.
func LeadingAnnotation(text string) bool {
	return annotationName(strings.TrimSpace(text)) != ""
}

// annotationName reads a name at the current position, never a prefix of an
// invalid identifier or a reference with a path or URL suffix.
func annotationName(text string) string {
	rest, ok := strings.CutPrefix(text, "/skill:")
	if !ok {
		return ""
	}
	end := 0
	for end < len(rest) {
		c := rest[end]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			break
		}
		end++
	}
	name := rest[:end]
	if name == "" || len(validateName(name)) != 0 {
		return ""
	}
	// Period, colon, question mark and exclamation mark can also occur in
	// filenames or URLs. Accept them only at the end of the reference.
	tail := strings.TrimLeft(rest[end:], ".:?!")
	if tail == "" {
		return name
	}
	next, _ := utf8.DecodeRuneInString(tail)
	// ASCII sentence punctuation and the corresponding CJK sentence and
	// closing punctuation (including the ideographic full stop and corner brackets).
	if unicode.IsSpace(next) || strings.ContainsRune(",;)]}，。；：？！）】」』", next) {
		return name
	}
	return ""
}

// annotationNames scans forward through authored prose, skipping literal
// quotes, inline code and Markdown fence spans.
func annotationNames(text string) func(func(string) bool) {
	return func(yield func(string) bool) {
		fences := annotationFences(text)
		sourceLen := len(text)
		prev := '\n'
		var quote rune
		var ticks int
		for len(text) > 0 {
			if offset := sourceLen - len(text); len(fences) > 0 && offset >= fences[0].start {
				if skip := fences[0].end - offset; skip > 0 {
					text = text[skip:]
					prev = '\n'
				}
				fences = fences[1:]
				continue
			}
			ch, size := utf8.DecodeRuneInString(text)
			switch {
			case ch == '`' && quote == 0:
				size = markerLength(text, '`')
				if ticks == size {
					ticks = 0
				} else if ticks == 0 {
					ticks = size
				}
			case ticks != 0:
			case ch == '\\' && size < len(text):
				ch, size = utf8.DecodeRuneInString(text[1:])
				size++
			case quote != 0:
				if ch == quote {
					next, _ := utf8.DecodeRuneInString(text[size:])
					if (ch != '\'' && ch != '’') || !annotationWord(prev) || !annotationWord(next) {
						quote = 0
					}
				}
			default:
				switch ch {
				case '"':
					quote = ch
				case '\'':
					// An apostrophe after a letter or digit is part of prose.
					if !annotationWord(prev) {
						quote = ch
					}
				case '‘': // LEFT SINGLE QUOTATION MARK
					quote = '’' // RIGHT SINGLE QUOTATION MARK
				case '“': // LEFT DOUBLE QUOTATION MARK
					quote = '”' // RIGHT DOUBLE QUOTATION MARK
				case '「': // LEFT CORNER BRACKET (quotation mark)
					quote = '」' // RIGHT CORNER BRACKET
				case '『': // LEFT WHITE CORNER BRACKET (quotation mark)
					quote = '』' // RIGHT WHITE CORNER BRACKET
				case '/':
					if unicode.IsSpace(prev) || strings.ContainsRune("([{", prev) {
						if name := annotationName(text); name != "" && !yield(name) {
							return
						}
					}
				}
			}
			prev, text = ch, text[size:]
		}
	}
}

func annotationWord(ch rune) bool {
	return unicode.IsLetter(ch) || unicode.IsDigit(ch)
}

func markerLength(text string, marker byte) int {
	n := 0
	for n < len(text) && text[n] == marker {
		n++
	}
	return n
}
