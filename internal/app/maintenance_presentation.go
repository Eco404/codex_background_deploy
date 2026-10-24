package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Status and the UI must remain read-only: missing optional archives are not
// grounds to recreate the installer directory or disable service operations.
func (a *App) maintenanceWarnings() []string {
	var warnings []string
	if !a.S.Installed && len(a.S.Components) == 0 {
		return warnings
	}
	if a.S.MaintenanceVersion < 2 {
		warnings = append(warnings, "检测到旧目录布局：此版本不迁移旧维护目录，请使用旧程序解除接管并卸载后重新安装。")
		if !directoryExists(a.P.Data) {
			warnings = append(warnings, "旧恢复资料已缺失：先重新安装相应插件以补齐原件，再核实旧部署的恢复与卸载条件；不要直接删除运行目录。")
		}
		return warnings
	}
	if _, err := os.ReadDir(a.maintenanceRoot()); err != nil {
		warnings = append(warnings, "运行必需资料不可用："+a.maintenanceRoot()+"；自动维护及恢复可能受影响，请运行诊断。")
	} else if a.S.DataID != "" {
		id, err := os.ReadFile(filepath.Join(a.maintenanceRoot(), "directory-id"))
		if err != nil || strings.TrimSpace(string(id)) != a.S.DataID {
			warnings = append(warnings, "运行必需资料的身份校验失败；请核实 maintenance 目录，相关修改已受保护。")
		}
	}
	if !a.artifactsAvailable() {
		warnings = append(warnings, "日志与历史目录不可用：停止写入可选档案，不影响后台运行及扩展自动接管；可重新关联目录以恢复记录。")
	}
	missing := make(map[string]bool)
	for _, id := range a.S.RecoveryMissing {
		missing[id] = true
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
	for _, binding := range a.S.Bindings {
		check(binding.BackupID)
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
		warnings = append(warnings, fmt.Sprintf("必要恢复材料缺失：%d项；既有后台可继续运行，但相关入口或组件无法保证完整恢复。", len(missing)))
	}
	return warnings
}

func (a *App) legacyLayoutBlock() string {
	if a.S.MaintenanceVersion < 2 && (a.S.Installed || len(a.S.Components) > 0) {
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
