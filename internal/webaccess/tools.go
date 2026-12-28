package webaccess

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

// Tool names keep pi-web-access compatibility so the plugin's tools.* switches
// and existing prompts apply unchanged.
const (
	ToolFetch   = "fetch_content"
	ToolSearch  = "web_search"
	ToolContent = "get_search_content"

	maxBatchURLs    = 20
	maxBatchQueries = 3
	maxWorkers      = 3
)

// Definitions returns the enabled, implemented tool declarations in stable
// order. Disabled tools are never advertised.
func (c *Client) Definitions() []provider.ToolDef {
	return c.DefinitionsForLanguage(config.LanguageEnglish)
}

// DefinitionsForLanguage returns selected tool declarations with localized descriptions.
func (c *Client) DefinitionsForLanguage(language string) []provider.ToolDef {
	var out []provider.ToolDef
	if c.cfg.SearchEnabled {
		out = append(out, c.searchDefinition(language))
	}
	if c.cfg.FetchEnabled {
		out = append(out, c.fetchDefinition(language))
	}
	if c.cfg.ContentEnabled {
		out = append(out, c.contentDefinition(language))
	}
	return out
}

func effectiveFetchModes(cfg Config) []string {
	if len(cfg.FetchModes) == 0 {
		if cfg.FetchMode != "" {
			return []string{cfg.FetchMode}
		}
		return []string{"readable"}
	}
	return cfg.FetchModes
}

func (c *Client) fetchDefinition(language string) provider.ToolDef {
	modes := effectiveFetchModes(c.cfg)
	return provider.ToolDef{
		Name:        ToolFetch,
		Description: definitionDescription(language, "fetch"),
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url":  map[string]any{"type": "string", "description": definitionDescription(language, "fetch.url")},
				"urls": map[string]any{"type": "array", "minItems": 1, "maxItems": maxBatchURLs, "items": map[string]any{"type": "string"}, "description": definitionDescription(language, "fetch.urls")},
				"mode": map[string]any{"type": "string", "enum": modes, "description": definitionDescription(language, "fetch.mode")},
			},
			"additionalProperties": false,
		},
	}
}

type fetchArgs struct {
	urls []string
	mode string
}

func parseFetchArgs(args map[string]any, cfg Config) (fetchArgs, error) {
	var out fetchArgs
	for key := range args {
		switch key {
		case "url", "urls", "mode":
		default:
			return out, validationError("unknown-argument", key)
		}
	}
	rawURL, hasURL := args["url"]
	rawURLs, hasURLs := args["urls"]
	if hasURL == hasURLs {
		return out, validationError("exactly-one", "url", "urls")
	}
	if hasURL {
		value, ok := rawURL.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return out, validationError("nonempty-string", "url")
		}
		if len(value) > maxURLBytes {
			return out, validationError("kib-limit", "url", 8)
		}
		out.urls = []string{value}
	} else {
		list, ok := rawURLs.([]any)
		if !ok {
			if typed, ok := rawURLs.([]string); ok {
				list = make([]any, len(typed))
				for i, v := range typed {
					list[i] = v
				}
			} else {
				return out, validationError("array", "urls")
			}
		}
		if len(list) == 0 || len(list) > maxBatchURLs {
			return out, validationError("urls-count", maxBatchURLs)
		}
		for _, item := range list {
			value, ok := item.(string)
			if !ok || strings.TrimSpace(value) == "" {
				return out, validationError("entries-nonempty-string", "urls")
			}
			if len(value) > maxURLBytes {
				return out, validationError("entry-kib-limit", "urls", 8)
			}
			out.urls = append(out.urls, value)
		}
	}
	modes := effectiveFetchModes(cfg)
	out.mode = cfg.FetchMode
	if !contains(modes, out.mode) {
		out.mode = modes[0]
	}
	if value, ok := args["mode"]; ok {
		parsed, ok := value.(string)
		if !ok {
			return out, validationError("string", "mode")
		}
		out.mode = parsed
	}
	if !contains(modes, out.mode) {
		return out, validationError("mode-disabled", out.mode)
	}
	return out, nil
}

