package app

import (
	"os"
	"path/filepath"
	"testing"
)

func codexArchiveFixture(t *testing.T) (*App, *Component, string, string) {
	t.Helper()
	a := componentTestApp(t)
	if err := a.EnsureData(); err != nil {
		t.Fatal(err)
	}
	c := &Component{Name: "codex-cli", Path: a.componentRoot("codex-cli"), Ownership: "managed", Status: "installed"}
	a.S.Components[c.Name] = c
	old := filepath.Join(a.codexReleasesRoot(), "old", "codex")
	current := filepath.Join(a.codexReleasesRoot(), "current", "codex")
	engineFile(t, old, "old-release")
	engineFile(t, current, "current-release")
	if err := os.Symlink(filepath.Dir(current), filepath.Join(filepath.Dir(a.codexReleasesRoot()), "current")); err != nil {
		t.Fatal(err)
	}
	a.S.Codex = Candidate{Path: current, Source: "managed"}
	return a, c, old, current
}

func TestCodexUnusedReleasesAndIndexesStayInInstaller(t *testing.T) {
	a, c, old, current := codexArchiveFixture(t)
	if err := a.archiveOldCodexPackages(c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(old)); !os.IsNotExist(err) {
		t.Fatal("historical release left runtime bytes or an archive symlink")
	}
	archived, err := a.readCodexReleaseArchive(filepath.Dir(old))
	if err != nil || archived.Original != filepath.Dir(old) {
		t.Fatal("historical release metadata unavailable", err)
	}
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, current) != "current-release" {
		t.Fatal("installer deletion affected the selected release")
	}
	if err := a.restoreRollbackCodex(old); err == nil {
		t.Fatal("missing optional rollback package accepted")
	}
	if directoryExists(a.P.Installer) {
		t.Fatal("rollback preflight recreated deleted archives")
	}
}

func TestCodexRollbackRestoresIndependentRuntimeRelease(t *testing.T) {
	for _, crossFS := range []bool{false, true} {
		name := "same_filesystem"
		if crossFS {
			name = "cross_filesystem"
		}
		t.Run(name, func(t *testing.T) {
			a, c, old, current := codexArchiveFixture(t)
			if crossFS {
				root, err := os.MkdirTemp("/dev/shm", "codex-release-archive-")
				if err != nil {
					t.Skipf("alternate filesystem unavailable: %v", err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(root) })
				a.S.Installer, a.P.Installer = root, root
				a.P.Data = filepath.Join(root, "installer-data")
			}
			if err := a.archiveOldCodexPackages(c); err != nil {
				t.Fatal(err)
			}
			if err := a.restoreRollbackCodex(old); err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(filepath.Dir(old))
			if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				t.Fatal("restored release is not an independent runtime directory", err)
			}
			if err = os.RemoveAll(a.P.Data); err != nil {
				t.Fatal(err)
			}
			if engineRead(t, old) != "old-release" || engineRead(t, current) != "current-release" {
				t.Fatal("restored release still depends on installer data")
			}
		})
	}
}

func TestCodexArchivalProtectsRunningAndPendingSelections(t *testing.T) {
	a, c, old, current := codexArchiveFixture(t)
	a.S.Codex.Path = old
	if err := a.archiveOldCodexPackages(c); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, old) != "old-release" {
		t.Fatal("running candidate was archived during update preparation")
	}
	a.S.Codex.Path = current
	tx := Transaction{Previous: State{Codex: Candidate{Path: old}}}
	if err := writeJSON(a.transactionFile(), tx); err != nil {
		t.Fatal(err)
	}
	if err := a.archiveOldCodexPackages(c); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, old) != "old-release" {
		t.Fatal("unfinished operation lost its previous candidate")
	}
	if err := os.Remove(a.transactionFile()); err != nil {
		t.Fatal(err)
	}
	if err := a.archiveOldCodexPackages(c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("completed operation did not release old runtime bytes")
	}
}

func TestCodexRollbackRejectsDamagedArchiveWithoutChangingRuntime(t *testing.T) {
	a, c, old, current := codexArchiveFixture(t)
	if err := a.archiveOldCodexPackages(c); err != nil {
		t.Fatal(err)
	}
	engineFile(t, filepath.Join(a.codexReleaseArchiveDir(filepath.Dir(old)), "content", "codex"), "changed")
	if err := a.restoreRollbackCodex(old); err == nil {
		t.Fatal("damaged archived executable accepted")
	}
	if _, err := os.Stat(filepath.Dir(old)); !os.IsNotExist(err) {
		t.Fatal("failed preflight wrote an incomplete runtime release")
	}
	if engineRead(t, current) != "current-release" {
		t.Fatal("failed rollback touched the selected release")
	}
}

func TestCodexReleaseRestoreCleanupIsBoundedToRecordedStaging(t *testing.T) {
	a, _, old, current := codexArchiveFixture(t)
	id := ID()
	stage := filepath.Join(a.codexReleasesRoot(), ".codex-bg-release-"+id)
	engineFile(t, filepath.Join(stage, "partial"), "interrupted")
	journal := filepath.Join(a.P.Data, "tmp", "codex-release-restore-"+id+".json")
	if err := writeJSON(journal, codexReleaseRestore{ID: id, Original: filepath.Dir(old), Staging: stage}); err != nil {
		t.Fatal(err)
	}
	if err := a.cleanupCodexReleaseRestores(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{stage, journal} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("interrupted restore artifact remains", path)
		}
	}
	if err := writeJSON(journal, codexReleaseRestore{ID: id, Original: filepath.Dir(old), Staging: filepath.Dir(current)}); err != nil {
		t.Fatal(err)
	}
	if err := a.cleanupCodexReleaseRestores(); err == nil {
		t.Fatal("journal directing cleanup at current release accepted")
	}
	if engineRead(t, current) != "current-release" {
		t.Fatal("cleanup changed the active release")
	}
}
