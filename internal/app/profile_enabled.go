//go:build profile

package app

import (
	"errors"
	"flag"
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
A CPU profile is sampled until orderly shutdown, with no size or time limit.
Omit --cpu-profile to write cpu.pprof in that directory.
--cpu-profile <file>        Write the CPU profile to <file> instead. The parent directory must exist.
Relative paths use the launch directory, not the session directory. Psi never overwrites an existing file or .partial file.
Capture I/O errors are nonfatal and leave partial files; invalid path operands stop startup.
Use /heap in the idle editor to save a heap profile. Each save pauses for garbage collection.
Keep captures private. See --docs cli for comparisons, files and limits.
`

const profileHelpChinese = `性能分析版本：交互模式和 RPC 模式会自动将执行跟踪文件写入启动目录下的 psi-profile-* 目录。
--no-session 不会关闭跟踪。跟踪文件达到 64 MiB 或程序退出时，psi 会请求停止跟踪。
程序会从启动到正常退出自动采集 CPU 分析数据，不限制大小或时长。
省略 --cpu-profile 时，CPU 分析文件写入该目录下的 cpu.pprof。
--cpu-profile <文件>        将 CPU 分析文件写入 <文件>。父目录必须已存在。
相对路径以启动目录为基准，不以会话目录为基准。psi 不会覆盖已有文件或 .partial 文件。
分析文件 I/O 错误不会中止会话，未完成的文件保留为 .partial；路径参数无效时启动失败。
编辑器空闲时，可用 /heap 保存堆分析文件。每次保存都会暂停程序以执行垃圾回收。
请妥善保管这些文件，不要公开。比较方法、文件和限制见 --docs cli。
`

func registerProfileFlag(fs *flag.FlagSet, o *Options) {
	fs.StringVar(&o.CPUProfile, "cpu-profile", "", "write the CPU profile to this file (profile build)")
}

type runProfile struct {
	dir        string
	dirInfo    os.FileInfo
	reportLate bool
	request    chan struct{}
	done       chan struct{}
	traceErr   error // readable after done closes
	cpu        *cpuCapture
}

type cpuCapture struct {
	capture *capture
	parent  captureParent
}

// captureParent is the directory whose identity guards capture publication.
type captureParent struct {
	path string
	info os.FileInfo
}

func (d captureParent) check() error {
	current, err := fileutil.SnapshotDir(d.path)
	if err != nil {
		return fmt.Errorf("inspect profiling directory %s: %w", d.path, err)
	}
	if !os.SameFile(d.info, current) {
		return fmt.Errorf("profiling directory changed: %s", d.path)
	}
	return nil
}

func (p *runProfile) parent() captureParent {
	return captureParent{path: p.dir, info: p.dirInfo}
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

func (c *capture) finish(parent captureParent, apiErr error) (string, error) {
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
	if err := parent.check(); err != nil {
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

func startProfile(cwd string, rpc bool, cpuPath string) *runProfile {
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
	target := p.defaultCPUTarget()
	if cpuPath != "" {
		target, err = resolveCPUProfileTarget(cwd, cpuPath)
		if err != nil {
			profileNotice(profileError(err))
			return p
		}
	}
	if err := p.startCPU(target); err != nil {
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
	return p.parent().check()
}

type cpuProfileTarget struct {
	final  string
	parent captureParent
}

func (p *runProfile) defaultCPUTarget() cpuProfileTarget {
	return cpuProfileTarget{
		final:  p.dir + string(os.PathSeparator) + "cpu.pprof",
		parent: p.parent(),
	}
}

// resolveCPUProfileTarget keeps the launch path spelling so the kernel sees
// the same logical components as the working directory. filepath.Join would
// collapse a symlink followed by .. before the OS resolves it.
func resolveCPUProfileTarget(cwd, operand string) (cpuProfileTarget, error) {
	if err := validateCPUProfilePath(operand); err != nil {
		return cpuProfileTarget{}, err
	}
	final := operand
	if !filepath.IsAbs(final) {
		if len(cwd) > 0 && os.IsPathSeparator(cwd[len(cwd)-1]) {
			final = cwd + final
		} else {
			final = cwd + string(os.PathSeparator) + final
		}
	}
	dir, _ := filepath.Split(final)
	parentPath := trimCaptureDir(dir)
	info, err := fileutil.SnapshotDir(parentPath)
	if err != nil {
		return cpuProfileTarget{}, fmt.Errorf("inspect capture directory %s: %w", parentPath, err)
	}
	return cpuProfileTarget{final: final, parent: captureParent{path: parentPath, info: info}}, nil
}

// trimCaptureDir removes trailing separators for the directory snapshot while
// keeping the separator that makes a drive root absolute, such as `C:\`.
func trimCaptureDir(dir string) string {
	for len(dir) > 1 && os.IsPathSeparator(dir[len(dir)-1]) {
		trimmed := dir[:len(dir)-1]
		if len(trimmed) == 2 && trimmed[1] == ':' {
			break
		}
		dir = trimmed
	}
	return dir
}

func (p *runProfile) startCPU(target cpuProfileTarget) error {
	if err := target.parent.check(); err != nil {
		return err
	}
	if _, err := os.Lstat(target.final); err == nil {
		return fmt.Errorf("CPU profile destination %s: %w", target.final, os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect CPU profile destination %s: %w", target.final, err)
	}
	stage := target.final + ".partial"
	f, err := os.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	c := &capture{file: f}
	if err := pprof.StartCPUProfile(c); err != nil {
		return fmt.Errorf("start CPU profile %s: %w", stage, errors.Join(err, c.file.Close()))
	}
	p.cpu = &cpuCapture{capture: c, parent: target.parent}
	return nil
}

func (p *runProfile) stopCPU() error {
	if p == nil || p.cpu == nil {
		return nil
	}
	cpu := p.cpu
	p.cpu = nil
	pprof.StopCPUProfile()
	_, err := cpu.capture.finish(cpu.parent, nil)
	return err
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
		_, p.traceErr = c.finish(p.parent(), nil)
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
	path, err := c.finish(p.parent(), pprof.WriteHeapProfile(c))
	if err != nil {
		fmt.Fprintln(out, profileError(err))
		return
	}
	fmt.Fprintln(out, terminal.Sanitize("Heap saved: "+strconv.Quote(path)))
}

func (p *runProfile) stop() {
	if p == nil {
		return
	}
	// Stop sampling before asking the trace writer to flush its final events.
	cpuErr := p.stopCPU()
	if p.done != nil {
		p.requestStop()
		<-p.done
		if p.traceErr != nil && p.reportLate {
			profileNotice(profileError(p.traceErr))
		}
	}
	if cpuErr != nil && p.reportLate {
		profileNotice(profileError(cpuErr))
	}
}
