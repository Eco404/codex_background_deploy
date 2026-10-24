package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (a *App) backupMeta(id string) string {
	return filepath.Join(a.maintenanceRoot(), "backups", id, "backup.json")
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
	return a.saveBackupAt(a.maintenanceRoot(), b)
}
func (a *App) ReadBackup(id string) (Backup, error) {
	var b Backup
	if !validID(id) {
		return b, errors.New("无效备份ID")
	}
	raw, e := os.ReadFile(a.backupMeta(id))
	if e != nil {
		return b, e
	}
	if e = json.Unmarshal(raw, &b); e != nil {
		return b, e
	}
	if b.ID != id || !a.validBackupContent(b.ID, b.DataPath) {
		return b, errors.New("备份目录记录无效")
	}
	optional := b.DataPath == backupContent(a.P.Data, id) && !a.backupReferenced(b)
	if e = checkParents(b.DataPath); e != nil {
		if optional {
			b.Deleted = true
			return b, nil
		}
		return b, e
	}
	if info, err := os.Stat(b.DataPath); errors.Is(err, os.ErrNotExist) {
		// Inspection is read-only, but must not claim that deleted archives exist.
		b.Deleted = true
	} else if err != nil {
		if optional {
			b.Deleted = true
		} else {
			return b, err
		}
	} else if !info.Mode().IsRegular() {
		if optional {
			b.Deleted = true
		} else {
			return b, errors.New("备份内容不是普通文件")
		}
	}
	return b, nil
}
func (a *App) Backups() ([]Backup, error) {
	entries, e := os.ReadDir(filepath.Join(a.maintenanceRoot(), "backups"))
	if errors.Is(e, os.ErrNotExist) {
		return []Backup{}, nil
	}
	if e != nil {
		return nil, e
	}
	out := []Backup{}
	for _, entry := range entries {
		if !entry.IsDir() || !validID(entry.Name()) {
			continue
		}
		b, e := a.ReadBackup(entry.Name())
		if errors.Is(e, os.ErrNotExist) {
			// Content copied before a crash is not a registered backup. Its
			// incomplete directory must not disable future entry maintenance.
			continue
		}
		if e != nil {
			return out, e
		}
		out = append(out, b)
	}
	return out, nil
}
func (a *App) BackupFile(path, kind, ref string) (Backup, error) {
	var b Backup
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
	h, e := Hash(path)
	if e != nil {
		return b, e
	}
	items, e := a.Backups()
	if e != nil {
		return b, e
	}
	for _, old := range items {
		if !old.Deleted && old.Original == path && old.Hash == h && old.Kind == kind &&
			(old.Ref == ref || old.Ref == "" && !a.backupReferenced(old)) {
			if got, e := Hash(old.DataPath); e == nil && got == h {
				// Reusing an archive must make it safe for the new operation;
				// historical content may live in disposable installer-data.
				old.Ref = ref
				return a.promoteBackup(old)
			}
		}
	}
	b = Backup{ID: ID(), Original: path, Kind: kind, Hash: h, Mode: uint32(info.Mode().Perm()), Size: info.Size(), Created: time.Now().UTC(), Ref: ref}
	b.DataPath = filepath.Join(a.maintenanceRoot(), "backups", b.ID, "content")
	if e = copyFile(path, b.DataPath, 0600); e != nil {
		return b, e
	}
	if check, e := Hash(b.DataPath); e != nil || check != h {
		return b, errors.New("备份校验失败")
	}
	// A newly captured original is required until the operation that created
	// its reference has committed. Do not archive it based on the pre-attach
	// state: Attach and component installers register the reference immediately
	// after BackupFile returns.
	if e = writeBackupMetadata(a.maintenanceRoot(), b); e != nil {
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
	if e = a.ReplaceFile(b.DataPath, b.Original, os.FileMode(b.Mode)); e != nil {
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
		// Active extension restores must also disable automatic re-hooking for that root.
		for _, bind := range a.S.Bindings {
			if bind.BackupID == id {
				return a.DetachRoot(ctx, bind.Root)
			}
		}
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
			{"运行维护资料", a.maintenanceRoot()},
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
