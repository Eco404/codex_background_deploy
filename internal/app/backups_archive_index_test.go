package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archiveTestBackup(t *testing.T, a *App) Backup {
	t.Helper()
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.P.Home, "archive-original")
	engineFile(t, path, "archive-content")
	b, err := a.BackupFile(path, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	b, err = a.ReadBackup(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDeletingInstallerDataRemovesEveryBackupIndex(t *testing.T) {
	a := engineApp(t)
	history := archiveTestBackup(t, a)
	path := filepath.Join(a.P.Home, "config")
	engineFile(t, path, "original")
	needed, err := a.BackupFile(path, "component-config", "component:test")
	if err != nil {
		t.Fatal(err)
	}
	a.S.Components["test"] = &Component{Backups: []string{needed.ID}}
	a.S.Installed = true
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	state := engineRead(t, a.P.StateFile())
	if err := os.RemoveAll(a.P.Data); err != nil {
		t.Fatal(err)
	}
	items, err := a.Backups()
	if err != nil || len(items) != 0 {
		t.Fatalf("deleted installer records remain: %+v %v", items, err)
	}
	for _, id := range []string{history.ID, needed.ID} {
		if _, err := a.ReadBackup(id); !os.IsNotExist(err) {
			t.Fatalf("deleted index remains addressable: %v", err)
		}
	}
	if err := a.VerifyBackup(needed.ID); err == nil {
		t.Fatal("lost recovery material was reported available")
	}
	if engineRead(t, a.P.StateFile()) != state {
		t.Fatal("listing backups changed installed state")
	}
	if !strings.Contains(strings.Join(a.maintenanceWarnings(), "\n"), "恢复材料缺失") {
		t.Fatal("missing current restore material was not reported")
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	items, err = a.Backups()
	if err != nil || len(items) != 0 {
		t.Fatalf("empty recreated data revived backups: %+v %v", items, err)
	}
}

func TestRelinkFreshDirectoryDoesNotImportOldHistory(t *testing.T) {
	a := engineApp(t)
	b := archiveTestBackup(t, a)
	oldData := a.P.Data
	target := filepath.Join(a.P.Home, "new-installer")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.DataAction(context.Background(), "relink", target); err != nil {
		t.Fatal(err)
	}
	items, err := a.Backups()
	if err != nil || len(items) != 0 {
		t.Fatalf("fresh directory inherited history: %+v %v", items, err)
	}
	if _, err := os.Stat(backupMetadata(oldData, b.ID)); err != nil {
		t.Fatal("relink deleted the user's old archive:", err)
	}
	if _, err := os.Stat(a.backupMeta(b.ID)); !os.IsNotExist(err) {
		t.Fatal("relink recreated a deleted index")
	}
}

func TestRelinkRejectsTamperedArchiveAndOutsidePath(t *testing.T) {
	for _, scenario := range []string{"hash", "outside-path", "symlink"} {
		t.Run(scenario, func(t *testing.T) {
			a := engineApp(t)
			b := archiveTestBackup(t, a)
			oldData := a.P.Data
			target := filepath.Join(a.P.Home, "moved-installer")
			if err := os.Rename(a.P.Installer, target); err != nil {
				t.Fatal(err)
			}
			newData := filepath.Join(target, "installer-data")
			switch scenario {
			case "hash":
				engineFile(t, backupContent(newData, b.ID), "tampered")
			case "outside-path":
				b.DataPath = filepath.Join(a.P.Home, "external")
				if err := writeBackupMetadata(newData, b); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Remove(backupContent(newData, b.ID)); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(b.Original, backupContent(newData, b.ID)); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.DataAction(context.Background(), "relink", target); err == nil {
				t.Fatal("invalid archive accepted")
			}
			if a.P.Data != oldData {
				t.Fatal("rejected relink changed binding")
			}
		})
	}
}

func TestUnreadableTransactionProtectsBackupAgainstOrdinaryDeletion(t *testing.T) {
	a := engineApp(t)
	b := archiveTestBackup(t, a)
	engineFile(t, a.transactionFile(), "{broken")
	if err := a.DeleteBackup(b.ID, false); err == nil {
		t.Fatal("unreadable transaction allowed ordinary backup deletion")
	}
	if err := a.VerifyBackup(b.ID); err != nil {
		t.Fatal(err)
	}
	if b.DataPath != backupContent(a.P.Data, b.ID) {
		t.Fatal("protected backup moved out of installer directory")
	}
}

func TestArchivePrunesHistoricalWarningsButKeepsComponentAndProxyReferences(t *testing.T) {
	a := engineApp(t)
	history := archiveTestBackup(t, a)
	path := filepath.Join(a.P.Home, "current")
	engineFile(t, path, "current")
	current, err := a.BackupFile(path, "component-config", "component:test")
	if err != nil {
		t.Fatal(err)
	}
	a.S.Components["test"] = &Component{Backups: []string{current.ID}}
	if err := a.DeleteBackup(current.ID, true); err != nil {
		t.Fatal(err)
	}
	stateOnly := "abcdef"
	a.S.CodexProxy = &CodexProxyState{Files: []codexProxyFile{{Path: filepath.Join(a.P.Home, ".codex/.env"), BackupID: stateOnly}}}
	a.S.RecoveryMissing = []string{history.ID, current.ID, stateOnly, "deadbeef"}
	if err := os.RemoveAll(a.P.Data); err != nil {
		t.Fatal(err)
	}
	if a.recoveryBackupReferenced(history.ID) || a.recoveryBackupReferenced("deadbeef") {
		t.Fatal("deleted history still claims a current reference")
	}
	if !a.recoveryBackupReferenced(current.ID) || !a.recoveryBackupReferenced(stateOnly) {
		t.Fatal("current component or proxy reference ignored")
	}
	if err := a.archiveUnusedBackups(); err != nil {
		t.Fatal(err)
	}
	if len(a.S.RecoveryMissing) != 2 || !hasString(a.S.RecoveryMissing, current.ID) || !hasString(a.S.RecoveryMissing, stateOnly) {
		t.Fatalf("wrong recovery warnings retained: %+v", a.S.RecoveryMissing)
	}
	if err := a.Reload(); err != nil {
		t.Fatal(err)
	}
	if len(a.S.RecoveryMissing) != 2 {
		t.Fatal("warning cleanup was not persisted")
	}
	if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
		t.Fatal("warning cleanup recreated deleted installer data")
	}
}
