package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func layoutBackupFixture(t *testing.T, a *App, root, id, kind, ref, content string, missing bool) Backup {
	t.Helper()
	b := Backup{ID: id, Kind: kind, Ref: ref, Original: filepath.Join(a.P.Home, "original-"+id),
		DataPath: backupContent(root, id), Hash: HashBytes([]byte(content)), Mode: 0600, Size: int64(len(content))}
	if !missing {
		engineFile(t, b.DataPath, content)
	}
	if err := writeBackupMetadata(root, b); err != nil {
		t.Fatal(err)
	}
	return b
}

func layoutBackupTx(t *testing.T, a *App, root string) *Transaction {
	t.Helper()
	backups, err := a.planLayoutBackups(root)
	if err != nil {
		t.Fatal(err)
	}
	return &Transaction{ID: "abc123", Action: "update", LayoutUpgrade: &layoutUpgrade{
		OldRoot: root, RawState: json.RawMessage(`{"data_id":"old-data-id"}`), Backups: backups}}
}

func TestLayoutBackupsPlanAndImportPreserveOriginals(t *testing.T) {
	a := engineApp(t)
	root := filepath.Join(a.P.Runtime, "maintenance")
	b := layoutBackupFixture(t, a, root, "aa", "component", "component:branding", "original", false)
	layoutBackupFixture(t, a, root, "bb", "extension-original", "binding:12", "public executable", true)
	layoutBackupFixture(t, a, root, "cc", "component", "component:marketplace", "missing config", true)
	a.S.Components["branding"] = &Component{Backups: []string{"aa"}}
	a.S.Components["marketplace"] = &Component{Backups: []string{"cc", "dd"}}
	a.S.RecoveryMissing = []string{"aa", "bb", "ee"}
	tx := layoutBackupTx(t, a, root)
	if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
		t.Fatal("planning created installer data")
	}
	if len(tx.LayoutUpgrade.Backups) != 3 || !tx.LayoutUpgrade.Backups[1].Missing {
		t.Fatalf("wrong backup plan: %+v", tx.LayoutUpgrade.Backups)
	}
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	if err := a.importLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	got, err := a.ReadBackup(b.ID)
	if err != nil || got.DataPath != backupContent(a.P.Data, b.ID) || got.Deleted {
		t.Fatalf("backup not imported: %+v %v", got, err)
	}
	if err = a.VerifyBackup(b.ID); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, b.DataPath) != "original" {
		t.Fatal("old original changed")
	}
	if !reflect.DeepEqual(a.S.RecoveryMissing, []string{"cc", "dd"}) {
		t.Fatalf("recovery dependencies not normalized: %v", a.S.RecoveryMissing)
	}
	missing, err := a.ReadBackup("cc")
	if err != nil || !missing.Deleted {
		t.Fatalf("missing content was not recorded: %+v %v", missing, err)
	}
	if err = a.importLayoutBackups(tx); err != nil {
		t.Fatal("import was not repeatable:", err)
	}
}

func TestLayoutBackupsRejectConflictsAndUnregisteredContentPaths(t *testing.T) {
	for _, name := range []string{"path", "source-hash", "target-hash", "metadata"} {
		t.Run(name, func(t *testing.T) {
			a := engineApp(t)
			root := filepath.Join(a.P.Runtime, "maintenance")
			b := layoutBackupFixture(t, a, root, "aa", "component", "component:test", "original", false)
			switch name {
			case "path":
				b.DataPath = filepath.Join(a.P.Home, "unregistered")
				if err := writeBackupMetadata(root, b); err != nil {
					t.Fatal(err)
				}
			case "source-hash":
				engineFile(t, b.DataPath, "changed")
			case "target-hash":
				engineFile(t, backupContent(a.P.Data, b.ID), "different")
			case "metadata":
				b.DataPath = backupContent(a.P.Data, b.ID)
				b.Original += "-other"
				engineFile(t, b.DataPath, "original")
				if err := writeBackupMetadata(a.P.Data, b); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.planLayoutBackups(root); err == nil {
				t.Fatal("conflicting backup was accepted")
			}
		})
	}
}

func TestLayoutBackupsRestoreExactMetadataAndRetainVerifiedCopies(t *testing.T) {
	a := engineApp(t)
	root := filepath.Join(a.P.Runtime, "maintenance")
	b := layoutBackupFixture(t, a, root, "aa", "component", "component:test", "original", false)
	raw, _ := json.Marshal(b)
	previous := " \n" + string(raw) + "\n\n"
	engineFile(t, backupMetadata(a.P.Data, b.ID), previous)
	layoutBackupFixture(t, a, root, "bb", "history", "", "second original", false)
	tx := layoutBackupTx(t, a, root)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	if err := a.importLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, backupMetadata(a.P.Data, b.ID)) == previous {
		t.Fatal("old runtime content path was not converted")
	}
	if err := a.restoreLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, backupMetadata(a.P.Data, b.ID)) != previous {
		t.Fatal("old metadata formatting was not restored")
	}
	for _, id := range []string{"aa", "bb"} {
		if _, err := os.Stat(backupContent(a.P.Data, id)); err != nil {
			t.Fatal("verified archive was removed on recovery:", err)
		}
		if _, err := os.Stat(backupContent(root, id)); err != nil {
			t.Fatal("old original was removed on recovery:", err)
		}
	}
}

