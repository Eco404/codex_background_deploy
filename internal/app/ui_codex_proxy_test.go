package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func proxyUIFixture(t *testing.T) (*uiModel, string) {
	t.Helper()
	a := componentTestApp(t)
	root := filepath.Join(a.P.Home, ".local/share/code-server/extensions")
	settings := filepath.Join(a.P.Home, ".local/share/code-server/User/settings.json")
	m := &uiModel{networkReady: true, ctx: context.Background(), app: a}
	m.installWizard()
	m.options.Roots = []string{root}
	m.installComponents()
	return m, settings
}

func TestUICodexProxyOptionalDraftRequiresFinalConfirmation(t *testing.T) {
	m, settings := proxyUIFixture(t)
	called := false
	m.actions.Install = func(_ context.Context, opt InstallOptions) error {
		called = true
		if opt.CodexProxy == nil || opt.CodexProxy.URL != "http://user:secret@127.0.0.1:7890" || len(opt.CodexProxy.SettingsPaths) != 1 || opt.CodexProxy.SettingsPaths[0] != settings {
			t.Fatalf("proxy choices not passed to installation: %+v", opt.CodexProxy)
		}
		return nil
	}
	if m.options.CodexProxy != nil {
		t.Fatal("runtime proxy enabled by default")
	}
	uiChooseTest(t, m, "[ ] Codex 网络代理")
	m.input = "http://user:secret@127.0.0.1:7890"
	if !strings.Contains(m.View(), m.input) {
		t.Fatal("proxy address should be visible while editing")
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.options.CodexProxy != nil || called {
		t.Fatal("cancelled proxy draft changed installation")
	}
	uiChooseTest(t, m, "[ ] Codex 网络代理")
	m.onInput(m, "http://user:secret@127.0.0.1:7890")
	if strings.Contains(m.note, "secret") || !strings.Contains(m.note, "其他") {
		t.Fatal("scope notice missing or credentials leaked")
	}
	uiChooseTest(t, m, "加入部署计划")
	uiChooseTest(t, m, "预览并确认")
	if !strings.Contains(m.detail, settings) || !strings.Contains(m.detail, filepath.Join(m.app.S.CodexHome, ".env")) || strings.Contains(m.detail, "secret") {
		t.Fatalf("incomplete/redaction failed proxy preview: %s", m.detail)
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if called {
		t.Fatal("Enter implicitly authorized proxy changes")
	}
	if _, err := os.Stat(settings); !os.IsNotExist(err) {
		t.Fatal("wizard changed settings before confirmation")
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if !called {
		t.Fatal("confirmed install did not execute")
	}
}

func TestUICodexProxyUnknownRootRequiresExplicitSettingsPath(t *testing.T) {
	m, _ := proxyUIFixture(t)
	m.options.Roots = []string{filepath.Join(m.app.P.Home, "custom-extensions")}
	m.beginCodexProxy(true)
	m.onInput(m, "http://127.0.0.1:7890")
	if len(m.codexProxyDraft.SettingsPaths) != 0 || uiFind(t, m, "加入部署计划").disabled == "" {
		t.Fatal("unknown root guessed a global settings file")
	}
	uiChooseTest(t, m, "添加 / 指定")
	m.onInput(m, "relative/settings.json")
	if m.err == nil || len(m.codexProxyDraft.SettingsPaths) != 0 {
		t.Fatal("relative settings path accepted")
	}
	settings := filepath.Join(m.app.P.Home, "custom-data/User/settings.json")
	m.onInput(m, settings)
	uiChooseTest(t, m, "加入部署计划")
	if m.options.CodexProxy == nil || m.options.CodexProxy.SettingsPaths[0] != settings {
		t.Fatal("explicit settings path not used")
	}
	uiChooseTest(t, m, "[x] Codex 网络代理")
	if m.options.CodexProxy != nil {
		t.Fatal("proxy cannot be deselected")
	}
}

func TestUICodexProxyMaintenanceNeedsConfirmationAndCanRecoverStoppedCore(t *testing.T) {
	m, settings := proxyUIFixture(t)
	m.app.S.Installed = true
	m.app.S.SelectedRoots = m.options.Roots
	m.inventory.ServiceState = "stopped"
	called := false
	m.actions.ConfigureProxy = func(_ context.Context, opt CodexProxyOptions) error {
		called = true
		if !opt.Yes || len(opt.SettingsPaths) != 1 || opt.SettingsPaths[0] != settings {
			t.Fatal("explicit confirmation or target lost")
		}
		return nil
	}
	m.codexProxyMenu()
	if uiFind(t, m, "恢复修改前").disabled == "" {
		t.Fatal("restore available without a proxy record")
	}
	uiChooseTest(t, m, "配置代理")
	m.onInput(m, "http://127.0.0.1:7890")
	uiChooseTest(t, m, "预览并确认代理")
	if !strings.Contains(m.detail, settings) || called {
		t.Fatal("maintenance skipped preview")
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if !called {
		t.Fatal("stopped core prevented configuration repair")
	}
}

func TestUICodexProxyPreventsIncompatibleCoreRollback(t *testing.T) {
	m, _ := proxyUIFixture(t)
	m.app.S.Installed = true
	m.app.S.CodexProxy = &CodexProxyState{URL: "http://127.0.0.1:7890"}
	m.deploymentMenu()
	if reason := uiFind(t, m, "回滚核心").disabled; !strings.Contains(reason, "恢复修改前") {
		t.Fatalf("core rollback must explain proxy restoration prerequisite: %s", reason)
	}
}

func TestUICodexProxyReusesExplicitExistingSelection(t *testing.T) {
	m, _ := proxyUIFixture(t)
	settings := filepath.Join(m.app.P.Home, "custom/User/settings.json")
	m.app.S.CodexProxy = &CodexProxyState{
		URL:   "http://user:secret@127.0.0.1:7890",
		Files: []codexProxyFile{{Kind: "settings", Path: settings}},
	}
	m.beginCodexProxy(false)
	if m.input != m.app.S.CodexProxy.URL || !strings.Contains(m.View(), m.input) {
		t.Fatal("existing proxy should be prefilled and visible")
	}
	if paths := m.codexProxyDraft.SettingsPaths; len(paths) != 1 || paths[0] != settings {
		t.Fatalf("existing manual target lost: %v", paths)
	}
}
