//go:build profile

package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"runtime/pprof"
	"runtime/trace"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/fileutil"
	"github.com/hypernewbie/psi/internal/terminal"
)

const profileHelp = `Profile build: interactive and RPC runs automatically trace to psi-profile-* in the launch directory.
--no-session does not disable tracing. Psi requests a stop at 64 MiB or at exit.
Use /heap in the idle editor to save a heap profile. Each save pauses for garbage collection.
Keep captures private. See --docs cli for comparisons and limits.
`

const profileHelpChinese = `性能分析版本：交互模式和 RPC 模式会自动将执行跟踪文件写入启动目录下的 psi-profile-* 目录。
--no-session 不会关闭跟踪。跟踪文件达到 64 MiB 或程序退出时，psi 会请求停止跟踪。
编辑器空闲时，可用 /heap 保存堆分析文件。每次保存都会暂停程序以执行垃圾回收。
请妥善保管这些文件，不要公开。比较方法和限制见 --docs cli。
`

type runProfile struct {
	dir        string
	dirInfo    os.FileInfo
	reportLate bool
	request    chan struct{}
	done       chan struct{}
	traceErr   error // readable after done closes
}

// The runtime APIs may discard writer errors. Keep the first one until close.
type capture struct {
	file    captureFile
	written int64
	err     error
}

type captureFile interface {
	io.WriteCloser
	Name() string
	Stat() (os.FileInfo, error)
}

func (c *capture) Write(b []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.file.Write(b)
	c.written += int64(n)
	if n != len(b) && err == nil {
		err = io.ErrShortWrite
	}
	c.err = err
	return n, err
}

func (c *capture) finish(p *runProfile, apiErr error) (string, error) {
	path := c.file.Name()
	info, statErr := c.file.Stat()
	closeErr := c.file.Close()
	writeErr := errors.Join(c.err, apiErr)
	if writeErr != nil {
		writeErr = fmt.Errorf("write %s: %w", path, writeErr)
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("close %s: %w", path, closeErr)
	}
	if err := errors.Join(writeErr, statErr, closeErr); err != nil {
		return "", err
	}
	// A trace can stay open for the whole session. Even the original file
	// can now be under a different directory at the same path.
	if err := p.checkDir(); err != nil {
		return "", err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !current.Mode().IsRegular() || !os.SameFile(info, current) || current.Size() != c.written {
		return "", fmt.Errorf("cannot publish changed capture %s", path)
	}
	final := strings.TrimSuffix(path, ".partial")
	// Refuse observed collisions and any that appear during publication.
	_, err = os.Lstat(final)
	switch {
	case err == nil:
		err = os.ErrExist
	case errors.Is(err, os.ErrNotExist):
		err = fileutil.RenameNoReplace(path, final)
	}
	if err != nil {
		return "", fmt.Errorf("publish %s as %s: %w", path, final, err)
	}
	return final, nil
}

func profileError(err error) string {
	return terminal.Sanitize("Profiling error: " + strconv.Quote(err.Error()))
}

func startProfile(cwd string, rpc bool) *runProfile {
	if !filepath.IsAbs(cwd) {
		profileNotice(profileError(errors.New("missing absolute launch directory")))
		return nil
	}
	dir, err := os.MkdirTemp(cwd, "psi-profile-*")
	if err != nil {
		profileNotice(profileError(err))
		return nil
	}
	p, err := openProfileDir(dir)
	if err != nil {
		profileNotice(profileError(err))
		return nil
	}
	profileNotice(terminal.Sanitize("Profiling directory: " + strconv.Quote(dir)))
	p.reportLate = rpc
	if !rpc {
		info, err := os.Stderr.Stat()
		p.reportLate = err == nil && info.Mode()&os.ModeCharDevice == 0
	}
	if err := p.startTrace(); err != nil {
		profileNotice(profileError(err))
	}
	return p
}

func openProfileDir(dir string) (*runProfile, error) {
	info, err := fileutil.SnapshotDir(dir)
	if err != nil {
		return nil, fmt.Errorf("inspect profiling directory %s: %w", dir, err)
	}
	return &runProfile{dir: dir, dirInfo: info}, nil
}

func (p *runProfile) checkDir() error {
	current, err := fileutil.SnapshotDir(p.dir)
	if err != nil {
		return fmt.Errorf("inspect profiling directory %s: %w", p.dir, err)
	}
	if !os.SameFile(p.dirInfo, current) {
		return fmt.Errorf("profiling directory changed: %s", p.dir)
	}
	return nil
}

const traceSoftLimit = 64 << 20 // 64 MiB; trace.Stop can flush additional events.

type traceWriter struct {
	capture *capture
	owner   *runProfile
	limit   int64
}

func (w *traceWriter) Write(data []byte) (int, error) {
	n, err := w.capture.Write(data)
	if err != nil || w.capture.written >= w.limit {
		w.owner.requestStop()
	}
	return n, err
}

func (p *runProfile) requestStop() {
	select {
	case p.request <- struct{}{}:
	default:
	}
}

func (p *runProfile) startTrace() error {
	if err := p.checkDir(); err != nil {
		return err
	}
	// Keep the exact directory we checked. filepath.Join would collapse a
	// symlink followed by .. in a logical launch path before the OS sees it.
	path := p.dir + string(os.PathSeparator) + "trace.out.partial"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return p.record(&capture{file: f}, traceSoftLimit)
}

func (p *runProfile) record(c *capture, limit int64) error {
	p.request = make(chan struct{}, 1)
	if err := trace.Start(&traceWriter{capture: c, owner: p, limit: limit}); err != nil {
		return fmt.Errorf("start trace %s: %w", c.file.Name(), errors.Join(err, c.file.Close()))
	}
	p.done = make(chan struct{})
	// Stop waits for the writer, so only this goroutine can stop and close.
	go func() {
		<-p.request
		trace.Stop()
		_, p.traceErr = c.finish(p, nil)
		close(p.done)
	}()
	return nil
}

func (p *runProfile) heap(out io.Writer) {
	if p == nil || p.dir == "" {
		fmt.Fprintln(out, "Profiling unavailable: no capture directory")
		return
	}
	if err := p.checkDir(); err != nil {
		fmt.Fprintln(out, profileError(err))
		return
	}
	f, err := os.CreateTemp(p.dir, "heap-*.pprof.partial")
	if err != nil {
		fmt.Fprintln(out, profileError(err))
		return
	}
	c := &capture{file: f}
	goruntime.GC()
	path, err := c.finish(p, pprof.WriteHeapProfile(c))
	if err != nil {
		fmt.Fprintln(out, profileError(err))
		return
	}
	fmt.Fprintln(out, terminal.Sanitize("Heap saved: "+strconv.Quote(path)))
}

func (p *runProfile) stop() {
	if p == nil || p.done == nil {
		return
	}
	p.requestStop()
	<-p.done
	if p.traceErr != nil && p.reportLate {
		profileNotice(profileError(p.traceErr))
	}
}