func (c *Client) handleFetch(ctx context.Context, inv tools.Invocation) tools.Result {
	fail := func(err error) tools.Result {
		return webToolFailure(inv.Language, ToolFetch, diagnosticText(inv.Language, err))
	}
	if !c.cfg.FetchEnabled {
		return fail(validationError("disabled", ToolFetch))
	}
	args, err := parseFetchArgs(inv.Arguments, c.cfg)
	if err != nil {
		return fail(err)
	}
	if len(args.urls) == 1 {
		return c.handleSingleFetch(ctx, args.urls[0], args.mode, inv.Language, inv.Report)
	}
	return c.handleFetchBatch(ctx, args.urls, args.mode, inv.Language, inv.Report)
}

func (c *Client) handleSingleFetch(ctx context.Context, target, mode, language string, report func(event.WebProgress)) tools.Result {
	reportWebProgress(report, event.WebProgressFetchPage, 0, 1, "")
	started := time.Now()
	page, err := c.fetchPage(ctx, target, mode)
	duration := time.Since(started)
	reportWebProgress(report, event.WebProgressFetchPage, 1, 1, "")
	if err != nil {
		return webToolFailure(language, ToolFetch, diagnosticText(language, err))
	}
	entry := &storedEntry{Kind: "fetch", Pages: []storedPage{{
		URL: page.URL, FinalURL: page.FinalURL, Title: page.Title, Text: page.Text, Truncated: page.Truncated,
	}}}
	responseID, storeErr := c.store.Add(entry)
	if storeErr != nil {
		responseID = ""
	}
	text, truncated := c.formatPage(page, responseID, language)
	details := map[string]any{
		"url":       page.FinalURL,
		"mode":      page.Mode,
		"title":     clipMeta(page.Title, 300),
		"truncated": page.Truncated || truncated,
		"bytes":     len(text),
		"stored":    responseID != "",
	}
	if responseID != "" {
		details["responseId"] = responseID
	}
	return tools.Result{
		Content: []tools.Block{{Type: "text", Text: text}},
		Details: details,
		Web:     c.pageResultDisplay(page, page.Truncated || truncated, duration),
	}
}

