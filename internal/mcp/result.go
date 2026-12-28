package mcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hypernewbie/psi/internal/tools"
)

const (
	maxResultText  = 20 << 10
	maxResultImage = 3 << 20
	maxNoticeBytes = 1 << 10
)

// ConvertOptions carries the safe identity attached to a result.
type ConvertOptions struct {
	Server        string
	Tool          string
	ReadAvailable bool
	Language      string
}

type toolDetails struct {
	Server         string `json:"server"`
	Tool           string `json:"tool"`
	FullOutputPath string `json:"fullOutputPath,omitempty"`
}

// Convert maps one MCP result to psi's tool result without changing provider
// or session types. Images that the existing provider paths cannot persist
// become bounded text notices instead.
func Convert(result *sdk.CallToolResult, opts ConvertOptions) tools.Result {
	language := opts.Language
	if result == nil {
		return textError(resultText(language, "empty"))
	}
	if result.NeedsInput() {
		return textError(resultText(language, "interactive", opts.Server, opts.Tool))
	}
	out := tools.Result{IsError: result.IsError}
	var textParts []string
	var content []tools.Block
	for _, block := range result.Content {
		switch item := block.(type) {
		case *sdk.TextContent:
			textParts = append(textParts, item.Text)
			content = append(content, tools.Block{Type: "text", Text: item.Text})
		case *sdk.ImageContent:
			if converted, ok := imageBlock(item.Data, baseMediaType(item.MIMEType)); ok {
				content = append(content, converted)
			} else {
				notice := resultText(language, "image", safeMIME(item.MIMEType))
				textParts = append(textParts, notice)
				content = append(content, tools.Block{Type: "text", Text: notice})
			}
		case *sdk.EmbeddedResource:
			block, notice, err := convertResource(item.Resource, language)
			if notice != "" {
				textParts = append(textParts, notice)
				if block == nil {
					content = append(content, tools.Block{Type: "text", Text: notice})
				}
			}
			if err != nil {
				notice := resultText(language, "resource.error", err.Error())
				textParts = append(textParts, notice)
				content = append(content, tools.Block{Type: "text", Text: notice})
				continue
			}
			if block != nil {
				content = append(content, *block)
				if block.Type == "text" && notice == "" {
					textParts = append(textParts, block.Text)
				}
			}
		case *sdk.ResourceLink:
			notice := resourceLinkText(item, language)
			textParts = append(textParts, notice)
			content = append(content, tools.Block{Type: "text", Text: notice})
		case *sdk.AudioContent:
			notice := resultText(language, "audio")
			textParts = append(textParts, notice)
			content = append(content, tools.Block{Type: "text", Text: notice})
		default:
			notice := resultText(language, "unsupported")
			textParts = append(textParts, notice)
			content = append(content, tools.Block{Type: "text", Text: notice})
		}
	}
	if len(content) == 0 && result.StructuredContent != nil {
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			return textError(resultText(language, "structured"))
		}
		textParts = append(textParts, string(data))
		content = append(content, tools.Block{Type: "text", Text: string(data)})
	}
	if result.IsError && !slices.ContainsFunc(textParts, func(text string) bool { return strings.TrimSpace(text) != "" }) {
		text := resultText(language, "tool.error", opts.Server, opts.Tool)
		textParts = append(textParts, text)
		content = append(content, tools.Block{Type: "text", Text: text})
	} else if len(content) == 0 {
		content = append(content, tools.Block{Type: "text", Text: resultText(language, "tool.no-output")})
	}
	combined := strings.Join(textParts, "\n")
	details := toolDetails{Server: opts.Server, Tool: opts.Tool}
	var noticeBlocks []tools.Block
	if len(combined) > maxResultText {
		fullPath, pathErr := writeFullOutput(combined)
		truncated := truncateMiddle(combined, language)
		var kept []tools.Block
		for _, block := range content {
			if block.Type == "image" {
				kept = append(kept, block)
			}
		}
		content = append([]tools.Block{{Type: "text", Text: truncated}}, kept...)
		if pathErr == nil {
			details.FullOutputPath = fullPath
			noticeBlocks = append(noticeBlocks, tools.Block{Type: "text", Text: fullOutputNotice(fullPath, opts.ReadAvailable, language)})
		} else {
			noticeBlocks = append(noticeBlocks, tools.Block{Type: "text", Text: resultText(language, "unsaved")})
		}
	}
	for _, block := range noticeBlocks {
		content = append(content, block)
	}
	out.Content = content
	out.Details = details
	return out
}

