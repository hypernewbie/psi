package terminal

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rivo/uniseg"

	pitheme "github.com/hypernewbie/psi/internal/theme"
)

// ThemeToken names the Pi semantic roles used by psi's regular-mode components.
// The selected, resolved theme supplies their colors.
type ThemeToken string

const (
	TokenText               ThemeToken = "text"
	TokenThinkingText       ThemeToken = "thinkingText"
	TokenMuted              ThemeToken = "muted"
	TokenBorder             ThemeToken = "border"
	TokenAccent             ThemeToken = "accent"
	TokenSuccess            ThemeToken = "success"
	TokenWarning            ThemeToken = "warning"
	TokenError              ThemeToken = "error"
	TokenHeading            ThemeToken = "mdHeading"
	TokenCode               ThemeToken = "mdCode"
	TokenCodeBlock          ThemeToken = "mdCodeBlock"
	TokenLink               ThemeToken = "mdLink"
	TokenQuote              ThemeToken = "mdQuote"
	TokenQuoteBorder        ThemeToken = "mdQuoteBorder"
	TokenLinkURL            ThemeToken = "mdLinkUrl"
	TokenCodeFence          ThemeToken = "mdCodeBlockBorder"
	TokenHorizontalRule     ThemeToken = "mdHr"
	TokenListBullet         ThemeToken = "mdListBullet"
	TokenUserMessageText    ThemeToken = "userMessageText"
	TokenUserMessageBg      ThemeToken = "userMessageBg"
	TokenToolTitle          ThemeToken = "toolTitle"
	TokenToolOutput         ThemeToken = "toolOutput"
	TokenToolPendingBg      ThemeToken = "toolPendingBg"
	TokenToolSuccessBg      ThemeToken = "toolSuccessBg"
	TokenToolErrorBg        ThemeToken = "toolErrorBg"
	TokenCustomMessageBg    ThemeToken = "customMessageBg"
	TokenCustomMessageLabel ThemeToken = "customMessageLabel"
	TokenCustomMessageText  ThemeToken = "customMessageText"
	TokenDim                ThemeToken = "dim"
	TokenSelectedBg         ThemeToken = "selectedBg"
	TokenThinkingOff        ThemeToken = "thinkingOff"
	TokenThinkingMinimal    ThemeToken = "thinkingMinimal"
	TokenThinkingLow        ThemeToken = "thinkingLow"
	TokenThinkingMedium     ThemeToken = "thinkingMedium"
	TokenThinkingHigh       ThemeToken = "thinkingHigh"
	TokenThinkingXhigh      ThemeToken = "thinkingXhigh"
	TokenThinkingMax        ThemeToken = "thinkingMax"
)

// Pi's indexed fallback maps semantic families to terminal palette slots. The
// neutral family is terminal-default; secondary neutral text is faint (SGR 2).
// Thinking levels use Pi's indexed slate/blue/periwinkle/violet/magenta/red map.
func tokenSGR(token ThemeToken) string {
	switch token {
	case TokenMuted, TokenDim, TokenCustomMessageLabel, TokenQuote, TokenQuoteBorder, TokenCodeFence, TokenHorizontalRule:
		return "2"
	case TokenBorder, TokenThinkingMinimal, TokenThinkingLow, TokenLinkURL:
		return "34" // palette slot 4, blue
	case TokenAccent, TokenCode, TokenThinkingHigh, TokenListBullet, TokenToolTitle:
		return "35" // palette slot 5, violet
	case TokenCodeBlock, TokenSuccess:
		return "32" // palette slot 2, green
	case TokenWarning, TokenHeading:
		return "33" // palette slot 3, yellow
	case TokenError:
		return "31" // palette slot 1, red
	case TokenLink:
		return "34" // Pi's mdLink uses the blue family, palette slot 4
	case TokenThinkingMedium:
		return "36" // palette slot 6, calamine
	case TokenThinkingXhigh:
		return "95" // palette slot 13, bright magenta
	case TokenThinkingMax:
		return "31"
	default:
		return ""
	}
}

func thinkingToken(level string) ThemeToken {
	switch level {
	case "minimal":
		return TokenThinkingMinimal
	case "low":
		return TokenThinkingLow
	case "medium":
		return TokenThinkingMedium
	case "high":
		return TokenThinkingHigh
	case "xhigh":
		return TokenThinkingXhigh
	case "max":
		return TokenThinkingMax
	default:
		return TokenThinkingOff
	}
}

type StyledSpan struct {
	Text          string
	Token         ThemeToken
	Background    ThemeToken
	Bold          bool
	Italic        bool
	Underline     bool
	Strikethrough bool
}

// StyledRow contains untrusted, plain-text spans. Only Serialize generates
// SGR. Cell width is always measured from Plain, never from ANSI bytes.
type StyledRow struct {
	Spans   []StyledSpan
	Surface ThemeToken
}

func (r StyledRow) Plain() string {
	var b strings.Builder
	for _, span := range r.Spans {
		b.WriteString(SanitizeStatusRow(span.Text))
	}
	return b.String()
}

func (r StyledRow) Width() int { return CellWidth(r.Plain()) }

func (r StyledRow) Serialize(noColor bool) string { return r.SerializeWithTheme(nil, noColor) }

