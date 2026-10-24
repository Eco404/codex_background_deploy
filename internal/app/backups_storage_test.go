package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRequiredBackupSurvivesInstallerRemovalAndDetach(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	ex := engineExtension(t, a)
	if err := a.Attach(context.Background(), ex); err != nil {
		t.Fatal(err)
	}
	id := a.S.Bindings[0].BackupID
	b, err := a.ReadBackup(id)
	if err != nil || !Within(filepath.Join(a.P.Runtime, "maintenance"), b.DataPath) {
		t.Fatalf("required backup is not installed: %+v %v", b, err)
	}
	if err = os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	if err = a.VerifyBackup(id); err != nil {
		t.Fatal(err)
	}
	if err = a.DetachRoot(context.Background(), ex.Root); err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, ex.Entry) != "original-v1" {
		t.Fatal("original not restored")
	}
	if _, err = os.Stat(a.P.Installer); !os.IsNotExist(err) {
		t.Fatal("detaching recreated optional installer directory")
	}
	b, err = a.ReadBackup(id)
	if err != nil || !b.Deleted {
		t.Fatalf("unavailable historical archive claims available: %+v %v", b, err)
	}
}

func TestReleasedBackupArchivesAfterReferencesAreRemoved(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "original")
	b, err := a.BackupFile(path, "test", "binding:123")
	if err != nil {
		t.Fatal(err)
	}
	a.S.Bindings = []Binding{{ID: "123", Entry: path, BackupID: b.ID}}
	b.Ref = ""
	if err = a.SaveBackup(b); err != nil {
		t.Fatal(err)
	}
	if got, err := a.ReadBackup(b.ID); err != nil || got.DataPath != backupContent(a.maintenanceRoot(), b.ID) {
		t.Fatalf("state reference released too early: %+v %v", got, err)
	}
	a.S.Bindings = nil
	b.Ref = ""
	if err = a.SaveBackup(b); err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	got, err := a.ReadBackup(b.ID)
	if err != nil || got.DataPath != backupContent(a.P.Data, b.ID) || got.Deleted {
		t.Fatalf("history not archived: %+v %v", got, err)
	}
	if _, err = os.Stat(b.DataPath); !os.IsNotExist(err) {
		t.Fatal("released required copy remains")
	}
	if err = os.RemoveAll(a.P.Data); err != nil {
		t.Fatal(err)
	}
	items, err := a.Backups()
	if err != nil || len(items) != 1 || !items[0].Deleted {
		t.Fatalf("lost historical backup not reported: %+v %v", items, err)
	}
}

func TestActiveTransactionKeepsOriginalsUntilCompletion(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "original")
	b, err := a.BackupFile(path, "transaction", "123")
	if err != nil {
		t.Fatal(err)
	}
	tx := Transaction{ID: "123", Resources: []TxResource{{Path: path, BackupID: b.ID}}}
	raw, _ := json.Marshal(tx)
	active := filepath.Join(a.maintenanceRoot(), "transactions", "active.json")
	engineFile(t, active, string(raw))
	b.Ref = "rollback:123"
	if err = a.SaveBackup(b); err != nil {
		t.Fatal(err)
	}
	got, err := a.ReadBackup(b.ID)
	if err != nil || got.DataPath != backupContent(a.maintenanceRoot(), b.ID) {
		t.Fatalf("unfinished operation lost original: %+v %v", got, err)
	}
	if err = os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	got, err = a.ReadBackup(b.ID)
	if err != nil || got.DataPath != backupContent(a.P.Data, b.ID) {
		t.Fatalf("completed rollback backup not optional: %+v %v", got, err)
	}
}

