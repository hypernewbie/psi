package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
)

// EditTool implements Pi-compatible edit matching and mutation.
type EditTool struct {
	Cwd string
	// Mutations serializes edits and writes per resolved file (shared with
	// WriteTool through the Registry). Nil runs the body directly.
	Mutations *MutationQueue
	// ReadFile/WriteFile/AfterRead seams admit deterministic schedules.
	ReadFile  func(string) ([]byte, error)
	WriteFile func(string, []byte, os.FileMode) error
	AfterRead func()
}

func (t *EditTool) doRead(abs string) ([]byte, error) {
	if t.ReadFile != nil {
		return t.ReadFile(abs)
	}
	return os.ReadFile(abs)
}

func (t *EditTool) doWrite(abs string, out []byte) error {
	if t.WriteFile != nil {
		return t.WriteFile(abs, out, 0o666)
	}
	// Ordinary recreated tool files follow the Node default (0666);
	// existing targets keep their mode under WriteFile.
	return os.WriteFile(abs, out, 0o666)
}

type editItem struct {
	Old string
	New string
}

// Prepare pre-registers the mutation slot in call order.
func (t *EditTool) Prepare(inv Invocation) func(context.Context) Result {
	path, _ := argString(inv.Arguments, "path")
	if path == "" {
		return func(ctx context.Context) Result { return errResult(resultText(inv.Language, "edit.path-required")) }
	}
	edits, err := normalizeEdits(inv.Arguments, inv.Language)
	if err != nil {
		return func(ctx context.Context) Result { return errResult(err.Error()) }
	}
	slot, err := t.Mutations.register(t.Cwd, path)
	if err != nil {
		return func(ctx context.Context) Result { return errResult(err.Error()) }
	}
	return func(ctx context.Context) Result {
		if err := ctx.Err(); err != nil {
			return slot.run(func() Result {
				return errResult(resultText(inv.Language, "mutation.before-start", Edit, cancellationText(inv.Language, err)))
			})
		}
		return slot.run(func() Result {
			return t.editChecked(ctx, path, edits, inv.Language)
		})
	}
}

// ExecuteCtx checks cancellation between read, transform, write, and result
// settlement (F06). The shared mutation slot stays held until an in-flight
// write settles, so a cancelled call never releases the next mutation early.
// Cancellation cannot roll a write back: results stay truthful about whether
// the file changed.
func (t *EditTool) ExecuteCtx(ctx context.Context, inv Invocation) Result {
	return t.Prepare(inv)(ctx)
}

func (t *EditTool) editChecked(ctx context.Context, path string, edits []editItem, language string) Result {
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "edit.wait-cancelled", cancellationText(language, err)))
	}
	abs := resolvePath(t.Cwd, path)
	data, err := t.doRead(abs)
	if err != nil {
		return errResult(resultText(language, "file.io", Edit, err))
	}
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "edit.after-read-cancelled", cancellationText(language, err)))
	}
	if t.AfterRead != nil {
		t.AfterRead()
	}
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "mutation.before-write", Edit, cancellationText(language, err)))
	}
	orig := string(data)
	bom := strings.HasPrefix(orig, "\xef\xbb\xbf")
	body := strings.TrimPrefix(orig, "\xef\xbb\xbf")
	ending := detectEnding(body)
	norm := normalizeLF(body)
	matches := make([]matchPos, 0, len(edits))
	for i, e := range edits {
		if e.Old == "" {
			return errResult(resultText(language, "edit.empty-old"))
		}
		nOld := normalizeLF(e.Old)
		idx := strings.Index(norm, nOld)
		if idx < 0 {
			return errResult(resultText(language, "edit.no-match", i))
		}
		if strings.Contains(norm[idx+1:], nOld) {
			// Overlapping occurrences count as ambiguous matches too (aaa/aa).
			return errResult(resultText(language, "edit.multiple-matches", i))
		}
		matches = append(matches, matchPos{start: idx, end: idx + len(nOld), edit: e})
	}
	// Overlap check against original coordinates.
	for i := 0; i < len(matches); i++ {
		for j := i + 1; j < len(matches); j++ {
			a, b := matches[i], matches[j]
			if a.start < b.end && b.start < a.end {
				return errResult(resultText(language, "edit.overlap"))
			}
			// Nested is a subset of overlap (same check covers it).
		}
	}
	var out string
	if len(matches) == 1 {
		m := matches[0]
		out = norm[:m.start] + normalizeLF(m.edit.New) + norm[m.end:]
	} else {
		// Assemble in original file order without copying the whole file per edit.
		for i := 0; i < len(matches); i++ {
			for j := i + 1; j < len(matches); j++ {
				if matches[j].start < matches[i].start {
					matches[i], matches[j] = matches[j], matches[i]
				}
			}
		}
		var assembled strings.Builder
		cursor := 0
		for _, m := range matches {
			assembled.WriteString(norm[cursor:m.start])
			assembled.WriteString(normalizeLF(m.edit.New))
			cursor = m.end
		}
		assembled.WriteString(norm[cursor:])
		out = assembled.String()
	}
	out = restoreEnding(out, ending)
	if bom {
		out = "\xef\xbb\xbf" + out
	}
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "edit.after-transform-cancelled", cancellationText(language, err)))
	}
	if err := t.doWrite(abs, []byte(out)); err != nil {
		return errResult(resultText(language, "edit.write-failed", err))
	}
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "mutation.after-write", Edit, cancellationText(language, err)))
	}
	return textResult(resultText(language, "edit.success", path, len(edits)))
}

type matchPos struct {
	start, end int
	edit       editItem
}

func normalizeEdits(args map[string]any, language string) ([]editItem, error) {
	var raw any
	if v, ok := args["edits"]; ok {
		raw = v
	}
	// JSON-string form.
	if s, ok := raw.(string); ok {
		var parsed any
		if err := json.Unmarshal([]byte(s), &parsed); err == nil {
			raw = parsed
		}
	}
	// Single-object form.
	if m, ok := raw.(map[string]any); ok {
		if _, hasOld := m["oldText"]; hasOld {
			raw = []any{m}
		}
	}
	var list []any
	switch v := raw.(type) {
	case []any:
		list = v
	case []map[string]any:
		for _, e := range v {
			list = append(list, e)
		}
	case nil:
		// A legacy top-level replacement can form the entire list.
	default:
		return nil, errors.New(resultText(language, "edit.array"))
	}
	// Pi appends a legacy top-level replacement to a current edits[] list.
	if oldT, ok := args["oldText"].(string); ok {
		if newT, ok := args["newText"].(string); ok {
			list = append(list, map[string]any{"oldText": oldT, "newText": newT})
		}
	}
	if len(list) == 0 {
		return nil, errors.New(resultText(language, "edit.array-empty"))
	}
	var out []editItem
	for i, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, errors.New(resultText(language, "edit.object", i))
		}
		o, _ := m["oldText"].(string)
		n, hasNew := m["newText"].(string)
		if o == "" || !hasNew {
			return nil, errors.New(resultText(language, "edit.text-pair", i))
		}
		out = append(out, editItem{Old: o, New: n})
	}
	return out, nil
}

func detectEnding(s string) string {
	if strings.Contains(s, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func normalizeLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func restoreEnding(s, ending string) string {
	if ending == "\r\n" {
		return strings.ReplaceAll(s, "\n", "\r\n")
	}
	return s
}