// SerializeWithTheme serializes trusted semantic roles through a resolved Pi theme.
func (r StyledRow) SerializeWithTheme(palette *pitheme.Theme, noColor bool) string {
	var b strings.Builder
	var text strings.Builder
	var active StyledSpan
	activeSet := false
	flush := func() {
		if text.Len() == 0 {
			return
		}
		if palette != nil && !noColor {
			attributes := pitheme.TextStyle{Bold: active.Bold, Italic: active.Italic, Underline: active.Underline, Strikethrough: active.Strikethrough}
			styled, err := palette.Style(text.String(), string(active.Token), string(active.Background), attributes)
			if err == nil {
				b.WriteString(styled)
			} else {
				b.WriteString(text.String())
			}
		} else {
			var codes []string
			if !noColor {
				if sgr := tokenSGR(active.Token); sgr != "" {
					codes = append(codes, sgr)
				}
				if active.Bold {
					codes = append(codes, "1")
				}
				if active.Italic {
					codes = append(codes, "3")
				}
				if active.Underline {
					codes = append(codes, "4")
				}
				if active.Strikethrough {
					codes = append(codes, "9")
				}
			}
			if len(codes) > 0 {
				b.WriteString("\x1b[")
				b.WriteString(strings.Join(codes, ";"))
				b.WriteByte('m')
			}
			b.WriteString(text.String())
			if len(codes) > 0 {
				b.WriteString("\x1b[0m")
			}
		}
		text.Reset()
	}
	for _, span := range r.Spans {
		plain := SanitizeStatusRow(span.Text)
		if plain == "" {
			continue
		}
		if span.Background == "" {
			span.Background = r.Surface
		}
		if activeSet && (active.Token != span.Token || active.Background != span.Background || active.Bold != span.Bold || active.Italic != span.Italic || active.Underline != span.Underline || active.Strikethrough != span.Strikethrough) {
			flush()
			activeSet = false
		}
		if !activeSet {
			active, activeSet = span, true
		}
		text.WriteString(plain)
	}
	flush()
	return b.String()
}

// ClipStyledRow clips at grapheme boundaries using the plain-cell width policy.
// FormatStyledRow applies the plain-cell width boundary, sanitizes text, and
// serializes only the small semantic token vocabulary.
func FormatStyledRow(row StyledRow, width int, noColor bool, palette ...*pitheme.Theme) string {
	var selected *pitheme.Theme
	if len(palette) > 0 {
		selected = palette[0]
	}
	limit := max(0, width-1)
	return serializeSoftRow(ClipStyledRow(row, limit), width, noColor, selected)
}

// surfaceErase fills the rest of a row with the surface background. The
// terminal's background-color erase paints blank cells without writing
// padding spaces. Selection of blank cells is controlled by the terminal.
// Writer erases must precede row bytes, or they wipe this fill.
func surfaceErase(palette *pitheme.Theme, surface ThemeToken, noColor bool) string {
	if palette == nil || surface == "" || colorDisabled(PresentationSnapshot{NoColor: noColor}) {
		return ""
	}
	background, err := palette.BackgroundANSI(string(surface))
	if err != nil || background == "" {
		return ""
	}
	return background + "\x1b[K\x1b[49m"
}

// serializeSoftRow serializes a committed row without the plain-cell clip.
// Soft rows are complete logical lines; the terminal wraps them. Surface
// tokens are applied by SerializeWithTheme, which also sanitizes each span.
func serializeSoftRow(row StyledRow, width int, noColor bool, palette *pitheme.Theme) string {
	text := row.SerializeWithTheme(palette, colorDisabled(PresentationSnapshot{NoColor: noColor}))
	fill := surfaceErase(palette, row.Surface, noColor)
	if fill == "" {
		return text
	}
	width = max(1, width)
	column := 0
	graphemes := uniseg.NewGraphemes(row.Plain())
	for graphemes.Next() {
		cells := GraphemeWidth(graphemes.Str())
		if column+cells > width {
			column = 0
		}
		column += cells
	}
	// EL at a pending autowrap erases the last printed cell, not an empty suffix.
	if column >= width {
		return text
	}
	return text + fill
}

func ClipStyledRow(row StyledRow, maxCells int) StyledRow {
	maxCells = max(0, maxCells)
	left := maxCells
	out := StyledRow{}
	for _, span := range row.Spans {
		text := SanitizeStatusRow(span.Text)
		clipped := TruncateToWidth(text, left)
		if clipped != "" {
			out.Spans = append(out.Spans, StyledSpan{Text: clipped, Token: span.Token, Background: span.Background, Bold: span.Bold, Italic: span.Italic, Underline: span.Underline})
			left -= CellWidth(clipped)
		}
		if CellWidth(clipped) < CellWidth(text) || left == 0 {
			break
		}
	}
	out.Surface = row.Surface
	return out
}

// PresentationSnapshot is computed by the application at state boundaries.
// Rendering it never reads files, credentials, history, or provider state.
type DisplaySettings struct {
	OutputPad              int
	EditorPaddingX         int
	AutocompleteMaxVisible int
	CodeBlockIndent        string
	// SoftWrap emits committed prose as complete logical lines so the
	// terminal wraps them. Chrome and the live tail stay hard-wrapped.
	SoftWrap bool
	// HideThinking collapses reasoning blocks to Pi's "Thinking..." label.
	HideThinking bool
	// ExpandSkills shows skill invocation bodies instead of the collapsed row.
	ExpandSkills bool
	// ExpandWeb shows the full bounded web card preview and extra rows instead
	// of the collapsed view. Both flags come from the same in-memory Ctrl+O
	// state and are never persisted.
	ExpandWeb bool
	// ExpandShell shows the retained shell output tail instead of the collapsed
	// 20-logical-line preview. It uses the same in-memory Ctrl+O state.
	ExpandShell bool
}

func DefaultDisplaySettings() DisplaySettings {
	return DisplaySettings{OutputPad: 1, AutocompleteMaxVisible: 5, CodeBlockIndent: "  "}
}

