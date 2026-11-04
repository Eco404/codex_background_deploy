package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigBackupsAlwaysStayInInstallerDirectory(t *testing.T) {
	a := engineApp(t)
	path := filepath.Join(a.P.Home, "component-config")
	engineFile(t, path, "original")
	b, err := a.BackupFile(path, "component-config", "component:test")
	if err != nil {
		t.Fatal(err)
	}
	a.S.Components["test"] = &Component{Backups: []string{b.ID}}
	for _, released := range []bool{false, true} {
		if released {
			delete(a.S.Components, "test")
			b.Ref = ""
			if err := a.SaveBackup(b); err != nil {
				t.Fatal(err)
			}
			if err := a.archiveUnusedBackups(); err != nil {
				t.Fatal(err)
			}
		}
		got, err := a.ReadBackup(b.ID)
		if err != nil || got.DataPath != backupContent(a.P.Data, b.ID) {
			t.Fatalf("wrong backup location (released %v): %+v %v", released, got, err)
		}
		if _, err := os.Stat(backupMetadata(a.P.Data, b.ID)); err != nil {
			t.Fatal("metadata is not next to content:", err)
		}
		if _, err := os.Stat(filepath.Join(a.P.Runtime, "maintenance", "backups")); !os.IsNotExist(err) {
			t.Fatal("installer backup leaked into runtime data")
		}
	}
}

func TestActiveTransactionProtectsInstallerBackupUntilCompletion(t *testing.T) {
	a := engineApp(t)
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "original")
	b, err := a.BackupFile(path, "transaction", "rollback:123")
	if err != nil {
		t.Fatal(err)
	}
	tx := Transaction{ID: "123", Resources: []TxResource{{Path: path, BackupID: b.ID}}}
	raw, _ := json.Marshal(tx)
	engineFile(t, a.transactionFile(), string(raw))
	if err = a.DeleteBackup(b.ID, false); err == nil {
		t.Fatal("active transaction backup deleted without force")
	}
	if err = a.VerifyBackup(b.ID); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(a.transactionFile()); err != nil {
		t.Fatal(err)
	}
	if err = a.DeleteBackup(b.ID, false); err != nil {
		t.Fatal("completed transaction keeps protecting ordinary history:", err)
	}
}

func TestRelinkMovedBackupsRestoresConfigAndHonorsDeletion(t *testing.T) {
	a := engineApp(t)
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "original")
	available, err := a.BackupFile(path, "component-config", "component:test")
	if err != nil {
		t.Fatal(err)
	}
	a.S.Components["test"] = &Component{Backups: []string{available.ID}}
	deleted, err := a.BackupFile(path, "history", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.DeleteBackup(deleted.ID, false); err != nil {
		t.Fatal(err)
	}
	newInstaller := filepath.Join(a.P.Home, "moved-installer")
	if err = os.Rename(a.P.Installer, newInstaller); err != nil {
		t.Fatal(err)
	}
	engineFile(t, backupContent(filepath.Join(newInstaller, "installer-data"), deleted.ID), "original")
	engineFile(t, path, "changed")
	if err = a.Save(); err != nil {
		t.Fatal(err)
	}
	if err = a.DataAction(context.Background(), "relink", newInstaller); err != nil {
		t.Fatal(err)
	}
	if err = a.RestoreBackup(available.ID); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, path) != "original" {
		t.Fatal("relinked backup did not restore config")
	}
	if err = a.VerifyBackup(deleted.ID); err == nil {
		t.Fatal("explicitly deleted archive revived")
	}
}

func TestReadBackupRejectsNoncanonicalContentPath(t *testing.T) {
	a := engineApp(t)
	if err := a.EnsureData(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(a.P.Home, "secret"), filepath.Join(a.P.Data, "backups", "abc", "other"), backupContent(a.P.Data, "def"), backupContent(filepath.Join(a.P.Runtime, "maintenance"), "abc")} {
		b := Backup{ID: "abc", DataPath: path}
		if err := writeBackupMetadata(a.P.Data, b); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ReadBackup(b.ID); err == nil {
			t.Fatalf("unregistered path accepted: %s", path)
		}
	}
}

