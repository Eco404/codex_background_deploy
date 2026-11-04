package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
)

func (a *App) applyCodexProxy(t *Transaction, p CodexProxyPlan) error {
	next := &CodexProxyState{URL: p.URL}
	// Validate every target before making the first change, so a changed
	// settings.json never leaves only the Codex side configured.
	for _, edit := range p.edits {
		raw, _, exists, err := proxyReadFile(edit.State.Path, edit.State.Kind)
		if err != nil {
			return err
		}
		if exists != edit.Exists || !bytes.Equal(raw, edit.Before) {
			return fmt.Errorf("代理配置在预览后发生变化: %s", edit.State.Path)
		}
		if err = verifyProxyEditMetadata(edit); err != nil {
			return err
		}
		if err = a.preflightConfigPermissions(edit.State.Path, edit.Metadata); err != nil {
			return err
		}
	}
	for _, edit := range p.edits {
		f := edit.State
		appliedMetadata := configDefaultMetadata(edit.Metadata)
		resource := TxResource{Path: f.Path, Hash: HashBytes(edit.After), Created: !edit.Exists, Deleted: edit.Remove, ConfigFile: true, ConfigMetadata: &appliedMetadata}
		if edit.Exists {
			backup, err := a.BackupFile(f.Path, "codex-proxy", t.ID)
			if err != nil {
				return err
			}
			resource.BackupID = backup.ID
			if !p.restoring && f.BackupID == "" && f.Existed {
				f.BackupID = backup.ID
			}
		}
		t.Resources = append(t.Resources, resource)
		if err := a.saveTx(t); err != nil {
			return err
		}
		raw, _, exists, err := proxyReadFile(f.Path, f.Kind)
		if err != nil {
			return err
		}
		if exists != edit.Exists || !bytes.Equal(raw, edit.Before) {
			return fmt.Errorf("代理配置已被外部修改: %s", f.Path)
		}
		if err = verifyProxyEditMetadata(edit); err != nil {
			return err
		}
		if edit.Remove {
			if err = a.removeConfigFile(f.Path, HashBytes(edit.Before), edit.Metadata); err != nil {
				return err
			}
		} else {
			expected := ""
			if edit.Exists {
				expected = HashBytes(edit.Before)
			}
			if err = a.replaceConfigFile(f.Path, edit.After, edit.Metadata, expected, resource.BackupID); err != nil {
				return err
			}
		}
		next.Files = append(next.Files, f)
	}
	if p.restoring {
		a.S.CodexProxy = nil
	} else {
		a.S.CodexProxy = next
	}
	return a.Save()
}

func configMetadataEqual(a, b *ConfigFileMetadata) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func verifyProxyEditMetadata(edit proxyEdit) error {
	metadata, err := configFileMetadata(edit.State.Path)
	if err != nil {
		return err
	}
	if !configMetadataEqual(metadata, edit.Metadata) {
		return fmt.Errorf("代理配置的归属或权限在预览后发生变化，已保留: %s", edit.State.Path)
	}
	return nil
}

// Component-only recovery must never stop the shared Codex process or reset its
// restart intent. This also handles a power loss between the two config writes.
func (a *App) recoverCodexProxy(t *Transaction) error {
	if !strings.HasPrefix(t.Action, "codex-proxy-") {
		return errors.New("不是代理事务")
	}
	if err := a.restoreTransactionResources(t); err != nil {
		return err
	}
	a.S.CodexProxy = t.Previous.CodexProxy
	if err := a.Save(); err != nil {
		return err
	}
	return a.commit(t)
}
func (a *App) restoreTransactionResources(t *Transaction) error {
	for i := len(t.Resources) - 1; i >= 0; i-- {
		r := t.Resources[i]
		if err := checkParents(r.Path); err != nil {
			return err
		}
		info, err := os.Lstat(r.Path)
		if err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("恢复冲突，保留 %s", r.Path)
		}
		h, e := Hash(r.Path)
		if r.Deleted && errors.Is(e, os.ErrNotExist) {
			if e = a.RestoreBackup(r.BackupID); e != nil {
				return e
			}
			continue
		}
		if errors.Is(e, os.ErrNotExist) && r.Created {
			continue
		}
		if e != nil {
			return e
		}
		if r.ConfigFile && r.ConfigMetadata != nil {
			metadata, err := configFileMetadata(r.Path)
			if err != nil {
				return err
			}
			if !configMetadataEqual(metadata, r.ConfigMetadata) {
				return fmt.Errorf("恢复冲突，配置归属或权限已变化，保留 %s", r.Path)
			}
		}
		if h != r.Hash {
			if r.BackupID != "" {
				b, er := a.ReadBackup(r.BackupID)
				if er == nil && h == b.Hash {
					continue
				}
			}
			return fmt.Errorf("恢复冲突，保留 %s", r.Path)
		}
		if r.Created {
			if r.ConfigFile {
				e = a.removeConfigFile(r.Path, r.Hash, r.ConfigMetadata)
			} else {
				e = os.Remove(r.Path)
			}
			if e != nil {
				return e
			}
		} else if e = a.RestoreBackup(r.BackupID); e != nil {
			return e
		}
	}
	return nil
}

// A new child must not observe one side of an interrupted proxy operation.
// Missing records are ordinary; unreadable or invalid records are uncertainty,
// never evidence that configuration is complete.
func (a *App) codexProxyMaintenancePending() (bool, error) {
	m, err := a.maintenanceStatus()
	if err != nil {
		return false, fmt.Errorf("无法检查配置维护状态，请先诊断并恢复: %w", err)
	}
	return m != nil && !m.Completed && strings.HasPrefix(m.Action, "codex-proxy-"), nil
}
