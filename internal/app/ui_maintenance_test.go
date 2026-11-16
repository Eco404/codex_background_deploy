package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestUIUpdatesV4LayoutsWithoutEnablingOtherMaintenance(t *testing.T) {
	for _, version := range []string{"4.0.0", "4.2.2", "3.9.0", "unknown"} {
		t.Run(version, func(t *testing.T) {
			a := engineApp(t)
			a.S.Installed = true
			a.S.MaintenanceVersion = 2
			a.S.Codex.Source = "managed"
			engineFile(t, a.P.Binary(), "version fixture")
			a.RunCommand = func(_ context.Context, name string, args, env []string) ([]byte, error) {
				if name != a.P.Binary() || len(args) != 1 || args[0] != "--version" {
					return nil, fmt.Errorf("unexpected command %s %v", name, args)
				}
				return []byte(version + "\n"), nil
			}
			m := &uiModel{ctx: context.Background(), app: a}
			m.deploymentMenu()
			found := false
			for _, item := range m.items {
				if strings.Contains(item.label, "迁移") {
					t.Fatal("layout upgrade added separate migration menu")
				}
				if item.label == "更新核心" {
					found = true
					if (item.disabled == "") != strings.HasPrefix(version, "4.") {
						t.Fatalf("version %s update availability incorrect: %s", version, item.disabled)
					}
				}
			}
			if !found || !strings.Contains(m.coreBlock(), "更新核心") || !strings.Contains(m.componentActionBlock("update"), "更新核心") {
				t.Fatal("old layout maintenance does not guide the core update")
			}
			if strings.HasPrefix(version, "4.") {
				uiChooseTest(t, m, "更新核心")
				if m.screen != "menu" || !strings.Contains(m.title, "保留当前 Codex CLI") {
					t.Fatalf("layout upgrade should not ask for CLI version: %s %s", m.screen, m.title)
				}
				uiChooseTest(t, m, "安全执行")
				if m.screen != "confirm" || !strings.Contains(m.detail, "目录布局 2 → 3") || !strings.Contains(m.detail, "无需卸载") {
					t.Fatalf("layout plan missing before confirmation: %s %s", m.screen, m.detail)
				}
			}
		})
	}
}

func TestUIV4UpdateRemainsAvailableAfterScanAndRefresh(t *testing.T) {
	a := engineApp(t)
	a.S.Installed = true
	a.S.MaintenanceVersion = 2
	a.RunCommand = nil
	engineFile(t, a.P.Binary(), "#!/bin/sh\nprintf '4.2.2\\n'\n")
	ctx := context.Background()
	m := &uiModel{ctx: ctx, parentCtx: ctx, app: a, actions: UIActions{
		Inventory: func(ctx context.Context) (Inventory, error) {
			return Inventory{}, ctx.Err()
		},
	}}
	m.home()
	scan := m.discover(uiShow((*uiModel).home))
	scanCtx := m.ctx
	uiDrain(t, m, scan)
	if scanCtx.Err() == nil {
		t.Fatal("completed scan context was not released")
	}
	if view := m.View(); !strings.Contains(view, "核心可更新") || strings.Contains(view, "旧目录布局") {
		t.Fatalf("home did not show a concise update notice: %s", view)
	}
	uiChooseTest(t, m, "部署管理")
	assertAvailable := func() {
		t.Helper()
		if item := uiFind(t, m, "更新核心"); item.disabled != "" {
			t.Fatalf("version probe failed after completed UI work: %s", item.disabled)
		}
	}
	assertAvailable()
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	assertAvailable()
	uiChooseTest(t, m, "更新核心")
	uiChooseTest(t, m, "安全执行")
	if m.screen != "confirm" || !strings.Contains(m.detail, "4.2.2 → "+Version) {
		t.Fatalf("version probe failed before confirmation: %s %v", m.detail, m.err)
	}
	a.S.MaintenanceVersion = 3
	engineFile(t, a.P.Binary(), "#!/bin/sh\nprintf '"+Version+"\\n'\n")
	uiDrain(t, m, m.discover(uiShow((*uiModel).home)))
	if strings.Contains(m.View(), "核心可更新") || m.coreUpdate.text != "" {
		t.Fatal("refresh kept a stale update notice")
	}
}