func TestLayoutBackupsRecoveryPreservesMetadataChangedByOldWatcher(t *testing.T) {
	a := engineApp(t)
	root := filepath.Join(a.P.Runtime, "maintenance")
	b := layoutBackupFixture(t, a, root, "aa", "extension-original", "binding:12", "original", false)
	if err := writeBackupMetadata(a.P.Data, b); err != nil {
		t.Fatal(err)
	}
	tx := layoutBackupTx(t, a, root)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	if err := a.importLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	b.DataPath = backupContent(a.P.Data, b.ID)
	b.Ref = ""
	if err := writeBackupMetadata(a.P.Data, b); err != nil {
		t.Fatal(err)
	}
	changed := engineRead(t, backupMetadata(a.P.Data, b.ID))
	if err := a.restoreLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, backupMetadata(a.P.Data, b.ID)) != changed {
		t.Fatal("recovery overwrote old watcher's later metadata")
	}
}

func TestLayoutBackupsFinishCleansRegisteredSourcesAfterCompletion(t *testing.T) {
	a := engineApp(t)
	root := filepath.Join(a.P.Runtime, "maintenance")
	b := layoutBackupFixture(t, a, root, "aa", "extension-original", "binding:12", "original", false)
	engineFile(t, filepath.Join(root, "directory-id"), "old-data-id\n")
	unknown := []string{filepath.Join(root, "unknown"), filepath.Join(root, "backups", "aa", "notes"), filepath.Join(root, "transactions", "replacements", "deadbeef.json")}
	for _, path := range unknown {
		engineFile(t, path, "preserve")
	}
	tx := layoutBackupTx(t, a, root)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	if err := a.importLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	if err := a.finishLayoutBackups(tx); err == nil {
		t.Fatal("unfinished upgrade removed originals")
	}
	gate := maintenanceForTransaction(tx)
	gate.Completed = true
	if err := a.saveRuntimeMaintenance(gate); err != nil {
		t.Fatal(err)
	}
	if err := a.finishLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{b.DataPath, backupMetadata(root, b.ID), filepath.Join(root, "directory-id")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("registered source remains: %s, %v", path, err)
		}
	}
	for _, path := range unknown {
		if engineRead(t, path) != "preserve" {
			t.Fatal("unknown file was changed")
		}
	}
	imported, err := a.ReadBackup(b.ID)
	if err != nil || imported.Ref != "" {
		t.Fatalf("old binding reference remains: %+v %v", imported, err)
	}
	if err := a.VerifyBackup(b.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.finishLayoutBackups(tx); err != nil {
		t.Fatal("cleanup not repeatable:", err)
	}
}

func TestLayoutBackupsFinishPreservesSourceWhenTargetIsLost(t *testing.T) {
	a := engineApp(t)
	root := filepath.Join(a.P.Runtime, "maintenance")
	b := layoutBackupFixture(t, a, root, "aa", "component", "component:test", "original", false)
	tx := layoutBackupTx(t, a, root)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	if err := a.importLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	gate := maintenanceForTransaction(tx)
	gate.Completed = true
	if err := a.saveRuntimeMaintenance(gate); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(backupContent(a.P.Data, b.ID)); err != nil {
		t.Fatal(err)
	}
	if err := a.finishLayoutBackups(tx); err == nil {
		t.Fatal("lost target reported cleanup success")
	}
	if engineRead(t, b.DataPath) != "original" {
		t.Fatal("last original was removed")
	}
}

func TestLayoutBackupsLayoutZeroKeepsCanonicalMetadata(t *testing.T) {
	a := engineApp(t)
	b := layoutBackupFixture(t, a, a.P.Data, "aa", "component", "component:test", "original", false)
	raw, _ := json.Marshal(b)
	prior := string(raw) + "\n"
	engineFile(t, backupMetadata(a.P.Data, b.ID), prior)
	engineFile(t, filepath.Join(a.P.Data, "directory-id"), "different-directory-id")
	tx := layoutBackupTx(t, a, a.P.Data)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	if err := a.importLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, backupMetadata(a.P.Data, b.ID)) != prior {
		t.Fatal("canonical metadata rewritten")
	}
	gate := maintenanceForTransaction(tx)
	gate.Completed = true
	if err := a.saveRuntimeMaintenance(gate); err != nil {
		t.Fatal(err)
	}
	if err := a.finishLayoutBackups(tx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(engineRead(t, filepath.Join(a.P.Data, "directory-id")), "different") {
		t.Fatal("unrelated directory marker removed")
	}
	if err := a.VerifyBackup(b.ID); err != nil {
		t.Fatal(err)
	}
}

func TestLayoutBackupsFinishPreservesDeletionAndHandlesInterruptedArchive(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(map[bool]string{false: "archive-not-finished", true: "deleted-record-with-bytes"}[deleted], func(t *testing.T) {
			a := engineApp(t)
			root := filepath.Join(a.P.Runtime, "maintenance")
			b := layoutBackupFixture(t, a, root, "aa", "history", "", "original", false)
			b.DataPath = backupContent(a.P.Data, b.ID)
			b.Deleted = deleted
			if err := writeBackupMetadata(root, b); err != nil {
				t.Fatal(err)
			}
			tx := layoutBackupTx(t, a, root)
			if err := a.ensureArtifacts(); err != nil {
				t.Fatal(err)
			}
			if err := a.importLayoutBackups(tx); err != nil {
				t.Fatal(err)
			}
			gate := maintenanceForTransaction(tx)
			gate.Completed = true
			if err := a.saveRuntimeMaintenance(gate); err != nil {
				t.Fatal(err)
			}
			if err := a.finishLayoutBackups(tx); err != nil {
				t.Fatal(err)
			}
			got, err := a.ReadBackup(b.ID)
			if err != nil || got.Deleted != deleted {
				t.Fatalf("deletion state changed: %+v %v", got, err)
			}
			if engineRead(t, got.DataPath) != "original" {
				t.Fatal("registered original was not retained")
			}
		})
	}
}