func TestRelinkAllowsFreshInstallerAndPreservesRequiredOriginal(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	if err := a.Attach(context.Background(), ex); err != nil {
		t.Fatal(err)
	}
	id := a.S.Bindings[0].BackupID
	before, err := a.ReadBackup(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	newInstaller := filepath.Join(a.P.Home, "new-installer")
	if err = os.MkdirAll(newInstaller, 0700); err != nil {
		t.Fatal(err)
	}
	if err = a.DataAction(context.Background(), "relink", newInstaller); err != nil {
		t.Fatal(err)
	}
	if a.P.Data != filepath.Join(newInstaller, "installer-data") {
		t.Fatal("new optional directory not registered")
	}
	after, err := a.ReadBackup(id)
	if err != nil || after.DataPath != before.DataPath || after.Deleted {
		t.Fatalf("relink moved required original: %+v %v", after, err)
	}
	if err = a.VerifyBackup(id); err != nil {
		t.Fatal(err)
	}
}

func TestRelinkValidatesMovedArchivesAndDoesNotReviveDeletedBackup(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "original")
	available, err := a.BackupFile(path, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := a.BackupFile(path, "other", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	if err = a.DeleteBackup(deleted.ID, false); err != nil {
		t.Fatal(err)
	}
	newInstaller := filepath.Join(a.P.Home, "moved-installer")
	if err = os.Rename(a.P.Installer, newInstaller); err != nil {
		t.Fatal(err)
	}
	// Even a matching copy does not undo an explicit deletion record.
	engineFile(t, backupContent(filepath.Join(newInstaller, "installer-data"), deleted.ID), "original")
	if err = a.Save(); err != nil {
		t.Fatal(err)
	}
	if err = a.DataAction(context.Background(), "relink", newInstaller); err != nil {
		t.Fatal(err)
	}
	if err = a.VerifyBackup(available.ID); err != nil {
		t.Fatal(err)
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
	for _, path := range []string{filepath.Join(a.P.Home, "secret"), filepath.Join(a.maintenanceRoot(), "backups", "abc", "other"), backupContent(a.P.Data, "def")} {
		b := Backup{ID: "abc", DataPath: path}
		if err := writeBackupMetadata(a.maintenanceRoot(), b); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ReadBackup(b.ID); err == nil {
			t.Fatalf("unregistered path accepted: %s", path)
		}
	}
}

func TestDataCleanPreservesRunningPathsAndWorksWithoutArtifacts(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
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
		t.Fatal("cleanup recreated missing optional data")
	}
}

func TestUnavailableOptionalArchiveDoesNotBlockNewRequiredBackup(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "original")
	history, err := a.BackupFile(path, "history", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(a.P.Data); err != nil {
		t.Fatal(err)
	}
	// An inaccessible/malformed optional directory must not make Backups fail.
	engineFile(t, a.P.Data, "not a directory")
	b, err := a.ReadBackup(history.ID)
	if err != nil || !b.Deleted {
		t.Fatalf("unavailable history blocks inspection: %+v %v", b, err)
	}
	required, err := a.BackupFile(path, "extension-original", "binding:123")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.VerifyBackup(required.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRequiredCopyPromotedBeforeRollbackSurvivesArchiveDeletion(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.P.Home, "original")
	engineFile(t, path, "before-update")
	b, err := a.BackupFile(path, "transaction", "rollback:123")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	b, err = a.ReadBackup(b.ID)
	if err != nil || b.DataPath != backupContent(a.P.Data, b.ID) {
		t.Fatalf("rollback history was not archived: %+v %v", b, err)
	}
	tx := Transaction{ID: "123", Resources: []TxResource{{Path: path, BackupID: b.ID}}}
	raw, _ := json.Marshal(tx)
	engineFile(t, filepath.Join(a.maintenanceRoot(), "transactions", "active.json"), string(raw))
	if err = a.SaveBackup(b); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	if err = a.VerifyBackup(b.ID); err != nil {
		t.Fatalf("active rollback still depends on optional history: %v", err)
	}
}

func TestBackupFileReusePromotesHistoricalContent(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.P.Home, "entry")
	engineFile(t, path, "same")
	b, err := a.BackupFile(path, "extension-original", "binding:reuse")
	if err != nil {
		t.Fatal(err)
	}
	// Release the original to history, then request the same backup again.
	a.S.Bindings = nil
	b.Ref = ""
	if err = a.SaveBackup(b); err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	old, err := a.ReadBackup(b.ID)
	if err != nil || old.DataPath != backupContent(a.P.Data, b.ID) {
		t.Fatalf("not archived: %+v %v", old, err)
	}
	reused, err := a.BackupFile(path, "extension-original", "binding:reuse")
	if err != nil {
		t.Fatal(err)
	}
	if reused.ID != b.ID || reused.Ref != "binding:reuse" {
		t.Fatalf("history was not reused with the new reference: %+v", reused)
	}
	if reused.DataPath != backupContent(a.maintenanceRoot(), reused.ID) {
		t.Fatalf("reused optional path: %+v", reused)
	}
	if err = os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	if err = a.VerifyBackup(reused.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRollbackPreflightPromotesAllAndRefusesMissingBeforeMutation(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.P.Home, "entry")
	engineFile(t, path, "before")
	b, err := a.BackupFile(path, "transaction", "rollback:tx")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	tx := &Transaction{ID: "tx", Resources: []TxResource{{Path: path, BackupID: b.ID}}}
	if err = a.preflightRollbackBackups(tx); err != nil {
		t.Fatal(err)
	}
	promoted, err := a.ReadBackup(b.ID)
	if err != nil || promoted.DataPath != backupContent(a.maintenanceRoot(), b.ID) {
		t.Fatalf("not promoted: %+v %v", promoted, err)
	}
	missing := *tx
	missing.Resources = append([]TxResource{{Path: filepath.Join(a.P.Home, "missing"), BackupID: "deadbeef"}}, missing.Resources...)
	if err = a.preflightRollbackBackups(&missing); err == nil {
		t.Fatal("missing rollback backup accepted")
	}
	if a.hasPending() {
		t.Fatal("preflight created transaction")
	}
}

func TestRollbackPreflightRejectsCorruptInstalledOriginalAndCurrentBinding(t *testing.T) {
	for _, scenario := range []string{"corrupt-installed", "missing-current-binding"} {
		t.Run(scenario, func(t *testing.T) {
			a := engineApp(t)
			path := filepath.Join(a.P.Home, "entry")
			engineFile(t, path, "before")
			b, err := a.BackupFile(path, "transaction", "rollback:tx")
			if err != nil {
				t.Fatal(err)
			}
			tx := &Transaction{ID: "tx", Resources: []TxResource{{Path: path, BackupID: b.ID}}}
			if scenario == "corrupt-installed" {
				engineFile(t, b.DataPath, "corrupt")
			} else {
				a.S.Bindings = []Binding{{ID: "new", Entry: filepath.Join(a.P.Home, "other-entry"), BackupID: "deadbeef"}}
			}
			if err = a.preflightRollbackBackups(tx); err == nil {
				t.Fatal("invalid recovery set accepted")
			}
			if a.hasPending() {
				t.Fatal("preflight changed transaction state")
			}
		})
	}
}