func (s DisplaySettings) normalized() DisplaySettings {
	defaults := DefaultDisplaySettings()
	if s == (DisplaySettings{}) {
		return defaults
	}
	s.OutputPad = max(0, min(1, s.OutputPad))
	s.EditorPaddingX = max(0, min(3, s.EditorPaddingX))
	if s.AutocompleteMaxVisible == 0 {
		s.AutocompleteMaxVisible = defaults.AutocompleteMaxVisible
	}
	s.AutocompleteMaxVisible = max(3, min(20, s.AutocompleteMaxVisible))
	s.CodeBlockIndent = SanitizeStatusRow(s.CodeBlockIndent)
	return s
}

// editorGeometry uses normalized settings and leaves at least one column for the draft.
func (s DisplaySettings) editorGeometry(width int) (padding, draftWidth int) {
	padding = min(s.EditorPaddingX, (width-1)/2)
	return padding, width - 2*padding
}

func (s DisplaySettings) transcriptIndent() string {
	s = s.normalized()
	return strings.Repeat(" ", 1+s.OutputPad)
}

type PresentationSnapshot struct {
	Language           string // Empty uses English.
	Display            DisplaySettings
	WorkingDirectory   string
	HomeDirectory      string
	SessionName        string
	GitBranch          string
	Usage              string  // stored input and output token counts
	CacheUsage         string  // cache reads, writes and hit rate
	ContextEstimate    string  // compact estimate label, e.g. 8%/100k or 80k/200k
	ContextPercent     float64 // numeric estimate used to fill the inline bar
	ContextUsageLabel  string  // preformatted percentage (2.4%) or compact token count (80k)
	ContextWindowLabel string  // preformatted context window, e.g. 1.0M
	AutoCompact        bool
	Provider           string
	ProviderCount      int
	Model              string
	Thinking           string
	Throughput         string // optional output rate, lower priority than quota
	Quota              FooterQuota
	NoColor            bool
	Theme              *pitheme.Theme
}

type FooterQuota struct {
	Label string
	Token ThemeToken
	// Deadline hides a stale label at composition time without a timer.
	Deadline time.Time
	// HasMeter marks a remaining-percent track; RemainingPercent is valid at
	// zero, which draws an empty track rather than omitting the meter.
	HasMeter         bool
	RemainingPercent float64
}

type EditorView struct {
	Rows      []string
	CellWidth []int
	CursorRow int
	CursorCol int
	// fragmentRows counts the fragment suffix actually retained by the layout.
	fragmentRows int
}

func homeAbbreviated(path, home string) string {
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	if home == "" {
		return SanitizeStatusRow(path)
	}
	home = filepath.Clean(home)
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return SanitizeStatusRow(path)
	}
	if rel == "." {
		return "~"
	}
	return "~" + string(filepath.Separator) + SanitizeStatusRow(rel)
}

// truncateFooterText mirrors Pi's truncateToWidth for sanitized footer text.
func truncateFooterText(text string, width int, ellipsis string) string {
	if width <= 0 {
		return ""
	}
	if CellWidth(text) <= width {
		return text
	}
	ellipsisWidth := CellWidth(ellipsis)
	if ellipsisWidth >= width {
		return TruncateToWidth(ellipsis, width)
	}
	return TruncateToWidth(text, width-ellipsisWidth) + ellipsis
}

const (
	footerTrackMinCells = 4
	footerTrackMaxCells = 10
	footerBarGreenEnd   = 40
	footerBarYellowEnd  = 70
)

var footerBarPartials = []rune{'▏', '▎', '▍', '▌', '▋', '▊', '▉'}

// footerBarPercent clamps the reported usage so the bar and its label always
// agree on the band, even when a snapshot carries NaN or an out-of-range value.
func footerBarPercent(percent float64) float64 {
	if math.IsNaN(percent) || percent < 0 {
		return 0
	}
	if math.IsInf(percent, 1) || percent > 100 {
		return 100
	}
	return percent
}

// footerBarZones splits the track into the green, yellow, and red bands,
// keeping every band wide enough to show its fill. A track below the
// minimum yields empty bands.
func footerBarZones(trackCells int) (green, yellow, red int) {
	if trackCells < footerTrackMinCells {
		return 0, 0, 0
	}
	green = max(1, min(trackCells-2, int(math.Round(float64(trackCells)*footerBarGreenEnd/100))))
	yellow = int(math.Round(float64(trackCells)*footerBarYellowEnd/100)) - green
	yellow = max(1, min(trackCells-green-1, yellow))
	return green, yellow, trackCells - green - yellow
}

// footerBarToken colors the usage text with the band its percentage falls in,
// matching the bar's green/yellow/red split.
func footerBarToken(percent float64) ThemeToken {
	switch {
	case percent < footerBarGreenEnd:
		return TokenSuccess
	case percent < footerBarYellowEnd:
		return TokenWarning
	default:
		return TokenError
	}
}

// footerBarEighths converts a percentage into eighth-block units for a track
// of cells. Positive usage keeps one partial cell visible at low values.
func footerBarEighths(percent float64, cells int) int {
	if cells <= 0 {
		return 0
	}
	percent = footerBarPercent(percent)
	eighths := int(math.Round(percent * float64(cells) * 8 / 100))
	if percent > 0 && eighths == 0 {
		eighths = 1
	}
	return eighths
}

// footerBarCells renders one band with eighth-block precision so low usage
// stays visible instead of rounding to an empty track.
func footerBarCells(eighths, cells int) (filled, empty string) {
	eighths = max(0, min(eighths, cells*8))
	full, part := eighths/8, eighths%8
	filledCells := full
	filled = strings.Repeat("█", full)
	if part > 0 {
		filled += string(footerBarPartials[part-1])
		filledCells++
	}
	return filled, strings.Repeat("░", cells-filledCells)
}

