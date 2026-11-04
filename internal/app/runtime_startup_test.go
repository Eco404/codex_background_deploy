package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRuntimeStartupFailureSurvivesRecoveryAndMissingInstaller(t *testing.T) {
	for _, missingInstaller := range []bool{false, true} {
		name := "installer_present"
		if missingInstaller {
			name = "installer_deleted"
		}
		t.Run(name, func(t *testing.T) {
			a, listener, proof := recoverySocketFixture(t, true)
			listener.Close()
			if err := a.Save(); err != nil {
				t.Fatal(err)
			}
			if missingInstaller {
				if err := os.RemoveAll(a.P.Data); err != nil {
					t.Fatal(err)
				}
			}
			proof.Target.Device++ // Same boot: this is still unsafe to remove.
			writeRecoveryProof(t, a, proof)
			controlBefore, _ := os.ReadFile(a.runtimeControlFile())
			if err := a.Serve(context.Background()); err == nil {
				t.Fatal("unsafe recovery did not fail")
			}
			failure := a.readRuntimeStartupFailure()
			if failure == nil || failure.Stage != "socket_recovery_failed" || failure.Code != "socket_target_changed" || failure.Generation != "fixture" || failure.BootID == "" {
				t.Fatalf("precise startup cause not retained: %+v", failure)
			}
			controlAfter, _ := os.ReadFile(a.runtimeControlFile())
			if string(controlBefore) != string(controlAfter) {
				t.Fatal("diagnostic failure record changed retry allowance or runtime intent")
			}
			if missingInstaller {
				if _, err := os.Stat(a.P.Data); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed startup recreated disposable installer data")
				}
			}
			raw, err := os.ReadFile(filepath.Join(a.P.Runtime, "logs", "startup.log"))
			if err != nil || !strings.Contains(string(raw), "socket_target_changed") || !strings.Contains(string(raw), "observed_target") || !strings.Contains(string(raw), "recorded_target") {
				t.Fatalf("detailed startup log missing: %s %v", raw, err)
			}
			failureBefore, _ := os.ReadFile(a.runtimeStartupFailureFile())
			proof.Target.Device--
			writeRecoveryProof(t, a, proof)
			if err := recoverFixtureSocket(t, a); err != nil {
				t.Fatal(err)
			}
			// A later healthy state has its own status, so the successful socket
			// recovery must not erase the evidence of the earlier failed boot.
			_, err = a.updateRuntimeControl("fixture", func(c *runtimeControl) error { c.Status = "running"; return nil })
			if err != nil {
				t.Fatal(err)
			}
			a.runtimeControlStatus(readRestartControl(t, a), 0, "ready")
			failureAfter, _ := os.ReadFile(a.runtimeStartupFailureFile())
			if string(failureBefore) != string(failureAfter) {
				t.Fatal("successful recovery overwrote failure evidence")
			}
			status := a.readRuntimeStatus()
			if status.LastStartupFailure == nil || !strings.Contains(status.Summary("running"), "最近启动失败（历史记录）") || !strings.Contains(status.Summary("running"), "socket_target_changed") {
				t.Fatal("runtime status omitted historical startup failure")
			}
		})
	}
}

func TestRuntimeStartupFailureNeverLogsRawErrorsOrResetsIntent(t *testing.T) {
	a, _, _ := restartFixture(t, "exit 0", true)
	before, _ := os.ReadFile(a.runtimeControlFile())
	a.recordRuntimeStartupFailure("fixture", "supervisor_record_unavailable", &os.PathError{Op: "write", Path: "https://user:secret-password@example.invalid/secret-token", Err: syscall.ENOSPC})
	failure := a.readRuntimeStartupFailure()
	if failure == nil || failure.Errno != syscall.ENOSPC.Error() {
		t.Fatalf("system failure cause not retained: %+v", failure)
	}
	for _, path := range []string{a.runtimeStartupFailureFile(), filepath.Join(a.P.Runtime, "logs", "startup.log")} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"secret-password", "secret-token", "example.invalid"} {
			if strings.Contains(string(raw), secret) {
				t.Fatal("raw error text leaked into startup diagnostics")
			}
		}
	}
	after, _ := os.ReadFile(a.runtimeControlFile())
	if string(before) != string(after) {
		t.Fatal("failure report changed control")
	}
	saved, _ := os.ReadFile(a.runtimeStartupFailureFile())
	for _, err := range []error{nil, context.Canceled, context.DeadlineExceeded, errRuntimeSuperseded, errRuntimeIntentStopped} {
		a.recordRuntimeStartupFailure("fixture", "supervision_failed", err)
	}
	a.recordRuntimeStartupFailure("obsolete-generation", "supervision_failed", errors.New("old process failure"))
	after, _ = os.ReadFile(a.runtimeStartupFailureFile())
	if string(saved) != string(after) {
		t.Fatal("cancelled or obsolete supervisor overwrote useful failure evidence")
	}
}

func TestRuntimeStartReportsSupervisorFailureWithoutHealthTimeout(t *testing.T) {
	a, listener, proof := recoverySocketFixture(t, true)
	listener.Close()
	a.S.Backend = "systemd"
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	proof.Target.Device++
	writeRecoveryProof(t, a, proof)
	a.RunCommand = func(ctx context.Context, name string, args, env []string) ([]byte, error) {
		if name != "systemctl" {
			t.Fatalf("unexpected command: %s", name)
		}
		if strings.Join(args, " ") == "--user is-active --quiet codex-bg.service" {
			return nil, errors.New("inactive fixture")
		}
		if strings.Join(args, " ") == "--user start codex-bg.service" {
			if err := a.Serve(ctx); err == nil {
				t.Fatal("fixture did not fail socket recovery")
			}
			return nil, nil // systemd acknowledged launch, then supervisor exited.
		}
		t.Fatalf("unexpected command args: %v", args)
		return nil, errors.New("unexpected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := a.Start(ctx)
	if err == nil || !strings.Contains(err.Error(), "socket_target_changed") || !strings.Contains(err.Error(), "startup-failure.json") || strings.Contains(err.Error(), "deadline") {
		t.Fatalf("startup failure became a generic readiness timeout: %v", err)
	}
}