func TestDataCleanPreservesRunningPathsAndWorksWithoutArtifacts(t *testing.T) {
	a := engineApp(t)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(a.P.Data, "cache", "live", "codex")
	unused := filepath.Join(a.P.Data, "cache", "unused")
	rollback := filepath.Join(a.P.Data, "cache", "codex-rollback", "v1")
	engineFile(t, active, "running")
	engineFile(t, unused, "unused")
	engineFile(t, rollback, "rollback")
	a.S.Codex.Path = active
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if err := a.DataAction(context.Background(), "clean", "cache"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{active, rollback} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(unused); !os.IsNotExist(err) {
		t.Fatal("unreferenced cache not removed")
	}
	if err := os.RemoveAll(a.P.Data); err != nil {
		t.Fatal(err)
	}
	if err := a.DataAction(context.Background(), "clean", "cache"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
		t.Fatal("cleanup recreated missing installer data")
	}
}

func TestUnavailableInstallerBlocksBackupWithoutRuntimeFallback(t *testing.T) {
	a := engineApp(t)
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "original")
	engineFile(t, a.P.Data, "not a directory")
	if _, err := a.BackupFile(path, "component-config", "component:test"); err == nil {
		t.Fatal("backup accepted unavailable installer data")
	}
	if _, err := os.Stat(filepath.Join(a.P.Runtime, "maintenance", "backups")); !os.IsNotExist(err) {
		t.Fatal("backup silently fell back to runtime directory")
	}
}

func TestServiceCannotCreateInstallerBackups(t *testing.T) {
	a := engineApp(t)
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "original")
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	a.RuntimeProcess = true
	if _, err := a.BackupFile(path, "component-config", "component:test"); err == nil {
		t.Fatal("service created an installer backup")
	}
	if _, err := os.Stat(a.P.Installer); !os.IsNotExist(err) {
		t.Fatal("service recreated installer directory")
	}
	if _, err := os.Stat(a.P.Runtime); !os.IsNotExist(err) {
		t.Fatal("rejected backup created runtime files")
	}
}

func TestBackupReuseKeepsContentAndIndexInInstaller(t *testing.T) {
	a := engineApp(t)
	path := filepath.Join(a.P.Home, "config")
	engineFile(t, path, "same")
	b, err := a.BackupFile(path, "component-config", "")
	if err != nil {
		t.Fatal(err)
	}
	reused, err := a.BackupFile(path, "component-config", "component:test")
	if err != nil {
		t.Fatal(err)
	}
	if reused.ID != b.ID || reused.Ref != "component:test" || reused.DataPath != b.DataPath {
		t.Fatalf("history was not reused in place: %+v", reused)
	}
	if err = a.VerifyBackup(reused.ID); err != nil {
		t.Fatal(err)
	}
	items, err := a.Backups()
	if err != nil || len(items) != 1 {
		t.Fatalf("reusing backup duplicated metadata: %+v %v", items, err)
	}
}

func TestRollbackRefusesUnavailableRecoveryBeforeChangingRuntimeIntent(t *testing.T) {
	for _, failure := range []string{"missing", "corrupt", "modified-wrapper"} {
		t.Run(failure, func(t *testing.T) {
			a := engineApp(t)
			path := filepath.Join(a.P.Home, "config")
			engineFile(t, path, "before")
			b, err := a.BackupFile(path, "transaction", "rollback:abc")
			if err != nil {
				t.Fatal(err)
			}
			tx := Transaction{ID: "abc", Action: "update", Previous: a.S, Resources: []TxResource{{Path: path, BackupID: b.ID}}}
			switch failure {
			case "missing":
				if err = os.RemoveAll(filepath.Dir(b.DataPath)); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				engineFile(t, b.DataPath, "corrupt")
			case "modified-wrapper":
				ex := engineExtension(t, a)
				if err = a.Attach(context.Background(), ex); err != nil {
					t.Fatal(err)
				}
				engineFile(t, ex.Entry, engineRead(t, ex.Entry)+"\n# external change")
			}
			engineFile(t, path, "current")
			if err = a.Save(); err != nil {
				t.Fatal(err)
			}
			if _, err = a.setRuntimeIntent("running", "normal", "", false); err != nil {
				t.Fatal(err)
			}
			control := engineRead(t, a.runtimeControlFile())
			raw, _ := json.Marshal(tx)
			engineFile(t, filepath.Join(a.P.Data, "history", "abc.json"), string(raw))
			err = a.Rollback(context.Background(), "abc", true)
			if err == nil || !(strings.Contains(err.Error(), "回退所需备份") || strings.Contains(err.Error(), "入口有外部改动")) {
				t.Fatalf("unexpected rollback result: %v", err)
			}
			if a.hasPending() || engineRead(t, a.runtimeControlFile()) != control || engineRead(t, path) != "current" {
				t.Fatal("rejected rollback changed runtime intent, transaction or target")
			}
		})
	}
}

func TestRollbackPreflightAcceptsBindingsWithoutOriginalBackups(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	if err := a.Attach(context.Background(), ex); err != nil {
		t.Fatal(err)
	}
	tx := Transaction{ID: "abc"}
	if err := a.preflightRollbackBackups(&tx); err != nil {
		t.Fatalf("safe wrapper deletion incorrectly required original backup: %v", err)
	}
	if err := a.restoreBinding(a.S.Bindings[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ex.Entry); !os.IsNotExist(err) {
		t.Fatal("rollback did not remove its exact wrapper")
	}
}
