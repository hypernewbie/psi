package webaccess

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

func (c *Client) contentDefinition(language string) provider.ToolDef {
	return provider.ToolDef{
		Name:        ToolContent,
		Description: definitionDescription(language, "content"),
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"responseId": map[string]any{"type": "string", "description": definitionDescription(language, "content.id")},
				"url":        map[string]any{"type": "string", "description": definitionDescription(language, "content.url")},
				"urlIndex":   map[string]any{"type": "integer", "minimum": 0, "description": definitionDescription(language, "content.index")},
				"offset":     map[string]any{"type": "integer", "minimum": 0, "description": definitionDescription(language, "content.offset")},
				"limit":      map[string]any{"type": "integer", "minimum": 1, "description": definitionDescription(language, "content.limit")},
				"findText":   map[string]any{"type": "string", "description": definitionDescription(language, "content.find")},
			},
			"required":             []string{"responseId"},
			"additionalProperties": false,
		},
	}
}

type contentArgs struct {
	responseID string
	url        string
	hasURL     bool
	urlIndex   int
	hasIndex   bool
	offset     int
	hasOffset  bool
	limit      int
	findText   string
	hasFind    bool
}

func parseContentArgs(args map[string]any, cfg Config) (contentArgs, error) {
	var out contentArgs
	for key := range args {
		switch key {
		case "responseId", "url", "urlIndex", "offset", "limit", "findText":
		default:
			return out, validationError("unknown-argument", key)
		}
	}
	raw, ok := args["responseId"]
	if !ok {
		return out, validationError("required", "responseId")
	}
	id, ok := raw.(string)
	if !ok || strings.TrimSpace(id) == "" {
		return out, validationError("nonempty-string", "responseId")
	}
	if len(id) > 128 {
		return out, validationError("bytes-limit", "responseId", 128)
	}
	out.responseID = strings.TrimSpace(id)
	out.limit = cfg.MaxInlineChars
	if cfg.MaxInlineChars < 1 {
		out.limit = DefaultInlineChars
	}

	if raw, ok := args["url"]; ok {
		value, ok := raw.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return out, validationError("nonempty-string", "url")
		}
		if len(value) > maxURLBytes {
			return out, validationError("kib-limit", "url", 8)
		}
		out.url, out.hasURL = strings.TrimSpace(value), true
	}
	if raw, ok := args["urlIndex"]; ok {
		value, err := argIndex(raw, "urlIndex")
		if err != nil {
			return out, err
		}
		out.urlIndex, out.hasIndex = value, true
	}
	if out.hasURL && out.hasIndex {
		return out, validationError("exclusive", "url", "urlIndex")
	}
	if raw, ok := args["offset"]; ok {
		value, err := argIndex(raw, "offset")
		if err != nil {
			return out, err
		}
		out.offset, out.hasOffset = value, true
	}
	if raw, ok := args["limit"]; ok {
		value, err := argInt(raw, "limit")
		if err != nil {
			return out, err
		}
		if value < 1 {
			return out, validationError("positive", "limit")
		}
		if value > int64(out.limit) {
			value = int64(out.limit)
		}
		out.limit = int(value)
	}
	if raw, ok := args["findText"]; ok {
		value, ok := raw.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return out, validationError("nonempty-string", "findText")
		}
		if len(value) > 4096 {
			return out, validationError("kib-limit", "findText", 4)
		}
		out.findText, out.hasFind = value, true
	}
	if out.hasFind && out.hasOffset {
		return out, validationError("exclusive", "findText", "offset")
	}
	return out, nil
}

func (c *Client) handleContent(ctx context.Context, inv tools.Invocation) tools.Result {
	fail := func(err error) tools.Result {
		return webToolFailure(inv.Language, ToolContent, diagnosticText(inv.Language, err))
	}
	if ctx.Err() != nil {
		return fail(interruptedResult(ctx, "interrupted-content"))
	}
	if !c.cfg.ContentEnabled {
		return fail(validationError("disabled", ToolContent))
	}
	args, err := parseContentArgs(inv.Arguments, c.cfg)
	if err != nil {
		return fail(err)
	}
	entry, ok := c.store.Get(args.responseID)
	if !ok {
		return fail(validationError("response-unknown"))
	}

	payload, url, title, pageNumber, pages, truncated, err := selectContent(entry, args, inv.Language)
	if err != nil {
		return fail(err)
	}
	if payload == "" {
		return fail(validationError("content-empty"))
	}

	if ctx.Err() != nil {
		return fail(interruptedResult(ctx, "interrupted-content"))
	}
	runes := []rune(payload)
	length := len(runes)
	start := args.offset
	if args.hasFind {
		found, ok, err := findTextOffsetContext(ctx, runes, args.findText)
		if err != nil {
			return fail(interruptedResult(ctx, "interrupted-find"))
		}
		if !ok {
			return fail(validationError("find-no-match"))
		}
		start = found
	}
	if ctx.Err() != nil {
		return fail(interruptedResult(ctx, "interrupted-content"))
	}
	if start > length {
		return fail(validationError("offset-past-end"))
	}

	text, next := c.formatContent(contentMeta{
		id:         entry.ID,
		kind:       entry.Kind,
		url:        url,
		title:      title,
		page:       pageNumber,
		pages:      pages,
		length:     length,
		start:      start,
		limit:      args.limit,
		incomplete: entry.Incomplete,
		truncated:  truncated,
		payload:    runes,
	}, inv.Language)
	details := map[string]any{
		"responseId": entry.ID,
		"offset":     start,
		"length":     length,
		"page":       pageNumber,
		"pages":      pages,
		"incomplete": entry.Incomplete,
		"truncated":  truncated,
	}
	if next < length {
		details["nextOffset"] = next
	}
	if url != "" {
		details["url"] = clipMeta(url, maxURLBytes)
	}
	display := contentResultDisplay(title, length, start, next, truncated, previewLines(string(runes[start:next]), event.WebMaxPreviewUnits, event.WebMaxPreviewLines))
	display.SearchOverview = entry.Kind == "search" && pageNumber == 0
	return tools.Result{Content: []tools.Block{{Type: "text", Text: text}}, Details: details, Web: display}
}

