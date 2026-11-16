package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The service needs only a durable maintenance gate, never the installer's
// backup bytes, previous configuration or transaction journal. This record
// survives removal of installer-data without pretending an interrupted switch
// completed successfully.
type runtimeMaintenance struct {
	Schema      int    `json:"schema"`
	ID          string `json:"id"`
	Action      string `json:"action"`
	Stage       string `json:"stage,omitempty"`
	HasCodexApp bool   `json:"codexapp,omitempty"`
	Completed   bool   `json:"completed,omitempty"`
}

func (a *App) transactionFile() string {
	return filepath.Join(a.P.Data, "transactions", "active.json")
}

func (a *App) runtimeMaintenanceFile() string {
	return filepath.Join(a.P.Runtime, "run", "maintenance.json")
}

func maintenanceForTransaction(t *Transaction) runtimeMaintenance {
	return runtimeMaintenance{Schema: 1, ID: t.ID, Action: t.Action, Stage: t.Stage, HasCodexApp: t.CodexApp != nil}
}

func (m runtimeMaintenance) validate() error {
	if m.Schema != 1 || !validID(m.ID) || m.HasCodexApp != strings.HasPrefix(m.Action, "codexapp-") {
		return errors.New("后台维护状态无效；请诊断并恢复安装器事务")
	}
	switch m.Action {
	case "install", "update", "update-restored", "codex-proxy-configure", "codex-proxy-restore", "codexapp-update", "codexapp-uninstall", "codexapp-update-restored", "codexapp-uninstall-restored":
	default:
		return errors.New("后台维护操作未知；请诊断并恢复安装器事务")
	}
	switch m.Stage {
	case "", "preparing", "switching", "recovering", "restoring", "verifying", "completed":
		return nil
	default:
		return errors.New("后台维护阶段未知；请诊断并恢复安装器事务")
	}
}

func (a *App) saveRuntimeMaintenance(m runtimeMaintenance) error {
	if err := m.validate(); err != nil {
		return err
	}
	if err := checkParents(a.runtimeMaintenanceFile()); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWrite(a.runtimeMaintenanceFile(), append(raw, '\n'), 0600)
}

func (a *App) readRuntimeMaintenance() (*runtimeMaintenance, error) {
	path := a.runtimeMaintenanceFile()
	if err := checkParents(path); err != nil {
		return nil, fmt.Errorf("无法读取后台维护状态: %w", err)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("无法读取后台维护状态: %w", err)
	}
	var m runtimeMaintenance
	if err = json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("后台维护状态损坏: %w", err)
	}
	if err = m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Only explicit management commands inspect installer journals. Autonomous
// service calls must keep working even when that directory is gone/unreadable.
func (a *App) maintenanceStatus() (*runtimeMaintenance, error) {
	m, err := a.readRuntimeMaintenance()
	if err != nil || m != nil || a.RuntimeProcess {
		return m, err
	}
	if err = checkParents(a.transactionFile()); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(a.transactionFile())
	if errors.Is(err, os.ErrNotExist) {
		if !a.RuntimeProcess && a.layoutUpgradeRequired() && a.S.MaintenanceVersion == 2 {
			old := filepath.Join(a.P.Runtime, "maintenance", "transactions", "active.json")
			if _, e := os.Lstat(old); e == nil || !errors.Is(e, os.ErrNotExist) {
				return nil, errors.New("旧 4.x 部署有未完成事务；请先使用已安装程序 recover，再更新核心")
			}
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("安装器事务不可读: %w", err)
	}
	var t Transaction
	if err = json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("安装器事务损坏: %w", err)
	}
	value := maintenanceForTransaction(&t)
	if err = value.validate(); err != nil {
		return nil, err
	}
	return &value, nil
}

func (a *App) hasPending() bool {
	m, err := a.maintenanceStatus()
	if err != nil {
		return true
	}
	if m != nil {
		return !m.Completed || !a.RuntimeProcess
	}
	return false
}

// A completed gate is written only after the operation and runtime checks
// succeed. Recovery may finish this cleanup without replaying a rollback, even
// if the disposable journal was removed between these two unlinks.
func (a *App) finishCompletedTransaction(id string) error {
	m, err := a.readRuntimeMaintenance()
	if err != nil {
		return err
	}
	if m == nil || !m.Completed || m.ID != id {
		return errors.New("后台维护状态与已完成事务不一致，未清理")
	}
	if err = checkParents(a.transactionFile()); err != nil {
		return err
	}
	raw, err := os.ReadFile(a.transactionFile())
	if err == nil {
		var t Transaction
		if json.Unmarshal(raw, &t) != nil || t.ID != id {
			return errors.New("安装器事务与已完成后台操作不一致，未清理")
		}
		if t.LayoutUpgrade != nil && t.Action == "update" {
			if err = a.finishLayoutBackups(&t); err != nil {
				return err
			}
		}
		if err = os.Remove(a.transactionFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.Remove(a.runtimeMaintenanceFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Candidate preparation protects the previous running release. It becomes
	// disposable rollback material only once the transaction gate is cleared.
	if c := a.S.Components["codex-cli"]; a.S.MaintenanceVersion == 3 && c != nil && c.Ownership == "managed" {
		if err := a.archiveOldCodexPackages(c); err != nil {
			a.event("codex_release_archive_unavailable", err.Error())
		}
	}
	return nil
}
