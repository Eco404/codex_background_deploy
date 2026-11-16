package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestInstallerStartupLeavesV4LayoutDataForConfirmedUpdate(t *testing.T) {
	for _, layout := range []int{0, 2} {
		t.Run(fmt.Sprint(layout), func(t *testing.T) {
			a := engineApp(t)
			a.S.Installed = true
			a.S.MaintenanceVersion = layout
			engineFile(t, a.P.Binary(), "#!/bin/sh\nprintf '4.2.2\\n'\n")
			a.RunCommand = func(_ context.Context, name string, args, env []string) ([]byte, error) {
				if name != a.P.Binary() || len(args) != 1 || args[0] != "--version" {
					t.Fatalf("unexpected command %s %v", name, args)
				}
				return []byte("4.2.2\n"), nil
			}
			if err := a.Save(); err != nil {
				t.Fatal(err)
			}
			before := engineRead(t, a.P.StateFile())
			notice, err := a.PrepareInstallerStartup()
			if err != nil || notice != "" {
				t.Fatalf("startup should leave version notices to discovery: %q %v", notice, err)
			}
			if before != engineRead(t, a.P.StateFile()) {
				t.Fatal("opening installer changed old state")
			}
			if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
				t.Fatalf("opening installer prepared old layout data before approval: %v", err)
			}
		})
	}
}

