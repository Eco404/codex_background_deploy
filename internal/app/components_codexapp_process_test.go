package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestCodexAppInstallerStopsOrphanedGroup(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 & wait")
	cmd.Env = setEnv(os.Environ(), "CODEX_BG_INSTALL_OPERATION", "fixture-orphan-operation")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	record, err := codexAppInstallerIdentity(cmd.Process.Pid, "fixture-orphan-operation")
	if err != nil {
		t.Fatal(err)
	}
	// Ensure the child is present before simulating loss of npm's leader.
	deadline := time.Now().Add(3 * time.Second)
	for {
		children, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "task", strconv.Itoa(cmd.Process.Pid), "children"))
		if err == nil && len(children) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture child did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err = stopCodexAppInstaller(ctx, record); err != nil {
		t.Fatal(err)
	}
	if alive, err := codexAppInstallGroupAlive(record); err != nil || alive {
		t.Fatal("orphaned installer still runs")
	}
}

func TestCodexAppCandidateGateRecordsBeforeRunningAndCleansChildren(t *testing.T) {
	a, prefix, _ := codexAppLifecycleFixture(t, false)
	a.RunCommand = nil
	tx, err := a.beginCodexAppTransaction("update", prefix, false, false)
	if err != nil {
		t.Fatal(err)
	}
	npm := filepath.Join(t.TempDir(), "npm")
	// Successful npm commands are not allowed to leave detached install scripts.
	if err = os.WriteFile(npm, []byte("#!/bin/sh\nsleep 60 >/dev/null 2>&1 &\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = a.installCodexAppCandidate(ctx, tx, nil, npm); err != nil {
		t.Fatal(err)
	}
	if tx.CodexApp.Installer != nil {
		t.Fatal("completed candidate installer left process record")
	}
	if err = a.recoverCodexApp(ctx, tx); err != nil {
		t.Fatal(err)
	}
}

func TestCodexAppLifecycleRejectsOldInstalledRuntimeBeforeMutation(t *testing.T) {
	a, prefix, queries := codexAppLifecycleFixture(t, false)
	a.S.Installed = true
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	before, _ := codexAppTreeHash(prefix)
	a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) { return []byte("old-version"), nil }
	if err := a.ManagedComponent(context.Background(), "update", "codexapp", ComponentOptions{ManageExternal: true, Yes: true}); err == nil {
		t.Fatal("old runtime accepted component transaction")
	}
	after, _ := codexAppTreeHash(prefix)
	if before != after || a.hasPending() || *queries != 0 {
		t.Fatal("unsupported runtime guard mutated resources or queried registry")
	}
}

func TestCodexAppInstallerRejectsUnrelatedGroupsAndOldNamespaces(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	cmd.Env = setEnv(os.Environ(), "CODEX_BG_INSTALL_OPERATION", "known-operation")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	identity, err := codexAppInstallerIdentity(cmd.Process.Pid, "known-operation")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"token", "boot", "namespace", "pid-start"} {
		t.Run(field, func(t *testing.T) {
			record := *identity
			switch field {
			case "token":
				record.Token = "unrelated-operation"
			case "boot":
				record.BootID = "previous-boot"
			case "namespace":
				record.Namespace = "previous-container"
			case "pid-start":
				record.Start = "1"
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err := stopCodexAppInstaller(ctx, &record)
			if (field == "token" || field == "pid-start") && err == nil {
				t.Fatal("unrecognized group identity accepted")
			}
			if err = cmd.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatal("unrelated process was signalled")
			}
		})
	}
}