func (c *Client) handleFetchBatch(ctx context.Context, urls []string, mode, language string, report func(event.WebProgress)) tools.Result {
	// Validate every target before starting any request, so an invalid entry
	// cannot produce a partially executed batch.
	for i, target := range urls {
		if _, err := validateTarget(target); err != nil {
			return webToolFailure(language, ToolFetch, fmt.Sprintf("urls[%d]: %s", i+1, diagnosticText(language, err)))
		}
	}
	reportWebProgress(report, event.WebProgressFetchURLs, 0, len(urls), "")
	pages := make([]pageData, len(urls))
	errs := make([]error, len(urls))
	var completed atomic.Int32
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxWorkers)
	for i := range urls {
		select {
		case <-ctx.Done():
			errs[i] = resultDiagnostic{class: classCancelled, key: "cancelled"}
			continue
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			page, err := c.fetchPage(ctx, urls[i], mode)
			if err != nil {
				errs[i] = err
			} else {
				pages[i] = page
			}
			reportWebProgress(report, event.WebProgressFetchURLs, int(completed.Add(1)), len(urls), "")
		}(i)
	}
	wg.Wait()

	okCount := 0
	for i := range urls {
		if errs[i] == nil {
			okCount++
		}
	}
	if okCount == 0 {
		first := webErrorText(language, "fetch-failed")
		for _, err := range errs {
			if err != nil {
				first = diagnosticText(language, err)
				break
			}
		}
		return webToolFailure(language, ToolFetch, webErrorText(language, "all-fetch-failed", first, len(urls)))
	}

	entry := &storedEntry{Kind: "fetch", Incomplete: okCount < len(urls)}
	for i := range urls {
		if errs[i] != nil {
			entry.Pages = append(entry.Pages, storedPage{URL: clipMeta(c.redact(urls[i], maxURLBytes), maxURLBytes), Error: diagnosticText(language, errs[i])})
			continue
		}
		page := pages[i]
		entry.Pages = append(entry.Pages, storedPage{
			URL: page.URL, FinalURL: page.FinalURL, Title: page.Title, Text: page.Text, Truncated: page.Truncated,
		})
	}
	responseID, storeErr := c.store.Add(entry)
	if storeErr != nil {
		responseID = ""
	}

	var b strings.Builder
	if responseID != "" {
		b.WriteString("responseId: " + responseID + "\n")
	} else {
		b.WriteString("content-not-retained: true\n")
	}
	b.WriteString("mode: " + mode + "\n")
	b.WriteString(fmt.Sprintf("urls: %d\nok: %d\nfailed: %d\n", len(urls), okCount, len(urls)-okCount))
	if okCount < len(urls) {
		b.WriteString(resultText(language, "incomplete.fetch"))
	}
	b.WriteString(resultText(language, "untrusted.batch"))
	b.WriteString("content:\n")
	for i := range urls {
		if errs[i] != nil {
			b.WriteString(fmt.Sprintf("%d. url: %s\n   error: %s\n", i+1, clipMeta(c.redact(urls[i], maxURLBytes), maxURLBytes), diagnosticText(language, errs[i])))
			continue
		}
		page := pages[i]
		b.WriteString(fmt.Sprintf("%d. url: %s\n", i+1, clipMeta(page.FinalURL, maxURLBytes)))
		if page.Title != "" {
			b.WriteString("   title: " + clipMeta(page.Title, 300) + "\n")
		}
		if page.Truncated {
			b.WriteString("   " + resultText(language, "source-cap"))
		}
		b.WriteString("   content:\n")
		preview := ""
		previewTruncated := false
		if limit := c.cfg.MaxInlineChars; limit > 0 {
			preview, previewTruncated = runeLimit(page.Text, limit)
		}
		if previewTruncated {
			b.WriteString("   " + resultText(language, "preview-cap", c.cfg.MaxInlineChars))
			if responseID != "" && c.cfg.ContentEnabled {
				b.WriteString("   " + resultText(language, "continue.batch", responseID, i))
			}
		}
		for _, line := range strings.Split(preview, "\n") {
			b.WriteString("   " + line + "\n")
		}
	}
	text, omitted := boundNumberedResult(b.String(), len(urls))

	details := map[string]any{
		"urls": len(urls), "ok": okCount, "failed": len(urls) - okCount,
		"incomplete": okCount < len(urls), "stored": responseID != "",
	}
	if responseID != "" {
		details["responseId"] = responseID
	}
	if omitted > 0 {
		details["omitted"] = omitted
	}
	return tools.Result{Content: []tools.Block{{Type: "text", Text: text}}, Details: details,
		Web: c.batchResultDisplay(ctx, okCount, len(urls), responseID, pages, errs)}
}

// argInt accepts the numeric forms used by built-in tools and rejects numeric
// strings, non-finite values, fractions, and values above 2^53-1.
func argInt(raw any, name string) (int64, error) {
	var value float64
	switch n := raw.(type) {
	case float64:
		value = n
	case int:
		value = float64(n)
	case int64:
		value = float64(n)
	case json.Number:
		parsed, err := n.Int64()
		if err != nil {
			return 0, validationError("integer", name)
		}
		if parsed < 0 || parsed > 1<<53-1 {
			return 0, validationError("range", name)
		}
		return parsed, nil
	default:
		return 0, validationError("integer", name)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, validationError("integer", name)
	}
	if value != math.Trunc(value) {
		return 0, validationError("integer", name)
	}
	if value < 0 || value > 1<<53-1 {
		return 0, validationError("range", name)
	}
	return int64(value), nil
}

func argIndex(raw any, name string) (int, error) {
	value, err := argInt(raw, name)
	if err != nil {
		return 0, err
	}
	if uint64(value) > uint64(^uint(0)>>1) {
		return 0, validationError("range", name)
	}
	return int(value), nil
}

func argBool(raw any, name string) (bool, error) {
	v, ok := raw.(bool)
	if !ok {
		return false, validationError("boolean", name)
	}
	return v, nil
}

func argStringArray(raw any, name string, max int) ([]string, error) {
	var list []any
	switch typed := raw.(type) {
	case []any:
		list = typed
	case []string:
		list = make([]any, len(typed))
		for i, v := range typed {
			list[i] = v
		}
	default:
		return nil, validationError("array", name)
	}
	if len(list) > max {
		return nil, validationError("array-limit", name, max)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		v, ok := item.(string)
		if !ok {
			return nil, validationError("array", name)
		}
		out = append(out, v)
	}
	return out, nil
}
