package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// Backup conversion preserves the old deployment's originals until the new
// runtime has been verified. TargetMetadata retains the exact previous bytes.
type layoutUpgradeBackup struct {
	Root                 string
	Backup               Backup
	SourceContent        string
	RawMetadata          []byte
	TargetMetadata       []byte
	TargetMetadataExists bool
	TargetContentExists  bool
	Missing              bool
}

func layoutBackupFile(path string) ([]byte, bool, error) {
	if err := checkParents(path); err != nil {
		return nil, false, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("布局升级资料不是普通文件: %s", path)
	}
	raw, err := os.ReadFile(path)
	return raw, true, err
}

func layoutBackupContentExists(path, hash string) (bool, error) {
	if err := checkParents(path); err != nil {
		return false, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("布局升级备份内容不是普通文件: %s", path)
	}
	if got, err := Hash(path); err != nil || hash == "" || got != hash {
		return false, fmt.Errorf("布局升级备份校验失败: %s", path)
	}
	return true, nil
}

func (a *App) layoutBackupValue(record layoutUpgradeBackup) Backup {
	b := record.Backup
	b.DataPath = backupContent(a.P.Data, b.ID)
	b.Deleted = b.Deleted || record.Missing
	return b
}

func (a *App) planLayoutBackups(oldRoot string) ([]layoutUpgradeBackup, error) {
	if oldRoot != a.P.Data && oldRoot != filepath.Join(a.P.Runtime, "maintenance") {
		return nil, errors.New("旧布局维护目录不属于此部署")
	}
	roots := []string{oldRoot}
	if oldRoot != a.P.Data {
		roots = append(roots, a.P.Data)
	}
	byID := make(map[string]layoutUpgradeBackup)
	for _, root := range roots {
		ids, err := backupDirectories(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			raw, exists, err := layoutBackupFile(backupMetadata(root, id))
			if err != nil {
				return nil, err
			}
			if !exists {
				continue // A directory without a registered record is not ours to move.
			}
			var b Backup
			if err = json.Unmarshal(raw, &b); err != nil || b.ID != id {
				return nil, fmt.Errorf("旧布局备份记录无效: %s", backupMetadata(root, id))
			}
			if b.DataPath != backupContent(oldRoot, id) && b.DataPath != backupContent(a.P.Data, id) {
				return nil, fmt.Errorf("旧布局备份路径不属于已登记目录: %s", id)
			}
			contentExists, err := layoutBackupContentExists(b.DataPath, b.Hash)
			if err != nil {
				return nil, err
			}
			targetExists, err := layoutBackupContentExists(backupContent(a.P.Data, id), b.Hash)
			if err != nil {
				return nil, err
			}
			localExists, err := layoutBackupContentExists(backupContent(root, id), b.Hash)
			if err != nil {
				return nil, err
			}
			targetRaw, targetMeta, err := layoutBackupFile(backupMetadata(a.P.Data, id))
			if err != nil {
				return nil, err
			}
			record := layoutUpgradeBackup{Root: root, Backup: b, RawMetadata: raw, TargetMetadata: targetRaw,
				TargetMetadataExists: targetMeta, TargetContentExists: targetExists, Missing: !contentExists && !targetExists && !localExists}
			switch {
			case contentExists:
				record.SourceContent = b.DataPath
			case targetExists:
				record.SourceContent = backupContent(a.P.Data, id)
			case localExists:
				record.SourceContent = backupContent(root, id)
			}
			if previous, exists := byID[id]; exists {
				if !reflect.DeepEqual(a.layoutBackupValue(previous), a.layoutBackupValue(record)) {
					return nil, fmt.Errorf("旧布局与安装器的同名备份记录冲突: %s", id)
				}
				continue
			}
			byID[id] = record
		}
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	result := make([]layoutUpgradeBackup, 0, len(ids))
	for _, id := range ids {
		result = append(result, byID[id])
	}
	return result, nil
}

func layoutBackupMetadataBytes(b Backup) ([]byte, error) {
	return json.MarshalIndent(b, "", "  ")
}

func copyLayoutBackup(source, target, hash string) error {
	if exists, err := layoutBackupContentExists(source, hash); err != nil {
		return err
	} else if !exists {
		return fmt.Errorf("准备期间旧备份已消失: %s", source)
	}
	if err := copyFile(source, target, 0600); err != nil {
		return err
	}
	if exists, err := layoutBackupContentExists(target, hash); err != nil {
		return err
	} else if !exists {
		return fmt.Errorf("布局升级备份副本缺失: %s", target)
	}
	return nil
}

func (a *App) importLayoutBackups(t *Transaction) error {
	if t.LayoutUpgrade == nil {
		return nil
	}
	for _, record := range t.LayoutUpgrade.Backups {
		b := a.layoutBackupValue(record)
		if !b.Deleted || record.SourceContent != "" {
			exists, err := layoutBackupContentExists(b.DataPath, b.Hash)
			if err != nil {
				return err
			}
			if !exists {
				if err = copyLayoutBackup(record.SourceContent, b.DataPath, b.Hash); err != nil {
					return err
				}
			}
		}
		raw, err := layoutBackupMetadataBytes(b)
		if err != nil {
			return err
		}
		current, exists, err := layoutBackupFile(backupMetadata(a.P.Data, b.ID))
		if err != nil {
			return err
		}
		if exists && !bytes.Equal(current, record.TargetMetadata) && !bytes.Equal(current, raw) {
			return fmt.Errorf("准备期间安装器备份记录已变化: %s", b.ID)
		}
		if record.TargetMetadataExists && exists {
			var previous Backup
			if json.Unmarshal(record.TargetMetadata, &previous) == nil && reflect.DeepEqual(previous, b) {
				continue // Keep existing canonical metadata byte-for-byte.
			}
		}
		if err = AtomicWrite(backupMetadata(a.P.Data, b.ID), raw, 0600); err != nil {
			return err
		}
	}
	// Only current component/proxy dependencies need a durable missing flag.
	// Public extension originals cease to be recovery dependencies in this layout.
	dependencies := make(map[string]bool)
	for _, component := range a.S.Components {
		if component == nil {
			continue
		}
		for _, id := range component.Backups {
			dependencies[id] = true
		}
	}
	if a.S.CodexProxy != nil {
		for _, file := range a.S.CodexProxy.Files {
			if file.BackupID != "" {
				dependencies[file.BackupID] = true
			}
		}
	}
	a.S.RecoveryMissing = nil
	for id := range dependencies {
		if err := a.VerifyBackup(id); err != nil {
			a.S.RecoveryMissing = append(a.S.RecoveryMissing, id)
		}
	}
	sort.Strings(a.S.RecoveryMissing)
	return nil
}

func (a *App) restoreLayoutBackups(t *Transaction) error {
	if t.LayoutUpgrade == nil {
		return nil
	}
	for _, record := range t.LayoutUpgrade.Backups {
		if !record.TargetMetadataExists {
			continue
		}
		path := backupMetadata(a.P.Data, record.Backup.ID)
		current, exists, err := layoutBackupFile(path)
		if err != nil {
			return err
		}
		written, err := layoutBackupMetadataBytes(a.layoutBackupValue(record))
		if err != nil {
			return err
		}
		if exists && bytes.Equal(current, written) && !bytes.Equal(current, record.TargetMetadata) {
			if err = AtomicWrite(path, record.TargetMetadata, 0600); err != nil {
				return err
			}
		}
	}
	// Verified copies may have been adopted by the old watcher after an
	// interrupted preparation. Keep those disposable archives on failure.
	return nil
}

func (a *App) finishLayoutBackups(t *Transaction) error {
	if t.LayoutUpgrade == nil {
		return nil
	}
	gate, err := a.readRuntimeMaintenance()
	if err != nil {
		return err
	}
	if gate == nil || !gate.Completed || gate.ID != t.ID {
		return errors.New("布局升级尚未完成，保留旧备份原件")
	}
	for _, record := range t.LayoutUpgrade.Backups {
		b, err := a.ReadBackup(record.Backup.ID)
		if err != nil {
			return err
		}
		if !b.Deleted {
			if err = a.VerifyBackup(b.ID); err != nil {
				return err
			}
		}
		if strings.HasPrefix(b.Ref, "binding:") {
			b.Ref = ""
			if err = a.SaveBackup(b); err != nil {
				return err
			}
		}
		if record.Root == a.P.Data {
			continue
		}
		oldMeta := backupMetadata(record.Root, b.ID)
		raw, exists, err := layoutBackupFile(oldMeta)
		if err != nil {
			return err
		}
		if exists && !bytes.Equal(raw, record.RawMetadata) {
			return fmt.Errorf("旧备份记录在升级期间发生变化，保留原件: %s", b.ID)
		}
		oldContent := backupContent(record.Root, b.ID)
		contentExists, err := layoutBackupContentExists(oldContent, record.Backup.Hash)
		if err != nil {
			return err
		}
		if contentExists {
			// Never remove the last remaining bytes, even if the old record
			// was marked deleted or pointed at an already archived copy.
			if targetExists, err := layoutBackupContentExists(backupContent(a.P.Data, b.ID), record.Backup.Hash); err != nil || !targetExists {
				return fmt.Errorf("旧备份仍有原件而安装器副本不可用，保留: %s", b.ID)
			}
			if err = os.Remove(oldContent); err != nil {
				return err
			}
		}
		if exists {
			if err = os.Remove(oldMeta); err != nil {
				return err
			}
		}
		_ = os.Remove(filepath.Dir(oldMeta)) // Unknown files keep their directory.
	}
	oldRoot := t.LayoutUpgrade.OldRoot
	if oldRoot != a.P.Data && oldRoot != filepath.Join(a.P.Runtime, "maintenance") {
		return errors.New("旧布局维护目录不属于此部署")
	}
	marker := filepath.Join(oldRoot, "directory-id")
	raw, exists, err := layoutBackupFile(marker)
	if err != nil {
		return err
	}
	if exists {
		var state struct {
			DataID string `json:"data_id"`
		}
		if err = json.Unmarshal(t.LayoutUpgrade.RawState, &state); err != nil {
			return err
		}
		if state.DataID != "" && strings.TrimSpace(string(raw)) == state.DataID {
			if err = os.Remove(marker); err != nil {
				return err
			}
		}
	}
	if oldRoot != a.P.Data {
		_ = os.Remove(filepath.Join(oldRoot, "backups"))
	}
	return nil
}
