package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func backupContent(root, id string) string {
	return filepath.Join(root, "backups", id, "content")
}

func (a *App) validBackupContent(id, path string) bool {
	if !validID(id) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	return path == backupContent(a.maintenanceRoot(), id) || path == backupContent(a.P.Data, id)
}

func writeBackupMetadata(root string, b Backup) error {
	if !validID(b.ID) {
		return errors.New("无效备份ID")
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWrite(filepath.Join(root, "backups", b.ID, "backup.json"), raw, 0600)
}

// saveBackupAt keeps required originals with the installed program. Archiving is
// best effort: missing optional storage must never prevent an entry update or
// detach. The durable metadata is updated before the last local copy is removed.
func (a *App) saveBackupAt(root string, b Backup) error {
	if !validID(b.ID) || !a.validBackupContent(b.ID, b.DataPath) {
		return errors.New("备份目录记录无效")
	}
	optionalSource := b.DataPath == backupContent(a.P.Data, b.ID) && !a.backupReferenced(b)
	if err := checkParents(b.DataPath); err != nil && !optionalSource {
		return err
	}
	source := b.DataPath
	if !b.Deleted && a.backupReferenced(b) {
		dst := backupContent(root, b.ID)
		if source != dst {
			if err := copyVerifiedBackup(source, dst, b.Hash); err != nil {
				return err
			}
			b.DataPath = dst
		}
		return writeBackupMetadata(root, b)
	}
	if !b.Deleted {
		dst := backupContent(a.P.Data, b.ID)
		if source != dst {
			b.DataPath = dst
			if !a.artifactsAvailable() || copyVerifiedBackup(source, dst, b.Hash) != nil {
				b.Deleted = true
			}
		} else if _, err := os.Stat(source); errors.Is(err, os.ErrNotExist) {
			b.Deleted = true
		} else if err != nil {
			return err
		}
	}
	if err := writeBackupMetadata(root, b); err != nil {
		return err
	}
	if source != b.DataPath && source == backupContent(root, b.ID) {
		// Losing optional archives is acceptable after a restore completes;
		// retaining unused originals indefinitely would turn them into leftovers.
		if err := os.Remove(source); err != nil && !errors.Is(err, os.ErrNotExist) {
			a.event("backup_archive_cleanup_failed", b.ID)
		}
	}
	return nil
}

// promoteBackup makes an archive needed by a new operation independent from
// disposable installer data. It verifies bytes before writing metadata.
func (a *App) promoteBackup(b Backup) (Backup, error) {
	if b.Deleted {
		return b, errors.New("备份已删除，恢复材料缺失")
	}
	if !a.validBackupContent(b.ID, b.DataPath) {
		return b, errors.New("备份目录记录无效")
	}
	if err := checkParents(b.DataPath); err != nil {
		return b, err
	}
	info, err := os.Lstat(b.DataPath)
	if err != nil {
		return b, err
	}
	if !info.Mode().IsRegular() {
		return b, errors.New("备份内容不是普通文件")
	}
	if got, err := Hash(b.DataPath); err != nil || got != b.Hash || b.Hash == "" {
		return b, fmt.Errorf("备份 %s 校验失败", b.ID)
	}
	canonical := backupContent(a.maintenanceRoot(), b.ID)
	if b.DataPath != canonical {
		if err := copyVerifiedBackup(b.DataPath, canonical, b.Hash); err != nil {
			return b, fmt.Errorf("无法提升备份 %s: %w", b.ID, err)
		}
		b.DataPath = canonical
	}
	if err := writeBackupMetadata(a.maintenanceRoot(), b); err != nil {
		return b, err
	}
	return b, nil
}

// preflightRollbackBackups validates and promotes every backup that recovery
// may use. Call while the operation lock is held, before changing runtime intent.
func (a *App) preflightRollbackBackups(t *Transaction) error {
	ids := map[string]bool{}
	for _, r := range t.Resources {
		if r.BackupID != "" {
			ids[r.BackupID] = true
		} else if !r.Created {
			return fmt.Errorf("回退资源 %s 缺少恢复备份", r.Path)
		}
	}
	previousBindings := map[string]bool{}
	for _, b := range t.Previous.Bindings {
		previousBindings[b.ID] = true
		if !validID(b.BackupID) {
			return fmt.Errorf("回退扩展 %s 缺少恢复备份", b.Entry)
		}
		ids[b.BackupID] = true
	}
	// recoverLocked also detaches bindings created after the historical state.
	for _, b := range a.S.Bindings {
		if !previousBindings[b.ID] {
			if !validID(b.BackupID) {
				return fmt.Errorf("当前扩展 %s 缺少恢复备份", b.Entry)
			}
			ids[b.BackupID] = true
		}
	}
	for _, c := range t.Previous.Components {
		if c == nil {
			continue
		}
		for _, id := range c.Backups {
			ids[id] = true
		}
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	backups := make([]Backup, 0, len(ordered))
	// Validate the entire recovery set before moving any archive, and before
	// the caller creates a transaction or enters runtime maintenance mode.
	for _, id := range ordered {
		if err := a.VerifyBackup(id); err != nil {
			return fmt.Errorf("回退所需备份 %s 不可用: %w", id, err)
		}
		b, err := a.ReadBackup(id)
		if err != nil {
			return err
		}
		backups = append(backups, b)
	}
	for _, b := range backups {
		if _, err := a.promoteBackup(b); err != nil {
			return err
		}
	}
	return nil
}

func copyVerifiedBackup(source, target, want string) error {
	if want == "" {
		return errors.New("备份缺少校验值")
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("备份内容不是普通文件")
	}
	if err = checkParents(source); err != nil {
		return err
	}
	if err = copyFile(source, target, 0600); err != nil {
		return err
	}
	got, err := Hash(target)
	if err != nil || got != want {
		_ = os.Remove(target)
		return errors.New("备份复制后校验失败")
	}
	return nil
}

func stateReferencesBackup(s State, id string) bool {
	for _, bind := range s.Bindings {
		if bind.BackupID == id {
			return true
		}
	}
	for _, c := range s.Components {
		if c == nil {
			continue
		}
		for _, backupID := range c.Backups {
			if backupID == id {
				return true
			}
		}
	}
	return false
}

func transactionReferencesBackup(t Transaction, id string) bool {
	if stateReferencesBackup(t.Previous, id) {
		return true
	}
	for _, r := range t.Resources {
		if r.BackupID == id {
			return true
		}
	}
	return false
}

func (a *App) transactionReferencesBackup(id string) bool {
	raw, err := os.ReadFile(filepath.Join(a.maintenanceRoot(), "transactions", "active.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	var t Transaction
	if err != nil || json.Unmarshal(raw, &t) != nil {
		return true // An unreadable transaction must not release originals.
	}
	return transactionReferencesBackup(t, id)
}

// Call only with the operation lock held, after state/transaction references
// have been durably removed. This also catches interrupted archive operations.
func (a *App) archiveUnusedBackups() error {
	items, err := a.Backups()
	if err != nil {
		return err
	}
	for _, b := range items {
		if a.backupReferenced(b) {
			continue
		}
		installedCopy := backupContent(a.maintenanceRoot(), b.ID)
		if !b.Deleted && b.DataPath == installedCopy {
			if err = a.SaveBackup(b); err != nil {
				return err
			}
		} else if b.DataPath != installedCopy {
			// Finish a previously interrupted archive only when the remaining
			// installed copy still matches its registered checksum.
			if got, err := Hash(installedCopy); err == nil && got == b.Hash {
				if err = os.Remove(installedCopy); err != nil && !errors.Is(err, os.ErrNotExist) {
					a.event("backup_archive_cleanup_failed", b.ID)
				}
			}
		}
	}
	return nil
}

func (a *App) runtimeUsesPath(path string) bool {
	paths := []string{a.P.Binary(), a.S.Codex.Path, a.S.CodexHome, a.P.Socket}
	for _, f := range a.S.Files {
		paths = append(paths, f.Path)
	}
	for _, c := range a.S.Components {
		if c == nil {
			continue
		}
		paths = append(paths, c.Path)
		for _, f := range c.Files {
			paths = append(paths, f.Path)
		}
		for _, v := range c.Options {
			if filepath.IsAbs(v) {
				paths = append(paths, v)
			}
		}
	}
	for _, p := range paths {
		if !filepath.IsAbs(p) {
			continue
		}
		if Within(path, p) {
			return true
		}
		if resolved, err := filepath.EvalSymlinks(p); err == nil && Within(path, resolved) {
			return true
		}
	}
	return false
}

func (a *App) relinkArtifacts(target string) error {
	if target == "" || strings.ContainsAny(target, "\x00\r\n") {
		return errors.New("请指定已存在的安装器目录")
	}
	root, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	if root == "/" {
		return errors.New("不能使用根目录")
	}
	if err = checkParents(root); err != nil {
		return err
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return errors.New("目标安装器目录不存在")
	}
	data := filepath.Join(root, "installer-data")
	if data == a.P.Data {
		return a.ensureArtifacts()
	}
	if err = checkParents(data); err != nil {
		return err
	}
	backups, err := a.Backups()
	if err != nil {
		return err
	}
	var histories []Backup
	for _, b := range backups {
		if b.DataPath != backupContent(a.P.Data, b.ID) {
			continue // Required originals remain installed and never move.
		}
		if a.backupReferenced(b) {
			return fmt.Errorf("备份 %s 仍用于运行恢复，不能把它作为历史资料移动", b.ID)
		}
		// ReadBackup marks physically absent archives as missing for display. A
		// complete directory move may make them available at the new location;
		// only a persisted deletion tombstone forbids restoring that availability.
		raw, err := os.ReadFile(a.backupMeta(b.ID))
		if err != nil {
			return err
		}
		var stored Backup
		if err = json.Unmarshal(raw, &stored); err != nil {
			return err
		}
		b.Deleted = stored.Deleted
		histories = append(histories, b)
	}
	oldPaths, oldInstaller := a.P, a.S.Installer
	a.P.Data = data
	a.P.Installer = root
	a.S.Installer = root
	if err = a.ensureArtifacts(); err != nil {
		a.P, a.S.Installer = oldPaths, oldInstaller
		return err
	}
	// First make historical records independent of both optional directories.
	// An interruption can lose archive availability, but can never leave a
	// metadata path which prevents the core's future backup scans from working.
	for _, b := range histories {
		tombstone := b
		tombstone.DataPath = backupContent(a.maintenanceRoot(), b.ID)
		tombstone.Deleted = true
		if err = writeBackupMetadata(a.maintenanceRoot(), tombstone); err != nil {
			a.P, a.S.Installer = oldPaths, oldInstaller
			for _, old := range histories {
				_ = writeBackupMetadata(a.maintenanceRoot(), old)
			}
			return err
		}
	}
	if err = a.Save(); err != nil {
		a.P, a.S.Installer = oldPaths, oldInstaller
		for _, old := range histories {
			_ = writeBackupMetadata(a.maintenanceRoot(), old)
		}
		return err
	}
	for _, b := range histories {
		b.DataPath = backupContent(data, b.ID)
		if !b.Deleted {
			if got, err := Hash(b.DataPath); err != nil || got != b.Hash {
				b.Deleted = true
			}
		}
		if err = writeBackupMetadata(a.maintenanceRoot(), b); err != nil {
			return err
		}
	}
	fmt.Fprintln(a.Out, "日志与历史资料目录已重新关联；运行维护资料仍保留在已安装程序的数据目录。")
	return a.archiveUnusedBackups()
}
