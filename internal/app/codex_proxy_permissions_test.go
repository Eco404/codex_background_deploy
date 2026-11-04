package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func proxyPermissionSudo(t *testing.T, args ...string) {
	t.Helper()
	if err := exec.Command("sudo", "-n", "true").Run(); err != nil {
		t.Skip("fixture requires already-authorized sudo")
	}
	if out, err := exec.Command("sudo", append([]string{"-n", "--"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("fixture setup failed: %v %s", err, out)
	}
}

func proxyPermissionCommands(a *App) func(context.Context, string, []string, []string) ([]byte, error) {
	return func(ctx context.Context, name string, args, env []string) ([]byte, error) {
		if name == a.P.Binary() && len(args) == 1 && args[0] == "codex-proxy-capabilities" {
			return []byte("codex-proxy-v2\n"), nil
		}
		if filepath.Base(name) != "sudo" {
			return nil, errors.New("unexpected external command")
		}
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = env
		return cmd.CombinedOutput()
	}
}

func TestCodexProxyPreservesForeignGroupThroughRestoreAndUninstall(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("exercise ordinary user's privilege path")
	}
	for _, action := range []string{"restore", "uninstall"} {
		t.Run(action, func(t *testing.T) {
			a, opt := proxyTestApp(t)
			a.S.Backend = "systemd"
			if err := a.Save(); err != nil {
				t.Fatal(err)
			}
			env := filepath.Join(a.S.CodexHome, ".env")
			engineFile(t, env, "KEEP=1\n")
			proxyPermissionSudo(t, "chown", fmt.Sprintf("%d:0", os.Geteuid()), "--", env)
			before, err := configFileMetadata(env)
			if err != nil {
				t.Fatal(err)
			}
			a.RunCommand = proxyPermissionCommands(a)
			plan, err := a.PlanCodexProxy(opt, a.S.SelectedRoots)
			if err != nil || !strings.Contains(plan.Summary(), "sudo") || !strings.Contains(plan.Summary(), env) {
				t.Fatalf("preview omitted permission handling: %v %s", err, plan.Summary())
			}
			if err = a.ConfigureCodexProxy(context.Background(), opt); err != nil {
				t.Fatal(err)
			}
			after, err := configFileMetadata(env)
			if err != nil || !configMetadataEqual(before, after) {
				t.Fatalf("proxy configuration changed ownership: %+v %+v %v", before, after, err)
			}
			stopped := false
			commands := a.RunCommand
			a.RunCommand = func(ctx context.Context, name string, args, envs []string) ([]byte, error) {
				if name == "systemctl" {
					if len(args) > 1 && args[1] == "stop" {
						stopped = true
						if engineRead(t, env) != "KEEP=1\n" {
							t.Fatal("core stopped before restoring proxy")
						}
					}
					return nil, nil
				}
				return commands(ctx, name, args, envs)
			}
			if action == "restore" {
				err = a.RestoreCodexProxy(context.Background(), true, false)
			} else {
				err = a.Uninstall(context.Background(), true)
			}
			if err != nil {
				t.Fatal(err)
			}
			after, err = configFileMetadata(env)
			if err != nil || !configMetadataEqual(before, after) || engineRead(t, env) != "KEEP=1\n" {
				t.Fatalf("restoration did not preserve original file: %+v %v", after, err)
			}
			if (action == "uninstall") != stopped {
				t.Fatal("proxy restoration affected unexpected runtime lifecycle")
			}
		})
	}
}

func TestCodexProxyDeniedSudoLeavesBothConfigurationsUntouched(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("exercise ordinary user's privilege path")
	}
	a, opt := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	settings := filepath.Join(a.P.Home, ".vscode-server/data/Machine/settings.json")
	engineFile(t, env, "KEEP=1\n")
	engineFile(t, settings, "{\"keep\":true}\n")
	proxyPermissionSudo(t, "chown", fmt.Sprintf("%d:0", os.Geteuid()), "--", env)
	before, _ := configFileMetadata(env)
	// proxyTestApp rejects every command except the capability query.
	err := a.ConfigureCodexProxy(context.Background(), opt)
	if err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("missing actionable permission error: %v", err)
	}
	after, _ := configFileMetadata(env)
	if !configMetadataEqual(before, after) || engineRead(t, env) != "KEEP=1\n" || engineRead(t, settings) != "{\"keep\":true}\n" || a.S.CodexProxy != nil || a.hasPending() {
		t.Fatal("permission denial partially configured proxy")
	}
}