func TestInstallerStartupExpiresInactiveInstallerLogs(t *testing.T) {
	for _, state := range []string{"installed", "no-installation-record"} {
		t.Run(state, func(t *testing.T) {
			a := engineApp(t)
			if state == "installed" {
				if err := a.Save(); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			oldDate := now.AddDate(0, 0, -7).Format("2006-01-02")
			root := filepath.Join(a.P.Data, "logs")
			for _, name := range []string{"installer", "operations"} {
				engineFile(t, filepath.Join(root, name+"-"+oldDate+".log"), "expired")
			}
			recent := filepath.Join(root, "installer-"+now.AddDate(0, 0, -6).Format("2006-01-02")+".log")
			engineFile(t, recent, "recent")
			serviceLog := filepath.Join(a.P.Runtime, "logs", "bridge-"+oldDate+".log")
			engineFile(t, serviceLog, "service log")
			if notice, err := a.PrepareInstallerStartup(); err != nil || notice != "" {
				t.Fatalf("installer cleanup failed: %s %v", notice, err)
			}
			files, err := os.ReadDir(root)
			if err != nil || len(files) != 1 || files[0].Name() != filepath.Base(recent) {
				t.Fatalf("installer cleanup retained wrong files: %v %v", files, err)
			}
			if engineRead(t, recent) != "recent" || engineRead(t, serviceLog) != "service log" {
				t.Fatal("installer cleanup changed retained or service logs")
			}
		})
	}
}

func TestInstallerStartupRestoresSavedBindingWithoutChangingRuntime(t *testing.T) {
	a := engineApp(t)
	if err := a.EnsureData(); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	state := engineRead(t, a.P.StateFile())
	pidPath := filepath.Join(a.P.Runtime, "run", "serve.pid")
	engineFile(t, pidPath, "12345")
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(a.P.Home, "other-installer")
	opened, err := New(a.P.Home, other, a.P.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	notice, err := opened.PrepareInstallerStartup()
	if err != nil || !strings.Contains(notice, "已按保存的绑定路径重新创建") || !strings.Contains(notice, "不会恢复") {
		t.Fatalf("startup did not report bound directory recreation: %q %v", notice, err)
	}
	for _, name := range []string{"backups", "logs", "cache", "tmp", "history", "reports"} {
		if !directoryExists(filepath.Join(a.P.Data, name)) {
			t.Fatalf("bound directory missing child %s", name)
		}
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("current executable directory replaced saved binding: %v", err)
	}
	if engineRead(t, a.P.StateFile()) != state || engineRead(t, pidPath) != "12345" {
		t.Fatal("installer startup changed installation state or process record")
	}
	if notice, err := opened.PrepareInstallerStartup(); err != nil || notice != "" {
		t.Fatalf("existing archive should not be reported as recreated: %q %v", notice, err)
	}
}

func TestInstallerStartupWithoutSavedStateDoesNotCreateInstallation(t *testing.T) {
	root := t.TempDir()
	a, err := New(filepath.Join(root, "home"), filepath.Join(root, "installer"), filepath.Join(root, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	if notice, err := a.PrepareInstallerStartup(); err != nil || notice != "" {
		t.Fatalf("new environment startup failed: %q %v", notice, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("opening uninstalled environment wrote files: %v %v", entries, err)
	}
}

func TestInstallerStartupDoesNotReviveDeletedHistoricalIndex(t *testing.T) {
	a := engineApp(t)
	if err := a.EnsureData(); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(a.P.Home, "original")
	engineFile(t, original, "original")
	needed, err := a.BackupFile(original, "entry", "binding:a1")
	if err != nil {
		t.Fatal(err)
	}
	a.S.Components = map[string]*Component{"branding": {Backups: []string{needed.ID}}}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	// Previous releases kept the historical index in maintenance even after
	// its optional content was removed. Opening the installer must not revive it.
	old := Backup{ID: "abc123", Kind: "transaction", Ref: "rollback:old", Original: original, Hash: HashBytes([]byte("old")), DataPath: backupContent(a.P.Data, "abc123")}
	if err := writeBackupMetadata(a.maintenanceRoot(), old); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PrepareInstallerStartup(); err != nil {
		t.Fatal(err)
	}
	items, err := a.Backups()
	if err != nil || len(items) != 0 {
		t.Fatalf("startup revived deleted recovery or history indexes: %+v %v", items, err)
	}
	if err := a.VerifyBackup(needed.ID); err == nil {
		t.Fatal("deleted recovery original claimed available")
	}
	if _, err := os.Stat(filepath.Join(a.maintenanceRoot(), "backups", old.ID)); !os.IsNotExist(err) {
		t.Fatalf("obsolete historical index remains outside installer-data: %v", err)
	}
}

func TestInstallerStartupDoesNotRecreateMissingRecoveryData(t *testing.T) {
	a := engineApp(t)
	if err := a.EnsureData(); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(a.P.Runtime, "maintenance")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	if notice, err := a.PrepareInstallerStartup(); err != nil || notice == "" {
		t.Fatalf("optional directory recreation failed: %q %v", notice, err)
	}
	if _, err := os.Stat(filepath.Join(a.P.Runtime, "maintenance")); !os.IsNotExist(err) {
		t.Fatalf("startup synthesized missing recovery data: %v", err)
	}
	if err := os.RemoveAll(a.P.Runtime); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PrepareInstallerStartup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.P.Runtime); !os.IsNotExist(err) {
		t.Fatalf("startup recreated removed installation: %v", err)
	}
}

func TestInstallerStartupRejectsUnsafeBindingsAndConcurrentOperation(t *testing.T) {
	for _, kind := range []string{"symlink", "inside-runtime", "contains-runtime", "parent-file", "locked"} {
		t.Run(kind, func(t *testing.T) {
			a := engineApp(t)
			if err := a.EnsureData(); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(a.P.Installer); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "symlink":
				if err := os.MkdirAll(a.P.Home, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(a.P.Home, a.P.Installer); err != nil {
					t.Fatal(err)
				}
			case "inside-runtime":
				a.S.Installer = filepath.Join(a.P.Runtime, "installer")
			case "contains-runtime":
				a.S.Installer = filepath.Dir(a.P.Runtime)
			case "parent-file":
				engineFile(t, a.P.Installer, "not a directory")
			case "locked":
				if err := os.MkdirAll(a.P.Runtime, 0700); err != nil {
					t.Fatal(err)
				}
				file, err := os.OpenFile(filepath.Join(a.P.Runtime, "operation.lock"), os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
					t.Fatal(err)
				}
				defer unix.Flock(int(file.Fd()), unix.LOCK_UN)
			}
			if err := a.Save(); err != nil {
				t.Fatal(err)
			}
			if _, err := a.PrepareInstallerStartup(); err == nil {
				t.Fatal("unsafe or competing directory preparation accepted")
			}
			if directoryExists(filepath.Join(a.S.Installer, "installer-data")) {
				t.Fatal("blocked startup created an archive directory")
			}
		})
	}
}

func TestInstallerStartupRejectsLinkedArchiveSubdirectory(t *testing.T) {
	a := engineApp(t)
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(a.P.Data, 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(a.P.Data, "backups")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PrepareInstallerStartup(); err == nil {
		t.Fatal("linked archive directory was accepted")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("startup wrote through archive link: %v %v", entries, err)
	}
}
