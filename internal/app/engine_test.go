package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func engineApp(t *testing.T) *App {
	t.Helper()
	dir, e := os.MkdirTemp(os.TempDir(), "engine-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	a, e := New(filepath.Join(dir, "h"), filepath.Join(dir, "i"), filepath.Join(dir, "r"))
	if e != nil {
		t.Fatal(e)
	}
	if e := os.MkdirAll(a.P.Installer, 0700); e != nil {
		t.Fatal(e)
	}
	a.P.Socket = filepath.Join(dir, "s")
	a.Out = io.Discard
	a.Err = io.Discard
	a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) {
		return nil, errors.New("unexpected external command")
	}
	return a
}
func engineFile(t *testing.T, p, contents string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(contents), 0700); e != nil {
		t.Fatal(e)
	}
}
func engineRead(t *testing.T, p string) string {
	t.Helper()
	b, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
func engineExtension(t *testing.T, a *App) Extension {
	root := filepath.Join(a.P.Home, "extensions")
	entry := filepath.Join(root, "openai.chatgpt-1/bin/linux/codex")
	engineFile(t, entry, "original-v1")
	return Extension{Root: root, Directory: filepath.Dir(filepath.Dir(filepath.Dir(entry))), Entry: entry, Version: "1"}
}

func TestEngineBackupOwnershipAndForcedDeletionDegradesRecovery(t *testing.T) {
	a := engineApp(t)
	path := filepath.Join(a.P.Home, "component-config")
	engineFile(t, path, "original configuration")
	backup, err := a.BackupFile(path, "component-config", "component:test")
	if err != nil {
		t.Fatal(err)
	}
	a.S.Components["test"] = &Component{Backups: []string{backup.ID}}
	if e := a.DeleteBackup(backup.ID, false); e == nil {
		t.Fatal("referenced backup deleted without force")
	}
	if e := a.DeleteBackup(backup.ID, true); e != nil {
		t.Fatal(e)
	}
	if !hasString(a.S.RecoveryMissing, backup.ID) {
		t.Fatal("missing recovery not recorded")
	}
	b, e := a.ReadBackup(backup.ID)
	if e != nil || !b.Deleted {
		t.Fatalf("missing tombstone: %+v %v", b, e)
	}
	if e := a.VerifyBackup(backup.ID); e == nil {
		t.Fatal("deleted backup claims recoverable")
	}
}
func TestEngineAtomicReplacementFailureLeavesOriginal(t *testing.T) {
	a := engineApp(t)
	original := filepath.Join(a.P.Home, "original")
	engineFile(t, original, "keep")
	link := filepath.Join(a.P.Home, "link")
	if e := os.Symlink(original, link); e != nil {
		t.Fatal(e)
	}
	if e := AtomicWrite(link, []byte("replace"), 0600); e == nil {
		t.Fatal("symlink overwrite accepted")
	}
	if engineRead(t, original) != "keep" {
		t.Fatal("failed replace changed original")
	}
	target := filepath.Join(a.P.Home, "directory")
	if e := os.MkdirAll(target, 0700); e != nil {
		t.Fatal(e)
	}
	if e := AtomicWrite(target, []byte("replace"), 0600); e == nil {
		t.Fatal("directory replace accepted")
	}
	entries, _ := os.ReadDir(a.P.Home)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".codex-bg-replace-") {
			t.Fatal("atomic temp leaked")
		}
	}
}
func TestEngineKnownHookUpgradeDoesNotBackUpExtension(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	if e := a.Attach(context.Background(), ex); e != nil {
		t.Fatal(e)
	}
	first := a.S.Bindings[0]
	engineFile(t, ex.Entry, "original-v2")
	if e := a.Attach(context.Background(), ex); e != nil {
		t.Fatal(e)
	}
	if len(a.S.Bindings) != 1 || a.S.Bindings[0].ID == first.ID {
		t.Fatal("upgrade did not replace the binding without a backup")
	}
	backups, err := a.Backups()
	if err != nil || len(backups) != 0 {
		t.Fatalf("extension originals must not be backed up: %+v %v", backups, err)
	}
	if e := a.DetachRoot(context.Background(), ex.Root); e != nil {
		t.Fatal(e)
	}
	if _, err := os.Lstat(ex.Entry); !os.IsNotExist(err) {
		t.Fatal("detach did not remove only its wrapper")
	}
	if _, err := os.Stat(ex.Directory); err != nil {
		t.Fatal("detach removed the extension directory")
	}
}
func TestEngineUnknownManagedMarkerRefused(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	engineFile(t, ex.Entry, "#!/bin/sh\n# "+Marker+"\nexit 0")
	scanned, e := scanRoot(ex.Root)
	if e != nil || len(scanned) != 1 {
		t.Fatal(e)
	}
	if e := a.Attach(context.Background(), scanned[0]); e == nil {
		t.Fatal("unowned hook adopted")
	}
	if len(a.S.Bindings) != 0 {
		t.Fatal("unknown hook recorded as owned")
	}
}
func TestEngineMissingStateInspectDoesNotCreateRecords(t *testing.T) {
	a := engineApp(t)
	t.Setenv("PATH", filepath.Join(a.P.Home, "empty-bin"))
	t.Setenv("NVM_DIR", filepath.Join(a.P.Home, ".nvm"))
	a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) {
		return nil, errors.New("not available")
	}
	_ = a.Status(context.Background())
	if _, e := os.Stat(a.P.Runtime); !os.IsNotExist(e) {
		t.Fatal("status created runtime")
	}
	if _, e := os.Stat(a.P.Data); !os.IsNotExist(e) {
		t.Fatal("status created installer-data")
	}
}
func TestEngineUninstallConflictKeepsDependencies(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	if e := a.Attach(context.Background(), ex); e != nil {
		t.Fatal(e)
	}
	engineFile(t, a.P.Binary(), "runtime")
	a.S.Files = []ManagedFile{{Path: a.P.Binary(), Hash: HashBytes([]byte("runtime")), Kind: "binary"}}
	a.S.SelectedRoots = []string{ex.Root}
	a.S.Installed = true
	a.S.Backend = "systemd"
	if e := a.Save(); e != nil {
		t.Fatal(e)
	}
	engineFile(t, ex.Entry, engineRead(t, ex.Entry)+"\n# user edit")
	calls := 0
	a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) { calls++; return nil, nil }
	if e := a.Uninstall(context.Background(), true); e == nil {
		t.Fatal("uninstall accepted restore conflict")
	}
	if calls != 0 {
		t.Fatal("conflict stopped service")
	}
	if engineRead(t, a.P.Binary()) != "runtime" {
		t.Fatal("runtime dependency deleted")
	}
}
func TestEngineRelinkChangesOnlyOptionalDirectory(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	if e := a.Attach(context.Background(), ex); e != nil {
		t.Fatal(e)
	}
	oldRuntime := a.P.Runtime
	target := filepath.Join(a.P.Home, "replacement")
	if e := os.MkdirAll(filepath.Join(target, "installer-data"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := a.DataAction(context.Background(), "relink", target); e != nil {
		t.Fatal(e)
	}
	if a.P.Data != filepath.Join(target, "installer-data") || a.P.Runtime != oldRuntime {
		t.Fatal("relink changed runtime directory or failed to update installer directory")
	}
	if hash, err := Hash(ex.Entry); err != nil || hash != a.S.Bindings[0].Hash {
		t.Fatalf("relink changed the active extension entry: %v", err)
	}
}
func TestEngineServiceFailureRollsBackPreparedFiles(t *testing.T) {
	for _, failure := range []string{"enable", "start"} {
		t.Run(failure, func(t *testing.T) {
			a := engineApp(t)
			ex := engineExtension(t, a)
			cli := filepath.Join(a.P.Home, "codex")
			engineFile(t, cli, "standalone")
			calls := []string{}
			a.RunCommand = func(_ context.Context, name string, args, env []string) ([]byte, error) {
				calls = append(calls, name+" "+strings.Join(args, " "))
				if name == cli {
					if len(args) == 1 {
						return []byte("codex-cli 1.0.0"), nil
					}
					return []byte("--listen unix://"), nil
				}
				if name == "systemctl" {
					if len(args) > 1 && args[1] == failure {
						return nil, errors.New("injected service failure")
					}
					return nil, nil
				}
				return nil, errors.New("unexpected command")
			}
			e := a.installCore(context.Background(), InstallOptions{Backend: "systemd", CodexPath: cli, Roots: []string{ex.Root}, Yes: true})
			if e == nil || !strings.Contains(e.Error(), "injected service failure") {
				t.Fatalf("failure not propagated: %v; calls=%v", e, calls)
			}
			if a.S.Installed {
				t.Fatal("failed install marked installed")
			}
			if a.hasPending() {
				t.Fatal("successful rollback left active transaction")
			}
			if engineRead(t, ex.Entry) != "original-v1" {
				t.Fatal("failed install altered original")
			}
			for _, p := range []string{a.P.Binary(), filepath.Join(a.P.Runtime, "codex"), filepath.Join(a.P.Home, ".config/systemd/user/codex-bg.service")} {
				if _, e := os.Stat(p); !os.IsNotExist(e) {
					t.Fatalf("rollback retained %s", p)
				}
			}
		})
	}
}

func TestEngineInterruptedAdjacentReplacementCleanup(t *testing.T) {
	a := engineApp(t)
	if e := a.EnsureData(); e != nil {
		t.Fatal(e)
	}
	target := filepath.Join(a.P.Home, "extensions", "codex")
	engineFile(t, target, "keep")
	id := ID()
	tmp := filepath.Join(filepath.Dir(target), ".codex-bg-replace-"+id)
	engineFile(t, tmp, "partial")
	b, _ := json.Marshal(replacementRecord{Target: target, Temporary: tmp})
	path := filepath.Join(a.maintenanceRoot(), "transactions", "replacements", id+".json")
	if e := AtomicWrite(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	release, e := a.Lock()
	if e != nil {
		t.Fatal(e)
	}
	release()
	if _, e = os.Stat(tmp); !os.IsNotExist(e) {
		t.Fatal("interrupted temporary file remains")
	}
	if engineRead(t, target) != "keep" {
		t.Fatal("cleanup altered original")
	}
}