// footerBarSpans draws the context bar as three adjacent bands: consumed cells
// fill with blocks colored by their own band, so the bar turns from green
// through yellow to red as usage grows.
func footerBarSpans(percent float64, trackCells int) []StyledSpan {
	if trackCells < footerTrackMinCells {
		return nil
	}
	green, yellow, red := footerBarZones(trackCells)
	eighths := footerBarEighths(percent, trackCells)
	// Two brackets and three bands. Only the band at the fill boundary
	// can need separate filled and empty spans.
	spans := make([]StyledSpan, 0, 6)
	spans = append(spans, StyledSpan{Text: "[", Token: TokenMuted})
	offset := 0
	for _, band := range [...]struct {
		cells int
		token ThemeToken
	}{{green, TokenSuccess}, {yellow, TokenWarning}, {red, TokenError}} {
		filled, empty := footerBarCells(eighths-offset*8, band.cells)
		if filled != "" {
			spans = append(spans, StyledSpan{Text: filled, Token: band.token})
		}
		if empty != "" {
			spans = append(spans, StyledSpan{Text: empty, Token: TokenDim})
		}
		offset += band.cells
	}
	return append(spans, StyledSpan{Text: "]", Token: TokenMuted})
}

func formatFooter(snapshot PresentationSnapshot, width int, height int, noColor bool) ([]string, []int) {
	if height <= 0 || width <= 0 {
		return nil, nil
	}
	width = max(1, width-1) // reserve the final cell against terminal autowrap
	path := homeAbbreviated(snapshot.WorkingDirectory, snapshot.HomeDirectory)
	if snapshot.GitBranch != "" {
		path += " (" + SanitizeStatusRow(snapshot.GitBranch) + ")"
	}
	if snapshot.SessionName != "" {
		path += " • " + SanitizeStatusRow(snapshot.SessionName)
	}
	path = truncateFooterText(path, width, "...")

	// Measure the same trimmed labels that we draw beside the meters.
	counts := strings.TrimSpace(SanitizeStatusRow(snapshot.Usage))
	cache := strings.TrimSpace(SanitizeStatusRow(snapshot.CacheUsage))
	usage := counts
	if cache != "" {
		usage = strings.TrimSpace(counts + " " + cache)
	}
	usageLabel := strings.TrimSpace(SanitizeStatusRow(snapshot.ContextUsageLabel))
	windowLabel := strings.TrimSpace(SanitizeStatusRow(snapshot.ContextWindowLabel))
	splitCaption := usageLabel != "" && windowLabel != ""
	var caption string
	if splitCaption {
		caption = usageLabel + "/" + windowLabel
	} else {
		caption = strings.TrimSpace(SanitizeStatusRow(snapshot.ContextEstimate))
	}
	auto := ""
	if snapshot.AutoCompact && caption != "" {
		auto = chromeText(snapshot.Language, "footer.auto")
	}
	leftText := strings.TrimSpace(usage + " " + caption + auto)
	leftWidth := CellWidth(leftText)
	textOmitted := leftWidth > width
	if textOmitted {
		leftText = truncateFooterText(leftText, width, "...")
		leftWidth = CellWidth(leftText)
	}

	// Keep two spaces between the stats and model when they stand alone.
	available := width - leftWidth
	if leftWidth > 0 {
		available = max(0, available-2)
	}
	model := SanitizeStatusRow(snapshot.Model)
	if snapshot.Thinking != "" {
		model += " • " + SanitizeStatusRow(snapshot.Thinking)
	}
	rightWidth := CellWidth(model)
	if rightWidth > available {
		textOmitted = true
		model = TruncateToWidth(model, available)
		rightWidth = CellWidth(model)
	}

	if rightWidth == 0 {
		model = ""
	}

	// Fit quota, speed, then the provider prefix. Stop at the first label
	// that cannot fit so shrinking the row never brings back a meter.
	gap := width - leftWidth - rightWidth
	minGap := 0
	if leftWidth > 0 && rightWidth > 0 {
		minGap = 2
	}
	fitLabel := func(label string, sameSide, oppositeSide bool) string {
		if textOmitted {
			return ""
		}
		label = SanitizeStatusRow(label)
		cells := CellWidth(label)
		if cells == 0 {
			return ""
		}
		if sameSide {
			cells++
		}
		if cells > gap || (oppositeSide && cells == gap) {
			textOmitted = true
			return ""
		}
		gap -= cells
		if oppositeSide {
			minGap = 1
		}
		return label
	}
	quotaInfo := snapshot.Quota
	quota := ""
	if quotaInfo.Deadline.IsZero() || time.Now().Before(quotaInfo.Deadline) {
		quota = fitLabel(quotaInfo.Label, rightWidth > 0, leftWidth > 0)
	}
	hasRight := quota != "" || model != ""
	rate := fitLabel(snapshot.Throughput, leftWidth > 0, hasRight)
	if rate != "" {
		usage = strings.TrimSpace(counts + " " + rate + " " + cache)
	}

	// The prefix belongs to the model group and must preserve the gap.
	if !textOmitted && rightWidth > 0 && snapshot.ProviderCount > 1 && snapshot.Provider != "" && snapshot.Model != "" {
		withProvider := "(" + SanitizeStatusRow(snapshot.Provider) + ") " + model
		if extra := CellWidth(withProvider) - rightWidth; extra <= gap-minGap {
			model = withProvider
			gap -= extra
		} else {
			textOmitted = true
		}
	}

	quotaMeter := quota != "" && quotaInfo.HasMeter
	meterCount := 0
	if splitCaption {
		meterCount++
	}
	if quotaMeter {
		meterCount++
	}
	trackCells := 0
	if !textOmitted && meterCount > 0 {
		const meterOverhead = 2 + 1 // two brackets and one space before the caption
		// Divide the space equally. Leave unused cells in the gap and
		// show either all eligible meters or none.
		if cells := min(footerTrackMaxCells, (gap-minGap)/meterCount-meterOverhead); cells >= footerTrackMinCells {
			trackCells = cells
			gap -= (trackCells + meterOverhead) * meterCount
		}
	}

	space := StyledSpan{Text: " ", Token: TokenText}
	var spans []StyledSpan
	if trackCells > 0 && splitCaption {
		if usage != "" {
			spans = append(spans, StyledSpan{Text: usage, Token: TokenMuted}, space)
		}
		spans = append(spans, footerBarSpans(snapshot.ContextPercent, trackCells)...)
		bandToken := footerBarToken(footerBarPercent(snapshot.ContextPercent))
		spans = append(spans, StyledSpan{Text: " " + caption, Token: bandToken})
		if auto != "" {
			spans = append(spans, StyledSpan{Text: auto, Token: TokenMuted})
		}
	} else {
		if rate != "" {
			leftText = strings.TrimSpace(usage + " " + caption + auto)
		}
		if leftText != "" {
			spans = append(spans, StyledSpan{Text: leftText, Token: TokenMuted})
		}
	}
	if hasRight && gap > 0 {
		spans = append(spans, StyledSpan{Text: strings.Repeat(" ", gap), Token: TokenText})
	}
	if quota != "" {
		token := quotaInfo.Token
		if token == "" {
			token = TokenMuted
		}
		if trackCells > 0 && quotaMeter {
			filled, empty := footerBarCells(footerBarEighths(quotaInfo.RemainingPercent, trackCells), trackCells)
			quota = "[" + filled + empty + "] " + quota
		}
		spans = append(spans, StyledSpan{Text: quota, Token: token})
		if model != "" {
			spans = append(spans, space)
		}
	}
	if model != "" {
		spans = append(spans, StyledSpan{Text: model, Token: TokenText})
	}
	pathRow := ClipStyledRow(StyledRow{Spans: []StyledSpan{{Text: path, Token: TokenMuted}}}, width)
	second := ClipStyledRow(StyledRow{Spans: spans}, width)
	rows := []string{pathRow.SerializeWithTheme(snapshot.Theme, noColor), second.SerializeWithTheme(snapshot.Theme, noColor)}
	cells := []int{pathRow.Width(), second.Width()}
	if height == 1 {
		return rows[:0], cells[:0]
	}
	if height == 2 {
		return rows[1:], cells[1:]
	}
	return rows, cells
}

