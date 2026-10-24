package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUIAbsentInstallerDoesNotDisableCoreMaintenance(t *testing.T) {
	root := t.TempDir()
	a := &App{
		P: Paths{Runtime: filepath.Join(root, "runtime"), Data: filepath.Join(root, "deleted-installer", "installer-data")},
		S: State{Installed: true, MaintenanceVersion: 2, Backend: "container"},
	}
	m := &uiModel{app: a, inventory: Inventory{ServiceState: "stopped"}}
	if block := m.coreBlock(); block != "" {
		t.Fatalf("core maintenance blocked by optional archive: %s", block)
	}
	if block := m.serviceBlock("start"); block != "" {
		t.Fatalf("start blocked by optional archive: %s", block)
	}
	m.inventory.ServiceState = "running"
	if block := m.serviceBlock("stop"); block != "" {
		t.Fatalf("stop blocked by optional archive: %s", block)
	}
	if m.cleanupBlock() == "" {
		t.Fatal("cleanup should report missing optional archive")
	}
	m.filesMenu()
	for _, item := range m.items {
		if item.label == "重新关联日志与历史目录" && item.disabled != "" {
			t.Fatalf("relink is disabled: %s", item.disabled)
		}
	}
	if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
		t.Fatalf("UI recreated optional archive: %v", err)
	}
}

func TestUILayoutAndNecessaryRecoveryWarningsAreDistinct(t *testing.T) {
	root := t.TempDir()
	a := &App{
		P: Paths{Runtime: filepath.Join(root, "runtime"), Data: filepath.Join(root, "missing-installer", "installer-data")},
		S: State{Installed: true, MaintenanceVersion: 2},
	}
	if err := os.MkdirAll(a.maintenanceRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	warnings := strings.Join(a.maintenanceWarnings(), "\n")
	if !strings.Contains(warnings, "不影响后台运行及扩展自动接管") || strings.Contains(warnings, "必要恢复材料缺失") {
		t.Fatalf("archive loss incorrectly reported as runtime loss: %s", warnings)
	}
	a.S.Bindings = []Binding{{BackupID: "a1"}}
	warnings = strings.Join(a.maintenanceWarnings(), "\n")
	if !strings.Contains(warnings, "必要恢复材料缺失") {
		t.Fatalf("necessary original loss was hidden: %s", warnings)
	}
	a.S.MaintenanceVersion = 0
	warnings = strings.Join(a.maintenanceWarnings(), "\n")
	if !strings.Contains(warnings, "旧程序解除接管并卸载后重新安装") || strings.Contains(warnings, "不影响后台运行及扩展自动接管") {
		t.Fatalf("old layout incorrectly promised installer independence: %s", warnings)
	}
	if a.legacyLayoutBlock() == "" {
		t.Fatal("old layout mutations should be unavailable")
	}
}

func TestBindingStatusChecksCurrentFileAndLabelsConnectionAsHistory(t *testing.T) {
	root := t.TempDir()
	a := &App{P: Paths{Runtime: root}}
	entry := filepath.Join(root, "extension-entry")
	wrapper := []byte("#!/bin/sh\nexec codex-bg proxy\n")
	if err := os.WriteFile(entry, wrapper, 0700); err != nil {
		t.Fatal(err)
	}
	binding := Binding{ID: "a1", Entry: entry, Hash: HashBytes(wrapper)}
	last := time.Date(2026, 10, 24, 4, 2, 0, 0, time.UTC)
	record, err := json.Marshal(map[string]any{"binding_id": binding.ID, "last_connection": last})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "connections"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "connections", "a1.json"), record, 0600); err != nil {
		t.Fatal(err)
	}
	status := a.bindingStatus(binding)
	if !strings.Contains(status, "入口有效") || !strings.Contains(status, displayRuntimeTime(last)) || !strings.Contains(status, "历史记录，不代表当前连接") {
		t.Fatalf("missing current validation or history semantics: %s", status)
	}
	if err := os.WriteFile(entry, []byte("new native extension executable"), 0700); err != nil {
		t.Fatal(err)
	}
	status = a.bindingStatus(binding)
	if !strings.Contains(status, "入口已被替换") || strings.Contains(status, "入口有效") || strings.Contains(status, "已观察到该入口连接") {
		t.Fatalf("old connection hides changed entry: %s", status)
	}
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	if status = a.bindingStatus(binding); !strings.Contains(status, "入口缺失或不可读") {
		t.Fatalf("missing entry not reported: %s", status)
	}
}
