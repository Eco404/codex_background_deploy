package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Layout numbers describe storage, not the program's major version. Preserve
// the complete old state because newer State structs omit old recovery fields.
type layoutUpgrade struct {
	RawState    []byte
	FromVersion string
	OldRoot     string
	Backups     []layoutUpgradeBackup
	HadControl  bool
	WasRunning  bool
}

func (a *App) layoutUpgradeRequired() bool {
	return a.S.Installed && a.S.MaintenanceVersion != 3
}

func (a *App) layoutUpgradeVersion(ctx context.Context) (string, error) {
	if !a.layoutUpgradeRequired() {
		return "", nil
	}
	version, err := a.installedCoreVersion(ctx)
	if err != nil {
		return "", err
	}
	switch a.S.MaintenanceVersion {
	case 0, 2:
		return version, nil
	default:
		return "", fmt.Errorf("Go %s 使用无法识别的目录布局 %d，未修改部署", version, a.S.MaintenanceVersion)
	}
}

func (a *App) installedCoreVersion(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := a.Run(probe, a.P.Binary(), "--version")
	if err != nil {
		return "", errors.New("无法确认已安装程序版本；请检查运行目录中的 codex-bg")
	}
	version := strings.TrimSpace(string(raw))
	if !regexp.MustCompile(`^4\.[0-9]+\.[0-9]+(?:[-+][A-Za-z0-9.-]+)?$`).MatchString(version) {
		return "", errors.New("仅支持 Go 4.x 部署升级；v3 及以前的部署需使用旧程序卸载后重新安装")
	}
	return version, nil
}

func (a *App) oldLayoutRoot() string {
	if a.S.MaintenanceVersion == 2 {
		return filepath.Join(a.P.Runtime, "maintenance")
	}
	return a.P.Data
}