func TestCodexProxyRejectsPermissionChangesAfterPlanning(t *testing.T) {
	a, opt := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	engineFile(t, env, "KEEP=1\n")
	plan, err := a.PlanCodexProxy(opt, a.S.SelectedRoots)
	if err != nil {
		t.Fatal(err)
	}
	transaction, err := a.begin("codex-proxy-configure")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(env, 0600); err != nil {
		t.Fatal(err)
	}
	if err = a.applyCodexProxy(transaction, plan); err == nil || !strings.Contains(err.Error(), "权限") {
		t.Fatalf("external permission change silently accepted: %v", err)
	}
	if len(transaction.Resources) != 0 || engineRead(t, env) != "KEEP=1\n" {
		t.Fatal("external change was overwritten")
	}
}

func TestCodexProxyBackupReuseIncludesPermissions(t *testing.T) {
	a, _ := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	engineFile(t, env, "KEEP=1\n")
	before, err := configFileMetadata(env)
	if err != nil {
		t.Fatal(err)
	}
	first, err := a.BackupFile(env, "codex-proxy", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(env, 0600); err != nil {
		t.Fatal(err)
	}
	after, err := configFileMetadata(env)
	if err != nil || configMetadataEqual(before, after) {
		t.Fatalf("fixture permission change did not take effect: %v", err)
	}
	second, err := a.BackupFile(env, "codex-proxy", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	// The workspace may inherit ACLs that alter a new file's requested mode.
	// Compare against actual metadata before and after the explicit change.
	if first.ID == second.ID || !configMetadataEqual(first.ConfigMetadata, before) || !configMetadataEqual(second.ConfigMetadata, after) {
		t.Fatalf("backup reused metadata from before permission change: first=%s/%+v second=%s/%+v", first.ID, first.ConfigMetadata, second.ID, second.ConfigMetadata)
	}
}

func TestCodexProxySecondFileFailureRestoresOwnership(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("exercise ordinary user's privilege path")
	}
	a, opt := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	// The workspace mount may allow writes despite mode bits. Use a real
	// temporary Linux filesystem for the denied-directory branch, then remove it.
	fixture, err := os.MkdirTemp("/dev/shm", "codex-bg-permission-")
	if err != nil {
		t.Skipf("local permission filesystem unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fixture) })
	settings := filepath.Join(fixture, "settings/settings.json")
	opt.SettingsPaths = []string{settings}
	engineFile(t, env, "KEEP=1\n")
	engineFile(t, settings, "{\"keep\":true}\n")
	parent := filepath.Dir(settings)
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	proxyPermissionSudo(t, "chown", "0:0", "--", parent)
	t.Cleanup(func() {
		_ = exec.Command("sudo", "-n", "chown", fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid()), "--", parent).Run()
	})
	proxyPermissionSudo(t, "chown", fmt.Sprintf("%d:0", os.Geteuid()), "--", env)
	envBefore, _ := configFileMetadata(env)
	settingsBefore, _ := configFileMetadata(settings)
	commands := proxyPermissionCommands(a)
	secondFailed := false
	a.RunCommand = func(ctx context.Context, name string, args, environ []string) ([]byte, error) {
		if filepath.Base(name) == "sudo" && len(args) > 3 && filepath.Base(args[2]) == "mv" && args[len(args)-1] == settings {
			secondFailed = true
			if !strings.Contains(engineRead(t, env), "HTTP_PROXY") {
				t.Fatal("failure fixture did not run after first configuration write")
			}
			return nil, errors.New("injected second-file failure")
		}
		return commands(ctx, name, args, environ)
	}
	if err := a.ConfigureCodexProxy(context.Background(), opt); err == nil || !secondFailed {
		t.Fatalf("expected second-file failure: %v", err)
	}
	envAfter, _ := configFileMetadata(env)
	settingsAfter, _ := configFileMetadata(settings)
	if !configMetadataEqual(envBefore, envAfter) || !configMetadataEqual(settingsBefore, settingsAfter) || engineRead(t, env) != "KEEP=1\n" || engineRead(t, settings) != "{\"keep\":true}\n" {
		t.Fatal("rollback lost original content or metadata")
	}
	if a.hasPending() || a.S.CodexProxy != nil {
		t.Fatal("successful recovery left incomplete proxy transaction")
	}
}

func TestCodexProxyRecoveryPreservesExternallyChangedNewFile(t *testing.T) {
	a, opt := proxyTestApp(t)
	plan, err := a.PlanCodexProxy(opt, a.S.SelectedRoots)
	if err != nil {
		t.Fatal(err)
	}
	transaction, err := a.begin("codex-proxy-configure")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.applyCodexProxy(transaction, plan); err != nil {
		t.Fatal(err)
	}
	settings := plan.SettingsPaths[0]
	if err = os.Chmod(settings, 0640); err != nil {
		t.Fatal(err)
	}
	if err = a.recoverCodexProxy(transaction); err == nil || !strings.Contains(err.Error(), "权限") {
		t.Fatalf("recovery ignored externally changed new file: %v", err)
	}
	if _, err = os.Stat(settings); err != nil {
		t.Fatal("recovery deleted externally changed new file")
	}
}
