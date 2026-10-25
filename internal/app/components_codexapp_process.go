package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type codexAppInstallProcess struct {
	PID                             int
	Start, BootID, Namespace, Token string
}

func codexAppInstallerIdentity(pid int, token string) (*codexAppInstallProcess, error) {
	start, _, err := componentIdentity(pid)
	if err != nil {
		return nil, err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return nil, err
	}
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return nil, err
	}
	return &codexAppInstallProcess{PID: pid, Start: start, BootID: strings.TrimSpace(string(boot)), Namespace: ns, Token: token}, nil
}

// Start npm behind a pipe gate. If the installer is killed before its process
// identity is persisted, the shell sees EOF and exits without running npm.
// Once released, the journal can stop exactly this npm group before recovery
// removes its working directory; no untracked installer races with rollback.
func (a *App) installCodexAppCandidate(ctx context.Context, t *Transaction, env map[string]string, npm string, args ...string) (err error) {
	if a.RunCommand != nil {
		_, err = a.installRun(ctx, env, npm, args...)
		return err
	}
	argv := append([]string{"-c", `IFS= read -r ready && [ "$ready" = codex-bg-continue ] || exit 1; exec "$@"`, "codex-bg-npm", npm}, args...)
	cmd := exec.CommandContext(ctx, "sh", argv...)
	cmd.Env = a.componentEnv(a.networkEnv(env))
	cmd.Env = setEnv(cmd.Env, "CODEX_BG_INSTALL_OPERATION", t.ID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	var output bytes.Buffer
	lines := &installOutput{a: a}
	cmd.Stdout = io.MultiWriter(&output, lines)
	cmd.Stderr = cmd.Stdout
	gate, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer gate.Close()
	if err = cmd.Start(); err != nil {
		return err
	}
	identity, err := codexAppInstallerIdentity(cmd.Process.Pid, t.ID)
	if err != nil {
		_ = cmd.Cancel()
		_ = cmd.Wait()
		return err
	}
	t.CodexApp.Installer = identity
	if err = a.saveTx(t); err != nil {
		_ = cmd.Cancel()
		_ = cmd.Wait()
		return err
	}
	_, writeErr := io.WriteString(gate, "codex-bg-continue\n")
	_ = gate.Close()
	if writeErr != nil {
		_ = cmd.Cancel()
	}
	waitErr := cmd.Wait()
	lines.flush()
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = stopCodexAppInstaller(cleanup, t.CodexApp.Installer); err != nil {
		return errors.Join(writeErr, waitErr, err)
	}
	t.CodexApp.Installer = nil
	if err = a.saveTx(t); err != nil {
		return err
	}
	if err = errors.Join(writeErr, waitErr); err != nil {
		return fmt.Errorf("npm candidate preparation failed: %w: %s", err, a.Network.redact(strings.TrimSpace(output.String())))
	}
	return nil
}

func codexAppInstallGroupAlive(record *codexAppInstallProcess) (bool, error) {
	if record == nil {
		return false, nil
	}
	if record.PID <= 1 || record.Start == "" || record.BootID == "" || record.Namespace == "" || record.Token == "" {
		return false, errors.New("invalid CodexApp installer identity")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return false, err
	}
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return false, err
	}
	// Process IDs and start ticks can repeat after reboot or in a new Docker
	// PID namespace. Such a record proves only that the previous group is gone.
	if strings.TrimSpace(string(boot)) != record.BootID || ns != record.Namespace {
		return false, nil
	}
	started, err := strconv.ParseUint(record.Start, 10, 64)
	if err != nil {
		return false, err
	}
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	alive := false
	for _, dir := range dirs {
		pid, err := strconv.Atoi(dir.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", dir.Name(), "stat"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			continue
		}
		end := strings.LastIndex(string(b), ") ")
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(b)[end+2:])
		if len(fields) < 20 {
			continue
		}
		// A reused group leader PID must never authorize a signal, even if
		// there are no visible descendants of the original npm process.
		if pid == record.PID && fields[19] != record.Start {
			return false, errors.New("CodexApp npm PID was reused; refusing signal")
		}
		if fields[2] != strconv.Itoa(record.PID) || fields[0] == "Z" {
			continue
		}
		memberStart, err := strconv.ParseUint(fields[19], 10, 64)
		if err != nil || memberStart < started {
			return false, errors.New("CodexApp npm process group ownership cannot be confirmed")
		}
		// A dead leader's PID/PGID can be reused after its last descendant exits.
		// Require the unique transaction marker in every surviving member, not
		// just a plausible start timestamp, before authorizing a group signal.
		env, err := os.ReadFile(filepath.Join("/proc", dir.Name(), "environ"))
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			if codexAppInstallProcessExited(dir.Name()) {
				continue
			}
			return false, fmt.Errorf("cannot verify CodexApp npm descendant identity: %w", err)
		}
		owned := false
		for _, item := range bytes.Split(env, []byte{0}) {
			if string(item) == "CODEX_BG_INSTALL_OPERATION="+record.Token {
				owned = true
				break
			}
		}
		if !owned {
			if codexAppInstallProcessExited(dir.Name()) {
				continue
			}
			return false, errors.New("CodexApp npm group contains an unrecognized process; refusing signal")
		}
		alive = true
	}
	return alive, nil
}

func codexAppInstallProcessExited(pid string) bool {
	b, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
	if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
		return true
	}
	if err != nil {
		return false
	}
	end := strings.LastIndex(string(b), ") ")
	if end < 0 {
		return false
	}
	fields := strings.Fields(string(b)[end+2:])
	return len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X")
}

func stopCodexAppInstaller(ctx context.Context, record *codexAppInstallProcess) error {
	alive, err := codexAppInstallGroupAlive(record)
	if err != nil || !alive {
		return err
	}
	if err = syscall.Kill(-record.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	for {
		alive, err = codexAppInstallGroupAlive(record)
		if err != nil || !alive {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("CodexApp npm descendants did not stop: %w", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}
