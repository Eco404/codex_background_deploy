package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Status and the UI must remain read-only: missing optional archives are not
// grounds to recreate the installer directory or disable service operations.
func (a *App) maintenanceWarnings() []string {
	var warnings []string
	if !a.S.Installed && len(a.S.Components) == 0 {
		return warnings
	}
	if a.S.MaintenanceVersion != 3 {
		warnings = append(warnings, "检测到旧目录布局：此版本不迁移旧维护目录，请使用旧程序解除接管并卸载后重新安装。")
		if !directoryExists(a.P.Data) {
			warnings = append(warnings, "旧恢复资料已缺失：先重新安装相应插件以补齐原件，再核实旧部署的恢复与卸载条件；不要直接删除运行目录。")
		}
		return warnings
	}
	if !a.artifactsAvailable() {
		warnings = append(warnings, "安装器资料目录不可用；后台运行、日志和插件自动接管不受影响。打开安装器会按绑定路径重建空目录，已删除的备份和历史不会恢复。")
	}
	missing := make(map[string]bool)
	for _, id := range a.S.RecoveryMissing {
		if a.recoveryBackupReferenced(id) {
			missing[id] = true
		}
	}
	check := func(id string) {
		b, err := a.ReadBackup(id)
		if err != nil || b.Deleted {
			missing[id] = true
			return
		}
		info, err := os.Stat(b.DataPath)
		if err != nil || !info.Mode().IsRegular() {
			missing[id] = true
		}
	}
	if a.S.CodexProxy != nil {
		for _, file := range a.S.CodexProxy.Files {
			if file.BackupID != "" {
				check(file.BackupID)
			}
		}
	}
	for _, component := range a.S.Components {
		if component == nil {
			continue
		}
		for _, id := range component.Backups {
			check(id)
		}
	}
	if len(missing) > 0 {
		warnings = append(warnings, fmt.Sprintf("安装器恢复材料缺失：%d项；后台可正常运行，相关组件或代理配置无法恢复到修改前。", len(missing)))
	}
	return warnings
}

func (a *App) backupAvailability(b Backup) string {
	purpose := "历史备份"
	if a.backupReferenced(b) {
		purpose = "当前恢复所需"
	}
	if b.Deleted {
		return purpose + " · 内容缺失"
	}
	info, err := os.Lstat(b.DataPath)
	if err != nil || !info.Mode().IsRegular() {
		return purpose + " · 内容缺失或不可读"
	}
	return purpose
}

func (a *App) legacyLayoutBlock() string {
	if a.S.MaintenanceVersion != 3 && (a.S.Installed || len(a.S.Components) > 0) {
		return "旧目录布局不支持直接修改，请使用旧程序卸载后重新安装"
	}
	return ""
}

func (a *App) bindingStatus(binding Binding) string {
	label := "后台连接入口有效（已校验）"
	hash, err := Hash(binding.Entry)
	if err != nil {
		label = "后台连接入口缺失或不可读：" + err.Error()
	} else if hash != binding.Hash {
		label = "入口已被替换，插件可能绕过后台；请修复并重新加载插件"
	}
	last := binding.LastConnection
	if raw, err := os.ReadFile(filepath.Join(a.P.Runtime, "connections", binding.ID+".json")); err == nil {
		var record struct {
			ID   string          `json:"binding_id"`
			Last json.RawMessage `json:"last_connection"`
		}
		if json.Unmarshal(raw, &record) != nil || record.ID != binding.ID || json.Unmarshal(record.Last, &last) != nil {
			return label + " · 连接历史记录无效，无法确认最近连接时间"
		}
	} else if !os.IsNotExist(err) {
		return label + " · 连接历史记录不可读"
	}
	if last.IsZero() {
		return label + " · 尚无扩展连接记录"
	}
	return label + " · 最近连接记录：" + displayRuntimeTime(last) + "（历史记录，不代表当前连接）"
}