// LayoutUpgradePlan is read-only and does not require the old archive directory
// to exist. Missing recovery materials are recorded during the confirmed update.
func (a *App) LayoutUpgradePlan(ctx context.Context) (string, error) {
	if !a.layoutUpgradeRequired() {
		return "", nil
	}
	version, err := a.layoutUpgradeVersion(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("升级 Go %s → %s（目录布局 %d → 3）\n保留 Codex CLI、组件、代理配置和插件后台连接，无需卸载。\n恢复备份及索引整理到 %s；服务数据与新日志留在 %s。\n确认空闲后切换程序；失败恢复旧部署。成功后不提供跨目录布局降级。", version, Version, a.S.MaintenanceVersion, a.P.Data, a.P.Runtime), nil
}

func (a *App) updateV4Layout(ctx context.Context, version string, force bool) error {
	if version != "" {
		return errors.New("请先留空 Codex CLI 版本完成核心布局升级，再单独更新 Codex CLI")
	}
	validate := func() error {
		_, err := a.layoutUpgradeVersion(ctx)
		return err
	}
	if err := validate(); err != nil {
		return err
	}
	unlock, err := a.lockOperation(validate)
	if err != nil {
		return err
	}
	defer unlock()
	if !a.layoutUpgradeRequired() {
		return a.updateLocked(ctx, "", force, nil)
	}
	if a.hasPending() {
		return errors.New("存在未完成事务；本次升级中断用新版 recover，原旧版事务先使用已安装程序 recover")
	}
	if err := a.checkManaged(); err != nil {
		return err
	}
	raw, err := os.ReadFile(a.P.StateFile())
	if err != nil {
		return err
	}
	from, err := a.layoutUpgradeVersion(ctx)
	if err != nil {
		return err
	}
	layout := &layoutUpgrade{RawState: raw, FromVersion: from, OldRoot: a.oldLayoutRoot()}
	_, err = os.Stat(a.runtimeControlFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	layout.HadControl = err == nil
	if _, err := a.readRuntimeControl(); err != nil {
		return err
	}
	if record, err := a.runtimeReadPID(); err == nil {
		layout.WasRunning = runtimeValidPID(record)
	}
	noOldProcess := !layout.HadControl && !layout.WasRunning
	if _, err := os.Lstat(a.P.Socket); !errors.Is(err, os.ErrNotExist) {
		noOldProcess = false
	}
	if !force && !noOldProcess && !a.runtimeKnownNotRunning() {
		busy, err := a.Busy(ctx)
		if err != nil || busy {
			return fmt.Errorf("%w：后台忙碌或无法确认空闲；升级未应用", errUpdateBusy)
		}
	}
	// Unfinished file replacements belong to the old program's recovery logic.
	for _, name := range []string{"replacements", "config-replacements", "marketplace-replacements"} {
		entries, err := os.ReadDir(filepath.Join(layout.OldRoot, "transactions", name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if len(entries) > 0 {
			return errors.New("旧部署有未完成文件替换，请先使用已安装程序 recover")
		}
	}
	layout.Backups, err = a.planLayoutBackups(layout.OldRoot)
	if err != nil {
		return err
	}
	// Change only the installer's in-memory view while preparing the journal.
	// Persisted old state and the running supervisor remain intact until switch.
	a.S.MaintenanceVersion = 3
	defer func() { _ = a.Reload() }()
	a.progress("准备 Go %s 的核心更新及目录整理；现有插件连接与软件环境继续保留", from)
	return a.updateLocked(ctx, "", force, layout)
}

func (a *App) checkRecoveryLayout() error {
	if a.S.MaintenanceVersion == 3 {
		return nil
	}
	raw, err := os.ReadFile(a.transactionFile())
	var t Transaction
	if err == nil && json.Unmarshal(raw, &t) == nil && t.LayoutUpgrade != nil {
		var old State
		if json.Unmarshal(t.LayoutUpgrade.RawState, &old) == nil && old.Schema == 1 && (old.MaintenanceVersion == 0 || old.MaintenanceVersion == 2) && old.Installer == a.S.Installer {
			return nil
		}
	}
	return errors.New("旧部署尚未进入新版升级事务；请使用已安装的旧程序 recover，再更新核心")
}

func (a *App) recoverLayoutUpgrade(ctx context.Context, t *Transaction) error {
	layout := t.LayoutUpgrade
	var old State
	if err := json.Unmarshal(layout.RawState, &old); err != nil {
		return err
	}
	if old.Schema != 1 || old.Installer != a.S.Installer || (old.MaintenanceVersion != 0 && old.MaintenanceVersion != 2) {
		return errors.New("目录升级恢复记录不匹配，未改动部署")
	}
	control, err := a.readRuntimeControl()
	if err != nil {
		return err
	}
	touched := control.Operation == t.ID || len(t.Resources) > 0
	if touched {
		if err := a.stopRuntimeFor(ctx, "recovering", t.ID); err != nil {
			return err
		}
		// File restoration uses the new installer's recovery materials, then
		// restores the old JSON verbatim, including fields unknown to this build.
		a.S.MaintenanceVersion = 3
		if err := a.restoreTransactionResources(t); err != nil {
			return err
		}
		if err := AtomicWrite(a.P.StateFile(), layout.RawState, 0600); err != nil {
			return err
		}
	}
	if err := a.Reload(); err != nil {
		return err
	}
	if err := a.restoreLayoutBackups(t); err != nil {
		return err
	}
	if touched {
		if a.S.Backend == "systemd" {
			if _, err := a.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
				return err
			}
		}
		if layout.HadControl {
			if err := a.restoreRuntimeIntent(ctx, t); err != nil {
				return err
			}
			requireRunning := t.PreviousControl != nil && t.PreviousControl.Desired == "running" && t.PreviousControl.Status != "failed" && t.PreviousControl.Status != "exhausted"
			if err := a.finishRuntimeMaintenance(requireRunning); err != nil {
				return err
			}
		} else {
			if err := os.Remove(a.runtimeControlFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if layout.WasRunning {
				if err := a.startPreviousUncontrolled(ctx); err != nil {
					return err
				}
			}
		}
	}
	for _, resource := range t.Resources {
		if resource.BackupID == "" {
			continue
		}
		b, err := a.ReadBackup(resource.BackupID)
		if err != nil {
			return err
		}
		if b.Ref == t.ID {
			b.Ref = ""
			if err := a.SaveBackup(b); err != nil {
				return err
			}
		}
	}
	t.Action = "update-restored"
	if err := a.saveTx(t); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(t, "", "  ")
	a.archiveHistory(t, raw)
	complete := maintenanceForTransaction(t)
	complete.Completed = true
	if err := a.saveRuntimeMaintenance(complete); err != nil {
		return err
	}
	return a.finishCompletedTransaction(t.ID)
}

// Early Go 4.0 supervisors do not publish control.json readiness. Start the
// restored supervisor directly while retaining the operation lock, then use
// its protocol handshake to verify readiness rather than waiting for new fields.
func (a *App) startPreviousUncontrolled(ctx context.Context) error {
	if a.S.Backend == "systemd" {
		if _, err := a.Run(ctx, "systemctl", "--user", "start", "codex-bg.service"); err != nil {
			return err
		}
	} else {
		if err := a.prepareRuntimeEnvironment(); err != nil {
			return err
		}
		cmd := exec.Command(a.P.Binary(), "--home", a.P.Home, "--runtime", a.P.Runtime, "serve")
		cmd.Dir = a.P.Home
		cmd.Env = a.serviceEnvironment(a.P.Home, a.S.CodexHome, map[string]string{"PWD": cmd.Dir})
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
	}
	ready, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		if a.Health(ready) == nil {
			if a.S.Backend == "container" {
				a.runtimeOptionalStart(ctx)
			}
			return nil
		}
		if err := runtimeWait(ready, 150*time.Millisecond); err != nil {
			return fmt.Errorf("旧版后台恢复后未就绪: %w", err)
		}
	}
}
