package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (a *App) backupMeta(id string) string {
	return backupMetadata(a.P.Data, id)
}
func validID(id string) bool {
	if id == "" {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'f' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
func (a *App) SaveBackup(b Backup) error {
	return a.saveBackupAt(a.P.Data, b)
}

// Backup records exist only in installer-data. Runtime state may retain a
// dependency ID, but never an index capable of resurrecting deleted history.
func (a *App) ReadBackup(id string) (Backup, error) {
	b, err := readBackupMetadata(a.P.Data, id)
	if err != nil {
		return b, err
	}
	if !a.validBackupContent(id, b.DataPath) {
		return b, errors.New("备份路径不属于已绑定的安装器资料目录")
	}
	if err := checkParents(b.DataPath); err != nil {
		return b, err
	}
	info, err := os.Lstat(b.DataPath)
	if errors.Is(err, os.ErrNotExist) {
		b.Deleted = true
	} else if err != nil {
		return b, err
	} else if !info.Mode().IsRegular() {
		return b, errors.New("备份内容不是普通文件")
	}
	return b, nil
}
func (a *App) Backups() ([]Backup, error) {
	ids, err := backupDirectories(a.P.Data)
	if errors.Is(err, os.ErrNotExist) {
		return []Backup{}, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	out := []Backup{}
	for _, id := range ids {
		b, err := a.ReadBackup(id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, err
		}
		out = append(out, b)
	}
	return out, nil
}
func (a *App) BackupFile(path, kind, ref string) (Backup, error) {
	var b Backup
	if a.RuntimeProcess {
		return b, errors.New("后台不创建安装器恢复备份")
	}
	if e := a.EnsureData(); e != nil {
		return b, e
	}
	info, e := os.Lstat(path)
	if e != nil {
		return b, e
	}
	if !info.Mode().IsRegular() {
		return b, fmt.Errorf("备份只接受普通文件: %s", path)
	}
	var configMetadata *ConfigFileMetadata
	if kind == "codex-proxy" {
		configMetadata, e = configFileMetadata(path)
		if e != nil {
			return b, e
		}
		if configMetadata == nil {
			return b, fmt.Errorf("备份期间配置文件已消失: %s", path)
		}
	}
	h, e := Hash(path)
	if e != nil {
		return b, e
	}
	items, e := a.Backups()
	if e != nil {
		return b, e
	}
	for _, old := range items {
		if !old.Deleted && old.Original == path && old.Hash == h && old.Kind == kind && old.Mode == uint32(info.Mode().Perm()) && configMetadataEqual(old.ConfigMetadata, configMetadata) &&
			(old.Ref == ref || old.Ref == "" && !a.backupReferenced(old)) {
			if got, e := Hash(old.DataPath); e == nil && got == h {
				// Reuse verified recovery bytes in the same installer directory.
				old.Ref = ref
				return a.promoteBackup(old)
			}
		}
	}
	b = Backup{ID: ID(), Original: path, Kind: kind, Hash: h, Mode: uint32(info.Mode().Perm()), Size: info.Size(), Created: time.Now().UTC(), Ref: ref}
	b.ConfigMetadata = configMetadata
	b.DataPath = backupContent(a.P.Data, b.ID)
	if e = copyFile(path, b.DataPath, 0600); e != nil {
		return b, e
	}
	if check, e := Hash(b.DataPath); e != nil || check != h {
		return b, errors.New("备份校验失败")
	}
	if configMetadata != nil {
		current, e := configFileMetadata(path)
		if e != nil || !configMetadataEqual(current, configMetadata) {
			return b, fmt.Errorf("备份期间配置归属或权限已变化: %s", path)
		}
	}
	// A newly captured original is required until the operation that created
	// its reference has committed. Do not archive it based on the pre-attach
	// state: Attach and component installers register the reference immediately
	// after BackupFile returns.
	if e = writeBackupMetadata(a.P.Data, b); e != nil {
		return b, e
	}
	return a.ReadBackup(b.ID)
}
func (a *App) VerifyBackup(id string) error {
	b, e := a.ReadBackup(id)
	if e != nil {
		return e
	}
	if b.Deleted {
		return errors.New("备份已删除，恢复能力缺失")
	}
	h, e := Hash(b.DataPath)
	if e != nil {
		return e
	}
	if h != b.Hash {
		return errors.New("备份校验不一致")
	}
	return nil
}
func (a *App) RestoreBackup(id string) error {
	b, e := a.ReadBackup(id)
	if e != nil {
		return e
	}
	if e = a.VerifyBackup(id); e != nil {
		return e
	}
	if b.ConfigMetadata != nil {
		data, err := os.ReadFile(b.DataPath)
		if err != nil {
			return err
		}
		expected := ""
		metadata, err := configFileMetadata(b.Original)
		if err != nil {
			return err
		}
		if metadata != nil {
			expected, err = Hash(b.Original)
			if err != nil {
				return err
			}
		}
		if e = a.replaceConfigFile(b.Original, data, b.ConfigMetadata, expected, b.ID); e != nil {
			return e
		}
	} else if e = a.ReplaceFile(b.DataPath, b.Original, os.FileMode(b.Mode)); e != nil {
		return e
	}
	h, e := Hash(b.Original)
	if e != nil || h != b.Hash {
		return errors.New("恢复后校验失败，备份已保留")
	}
	b.Ref = ""
	return a.SaveBackup(b)
}
func (a *App) backupReferenced(b Backup) bool {
	if b.Ref != "" && !strings.HasPrefix(b.Ref, "rollback:") {
		return true
	}
	if stateReferencesBackup(a.S, b.ID) {
		return true
	}
	return a.transactionReferencesBackup(b.ID)
}
func (a *App) DeleteBackup(id string, force bool) error {
	b, e := a.ReadBackup(id)
	if e != nil {
		return e
	}
	if b.Deleted {
		if a.backupReferenced(b) {
			a.S.RecoveryMissing = appendUnique(a.S.RecoveryMissing, id)
			if e = a.Save(); e != nil {
				return e
			}
		}
		return a.SaveBackup(b)
	}
	if a.backupReferenced(b) && !force {
		return fmt.Errorf("备份仍被 %s 引用；若确实放弃恢复，需 --force 和显式确认", b.Ref)
	}
	// Write degradation first: a power loss must never claim recovery after deletion.
	if a.backupReferenced(b) {
		a.S.RecoveryMissing = appendUnique(a.S.RecoveryMissing, id)
		if e = a.Save(); e != nil {
			return e
		}
	}
	if e = os.Remove(b.DataPath); e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	b.Deleted = true
	if e = a.SaveBackup(b); e != nil {
		return e
	}
	a.event("backup_deleted", id)
	return nil
}
func appendUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}
func (a *App) BackupAction(ctx context.Context, action, id string, force bool) error {
	switch action {
	case "list":
		b, e := a.Backups()
		if e != nil {
			return e
		}
		return json.NewEncoder(a.Out).Encode(b)
	case "show", "path", "verify":
		b, e := a.ReadBackup(id)
		if e != nil {
			return e
		}
		if action == "path" {
			fmt.Fprintln(a.Out, b.DataPath)
			return nil
		}
		if action == "verify" {
			return a.VerifyBackup(id)
		}
		return json.NewEncoder(a.Out).Encode(b)
	}
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	if e = a.EnsureData(); e != nil {
		return e
	}
	if a.hasPending() {
		return errors.New("存在未完成事务，先恢复再管理备份")
	}
	switch action {
	case "delete":
		if e = a.DeleteBackup(id, force); e != nil {
			return e
		}
		return a.archiveUnusedBackups()
	case "prune":
		items, e := a.Backups()
		if e != nil {
			return e
		}
		for _, b := range items {
			if !a.backupReferenced(b) && !b.Deleted {
				if e = a.DeleteBackup(b.ID, false); e != nil {
					return e
				}
			}
		}
		return a.archiveUnusedBackups()
	case "restore":
		b, e := a.ReadBackup(id)
		if e != nil {
			return e
		}
		if a.backupReferenced(b) {
			return fmt.Errorf("备份属于 %s，请先解除对应组件再恢复", b.Ref)
		}
		if e = a.RestoreBackup(id); e != nil {
			return e
		}
		return a.archiveUnusedBackups()
	default:
		return fmt.Errorf("未知备份操作: %s", action)
	}
}
func (a *App) DataAction(ctx context.Context, action, target string) error {
	if action == "path" {
		fmt.Fprintln(a.Out, a.P.Data)
		return nil
	}
	if action == "status" {
		for _, item := range []struct{ name, root string }{
			{"后台维护资料", filepath.Join(a.P.Runtime, "maintenance")},
			{"后台日志", filepath.Join(a.P.Runtime, "logs")},
			{"backups", filepath.Join(a.P.Data, "backups")},
			{"logs", filepath.Join(a.P.Data, "logs")},
			{"cache", filepath.Join(a.P.Data, "cache")},
			{"tmp", filepath.Join(a.P.Data, "tmp")},
			{"history", filepath.Join(a.P.Data, "history")},
			{"reports", filepath.Join(a.P.Data, "reports")},
		} {
			var size int64
			_ = filepath.WalkDir(item.root, func(p string, d os.DirEntry, e error) error {
				if e == nil && !d.IsDir() {
					if i, e := d.Info(); e == nil {
						size += i.Size()
					}
				}
				return nil
			})
			fmt.Fprintf(a.Out, "%s\t%d bytes\t%s\n", item.name, size, item.root)
		}
		return nil
	}
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	if action == "relink" {
		if a.hasPending() {
			return errors.New("未完成事务阻止清理或重新关联资料目录")
		}
		return a.relinkArtifacts(target)
	}
	if action != "clean" {
		return errors.New("用法: data path|status|relink DIR|clean logs|cache|tmp")
	}
	if target != "logs" && target != "cache" && target != "tmp" {
		return errors.New("仅允许清理 logs/cache/tmp；备份使用 backup 管理")
	}
	if a.hasPending() {
		return errors.New("未完成事务阻止清理")
	}
	dir := filepath.Join(a.P.Data, target)
	entries, e := os.ReadDir(dir)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if e = checkParents(dir); e != nil {
		return e
	}
	for _, x := range entries {
		p := filepath.Join(dir, x.Name())
		if target == "cache" && x.Name() == "codex-rollback" || a.runtimeUsesPath(p) {
			fmt.Fprintln(a.Out, "保留仍用于运行或版本回退的文件:", p)
			continue
		}
		if e = os.RemoveAll(p); e != nil {
			return e
		}
	}
	return nil
}
