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

func backupMetadata(root, id string) string {
	return filepath.Join(root, "backups", id, "backup.json")
}

func backupDirectoryReadable(root string) bool {
	path := filepath.Join(root, "backups")
	if checkParents(path) != nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func backupDirectories(root string) ([]string, error) {
	path := filepath.Join(root, "backups")
	if err := checkParents(path); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && validID(entry.Name()) {
			ids = append(ids, entry.Name())
		}
	}
	return ids, nil
}

func readBackupMetadata(root, id string) (Backup, error) {
	var b Backup
	if !validID(id) {
		return b, errors.New("无效备份ID")
	}
	path := backupMetadata(root, id)
	if err := checkParents(path); err != nil {
		return b, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return b, err
	}
	if !info.Mode().IsRegular() {
		return b, errors.New("备份记录不是普通文件")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	if err = json.Unmarshal(raw, &b); err != nil {
		return b, err
	}
	if b.ID != id {
		return b, errors.New("备份目录记录无效")
	}
	return b, nil
}

func (a *App) validBackupContent(id, path string) bool {
	if !validID(id) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	return path == backupContent(a.P.Data, id)
}

func writeBackupMetadata(root string, b Backup) error {
	if !validID(b.ID) {
		return errors.New("无效备份ID")
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWrite(backupMetadata(root, b.ID), raw, 0600)
}

// All recovery originals and their indexes belong to the installer. Never
// recreate a deleted archive as a side effect of background service upkeep.
func (a *App) saveBackupAt(root string, b Backup) error {
	if root != a.P.Data || !a.validBackupContent(b.ID, b.DataPath) {
		return errors.New("备份目录记录无效")
	}
	if !a.artifactsAvailable() {
		return errors.New("安装器资料目录不可用，无法保存备份索引")
	}
	if !b.Deleted {
		if err := checkParents(b.DataPath); err != nil {
			return err
		}
	}
	return writeBackupMetadata(root, b)
}

// Reusing a backup changes its reference, never its storage location.
func (a *App) promoteBackup(b Backup) (Backup, error) {
	if b.Deleted {
		return b, errors.New("备份已删除，恢复材料缺失")
	}
	if err := a.VerifyBackup(b.ID); err != nil {
		return b, err
	}
	return b, a.SaveBackup(b)
}

// preflightRollbackBackups validates every installer backup that recovery
// may use. Call while the operation lock is held, before changing runtime intent.
func (a *App) preflightRollbackBackups(t *Transaction) error {
	if err := a.restoreRollbackCodex(t.Previous.Codex.Path); err != nil {
		return err
	}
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
	}
	for _, b := range a.S.Bindings {
		if !previousBindings[b.ID] {
			if err := a.preflightDetachBinding(b); err != nil {
				return err
			}
		}
	}
	if t.Previous.CodexProxy != nil {
		for _, f := range t.Previous.CodexProxy.Files {
			if f.BackupID != "" {
				ids[f.BackupID] = true
			}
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
	// Validate the entire recovery set before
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

func stateReferencesBackup(s State, id string) bool {
	if s.CodexProxy != nil {
		for _, f := range s.CodexProxy.Files {
			if f.BackupID == id {
				return true
			}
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
	raw, err := os.ReadFile(a.transactionFile())
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	var t Transaction
	if err != nil || json.Unmarshal(raw, &t) != nil {
		return true // An unreadable transaction must not release originals.
	}
	return transactionReferencesBackup(t, id)
}

// Recovery degradation is meaningful only while the original is still needed.
// Keep uncertainty conservative: unreadable required records/transactions must
// not be mistaken for a completed release of their recovery materials.
func (a *App) recoveryBackupReferenced(id string) bool {
	if stateReferencesBackup(a.S, id) || a.transactionReferencesBackup(id) {
		return true
	}
	for _, root := range []string{a.P.Data} {
		if root == a.P.Data && !backupDirectoryReadable(root) {
			continue
		}
		b, err := readBackupMetadata(root, id)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err == nil && b.Ref != "" && !strings.HasPrefix(b.Ref, "rollback:") {
			return true
		}
	}
	return false
}

func (a *App) clearUnusedRecoveryMissing() error {
	if len(a.S.RecoveryMissing) == 0 {
		return nil
	}
	var keep []string
	for _, id := range a.S.RecoveryMissing {
		if a.recoveryBackupReferenced(id) {
			keep = appendUnique(keep, id)
		}
	}
	if len(keep) == len(a.S.RecoveryMissing) {
		return nil
	}
	previous := a.S.RecoveryMissing
	a.S.RecoveryMissing = keep
	if err := a.Save(); err != nil {
		a.S.RecoveryMissing = previous
		return err
	}
	return nil
}

// References are runtime metadata; backup files themselves never move out
// of installer-data when a reference is acquired or released.
func (a *App) archiveUnusedBackups() error {
	if a.RuntimeProcess {
		return nil
	}
	return a.clearUnusedRecoveryMissing()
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
		if err := a.ensureArtifacts(); err != nil {
			return err
		}
		return a.archiveUnusedBackups()
	}
	if err = checkParents(data); err != nil {
		return err
	}
	// Historical records are discovered from the selected directory itself.
	// A fresh target starts empty; a directory move keeps its complete archive.
	var histories []Backup
	ids, err := backupDirectories(data)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, id := range ids {
		b, err := readBackupMetadata(data, id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if b.DataPath != backupContent(a.P.Data, id) && b.DataPath != backupContent(data, id) {
			return fmt.Errorf("历史备份 %s 的路径不属于原绑定目录或目标目录", id)
		}
		b.DataPath = backupContent(data, id)
		if !b.Deleted {
			if err = checkParents(b.DataPath); err != nil {
				return err
			}
			info, statErr := os.Lstat(b.DataPath)
			if statErr != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("历史备份 %s 的内容缺失或不是普通文件", id)
			}
			if got, err := Hash(b.DataPath); err != nil || got != b.Hash || b.Hash == "" {
				return fmt.Errorf("历史备份 %s 校验失败", id)
			}
		}
		histories = append(histories, b)
	}
	// Finish old-format archive indexes before switching the optional root.
	// Required backups are promoted; unavailable pure history is discarded.
	if err = a.archiveUnusedBackups(); err != nil {
		return err
	}
	oldPaths, oldInstaller := a.P, a.S.Installer
	a.P.Data = data
	a.P.Installer = root
	a.S.Installer = root
	if err = a.ensureArtifacts(); err != nil {
		a.P, a.S.Installer = oldPaths, oldInstaller
		return err
	}
	for _, b := range histories {
		if err = writeBackupMetadata(data, b); err != nil {
			a.P, a.S.Installer = oldPaths, oldInstaller
			return err
		}
	}
	if err = a.Save(); err != nil {
		a.P, a.S.Installer = oldPaths, oldInstaller
		return err
	}
	fmt.Fprintln(a.Out, "安装器资料目录已重新关联；后台运行数据和日志仍保留在已安装程序的数据目录。")
	return a.archiveUnusedBackups()
}