func textError(text string) tools.Result {
	return tools.Result{IsError: true, Content: []tools.Block{{Type: "text", Text: text}}}
}

func safeMIME(mime string) string {
	if len(mime) > 64 {
		return mime[:64]
	}
	return mime
}

// baseMediaType removes valid parameters for type checks and provider image
// blocks. Keep the previous classification for malformed media types.
func baseMediaType(value string) string {
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(value))
	}
	return mediaType
}

func imageBlock(data []byte, mime string) (tools.Block, bool) {
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return tools.Block{}, false
	}
	if len(data) == 0 || len(data) > maxResultImage {
		return tools.Block{}, false
	}
	return tools.Block{Type: "image", Data: base64.StdEncoding.EncodeToString(data), MimeType: mime}, true
}

func convertResource(resource *sdk.ResourceContents, language string) (*tools.Block, string, error) {
	if resource == nil {
		return nil, "", errors.New(resultText(language, "resource.missing"))
	}
	if resource.Text != "" {
		block := &tools.Block{Type: "text", Text: resource.Text}
		return block, "", nil
	}
	if len(resource.Blob) == 0 {
		return nil, "", errors.New(resultText(language, "resource.empty"))
	}
	mime := baseMediaType(resource.MIMEType)
	if strings.HasPrefix(mime, "image/") {
		if block, ok := imageBlock(resource.Blob, mime); ok {
			return &block, "", nil
		}
		return nil, resultText(language, "resource.image"), nil
	}
	if isTextMIME(mime) {
		if !utf8.Valid(resource.Blob) {
			return nil, resultText(language, "resource.utf8"), nil
		}
		text := string(resource.Blob)
		return &tools.Block{Type: "text", Text: text}, "", nil
	}
	path, err := writeResourceFile(resource.Blob, mime)
	if err != nil {
		return nil, "", err
	}
	notice := resultText(language, "resource.saved", path)
	return &tools.Block{Type: "text", Text: notice}, notice, nil
}

func isTextMIME(mime string) bool {
	if strings.HasPrefix(mime, "text/") {
		return true
	}
	switch mime {
	case "application/json", "application/xml", "application/xhtml+xml":
		return true
	}
	return strings.HasSuffix(mime, "+json") || strings.HasSuffix(mime, "+xml")
}

func resourceLinkText(link *sdk.ResourceLink, language string) string {
	name := strings.TrimSpace(link.Name)
	if name == "" {
		name = strings.TrimSpace(link.Title)
	}
	if name == "" {
		name = resultText(language, "resource.name")
	}
	const maxURIPreviewBytes = 512
	text := resultText(language, "resource.link", name, utf8Prefix(link.URI, maxURIPreviewBytes))
	return boundNotice(text)
}

func boundNotice(text string) string {
	if len(text) <= maxNoticeBytes {
		return text
	}
	const ellipsis = "..."
	return utf8Prefix(text, maxNoticeBytes-len(ellipsis)) + ellipsis
}

// utf8Prefix clips valid UTF-8 text without splitting the rune at the limit.
func utf8Prefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func truncateMiddle(text, language string) string {
	if len(text) <= maxResultText {
		return text
	}
	marker := resultText(language, "truncated")
	budget := maxResultText - len(marker)
	startBudget := budget / 2
	endBudget := budget - startBudget
	start := text[:startBudget]
	for len(start) > 0 && !utf8.ValidString(start) {
		start = start[:len(start)-1]
	}
	end := text[len(text)-endBudget:]
	for len(end) > 0 && !utf8.ValidString(end) {
		end = end[1:]
	}
	return start + marker + end
}

func writeFullOutput(text string) (string, error) {
	f, err := os.CreateTemp("", "psi-mcp-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := f.WriteString(text); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func writeResourceFile(data []byte, mime string) (string, error) {
	ext := ".bin"
	switch mime {
	case "application/pdf":
		ext = ".pdf"
	case "application/zip":
		ext = ".zip"
	case "application/octet-stream":
		ext = ".bin"
	}
	f, err := os.CreateTemp("", "psi-mcp-resource-*"+ext)
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func fullOutputNotice(path string, readAvailable bool, language string) string {
	if readAvailable {
		return boundNotice(resultText(language, "full.read", path))
	}
	return boundNotice(resultText(language, "full.no-read", path))
}