func colorDisabled(snapshot PresentationSnapshot) bool {
	if snapshot.NoColor {
		return true
	}
	_, set := os.LookupEnv("NO_COLOR")
	return set
}

// ComposeEditorView builds Pi's horizontal-border editor and compact footer.
func ComposeEditorView(width, height int, buf []rune, pos int, snapshot PresentationSnapshot, activity string) EditorView {
	return ComposeConsoleView(width, height, buf, pos, snapshot, activity, "")
}

// ComposeConsoleView composes the active assistant fragment above the editor,
// then the persistent footer. The fragment is bounded by the console owner.
func ComposeConsoleView(width, height int, buf []rune, pos int, snapshot PresentationSnapshot, activity, fragment string) EditorView {
	width = max(1, width)
	fragmentRows := []string{}
	if fragment != "" && width > 3 {
		fragmentRows = wrapAssistantFragment(fragment, width)
	}
	return ComposeConsoleViewComponents(width, height, buf, pos, snapshot, activity, fragmentRows, nil)
}

// ComposeConsoleViewWithRows composes already-rendered Markdown rows above the
// editor and footer. Rows carry generated SGR only; their visible width is plain.
func ComposeConsoleViewWithRows(width, height int, buf []rune, pos int, snapshot PresentationSnapshot, activity string, fragmentRows []string) EditorView {
	return ComposeConsoleViewComponents(width, height, buf, pos, snapshot, activity, fragmentRows, nil)
}

// EditorComponentRowBudget leaves room for the focused input row, borders,
// the widget spacer above them, and footer. Picker layout and composition must
// use the same height budget.
func EditorComponentRowBudget(height int) int {
	if height <= 2 {
		return 0
	}
	footer := 2
	if height < 8 {
		footer = 1
	}
	return max(0, height-footer-4)
}

type editorViewCache struct {
	// The console may still be showing one slot while it builds the other.
	views                   [2]EditorView
	next                    int
	footerKey               editorFooterKey
	footerRows              []string
	footerWidths            []int
	topBorder, bottomBorder cachedEditorBorder
}

type editorFooterKey struct {
	snapshot      PresentationSnapshot
	width, height int
	noColor       bool
}

type editorBorderKey struct {
	theme           *pitheme.Theme
	token           ThemeToken
	width, overflow int
	activity        string
	noColor         bool
}

type cachedEditorBorder struct {
	key   editorBorderKey
	row   string
	cells int
}

// ComposeConsoleViewComponents places an active fragment above the editor,
// then editor-owned suggestions, then the persistent footer.
func ComposeConsoleViewComponents(width, height int, buf []rune, pos int, snapshot PresentationSnapshot, activity string, fragmentRows, completionRows []string) EditorView {
	var cache editorViewCache
	return cache.compose(width, height, buf, pos, snapshot, activity, fragmentRows, completionRows)
}

