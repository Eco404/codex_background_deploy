package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedCodexVersionUsesStdout(t *testing.T) {
	a := componentTestApp(t)
	c := &Component{Path: a.componentRoot("codex-cli"), Version: "0.153.4"}
	binary := filepath.Join(c.Path, "bin", "codex")
	for _, tc := range []struct {
		name, stdout, stderr, status, wantError string
	}{
		{"warning", "codex-cli 0.153.4", "WARNING: could not create PATH aliases", "0", ""},
		{"wrong version", "codex-cli 0.153.5", "codex-cli 0.153.4", "0", "selection differs"},
		{"failed command", "codex-cli 0.153.4", "probe failure", "1", "probe failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engineFile(t, binary, "#!/bin/sh\necho '"+tc.stdout+"'\necho '"+tc.stderr+"' >&2\nexit "+tc.status+"\n")
			err := a.verifyManagedCodexSelection(context.Background(), c)
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("want %q, got %v", tc.wantError, err)
			}
		})
	}
}

func managedCodexRollbackFixture(t *testing.T, oldHasHost bool) (*App, *bool) {
	t.Helper()
	a := controlApp(t, "stopped")
	failRestoredSelection := false
	root := a.componentRoot("codex-cli")
	a.RunCommand = func(ctx context.Context, name string, args, env []string) ([]byte, error) {
		if name == "curl" {
			return nil, os.WriteFile(args[len(args)-1], []byte("isolated installer fixture"), 0600)
		}
		if name == "sh" {
			version := args[len(args)-1]
			hasHost := version != "1.0.0"
			if oldHasHost {
				hasHost = !hasHost
			}
			release := filepath.Join(a.codexReleasesRoot(), version)
			binaryRel := "codex"
			if hasHost {
				binaryRel = filepath.Join("bin", "codex")
				engineFile(t, filepath.Join(release, "bin", "codex-code-mode-host"), "#!/bin/sh\nexit 0\n")
			}
			engineFile(t, filepath.Join(release, binaryRel), "#!/bin/sh\n[ \"$1\" = --version ] || exit 2\nprintf 'codex-cli "+version+"\\n'\n")
			current := filepath.Join(filepath.Dir(a.codexReleasesRoot()), "current")
			if err := selectCodexLink(current, release); err != nil {
				return nil, err
			}
			if err := selectCodexLink(filepath.Join(root, "bin", "codex"), filepath.Join(current, binaryRel)); err != nil {
				return nil, err
			}
			host := filepath.Join(root, "bin", "codex-code-mode-host")
			if hasHost {
				return nil, selectCodexLink(host, filepath.Join(current, "bin", "codex-code-mode-host"))
			}
			if err := os.Remove(host); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			return nil, nil
		}
		if len(args) == 1 && args[0] == "--version" && Within(root, name) {
			if name == filepath.Join(root, "bin", "codex") && failRestoredSelection {
				resolved, _ := filepath.EvalSymlinks(name)
				if Within(filepath.Join(a.codexReleasesRoot(), "1.0.0"), resolved) {
					failRestoredSelection = false
					return nil, errors.New("interrupted selection verification fixture")
				}
			}
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Env = env
			return cmd.CombinedOutput()
		}
		return nil, errors.New("unexpected fixture command")
	}
	old, err := a.InstallManagedCodex(context.Background(), "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	a.S.Codex = old
	engineFile(t, a.P.Binary(), "original-manager")
	a.S.Files = []ManagedFile{{Path: a.P.Binary(), Hash: HashBytes([]byte("original-manager")), Kind: "binary"}}
	if err = a.Save(); err != nil {
		t.Fatal(err)
	}
	return a, &failRestoredSelection
}

func managedCodexUpdateHistory(t *testing.T, a *App) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(a.P.Data, "history"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		var tx Transaction
		raw, err := os.ReadFile(filepath.Join(a.P.Data, "history", entry.Name()))
		if err == nil && json.Unmarshal(raw, &tx) == nil && tx.Action == "update" && tx.Previous.Codex.Version == "1.0.0" {
			return tx.ID
		}
	}
	t.Fatal("missing actual update history")
	return ""
}

func assertManagedCodexSelection(t *testing.T, a *App, version string) {
	t.Helper()
	if err := a.Reload(); err != nil {
		t.Fatal(err)
	}
	c := a.S.Components["codex-cli"]
	if c == nil || c.Version != version || a.S.Codex.Version != version {
		t.Fatalf("state/CLI version mismatch: %+v %+v", a.S.Codex, c)
	}
	if err := a.verifyManagedCodexSelection(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	visible, err := filepath.EvalSymlinks(filepath.Join(c.Path, "bin", "codex"))
	if err != nil || visible != a.S.Codex.Path {
		t.Fatalf("visible CLI differs from core candidate: %s %s %v", visible, a.S.Codex.Path, err)
	}
	current, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(a.codexReleasesRoot()), "current"))
	if err != nil || current != filepath.Join(a.codexReleasesRoot(), version) {
		t.Fatalf("current selector not restored: %s %v", current, err)
	}
}

