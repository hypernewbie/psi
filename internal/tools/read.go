package tools

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

type ReadTool struct {
	Cwd         string
	BlockImages bool
	// AfterOpen runs after the file opens, before the first read, with the
	// resolved path. It is a deterministic per-call gate seam for concurrency
	// schedules, like WriteTool's AfterMkdir.
	AfterOpen func(path string)
}

var imageExts = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp",
}

func (t *ReadTool) ExecuteCtx(ctx context.Context, inv Invocation) Result {
	path, ok := argString(inv.Arguments, "path")
	if !ok || path == "" {
		return errResult(resultText(inv.Language, "read.required"))
	}
	offset, limit := 1, DefaultMaxLines
	for name, target := range map[string]*int{"offset": &offset, "limit": &limit} {
		if _, present := inv.Arguments[name]; !present {
			continue
		}
		f, ok := argFloat(inv.Arguments, name)
		if !ok || !isFinite(f) || f < 1 || f > 1<<53-1 || math.Trunc(f) != f {
			return errResult(resultText(inv.Language, "read.range"))
		}
		*target = int(f)
	}
	abs := resolvePath(t.Cwd, path)
	fi, err := os.Stat(abs)
	if err != nil {
		return errResult(resultText(inv.Language, "file.io", Read, err))
	}
	if !fi.Mode().IsRegular() {
		return errResult(resultText(inv.Language, "read.regular"))
	}
	if mime, ok := imageExts[strings.ToLower(filepath.Ext(abs))]; ok {
		if t.BlockImages {
			return errResult(resultText(inv.Language, "read.no-images"))
		}
		if mime == "image/bmp" {
			return errResult(resultText(inv.Language, "read.no-bmp"))
		}
		return t.readImage(abs, mime, inv.Language)
	}
	f, err := os.Open(abs)
	if err != nil {
		return errResult(resultText(inv.Language, "file.io", Read, err))
	}
	defer f.Close()
	if t.AfterOpen != nil {
		t.AfterOpen(abs)
	}
	br := bufio.NewReader(f)
	var out strings.Builder
	lineNumber, kept := 1, 0
	truncated := false
	for {
		if err := ctx.Err(); err != nil {
			return errResult(cancellationText(inv.Language, err))
		}
		// Consume only complete skipped lines already in the reader. Leave
		// partial lines and selected output to ReadSlice so the byte cap
		// still applies to the same fragments.
		if lineNumber < offset && br.Buffered() > 0 {
			buffered, _ := br.Peek(br.Buffered()) // Already buffered; cannot refill or fail.
			availableLines := bytes.Count(buffered, []byte{'\n'})
			if availableLines > 0 {
				skipped := min(offset-lineNumber, availableLines)
				consumed := 0
				if skipped == availableLines {
					consumed = bytes.LastIndexByte(buffered, '\n') + 1
				} else {
					for range skipped {
						consumed += bytes.IndexByte(buffered[consumed:], '\n') + 1
					}
				}
				if _, err := br.Discard(consumed); err != nil {
					return errResult(resultText(inv.Language, "file.io", Read, err))
				}
				lineNumber += skipped
				continue
			}
		}
		part, err := br.ReadSlice('\n')
		if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
			return errResult(resultText(inv.Language, "file.io", Read, err))
		}
		if lineNumber >= offset {
			if !isText(part) {
				return errResult(resultText(inv.Language, "read.binary"))
			}
			remaining := DefaultMaxBytes - out.Len()
			if len(part) > remaining {
				truncated = true
				break
			}
			out.Write(part)
		}
		if err != bufio.ErrBufferFull && len(part) > 0 {
			if lineNumber >= offset {
				kept++
			}
			lineNumber++
		}
		if err == io.EOF {
			break
		}
		if kept >= min(limit, DefaultMaxLines) {
			_, peekErr := br.Peek(1)
			truncated = peekErr != io.EOF
			break
		}
	}
	if out.Len() == 0 && !truncated {
		if lineNumber > 1 || offset > 1 {
			return errResult(resultText(inv.Language, "read.eof", offset))
		}
		return textResult(resultText(inv.Language, "read.empty"))
	}
	text := out.String()
	if truncated {
		text += resultText(inv.Language, "read.truncated", offset+kept)
	}
	return Result{Content: []Block{{Type: "text", Text: text}}, Details: map[string]any{"truncated": truncated}}
}

func (t *ReadTool) readImage(abs, mime, language string) Result {
	// Base64 expands by 4/3. Keep new image payloads below Anthropic's 5 MiB bound.
	const maxImageBytes = 3 * 1024 * 1024
	f, err := os.Open(abs)
	if err != nil {
		return errResult(resultText(language, "file.io", Read, err))
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxImageBytes+1))
	if err != nil {
		return errResult(resultText(language, "file.io", Read, err))
	}
	if len(data) > maxImageBytes {
		return errResult(resultText(language, "read.image-limit"))
	}
	return Result{Content: []Block{{Type: "text", Text: resultText(language, "read.image", mime)}, {Type: "image", Data: encodeBase64(data), MimeType: mime}}}
}

func isText(data []byte) bool {
	for _, b := range data {
		if b == 0 {
			return false
		}
	}
	return true
}