func (cache *editorViewCache) compose(width, height int, buf []rune, pos int, snapshot PresentationSnapshot, activity string, fragmentRows, completionRows []string) EditorView {
	width, height = max(1, width), max(1, height)
	noColor := colorDisabled(snapshot)
	editorPad, draftWidth := snapshot.Display.normalized().editorGeometry(width)
	layout := Layout{Rows: []string{""}}
	if len(buf) > 0 {
		layout = LayoutDraft(buf, pos, draftWidth)
	}
	slot := &cache.views[cache.next]
	// Clear vacated references before this slot is reused, even on a tiny
	// screen where only the editor row will be replaced.
	clear(slot.Rows)
	rows, cells := slot.Rows[:0], slot.CellWidth[:0]

	// At the smallest sizes keep the focused input usable before chrome.
	if height <= 2 {
		row := strings.Repeat(" ", editorPad)
		if len(layout.Rows) > 0 {
			row += TruncateToWidth(layout.Rows[layout.CursorRow], max(0, width-1-editorPad))
		}
		col := min(layout.CursorCol+editorPad, max(0, width-1))
		slot.Rows, slot.CellWidth = append(rows, row), append(cells, CellWidth(row))
		return EditorView{Rows: slot.Rows, CellWidth: slot.CellWidth, CursorCol: col}
	}

	key := editorFooterKey{snapshot: snapshot, width: width, height: height, noColor: noColor}
	var footerRows []string
	var footerWidths []int
	if !snapshot.Quota.Deadline.IsZero() {
		// A quota can expire without any other frame input changing.
		footerRows, footerWidths = formatFooter(snapshot, width, height, noColor)
	} else {
		if cache.footerKey != key {
			cache.footerRows, cache.footerWidths = formatFooter(snapshot, width, height, noColor)
			cache.footerKey = key
		}
		footerRows, footerWidths = cache.footerRows, cache.footerWidths
	}
	footerCount := len(footerRows)
	if height < 8 && footerCount > 0 {
		// Preserve model/status line before the optional folder line.
		footerRows, footerWidths = footerRows[len(footerRows)-1:], footerWidths[len(footerWidths)-1:]
		footerCount = 1
	}
	borderCount := 2
	preferred := max(5, int(float64(height)*0.3))
	preferred = min(preferred, len(layout.Rows))
	// Preserve the focused editor row, then allocate remaining height to the
	// active picker/completion before expanding the draft viewport.
	componentBudget := EditorComponentRowBudget(height)
	if len(completionRows) > componentBudget {
		completionRows = completionRows[:componentBudget]
	}
	fragmentBudget := max(0, componentBudget-len(completionRows))
	if len(fragmentRows) > fragmentBudget {
		fragmentRows = fragmentRows[len(fragmentRows)-fragmentBudget:]
	}
	// Pi keeps one Spacer row above the editor container at all times
	// (renderWidgetContainer: spacerWhenEmpty), so the transcript, status, and
	// fragment rows never touch the editor's top border.
	spacerCount := 1
	bodyBudget := max(1, height-footerCount-borderCount-spacerCount-len(fragmentRows)-len(completionRows))
	bodyBudget = min(bodyBudget, preferred)
	bodyBudget = min(bodyBudget, len(layout.Rows))
	start := max(0, layout.CursorRow-bodyBudget+1)
	end := min(len(layout.Rows), start+bodyBudget)
	if end-start < bodyBudget {
		start = max(0, end-bodyBudget)
	}
	above, below := start, len(layout.Rows)-end
	borderToken := thinkingToken(snapshot.Thinking)
	borderRow := func(top bool) (string, int) {
		cached := &cache.bottomBorder
		key := editorBorderKey{theme: snapshot.Theme, token: borderToken, width: width, overflow: below, noColor: noColor}
		if top {
			cached = &cache.topBorder
			key.overflow, key.activity = above, activity
		}
		if cached.key == key {
			return cached.row, cached.cells
		}
		borderWidth := max(1, width-1)
		overflow := ""
		status := ""
		if top {
			if activity != "" {
				reserve := 4
				if above > 0 {
					reserve += CellWidth(" ↑ " + itoa(above) + " more ")
				}
				status = compactActivity(SanitizeStatusRow(activity), max(1, borderWidth-reserve))
			}
			if above > 0 {
				overflow = " ↑ " + itoa(above) + " more "
			}
		} else if below > 0 {
			overflow = " ↓ " + itoa(below) + " more "
		}
		text := piBorderRow(borderWidth, status, overflow)
		row := StyledRow{Spans: []StyledSpan{{Text: text, Token: borderToken}}}
		if status != "" {
			if start := strings.Index(text, status); start >= 0 {
				end := start + len(status)
				row.Spans = []StyledSpan{{Text: text[:start], Token: borderToken}}
				clusters := Graphemes(status)
				if len(clusters) > 0 && strings.Contains("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏", clusters[0]) {
					row.Spans = append(row.Spans, StyledSpan{Text: clusters[0], Token: TokenAccent})
					status = status[len(clusters[0]):]
				}
				row.Spans = append(row.Spans, StyledSpan{Text: status, Token: TokenMuted}, StyledSpan{Text: text[end:], Token: borderToken})
			}
		}
		*cached = cachedEditorBorder{key: key, row: row.SerializeWithTheme(snapshot.Theme, noColor), cells: row.Width()}
		return cached.row, cached.cells
	}
	fragmentCount := len(fragmentRows)
	needed := len(fragmentRows) + spacerCount + borderCount + bodyBudget + len(completionRows) + footerCount
	if cap(rows) < needed {
		rows, cells = make([]string, 0, needed), make([]int, 0, needed)
	}
	for _, row := range fragmentRows {
		rows, cells = append(rows, row), append(cells, CellWidth(Sanitize(row)))
	}
	rows, cells = append(rows, ""), append(cells, 0)
	top, topWidth := borderRow(true)
	rows, cells = append(rows, top), append(cells, topWidth)
	cursorRow := len(fragmentRows) + spacerCount + layout.CursorRow - start + 1
	for i := start; i < end; i++ {
		plain := SanitizeStatusRow(layout.Rows[i])
		clipped := strings.Repeat(" ", editorPad) + TruncateToWidth(plain, max(0, width-1-editorPad))
		rows, cells = append(rows, clipped), append(cells, CellWidth(clipped))
	}
	bottom, bottomWidth := borderRow(false)
	rows, cells = append(rows, bottom), append(cells, bottomWidth)
	for _, row := range completionRows {
		plain := Sanitize(row)
		if CellWidth(plain) > width-1 {
			row = TruncateToWidth(plain, max(0, width-1))
		}
		rows, cells = append(rows, row), append(cells, CellWidth(Sanitize(row)))
	}
	rows = append(rows, footerRows...)
	cells = append(cells, footerWidths...)
	// Keep the entire populated span for clearing, not just the visible view.
	slot.Rows, slot.CellWidth = rows, cells
	if len(rows) > height {
		// Height fallback must not discard the focused row or cancellation signal.
		fragmentCount = max(0, fragmentCount-(len(rows)-height))
		rows = rows[len(rows)-height:]
		cells = cells[len(cells)-height:]
		cursorRow = min(len(rows)-1, max(0, cursorRow-(len(rows)-(height))))
	}
	return EditorView{Rows: rows, CellWidth: cells, CursorRow: cursorRow, CursorCol: min(layout.CursorCol+editorPad, max(0, width-1)), fragmentRows: fragmentCount}
}

