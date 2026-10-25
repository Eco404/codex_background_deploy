package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestUICodexAppUpdateAvailability(t *testing.T) {
	a := componentTestApp(t)
	root := a.componentRoot("codexapp")
	node := filepath.Join(t.TempDir(), "node")
	for _, path := range []string{node, filepath.Join(filepath.Dir(node), "npm")} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	c := &Component{Name: "codexapp", Status: "installed", Ownership: "managed", Path: root, Options: map[string]string{"node": node}}
	a.S.Components["codexapp"] = c
	m := &uiModel{ctx: context.Background(), app: a, component: "codexapp"}
	m.componentMenu()
	if uiFind(t, m, "更新 CodexApp").disabled != "" {
		t.Fatal("installed app with Node/npm should allow update")
	}
	if err := os.Remove(filepath.Join(filepath.Dir(node), "npm")); err != nil {
		t.Fatal(err)
	}
	m.componentMenu()
	if uiFind(t, m, "更新 CodexApp").disabled == "" {
		t.Fatal("update offered without npm")
	}
	c.Status = "available"
	m.componentMenu()
	for _, item := range m.items {
		if strings.HasPrefix(item.label, "更新") {
			t.Fatal("unconfigured external app must not offer update")
		}
	}
}

func TestUICodexAppExternalUninstallKeepsSafeDefault(t *testing.T) {
	a := componentTestApp(t)
	a.S.Components["codexapp"] = &Component{Name: "codexapp", Status: "available", Ownership: "reused", Path: "/unknown/codexapp", Options: map[string]string{}}
	m := &uiModel{ctx: context.Background(), app: a, component: "codexapp", componentAction: "uninstall"}
	m.codexAppMaintenanceOptions()
	if uiFind(t, m, "停止 Web 并解除引用").disabled != "" {
		t.Fatal("safe removal must remain available for an unknown external layout")
	}
	if uiFind(t, m, "同时卸载现有 npm 程序包").disabled == "" {
		t.Fatal("unknown external layout must not be deletable")
	}
	if m.componentOptions.ManageExternal || m.pending != nil {
		t.Fatal("entering scope selection authorized an external package mutation")
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.title != "组件 · codexapp" || m.componentOptions.ManageExternal {
		t.Fatal("cancelling uninstall did not return safely")
	}
}

func TestUICodexAppVersionRejectsPackageSpecBeforeDownload(t *testing.T) {
	m := &uiModel{ctx: context.Background(), app: &App{}, component: "codexapp", componentAction: "update"}
	m.codexAppUpdateVersion()
	for _, version := range []string{"file:/tmp/package", "git+https://example.com/pkg", "^0.1.0", "0.1.0; echo bad"} {
		m.onInput(m, version)
		if m.err == nil || m.networkReady || m.componentOptions.Version != "" || m.pending != nil {
			t.Fatalf("invalid package spec advanced to update: %q", version)
		}
	}
}

func TestUICodexAppUpdatePreviewsExternalScopeAndNetworkBeforeConfirmation(t *testing.T) {
	a := componentTestApp(t)
	link, _, node, _ := codexAppNPMFixture(t, a.P.Home)
	prefix := filepath.Join(a.P.Home, "apps/codexapp")
	discoveryFixture(t, filepath.Join(prefix, "package.json"), `{"private":true,"dependencies":{"codexapp":"0.1.90"}}`)
	discoveryFixture(t, filepath.Join(prefix, "package-lock.json"), `{"lockfileVersion":3,"packages":{"":{"dependencies":{"codexapp":"0.1.90"}},"node_modules/codexapp":{"version":"0.1.90"}}}`)
	discoveryFixture(t, filepath.Join(filepath.Dir(node), "npm"), "#!/bin/sh\nexit 1\n")
	a.S.Components["codexapp"] = &Component{Name: "codexapp", Path: link, Ownership: "reused", Status: "installed", Options: map[string]string{"node": node}}
	called := false
	m := &uiModel{ctx: context.Background(), app: a, component: "codexapp", actions: UIActions{
		Component: func(_ context.Context, action, name string, opts ComponentOptions) error {
			called = true
			if action != "update" || name != "codexapp" || !opts.ManageExternal || opts.Version != "" || !opts.Yes {
				t.Fatalf("wrong update authorization: %s %s %+v", action, name, opts)
			}
			return nil
		},
	}}
	m.componentMenu()
	uiChooseTest(t, m, "更新 CodexApp")
	if m.componentOptions.ManageExternal || called {
		t.Fatal("entering update implicitly authorized external changes")
	}
	uiChooseTest(t, m, "更新现有安装")
	m.onInput(m, "")
	if !strings.Contains(m.title, "镜像源") || m.pending != nil || called {
		t.Fatal("update skipped network selection or executed before confirmation")
	}
	uiChooseTest(t, m, "使用官方源")
	uiChooseTest(t, m, "不使用代理")
	if m.screen != "confirm" || !strings.Contains(m.detail, prefix) || !strings.Contains(m.detail, "密码") || !strings.Contains(m.detail, "官方源") || called {
		t.Fatalf("incomplete update preview: %s %s %v", m.screen, m.detail, m.err)
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if called {
		t.Fatal("Enter implicitly confirmed update")
	}
	uiKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if !called {
		t.Fatal("explicit confirmation did not apply update")
	}
}