// selectContent resolves the paged text. Fetch entries page one stored page;
// search entries page the overview or one inline result.
func selectContent(entry *storedEntry, args contentArgs, language string) (payload, url, title string, pageNumber, pages int, truncated bool, err error) {
	switch entry.Kind {
	case "search":
		pages = len(entry.Results)
		if args.hasURL || args.hasIndex {
			index := args.urlIndex
			if args.hasURL {
				found := -1
				for i, result := range entry.Results {
					if result.URL == args.url {
						found = i
						break
					}
				}
				if found < 0 {
					return "", "", "", 0, 0, false, validationError("url-not-stored")
				}
				index = found
			}
			if index < 0 || index >= len(entry.Results) {
				return "", "", "", 0, 0, false, validationError("range", "urlIndex")
			}
			result := entry.Results[index]
			if result.Content == "" {
				if detail := result.Failure.text(language); detail != "" {
					return "", "", "", 0, 0, false, validationError("stored-page-failed", detail)
				}
				return "", "", "", 0, 0, false, validationError("result-not-stored")
			}
			return result.Content, result.URL, result.Title, index + 1, len(entry.Results), result.Truncated, nil
		}
		if entry.Overview == "" {
			return "", "", "", 0, 0, false, validationError("overview-empty")
		}
		return entry.Overview, "", "Search results", 0, len(entry.Results), false, nil
	default:
		pages = len(entry.Pages)
		index := 0
		if args.hasIndex {
			index = args.urlIndex
		}
		if args.hasURL {
			found := -1
			for i, page := range entry.Pages {
				if page.URL == args.url || page.FinalURL == args.url {
					found = i
					break
				}
			}
			if found < 0 {
				return "", "", "", 0, 0, false, validationError("url-not-stored")
			}
			index = found
		}
		if index < 0 || index >= len(entry.Pages) {
			return "", "", "", 0, 0, false, validationError("range", "urlIndex")
		}
		page := entry.Pages[index]
		if page.Text == "" {
			if detail := page.Failure.text(language); detail != "" {
				return "", "", "", 0, 0, false, validationError("stored-page-failed", detail)
			}
			return "", "", "", 0, 0, false, validationError("page-not-stored")
		}
		return page.Text, page.FinalURL, page.Title, index + 1, len(entry.Pages), page.Truncated, nil
	}
}

type contentMeta struct {
	id         string
	kind       string
	url        string
	title      string
	page       int
	pages      int
	length     int
	start      int
	limit      int
	incomplete bool
	truncated  bool
	payload    []rune
}

// formatContent builds bounded metadata, a stable `content:` boundary, and an
// exact payload prefix. The next offset reflects the actual returned prefix.
func (c *Client) formatContent(meta contentMeta, language string) (string, int) {
	base := c.contentMetadata(meta, false, 0, language)
	payload, next := fitPayload(meta.payload, meta.start, meta.limit, base)
	if next < meta.length {
		base = c.contentMetadata(meta, true, next, language)
		payload, next = fitPayload(meta.payload, meta.start, meta.limit, base)
		// Continuation metadata reduces the payload budget. Refresh its offset
		// after fitting; the smaller offset cannot make the metadata longer.
		base = c.contentMetadata(meta, true, next, language)
	}
	return base + payload, next
}

