package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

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
