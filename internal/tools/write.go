package tools

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
)

func encodeBase64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// WriteTool creates parent dirs and writes complete UTF-8 content.
type WriteTool struct {
	Cwd string
	// Mutations serializes writes and edits per resolved file. Nil runs the
	// body directly (single-tool tests).
	Mutations *MutationQueue
	// MkdirAll/WriteFile seams admit deterministic cancellation schedules.
	MkdirAll  func(path string, perm os.FileMode) error
	WriteFile func(path string, data []byte, perm os.FileMode) error
	// AfterMkdir runs between directory creation and the file write.
	AfterMkdir func()
}

func (t *WriteTool) doMkdirAll(dir string) error {
	if t.MkdirAll != nil {
		return t.MkdirAll(dir, 0o777)
	}
	return os.MkdirAll(dir, 0o777)
}

func (t *WriteTool) doWriteFile(abs, content string) error {
	if t.WriteFile != nil {
		return t.WriteFile(abs, []byte(content), 0o666)
	}
	// Ordinary new tool files follow the Node default (0666 before umask).
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// Prepare pre-registers the mutation slot in call order.
func (t *WriteTool) Prepare(inv Invocation) func(context.Context) Result {
	path, ok := argString(inv.Arguments, "path")
	if !ok || path == "" {
		return func(ctx context.Context) Result { return errResult(resultText(inv.Language, "write.path-required")) }
	}
	content, ok := argString(inv.Arguments, "content")
	if !ok {
		return func(ctx context.Context) Result { return errResult(resultText(inv.Language, "write.content-required")) }
	}
	slot, err := t.Mutations.register(t.Cwd, path)
	if err != nil {
		return func(ctx context.Context) Result { return errResult(err.Error()) }
	}
	return func(ctx context.Context) Result {
		if err := ctx.Err(); err != nil {
			return slot.run(func() Result {
				return errResult(resultText(inv.Language, "mutation.before-start", Write, cancellationText(inv.Language, err)))
			})
		}
		return slot.run(func() Result {
			return t.writeChecked(ctx, path, content, inv.Language)
		})
	}
}

// ExecuteCtx checks cancellation between every filesystem step (F06): before
// mkdir, after mkdir, and after the write. A cancelled write cannot be
// rolled back, so the result reports cancellation truthfully without
// claiming the file stayed unchanged. Same-file ordering is the shared
// mutation queue's; the body runs inside its slot and never releases a
// successor early.
func (t *WriteTool) ExecuteCtx(ctx context.Context, inv Invocation) Result {
	return t.Prepare(inv)(ctx)
}

func (t *WriteTool) writeChecked(ctx context.Context, path, content, language string) Result {
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "write.wait-cancelled", cancellationText(language, err)))
	}
	abs := resolvePath(t.Cwd, path)
	if err := t.doMkdirAll(filepath.Dir(abs)); err != nil {
		return errResult(resultText(language, "file.io", Write, err))
	}
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "write.after-mkdir-cancelled", cancellationText(language, err)))
	}
	if t.AfterMkdir != nil {
		t.AfterMkdir()
	}
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "mutation.before-write", Write, cancellationText(language, err)))
	}
	if err := t.doWriteFile(abs, content); err != nil {
		return errResult(resultText(language, "file.io", Write, err))
	}
	if err := ctx.Err(); err != nil {
		return errResult(resultText(language, "mutation.after-write", Write, cancellationText(language, err)))
	}
	return textResult(resultText(language, "write.success", path))
}