func TestManagedCodexUpdateRollbackRestoresSelectionAndAllowsNextUpdate(t *testing.T) {
	for _, oldHasHost := range []bool{false, true} {
		name := "old_without_host"
		if oldHasHost {
			name = "old_with_host"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := managedCodexRollbackFixture(t, oldHasHost)
			if err := a.Update(context.Background(), "2.0.0", false); err != nil {
				t.Fatal(err)
			}
			assertManagedCodexSelection(t, a, "2.0.0")
			if _, err := os.Stat(filepath.Join(a.codexReleasesRoot(), "1.0.0")); !os.IsNotExist(err) {
				t.Fatal("completed update did not archive unused old CLI")
			}
			if err := a.Rollback(context.Background(), managedCodexUpdateHistory(t, a), false); err != nil {
				t.Fatal(err)
			}
			assertManagedCodexSelection(t, a, "1.0.0")
			host := filepath.Join(a.componentRoot("codex-cli"), "bin", "codex-code-mode-host")
			if oldHasHost && !executable(host) {
				t.Fatal("rollback omitted the older code-mode-host selector")
			}
			if !oldHasHost {
				if _, err := os.Lstat(host); !os.IsNotExist(err) {
					t.Fatal("rollback retained a newer code-mode-host selector")
				}
			}
			if _, err := a.InstallManagedCodex(context.Background(), ""); err != nil {
				t.Fatalf("existing CLI cannot be selected after rollback: %v", err)
			}
			if err := a.Update(context.Background(), "3.0.0", false); err != nil {
				t.Fatalf("subsequent update failed after rollback: %v", err)
			}
			assertManagedCodexSelection(t, a, "3.0.0")
		})
	}
}

func TestManagedCodexRollbackPreservesExternalSelectorBeforeStopping(t *testing.T) {
	a, _ := managedCodexRollbackFixture(t, false)
	if err := a.Update(context.Background(), "2.0.0", false); err != nil {
		t.Fatal(err)
	}
	id := managedCodexUpdateHistory(t, a)
	visible := filepath.Join(a.componentRoot("codex-cli"), "bin", "codex")
	if err := os.Remove(visible); err != nil {
		t.Fatal(err)
	}
	engineFile(t, visible, "user-owned replacement")
	before := engineRead(t, a.runtimeControlFile())
	if err := a.Rollback(context.Background(), id, false); err == nil || !strings.Contains(err.Error(), "外部文件") {
		t.Fatalf("external selection conflict was not rejected: %v", err)
	}
	if engineRead(t, visible) != "user-owned replacement" || before != engineRead(t, a.runtimeControlFile()) || a.hasPending() {
		t.Fatal("rejected rollback changed selection, service intent or transaction state")
	}
}

func TestManagedCodexInterruptedRollbackSelectionCanRecover(t *testing.T) {
	a, failRestoredSelection := managedCodexRollbackFixture(t, true)
	if err := a.Update(context.Background(), "2.0.0", false); err != nil {
		t.Fatal(err)
	}
	*failRestoredSelection = true
	if err := a.Rollback(context.Background(), managedCodexUpdateHistory(t, a), false); err == nil {
		t.Fatal("injected selection verification failure ignored")
	}
	if !a.hasPending() || readRestartControl(t, a).Mode == "normal" {
		t.Fatal("incomplete selection restore lost its recovery transaction")
	}
	if err := a.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertManagedCodexSelection(t, a, "1.0.0")
	if a.hasPending() || readRestartControl(t, a).Mode != "normal" {
		t.Fatal("repeated recovery left maintenance blocked")
	}
}

func TestCodexSelectionTemporaryCleanupDoesNotFollowSymlink(t *testing.T) {
	a, _ := managedCodexRollbackFixture(t, false)
	id := ID()
	target := filepath.Join(a.componentRoot("codex-cli"), "bin", "codex")
	tmp := filepath.Join(filepath.Dir(target), ".codex-bg-replace-"+id)
	if err := os.Symlink(a.S.Codex.Path, tmp); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(a.maintenanceRoot(), "transactions", "replacements", id+".json")
	if err := writeJSON(journal, replacementRecord{Target: target, Temporary: tmp, Symlink: true}); err != nil {
		t.Fatal(err)
	}
	if err := a.cleanupReplacements(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tmp); !os.IsNotExist(err) {
		t.Fatal("interrupted selector temporary file remains")
	}
	assertManagedCodexSelection(t, a, "1.0.0")
}