// ComposeConsoleViewPicker renders an application-owned picker in place of the
// editor region. Pi's showSelector clears the editor container and installs a
// bordered selector that owns its search query, so psi renders the picker
// border, the query row, the bounded list, and the closing border instead of
// the editor block. The committed transcript above stays untouched.
func ComposeConsoleViewPicker(width, height int, buf []rune, pos int, snapshot PresentationSnapshot, activity string, fragmentRows, pickerRows []string, mode PickerMode) EditorView {
	width, height = max(1, width), max(1, height)
	noColor := colorDisabled(snapshot)
	footerRows, footerWidths := formatFooter(snapshot, width, height, noColor)
	footerCount := len(footerRows)
	if height < 8 && footerCount > 0 {
		// Preserve model/status line before the optional folder line.
		footerRows, footerWidths = footerRows[len(footerRows)-1:], footerWidths[len(footerWidths)-1:]
		footerCount = 1
	}
	withInput := mode == PickerSearch || mode == PickerSecret
	inputRows := 0
	if withInput {
		inputRows = 1
	}

	// At the smallest sizes keep the focus usable before chrome. A masked
	// panel also keeps its first instruction above the field if it fits.
	if height <= 2 && !(mode == PickerSecret && height == 2 && len(pickerRows) > 0) {
		row, col := "", 0
		if withInput {
			row, col = pickerQueryRow(buf, pos, width)
		} else if len(pickerRows) > 0 {
			row = TruncateToWidth(Sanitize(pickerRows[0]), max(0, width-1))
		}
		return EditorView{Rows: []string{row}, CellWidth: []int{CellWidth(row)}, CursorRow: 0, CursorCol: col}
	}

	// The picker owns its borders and any input. The input and one body
	// row outrank the chrome, so the footer and borders give way first.
	minBody := 0
	if len(pickerRows) > 0 {
		minBody = 1
	}
	keepTop, keepBottom := true, true
	if height < inputRows+minBody+2+footerCount {
		// The footer is the first thing to give way.
		footerRows, footerWidths = nil, nil
		footerCount = 0
	}
	if height < inputRows+minBody+2 {
		keepBottom = false
	}
	if height < inputRows+minBody+1 {
		keepTop = false
	}
	chromeRows := 0
	if keepTop {
		chromeRows++
	}
	if keepBottom {
		chromeRows++
	}
	bodySpace := max(0, height-inputRows-chromeRows-footerCount)
	bodyCount := min(len(pickerRows), bodySpace)

	fragment := fragmentRows
	fragmentCount := max(0, bodySpace-bodyCount)
	if len(fragment) > fragmentCount {
		fragment = fragment[len(fragment)-fragmentCount:]
	}
	fragmentCount = len(fragment)

	border := StyledRow{Spans: []StyledSpan{{Text: strings.Repeat("─", max(1, width-1)), Token: thinkingToken(snapshot.Thinking)}}}
	if activity != "" && keepTop {
		// The busy indicator stays visible even when a picker owns the region.
		status := compactActivity(SanitizeStatusRow(activity), max(1, width-1-4))
		if status != "" {
			label := "── " + status + " "
			fill := max(0, max(1, width-1)-CellWidth(label))
			border = StyledRow{Spans: []StyledSpan{
				{Text: "── ", Token: thinkingToken(snapshot.Thinking)},
				{Text: status, Token: TokenMuted},
				{Text: " ", Token: TokenMuted},
				{Text: strings.Repeat("─", fill), Token: thinkingToken(snapshot.Thinking)},
			}}
		}
	}
	border = ClipStyledRow(border, max(1, width-1))
	borderText := border.SerializeWithTheme(snapshot.Theme, noColor)
	borderCells := border.Width()

	rows := make([]string, 0, len(fragment)+inputRows+chromeRows+bodyCount+footerCount+1)
	cells := make([]int, 0, cap(rows))
	for _, row := range fragment {
		rows, cells = append(rows, row), append(cells, CellWidth(Sanitize(row)))
	}
	// Pi's widget spacer stays above the editor container even when a selector
	// replaces the editor, so the picker border keeps the same leading gap.
	rows, cells = append(rows, ""), append(cells, 0)
	cursorRow, cursorCol := len(rows), 0
	if keepTop {
		rows, cells = append(rows, borderText), append(cells, borderCells)
	}
	appendInput := func() {
		row, col := pickerQueryRow(buf, pos, width)
		rows, cells = append(rows, row), append(cells, CellWidth(row))
		cursorRow, cursorCol = len(rows)-1, col
	}
	if mode == PickerSearch {
		appendInput()
	}
	for _, row := range pickerRows[:bodyCount] {
		plain := Sanitize(row)
		if CellWidth(plain) > width-1 {
			row = TruncateToWidth(plain, max(0, width-1))
		}
		rows, cells = append(rows, row), append(cells, CellWidth(Sanitize(row)))
	}
	if mode == PickerSecret {
		appendInput()
	}
	if keepBottom {
		rows, cells = append(rows, borderText), append(cells, borderCells)
	}
	rows = append(rows, footerRows...)
	cells = append(cells, footerWidths...)
	if len(rows) > height {
		// Height fallback must not discard the focused row or cancellation signal.
		fragmentCount = max(0, fragmentCount-(len(rows)-height))
		rows = rows[len(rows)-height:]
		cells = cells[len(cells)-height:]
		cursorRow = min(len(rows)-1, max(0, cursorRow-(len(rows)-(height))))
	}
	return EditorView{Rows: rows, CellWidth: cells, CursorRow: cursorRow, CursorCol: min(cursorCol, max(0, width-1)), fragmentRows: fragmentCount}
}

