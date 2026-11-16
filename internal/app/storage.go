package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func New(home, installer, runtimeDir string) (*App, error) {
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
	}
	if installer == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		installer = filepath.Dir(exe)
	}
	home, _ = filepath.Abs(home)
	installer, _ = filepath.Abs(installer)
	if runtimeDir == "" {
		runtimeDir = filepath.Join(home, ".local", "share", "codex-bg")
	}
	runtimeDir, _ = filepath.Abs(runtimeDir)
	for _, p := range []string{home, installer, runtimeDir} {
		if p == "/" || strings.ContainsAny(p, "\x00\r\n") {
			return nil, fmt.Errorf("不安全的目录: %q", p)
		}
	}
	a := &App{P: Paths{Home: home, Installer: installer, Data: filepath.Join(installer, "installer-data"), Runtime: runtimeDir, Socket: filepath.Join(runtimeDir, "run", "app-server.sock")}, Out: os.Stdout, Err: os.Stderr}
	a.S = State{Schema: 1, MaintenanceVersion: 3, Installer: installer, CodexHome: filepath.Join(home, ".codex"), Components: map[string]*Component{}}
	if err := a.Reload(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return a, nil
}
func (a *App) Reload() error {
	b, err := os.ReadFile(a.P.StateFile())
	if err != nil {
		return err
	}
	var s State
	if err = json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("状态损坏，保留文件以便恢复: %w", err)
	}
	if s.Schema != 1 {
		return fmt.Errorf("不支持的状态版本 %d", s.Schema)
	}
	if !filepath.IsAbs(s.Installer) || !filepath.IsAbs(s.CodexHome) {
		return errors.New("状态中的路径不是绝对路径")
	}
	if s.Components == nil {
		s.Components = map[string]*Component{}
	}
	a.S = s
	a.P.Data = filepath.Join(s.Installer, "installer-data")
	return nil
}
func (a *App) Save() error {
	if err := os.MkdirAll(a.P.Runtime, 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(a.S, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWrite(a.P.StateFile(), append(b, '\n'), 0600)
}
func ID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func Hash(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func HashBytes(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func Within(base, path string) bool {
	r, e := filepath.Rel(base, path)
	return e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(os.PathSeparator))
}
func checkParents(path string) error {
	for p := filepath.Clean(path); p != "/" && p != "."; p = filepath.Dir(p) {
		i, e := os.Lstat(p)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return e
		}
		if i.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝经过符号链接写入: %s", p)
		}
	}
	return nil
}

// An adjacent replacement is the sole permitted temporary-file exception.
func AtomicWrite(path string, b []byte, mode os.FileMode) error {
	if err := checkParents(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp, err := os.OpenFile(filepath.Join(filepath.Dir(path), ".codex-bg-replace-"+ID()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	n := tmp.Name()
	defer os.Remove(n)
	if _, err = tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(n, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err == nil {
		defer d.Close()
		return d.Sync()
	}
	return err
}
func copyFile(src, dst string, mode os.FileMode) error {
	if err := checkParents(dst); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.OpenFile(filepath.Join(filepath.Dir(dst), ".codex-bg-replace-"+ID()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// EnsureData prepares only the current actor's working files. Installed
// services never need, create, or validate installer-data to keep running.
func (a *App) EnsureData() error {
	if err := a.checkLayout(); err != nil {
		return err
	}
	if !a.RuntimeProcess {
		return a.ensureArtifacts()
	}
	root := a.maintenanceRoot()
	if err := checkParents(root); err != nil {
		return err
	}
	for _, name := range []string{"tmp", "transactions"} {
		path := filepath.Join(root, name)
		if err := checkParents(path); err != nil {
			return err
		}
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
	}
	return nil
}
func (a *App) Lock() (func(), error) {
	return a.lockOperation(a.checkLayout)
}

func (a *App) lockOperation(validate func() error) (func(), error) {
	if err := os.MkdirAll(a.P.Runtime, 0700); err != nil {
		return nil, err
	}
	p := filepath.Join(a.P.Runtime, "operation.lock")
	if err := checkParents(p); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("另一个管理操作正在运行")
	}
	if err = a.Reload(); err != nil && !errors.Is(err, os.ErrNotExist) {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, err
	}
	if err = validate(); err != nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, err
	}
	// Older 4.x deployments use different replacement journals. Only the
	// explicit core upgrade/recovery paths may hold this lock for that layout.
	if a.S.MaintenanceVersion != 3 {
		return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
	}
	if !a.RuntimeProcess {
		if err = a.cleanupCodexReleaseRestores(); err != nil {
			syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			f.Close()
			return nil, err
		}
	}
	if err = a.cleanupReplacements(); err != nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, err
	}
	if err = a.cleanupMarketplaceReplacements(); err != nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, err
	}
	if err = a.cleanupConfigReplacements(); err != nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		return nil, err
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
func (a *App) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	env := os.Environ()
	env = setEnv(env, "HOME", a.P.Home)
	env = setEnv(env, "CODEX_HOME", a.S.CodexHome)
	if a.RunCommand != nil {
		return a.RunCommand(ctx, name, args, env)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	return cmd.CombinedOutput()
}
func setEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, v := range env {
		if !strings.HasPrefix(v, key+"=") {
			out = append(out, v)
		}
	}
	return append(out, key+"="+value)
}

type discardCloser struct{ io.Writer }

func (discardCloser) Close() error { return nil }

type rotatingLog struct {
	mu              sync.Mutex
	root            string
	statePath, name string
	createRoot      bool
	now             func() time.Time
	cleanedPath     string
	dropped         atomic.Uint64
}

const logRetainedFiles = 7
const logRetainedDays = 7

// DroppedWrites includes unavailable storage and contention.
func (l *rotatingLog) DroppedWrites() uint64 { return l.dropped.Load() }

func (l *rotatingLog) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	// Lock contention and write errors must not propagate to child output.
	if !l.mu.TryLock() {
		l.dropped.Add(1)
		return len(b), nil
	}
	defer l.mu.Unlock()
	if !l.append(b) {
		l.dropped.Add(1)
	}
	return len(b), nil
}

func (l *rotatingLog) append(b []byte) bool {
	if l.statePath != "" {
		if raw, e := os.ReadFile(l.statePath); e == nil {
			var state State
			if json.Unmarshal(raw, &state) == nil && filepath.IsAbs(state.Installer) {
				l.root = filepath.Join(state.Installer, "installer-data", "logs")
			}
		}
	}
	if err := checkParents(l.root); err != nil {
		return false
	}
	if l.createRoot {
		if err := os.MkdirAll(l.root, 0700); err != nil {
			return false
		}
	}
	// Lock the directory instead of leaving lock files behind. Every writer
	// uses a separate descriptor, including writers in the same process.
	dir, err := os.Open(l.root)
	if err != nil {
		return false
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false
	}
	defer syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	path := filepath.Join(l.root, l.name+"-"+now.Format("2006-01-02")+".log")
	_, statErr := os.Lstat(path)
	if path != l.cleanedPath || os.IsNotExist(statErr) {
		if err := l.prune(now, filepath.Base(path)); err != nil {
			return false
		}
		l.cleanedPath = path
	}
	// A FIFO or link must not turn optional logging into a blocked writer.
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_APPEND|syscall.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return false
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	n, err := f.Write(b)
	return err == nil && n == len(b)
}

// prune touches only this stream's dated files and its two former log names.
// Dates use the local calendar; undated files use their modification date.
// The caller holds the directory lock. Current reserves a slot before creation.
func (l *rotatingLog) prune(now time.Time, current string) error {
	entries, err := os.ReadDir(l.root)
	if err != nil {
		return err
	}
	type logFile struct{ name, date string }
	today := now.Format("2006-01-02")
	firstDate := now.AddDate(0, 0, 1-logRetainedDays).Format("2006-01-02")
	var files []logFile
	if current != "" {
		files = append(files, logFile{current, today})
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == current || !entry.Type().IsRegular() {
			continue
		}
		date := ""
		switch name {
		case l.name + ".log", l.name + ".log.1":
			info, err := entry.Info()
			if err != nil {
				return err
			}
			date = info.ModTime().In(now.Location()).Format("2006-01-02")
		default:
			if !strings.HasPrefix(name, l.name+"-") || !strings.HasSuffix(name, ".log") {
				continue
			}
			date = strings.TrimSuffix(strings.TrimPrefix(name, l.name+"-"), ".log")
			if _, err := time.Parse("2006-01-02", date); err != nil {
				continue
			}
		}
		if date < firstDate || date > today {
			if err := os.Remove(filepath.Join(l.root, name)); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		files = append(files, logFile{name, date})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].date != files[j].date {
			return files[i].date > files[j].date
		}
		if files[i].name == current || files[j].name == current {
			return files[i].name == current
		}
		return files[i].name < files[j].name
	})
	for i := logRetainedFiles; i < len(files); i++ {
		path := filepath.Join(l.root, files[i].name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// pruneLogs also expires inactive streams without creating directories or logs.
// It shares the writers' nonblocking lock so cleanup never waits on log output.
func pruneLogs(root string, now time.Time, names ...string) error {
	if err := checkParents(root); err != nil {
		return err
	}
	dir, err := os.Open(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	defer syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)
	var failures []error
	for _, name := range names {
		log := rotatingLog{root: root, name: name}
		if err := log.prune(now, ""); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (l *rotatingLog) Close() error { return nil }
func (a *App) RuntimeLog(name string) io.WriteCloser {
	if filepath.Base(name) != name || name == "." || name == ".." || name == "" {
		return discardCloser{io.Discard}
	}
	root := filepath.Join(a.P.Runtime, "logs")
	return &rotatingLog{root: root, name: name, createRoot: true}
}

// InstallerLog never recreates optional archives from an active operation.
// The installer startup or a newly confirmed operation prepares them first.
func (a *App) InstallerLog(name string) io.WriteCloser {
	if filepath.Base(name) != name || name == "." || name == ".." || name == "" {
		return discardCloser{io.Discard}
	}
	root := filepath.Join(a.P.Data, "logs")
	return &rotatingLog{root: root, statePath: a.P.StateFile(), name: name}
}
func (a *App) event(kind, message string) {
	l := a.InstallerLog("operations")
	if a.RuntimeProcess {
		l = a.RuntimeLog("operations")
	}
	defer l.Close()
	b, _ := json.Marshal(map[string]any{"time": time.Now().UTC(), "event": kind, "message": message})
	l.Write(append(b, '\n'))
}
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
