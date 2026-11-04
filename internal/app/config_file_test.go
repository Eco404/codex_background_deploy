package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func configTestFile(t *testing.T, a *App) (string, *ConfigFileMetadata, Backup) {
	t.Helper()
	path := filepath.Join(a.P.Home, ".codex", ".env")
	engineFile(t, path, "ORIGINAL=yes\n")
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	meta, err := configFileMetadata(path)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := a.BackupFile(path, "codex-proxy", "test")
	if err != nil {
		t.Fatal(err)
	}
	return path, meta, backup
}
func configTestNoResiduals(t *testing.T, a *App, path string) {
	t.Helper()
	for _, pattern := range []string{filepath.Join(filepath.Dir(path), ".codex-bg-config-*"), filepath.Join(a.maintenanceRoot(), "tmp", "config-source-*"), filepath.Join(a.maintenanceRoot(), "transactions", "config-replacements", "*")} {
		matches, err := filepath.Glob(pattern)
		if err != nil || len(matches) > 0 {
			t.Fatalf("replacement residue: %s %#v %v", pattern, matches, err)
		}
	}
}
func configTestSudo(t *testing.T, args ...string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("fixture requires an unprivileged user")
	}
	if err := exec.Command("/usr/bin/sudo", "-n", "/usr/bin/true").Run(); err != nil {
		t.Skip("sudo -n unavailable")
	}
	out, err := exec.Command("/usr/bin/sudo", append([]string{"-n", "--"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture sudo failed: %v %s", err, out)
	}
}
func TestConfigFilePreservesMetadataAndChecksConflicts(t *testing.T) {
	a := engineApp(t)
	path, meta, b := configTestFile(t, a)
	a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) {
		return nil, errors.New("unexpected privilege escalation")
	}
	if err := a.replaceConfigFile(path, []byte("CHANGED=yes\n"), meta, b.Hash, b.ID); err != nil {
		t.Fatal(err)
	}
	got, err := configFileMetadata(path)
	if err != nil || *got != *meta {
		t.Fatalf("metadata changed: %#v %v", got, err)
	}
	if err = a.replaceConfigFile(path, []byte("bad"), meta, b.Hash, b.ID); err == nil {
		t.Fatal("stale content accepted")
	}
	if got := engineRead(t, path); got != "CHANGED=yes\n" {
		t.Fatal(got)
	}
	configTestNoResiduals(t, a, path)
}
func TestConfigFileSupplementaryGroupNeedsNoSudo(t *testing.T) {
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	gid := -1
	for _, g := range groups {
		if g != os.Getegid() {
			gid = g
			break
		}
	}
	if gid < 0 {
		t.Skip("no supplementary group")
	}
	a := engineApp(t)
	path, _, _ := configTestFile(t, a)
	if err = os.Chown(path, os.Geteuid(), gid); err != nil {
		t.Fatal(err)
	}
	meta, err := configFileMetadata(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := a.BackupFile(path, "codex-proxy", "supplementary")
	if err != nil {
		t.Fatal(err)
	}
	if note, err := configPermissionNote(path, meta); err != nil || note != "" {
		t.Fatalf("unneeded sudo: %s %v", note, err)
	}
	a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) {
		return nil, errors.New("unexpected sudo")
	}
	if err = a.replaceConfigFile(path, []byte("changed"), meta, b.Hash, b.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := configFileMetadata(path)
	if got.GID != uint32(gid) {
		t.Fatal("supplementary group lost")
	}
	configTestNoResiduals(t, a, path)
}
func TestConfigFileSudoPreservesForeignGroupAndOwner(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		mode        os.FileMode
	}{{"foreign-group", fmt.Sprintf("%d:0", os.Geteuid()), 0640}, {"foreign-owner", "0:0", 0644}} {
		t.Run(tc.name, func(t *testing.T) {
			a := engineApp(t)
			a.RunCommand = nil
			path, _, _ := configTestFile(t, a)
			configTestSudo(t, "/usr/bin/chown", "--", tc.owner, path)
			configTestSudo(t, "/usr/bin/chmod", "--", fmt.Sprintf("%04o", tc.mode), path)
			meta, err := configFileMetadata(path)
			if err != nil {
				t.Fatal(err)
			}
			b, err := a.BackupFile(path, "codex-proxy", "sudo-test")
			if err != nil {
				t.Fatal(err)
			}
			note, err := configPermissionNote(path, meta)
			if err != nil || !strings.Contains(note, "sudo -n") || !strings.Contains(note, "gid=0") {
				t.Fatalf("missing explicit preview: %s %v", note, err)
			}
			if err = a.replaceConfigFile(path, []byte("changed"), meta, b.Hash, b.ID); err != nil {
				t.Fatal(err)
			}
			got, err := configFileMetadata(path)
			if err != nil || *got != *meta {
				t.Fatalf("ownership lost %#v %v", got, err)
			}
			if err = a.RestoreBackup(b.ID); err != nil {
				t.Fatal(err)
			}
			got, err = configFileMetadata(path)
			if err != nil || *got != *meta || engineRead(t, path) != "ORIGINAL=yes\n" {
				t.Fatalf("restore lost ownership %#v %v", got, err)
			}
			configTestNoResiduals(t, a, path)
		})
	}
}
func TestConfigFileSudoWritesAndRemovesInNonWritableParent(t *testing.T) {
	a := engineApp(t)
	a.RunCommand = nil
	native, err := os.MkdirTemp("/dev/shm", "codex-bg-config-permission-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(native) })
	a.P.Home = native
	path, meta, b := configTestFile(t, a)
	dir := filepath.Dir(path)
	configTestSudo(t, "/usr/bin/chown", "--", "0:0", dir)
	configTestSudo(t, "/usr/bin/chmod", "--", "0755", dir)
	t.Cleanup(func() {
		configTestSudo(t, "/usr/bin/chown", "--", fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid()), dir)
		_ = os.Chmod(dir, 0700)
	})
	if err := a.replaceConfigFile(path, []byte("changed"), meta, b.Hash, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.removeConfigFile(path, HashBytes([]byte("changed")), meta); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("file remains")
	}
	if err := a.replaceConfigFile(path, []byte("ORIGINAL=yes\n"), meta, "", b.ID); err != nil {
		t.Fatal(err)
	}
	configTestNoResiduals(t, a, path)
}
func TestConfigFileDeclinedSudoDoesNotChangeOriginal(t *testing.T) {
	a := engineApp(t)
	path, _, _ := configTestFile(t, a)
	configTestSudo(t, "/usr/bin/chown", "--", fmt.Sprintf("%d:0", os.Geteuid()), path)
	meta, err := configFileMetadata(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := a.BackupFile(path, "codex-proxy", "denied")
	if err != nil {
		t.Fatal(err)
	}
	a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) {
		return nil, errors.New("sudo denied")
	}
	if err = a.replaceConfigFile(path, []byte("bad"), meta, b.Hash, b.ID); err == nil {
		t.Fatal("sudo denial ignored")
	}
	if engineRead(t, path) != "ORIGINAL=yes\n" {
		t.Fatal("original changed")
	}
	configTestNoResiduals(t, a, path)
}
func TestConfigFileRejectsLinksSpecialBitsAndUnwritableMissingParent(t *testing.T) {
	a := engineApp(t)
	path, _, _ := configTestFile(t, a)
	hard := filepath.Join(filepath.Dir(path), "hard")
	if err := os.Link(path, hard); err != nil {
		t.Fatal(err)
	}
	if _, err := configFileMetadata(path); err == nil {
		t.Fatal("hard links accepted")
	}
	if err := os.Remove(hard); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(path), "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := configFileMetadata(link); err == nil {
		t.Fatal("symlink accepted")
	}
	for _, special := range []os.FileMode{os.ModeSetuid, os.ModeSetgid, os.ModeSticky} {
		if err := os.Chmod(path, 0640|special); err != nil {
			t.Fatal(err)
		}
		if _, err := configFileMetadata(path); err == nil {
			t.Fatal("special permissions accepted")
		}
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		_ = syscall.Removexattr(filepath.Dir(path), "system.posix_acl_access")
		if err := os.Chmod(filepath.Dir(path), 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0700) })
		if syscall.Access(filepath.Dir(path), 2) == nil {
			native, err := os.MkdirTemp("/dev/shm", "codex-bg-config-permission-")
			if err != nil {
				t.Skip(err)
			}
			t.Cleanup(func() { _ = os.Chmod(native, 0700); _ = os.RemoveAll(native) })
			if err = os.Chmod(native, 0500); err != nil {
				t.Fatal(err)
			}
			path = filepath.Join(native, "existing")
		}
		if _, err := configPermissionNote(filepath.Join(filepath.Dir(path), "missing", "file"), nil); err == nil {
			t.Fatal("unwritable missing parent accepted")
		}
	}
}
func TestConfigFileCreatesOnlyTransactionRegisteredFiles(t *testing.T) {
	a := engineApp(t)
	path := filepath.Join(a.P.Home, "config", "settings.json")
	data := []byte("{}\n")
	if err := a.replaceConfigFile(path, data, nil, "", ""); err == nil {
		t.Fatal("unregistered file accepted")
	}
	tx, err := a.begin("codex-proxy-configure")
	if err != nil {
		t.Fatal(err)
	}
	tx.Resources = []TxResource{{Path: path, Created: true, Hash: HashBytes(data)}}
	if err = a.saveTx(tx); err != nil {
		t.Fatal(err)
	}
	if err = a.replaceConfigFile(path, data, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	meta, err := configFileMetadata(path)
	if err != nil || meta.Mode != 0600 || meta.UID != uint32(os.Geteuid()) || meta.AccessACL != "" {
		t.Fatalf("unsafe new file %#v %v", meta, err)
	}
	configTestNoResiduals(t, a, path)
}
func TestConfigFileCleanupVerifiesBackupAndInode(t *testing.T) {
	a := engineApp(t)
	path, meta, b := configTestFile(t, a)
	id := ID()
	r := configReplacement{ID: id, Target: path, Temporary: filepath.Join(filepath.Dir(path), ".codex-bg-config-"+id), Source: filepath.Join(a.maintenanceRoot(), "tmp", "config-source-"+id), Hash: HashBytes([]byte("new")), PreviousHash: b.Hash, BackupID: b.ID, Metadata: *meta}
	engineFile(t, r.Temporary, "partial")
	info, _ := os.Lstat(r.Temporary)
	st := info.Sys().(*syscall.Stat_t)
	r.Identity = &configFileIdentity{Device: uint64(st.Dev), Inode: st.Ino}
	if err := os.WriteFile(r.Source, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.Source); err == nil {
		if err = os.Chmod(r.Source, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.saveConfigReplacement(r); err != nil {
		t.Fatal(err)
	}
	if err := a.cleanupConfigReplacements(); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, path) != "ORIGINAL=yes\n" {
		t.Fatal("cleanup changed target")
	}
	configTestNoResiduals(t, a, path)
	engineFile(t, r.Temporary, "foreign")
	r.Identity = &configFileIdentity{Device: 0, Inode: 0}
	if _, err := os.Stat(r.Source); err == nil {
		if err = os.Chmod(r.Source, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.saveConfigReplacement(r); err != nil {
		t.Fatal(err)
	}
	if err := a.cleanupConfigReplacements(); err == nil {
		t.Fatal("foreign inode removed")
	}
	if engineRead(t, r.Temporary) != "foreign" {
		t.Fatal("foreign temp modified")
	}
}
func TestConfigFileCleanupRejectsForgedBackupTarget(t *testing.T) {
	a := engineApp(t)
	path, meta, b := configTestFile(t, a)
	id := ID()
	target := filepath.Join(filepath.Dir(path), "other")
	r := configReplacement{ID: id, Target: target, Temporary: filepath.Join(filepath.Dir(target), ".codex-bg-config-"+id), Source: filepath.Join(a.maintenanceRoot(), "tmp", "config-source-"+id), Hash: HashBytes([]byte("original")), PreviousHash: b.Hash, BackupID: b.ID, Metadata: *meta}
	engineFile(t, r.Temporary, "keep")
	if _, err := os.Stat(r.Source); err == nil {
		if err = os.Chmod(r.Source, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.saveConfigReplacement(r); err != nil {
		t.Fatal(err)
	}
	if err := a.cleanupConfigReplacements(); err == nil {
		t.Fatal("forged association accepted")
	}
	if engineRead(t, r.Temporary) != "keep" {
		t.Fatal("forged cleanup deleted file")
	}
}

func TestConfigFileCleanupHandlesInterruptedCreationBeforeIdentitySave(t *testing.T) {
	for _, partial := range []string{"", "part"} {
		t.Run(fmt.Sprintf("size-%d", len(partial)), func(t *testing.T) {
			a := engineApp(t)
			path, meta, b := configTestFile(t, a)
			id := ID()
			r := configReplacement{ID: id, Target: path, Temporary: filepath.Join(filepath.Dir(path), ".codex-bg-config-"+id), Source: filepath.Join(a.maintenanceRoot(), "tmp", "config-source-"+id), Hash: HashBytes([]byte("complete content")), PreviousHash: b.Hash, BackupID: b.ID, Metadata: *meta}
			engineFile(t, r.Temporary, partial)
			if err := os.Chmod(r.Temporary, 0600); err != nil {
				t.Fatal(err)
			}
			engineFile(t, r.Source, partial)
			if err := os.Chmod(r.Source, 0700); err != nil {
				t.Fatal(err)
			}
			if err := a.saveConfigReplacement(r); err != nil {
				t.Fatal(err)
			}
			if err := a.cleanupConfigReplacements(); err != nil {
				t.Fatal(err)
			}
			configTestNoResiduals(t, a, path)
			if engineRead(t, path) != "ORIGINAL=yes\n" {
				t.Fatal("cleanup changed target")
			}
		})
	}
}
func TestConfigFileCleanupRejectsUnsafeRecoveryRecords(t *testing.T) {
	for _, kind := range []string{"fifo", "symlink", "writable"} {
		t.Run(kind, func(t *testing.T) {
			a := engineApp(t)
			path, meta, b := configTestFile(t, a)
			id := ID()
			r := configReplacement{ID: id, Target: path, Temporary: filepath.Join(filepath.Dir(path), ".codex-bg-config-"+id), Source: filepath.Join(a.maintenanceRoot(), "tmp", "config-source-"+id), Hash: HashBytes([]byte("new")), PreviousHash: b.Hash, BackupID: b.ID, Metadata: *meta}
			engineFile(t, r.Temporary, "keep")
			if err := a.saveConfigReplacement(r); err != nil {
				t.Fatal(err)
			}
			record := filepath.Join(a.maintenanceRoot(), "transactions", "config-replacements", id+".json")
			switch kind {
			case "fifo":
				if err := os.Remove(record); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Mkfifo(record, 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Remove(record); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, record); err != nil {
					t.Fatal(err)
				}
			case "writable":
				if err := os.Chmod(record, 0666); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.cleanupConfigReplacements(); err == nil {
				t.Fatal("unsafe record accepted")
			}
			if engineRead(t, r.Temporary) != "keep" {
				t.Fatal("untrusted cleanup deleted file")
			}
		})
	}
}

func TestConfigFilePreservesExtendedACLOnNativeFilesystem(t *testing.T) {
	a := engineApp(t)
	native, err := os.MkdirTemp("/dev/shm", "codex-bg-config-acl-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(native) })
	a.P.Home = native
	path, _, _ := configTestFile(t, a)
	// Linux ACL v2: owner rw, named uid 12345 r, owning group r, mask r, other none.
	acl := []byte{2, 0, 0, 0, 1, 0, 6, 0, 255, 255, 255, 255, 2, 0, 4, 0, 57, 48, 0, 0, 4, 0, 4, 0, 255, 255, 255, 255, 16, 0, 4, 0, 255, 255, 255, 255, 32, 0, 0, 0, 255, 255, 255, 255}
	if err = syscall.Setxattr(path, "system.posix_acl_access", acl, 0); errors.Is(err, syscall.ENOTSUP) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
	meta, err := configFileMetadata(path)
	if err != nil || meta.AccessACL == "" {
		t.Fatalf("missing ACL: %#v %v", meta, err)
	}
	b, err := a.BackupFile(path, "codex-proxy", "acl")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.replaceConfigFile(path, []byte("changed"), meta, b.Hash, b.ID); err != nil {
		t.Fatal(err)
	}
	got, err := configFileMetadata(path)
	if err != nil || *got != *meta {
		t.Fatalf("ACL or mode lost: %#v %#v %v", meta, got, err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err = a.RestoreBackup(b.ID); err != nil {
		t.Fatal(err)
	}
	got, err = configFileMetadata(path)
	if err != nil || *got != *meta {
		t.Fatalf("backup restore lost ACL: %#v %v", got, err)
	}
	configTestNoResiduals(t, a, path)
}
func TestConfigFileExternalPermissionChangePreventsReplacement(t *testing.T) {
	a := engineApp(t)
	path, _, _ := configTestFile(t, a)
	configTestSudo(t, "/usr/bin/chown", "--", fmt.Sprintf("%d:0", os.Geteuid()), path)
	meta, err := configFileMetadata(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := a.BackupFile(path, "codex-proxy", "conflict")
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	a.RunCommand = func(ctx context.Context, name string, args, env []string) ([]byte, error) {
		if !changed {
			changed = true
			if err := os.Chmod(path, 0644); err != nil {
				return nil, err
			}
		}
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = env
		return cmd.CombinedOutput()
	}
	if err = a.replaceConfigFile(path, []byte("new"), meta, b.Hash, b.ID); err == nil {
		t.Fatal("external permission change ignored")
	}
	if engineRead(t, path) != "ORIGINAL=yes\n" {
		t.Fatal("original overwritten after conflict")
	}
	configTestNoResiduals(t, a, path)
}