func TestUICoreUpdateNoticeReflectsCompatibilityAndVersion(t *testing.T) {
	for _, tc := range []struct {
		version      string
		layout       int
		text         string
		incompatible bool
	}{
		{"4.0.0", 0, "核心可更新", false},
		{"4.2.2", 2, "核心可更新", false},
		{"4.4.0", 3, "核心可更新", false},
		{Version, 3, "", false},
		{"4.4.10", 3, "", false},
		{"3.9.0", 2, "已部署的核心与当前管理器不兼容", true},
		{"4.2.2", 99, "已部署的核心与当前管理器不兼容", true},
		{"unknown", 2, "已部署的核心与当前管理器不兼容", true},
	} {
		t.Run(fmt.Sprintf("%s-layout%d", tc.version, tc.layout), func(t *testing.T) {
			a := engineApp(t)
			a.S.Installed = true
			a.S.MaintenanceVersion = tc.layout
			a.RunCommand = func(ctx context.Context, _ string, _, _ []string) ([]byte, error) {
				return []byte(tc.version + "\n"), ctx.Err()
			}
			status := a.coreUpdateStatus(context.Background())
			if status.text != tc.text || status.incompatible != tc.incompatible {
				t.Fatalf("incorrect update notice: %+v", status)
			}
			m := &uiModel{app: a, coreUpdate: status}
			m.home()
			view := m.View()
			if tc.text != "" && !strings.Contains(view, tc.text) {
				t.Fatalf("notice missing from home: %s", view)
			}
			if strings.Contains(view, "旧目录布局") || strings.Contains(view, "v3.x") {
				t.Fatalf("detailed compatibility warning leaked onto home: %s", view)
			}
		})
	}
}

func TestUIRollbackExcludesHistoryFromPreviousLayout(t *testing.T) {
	a := engineApp(t)
	a.S.Installed = true
	old := Transaction{ID: "old", Action: "update", Previous: State{MaintenanceVersion: 2}}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	engineFile(t, filepath.Join(a.P.Data, "history", "old.json"), string(raw))
	m := &uiModel{ctx: context.Background(), app: a}
	if m.rollbackAvailable() {
		t.Fatal("cross-layout history enables rollback")
	}
	result := m.history()().(uiResult)
	if result.err != nil || !strings.Contains(result.text, "不支持跨布局回滚") {
		t.Fatalf("history hides rollback constraint: %+v", result)
	}
	current := Transaction{ID: "current", Action: "update", Previous: State{MaintenanceVersion: 3}}
	raw, err = json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	engineFile(t, filepath.Join(a.P.Data, "history", "current.json"), string(raw))
	if !m.rollbackAvailable() {
		t.Fatal("same-layout history should enable rollback")
	}
}

func TestUIWaitIdleRequiresConfirmationAndUsesSafeOperation(t *testing.T) {
	called := false
	m := &uiModel{ctx: context.Background(), app: &App{}}
	m.actions.Update = func(context.Context, string, bool) error { t.Fatal("selected immediate update"); return nil }
	m.actions.UpdateWhenIdle = func(_ context.Context, version string, timeout time.Duration) error {
		called = true
		if version != "" || timeout != 30*time.Minute {
			t.Fatal("lost selected update constraints")
		}
		return nil
	}
	m.updateChoice("更新工具", "")
	uiChooseTest(t, m, "等待空闲后更新")
	if called || m.screen != "confirm" {
		t.Fatal("missing confirmation")
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if called {
		t.Fatal("Enter implicitly agreed to update")
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if !called {
		t.Fatal("confirmed waiting update was not invoked")
	}
}

func TestUIMaintenanceOmitsRemovedLegacyUpdaterOperation(t *testing.T) {
	a := engineApp(t)
	a.S.Installed = true
	m := &uiModel{ctx: context.Background(), app: a}
	m.maintenanceMenu()
	for _, item := range m.items {
		if strings.Contains(item.label, "updater") {
			t.Fatal("absent updater offered")
		}
	}
	engineFile(t, filepath.Join(a.P.Data, ".marker"), "test")
	engineFile(t, filepath.Join(a.S.CodexHome, "app-server-daemon", "app-server-updater.pid"), "unverified")
	m.maintenanceMenu()
	for _, item := range m.items {
		if strings.Contains(item.label, "updater") {
			t.Fatal("removed updater operation was offered")
		}
	}
}