// piBorderRow builds Pi's editor border row. The working status sits at the
// left of the top border, the overflow count is centered like Pi's
// createScrollBorder, and the rest is horizontal fill.
func piBorderRow(width int, status string, overflow string) string {
	if width <= 0 {
		return ""
	}
	status = TruncateToWidth(status, width)
	overflowWidth := CellWidth(overflow)
	overflowStart := max(0, (width-overflowWidth)/2)
	statusWidth := CellWidth(status)
	canFitOverflow := overflow != "" && overflowWidth+2 <= width && overflowStart-(3+statusWidth+1) >= 1
	switch {
	case statusWidth > 0 && canFitOverflow:
		left := 3 + statusWidth + 1
		return "── " + status + " " + strings.Repeat("─", max(0, overflowStart-left)) + overflow + strings.Repeat("─", max(0, width-overflowStart-overflowWidth))
	case statusWidth > 0:
		if width >= statusWidth+5 {
			return "── " + status + " " + strings.Repeat("─", max(0, width-statusWidth-4))
		}
		return TruncateToWidth(status, width)
	case overflow != "" && overflowWidth+2 <= width:
		return strings.Repeat("─", overflowStart) + overflow + strings.Repeat("─", max(0, width-overflowStart-overflowWidth))
	default:
		return strings.Repeat("─", width)
	}
}

// pickerQueryRow renders Pi's selector search input: the "> " prompt, the
// bounded query text, and the cursor column of the query inside that row.
func pickerQueryRow(buf []rune, pos int, width int) (string, int) {
	const prompt = "> "
	promptCells := CellWidth(prompt)
	available := max(1, width-1-promptCells)
	pos = max(0, min(pos, len(buf)))
	query := SanitizeStatusRow(string(buf))
	cursorCells := CellWidth(SanitizeStatusRow(string(buf[:pos])))
	total := CellWidth(query)
	start := 0
	if total > available {
		half := available / 2
		switch {
		case cursorCells <= half:
			start = 0
		case cursorCells >= total-half:
			start = max(0, total-available)
		default:
			start = cursorCells - half
		}
		start = max(0, min(start, max(0, total-available)))
	}
	visible := SliceCells(query, start, available)
	cursorCol := promptCells + cursorCells - start
	return prompt + visible, max(0, min(cursorCol, width-1))
}

func compactActivity(status string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if CellWidth(status) <= maxWidth {
		return status
	}
	return TruncateToWidth(status, maxWidth)
}

func wrapAssistantFragment(text string, width int) []string {
	const indent = "  "
	limit := max(1, width-1)
	cells := CellWidth(indent)
	var rows []string
	var line strings.Builder
	line.WriteString(indent)
	flush := func() {
		rows = append(rows, line.String())
		line.Reset()
		line.WriteString(indent)
		cells = CellWidth(indent)
	}
	gr := uniseg.NewGraphemes(text)
	for gr.Next() {
		cluster := gr.Str()
		if cluster == "\n" {
			flush()
			continue
		}
		widthOf := GraphemeWidth(cluster)
		if cluster == "\t" {
			widthOf = 8 - cells%8
		}
		if cells > CellWidth(indent) && cells+widthOf > limit {
			flush()
			if cluster == "\t" {
				widthOf = 8 - cells%8
			}
		}
		if cluster == "\t" {
			line.WriteString(strings.Repeat(" ", min(widthOf, max(0, limit-cells))))
			cells += min(widthOf, max(0, limit-cells))
		} else if widthOf > limit-CellWidth(indent) {
			line.WriteByte('?')
			cells++
		} else {
			line.WriteString(cluster)
			cells += widthOf
		}
	}
	rows = append(rows, line.String())
	return rows
}

func itoa(n int) string {
	if n <= 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