func (c *Client) contentMetadata(meta contentMeta, more bool, next int, language string) string {
	var b strings.Builder
	b.WriteString("responseId: " + meta.id + "\n")
	b.WriteString("kind: " + meta.kind + "\n")
	if meta.incomplete {
		b.WriteString("incomplete: true\n")
	}
	if meta.truncated {
		b.WriteString(resultText(language, "source-cap"))
	}
	if meta.url != "" {
		b.WriteString("url: " + clipMeta(meta.url, maxURLBytes) + "\n")
	}
	if meta.title != "" {
		b.WriteString("title: " + clipMeta(meta.title, 300) + "\n")
	}
	if meta.page > 0 && meta.pages > 1 {
		b.WriteString(fmt.Sprintf("page: %d of %d\n", meta.page, meta.pages))
	}
	b.WriteString(fmt.Sprintf("offset: %d\n", meta.start))
	b.WriteString(fmt.Sprintf("length: %d\n", meta.length))
	if more {
		b.WriteString(fmt.Sprintf("next-offset: %d\n", next))
		b.WriteString(resultText(language, "continue.content", next))
	}
	b.WriteString(resultText(language, "untrusted.page"))
	b.WriteString("content:\n")
	return b.String()
}

func fitPayload(text []rune, start, limit int, meta string) (string, int) {
	if start < 0 {
		start = 0
	}
	if start > len(text) {
		start = len(text)
	}
	remaining := text[start:]
	if limit >= 0 && len(remaining) > limit {
		remaining = remaining[:limit]
	}
	payload := string(remaining)

	// Reserve room for the continuation lines so a second pass cannot exceed
	// the shared output cap. The reservation is only used when more remains.
	bytesBudget := resultMaxBytes - len(meta) - 128
	linesBudget := resultMaxLines - lineCount(meta) - 2
	if bytesBudget < 0 {
		bytesBudget = 0
	}
	if linesBudget < 0 {
		linesBudget = 0
	}
	payload = runePrefix(payload, bytesBudget)
	payload = prefixLines(payload, linesBudget)
	return payload, start + utf8.RuneCountInString(payload)
}

// prefixLines returns a prefix with at most maxLines lines. A cut newline is
// excluded, so the result is still an exact prefix of the input.
func prefixLines(s string, maxLines int) string {
	if maxLines <= 0 {
		return ""
	}
	lines := 1
	for i := 0; i < len(s); i++ {
		if s[i] != '\n' {
			continue
		}
		lines++
		if lines > maxLines {
			return s[:i]
		}
	}
	return s
}

// findTextOffset tries exact, then Unicode simple case-folded matching. A
// whitespace-normalized pass is added with batched search support.
func findTextOffset(text []rune, needle string) (int, bool) {
	pos, ok, _ := findTextOffsetContext(context.Background(), text, needle)
	return pos, ok
}

func findTextOffsetContext(ctx context.Context, text []rune, needle string) (int, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	pattern := []rune(needle)
	if len(pattern) == 0 {
		return 0, false, nil
	}
	if at := findRuneSequence(text, pattern, false); at >= 0 {
		return at, true, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	if at := findRuneSequence(text, pattern, true); at >= 0 {
		return at, true, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	normalized, offsets := collapseWhitespace(text)
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	normalizedNeedle, _ := collapseWhitespace(pattern)
	if len(normalizedNeedle) == 0 || len(normalizedNeedle) > len(normalized) {
		return 0, false, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	if at := findRuneSequence(normalized, normalizedNeedle, true); at >= 0 {
		return offsets[at], true, nil
	}
	return 0, false, ctx.Err()
}

// findRuneSequence uses KMP so a long repeated prefix in untrusted page text
// cannot make a failed search quadratic.
func findRuneSequence(text, pattern []rune, fold bool) int {
	if len(pattern) == 0 || len(pattern) > len(text) {
		return -1
	}
	fail := make([]int, len(pattern))
	for i, j := 1, 0; i < len(pattern); i++ {
		for j > 0 && !runeMatches(pattern[i], pattern[j], fold) {
			j = fail[j-1]
		}
		if runeMatches(pattern[i], pattern[j], fold) {
			j++
		}
		fail[i] = j
	}
	j := 0
	for i, r := range text {
		for j > 0 && !runeMatches(r, pattern[j], fold) {
			j = fail[j-1]
		}
		if runeMatches(r, pattern[j], fold) {
			j++
		}
		if j == len(pattern) {
			return i - len(pattern) + 1
		}
	}
	return -1
}

func runeMatches(a, b rune, fold bool) bool {
	return a == b || (fold && foldEqual(a, b))
}

func foldEqual(a, b rune) bool {
	if a == b {
		return true
	}
	if unicode.ToLower(a) == unicode.ToLower(b) {
		return true
	}
	for r := unicode.SimpleFold(a); r != a; r = unicode.SimpleFold(r) {
		if r == b {
			return true
		}
	}
	return false
}

// collapseWhitespace maps each output rune to its original scalar offset.
func collapseWhitespace(text []rune) ([]rune, []int) {
	out := make([]rune, 0, len(text))
	offsets := make([]int, 0, len(text))
	spaceStart := -1
	for i, r := range text {
		if unicode.IsSpace(r) {
			if spaceStart < 0 {
				spaceStart = i
			}
			continue
		}
		if spaceStart >= 0 && len(out) > 0 {
			out = append(out, ' ')
			offsets = append(offsets, spaceStart)
		}
		spaceStart = -1
		out = append(out, r)
		offsets = append(offsets, i)
	}
	return out, offsets
}
