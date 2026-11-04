package app

import (
	"fmt"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *uiModel) codexProxyMenu() {
	restoreReason := m.coreBlock()
	if restoreReason == "" && m.app.S.CodexProxy == nil {
		restoreReason = "没有本工具配置的代理记录"
	}
	m.menu("Codex 网络代理", uiShow((*uiModel).deploymentMenu),
		m.choice("配置代理 · 同步 .env 与 IDE", m.coreBlock(), func(m *uiModel) tea.Cmd {
			return m.beginCodexProxy(false)
		}),
		m.choice("恢复修改前的代理设置", restoreReason, func(m *uiModel) tea.Cmd {
			plan, err := m.app.PlanRestoreCodexProxy()
			if err != nil {
				m.err = err
				return nil
			}
			return m.confirm(plan.Summary(), false, func() tea.Msg {
				if m.actions.RestoreProxy == nil {
					return unavailable()
				}
				return uiResult{err: m.actions.RestoreProxy(m.ctx, true, false), text: "代理设置已恢复；请在后台空闲时重启，并重载 IDE"}
			})
		}))
	m.note = m.app.CurrentCodexProxySummary()
	m.resultTo = uiShow((*uiModel).codexProxyMenu)
	m.refreshTo = m.resultTo
}

func (m *uiModel) codexProxyBack() uiRoute {
	if m.codexProxyForInstall {
		return uiShow((*uiModel).installComponents)
	}
	return uiShow((*uiModel).codexProxyMenu)
}

func (m *uiModel) codexProxyRoots() []string {
	if m.codexProxyForInstall {
		return m.options.Roots
	}
	return m.app.S.SelectedRoots
}

func (m *uiModel) beginCodexProxy(installing bool) tea.Cmd {
	m.codexProxyForInstall = installing
	m.codexProxyDraft = CodexProxyOptions{}
	if !installing && m.app.S.CodexProxy != nil {
		m.codexProxyDraft.URL = m.app.S.CodexProxy.URL
		for _, file := range m.app.S.CodexProxy.Files {
			if file.Kind == "settings" {
				m.codexProxyDraft.SettingsPaths = append(m.codexProxyDraft.SettingsPaths, file.Path)
			}
		}
	} else {
		for _, target := range m.app.CodexProxyTargets(m.codexProxyRoots()) {
			if target.Path != "" && target.Reason == "" && !hasString(m.codexProxyDraft.SettingsPaths, target.Path) {
				m.codexProxyDraft.SettingsPaths = append(m.codexProxyDraft.SettingsPaths, target.Path)
			}
		}
	}
	m.ask("Codex 代理地址（http:// 或 https://；Ctrl+U 清空）", func(m *uiModel, value string) tea.Cmd {
		if err := ValidateCodexProxyURL(value); err != nil {
			m.err = err
			return nil
		}
		m.codexProxyDraft.URL = value
		m.codexProxyTargetMenu()
		return nil
	})
	if m.codexProxyDraft.URL != "" {
		m.input = m.codexProxyDraft.URL
	} else if m.app.Network.ProxyMode == "custom" && ValidateCodexProxyURL(m.app.Network.Proxy) == nil {
		m.input = m.app.Network.Proxy
	}
	m.backTo = m.codexProxyBack()
	return nil
}

func (m *uiModel) codexProxyTargetMenu() {
	items := []uiItem{}
	for _, path := range m.codexProxyDraft.SettingsPaths {
		path := path
		items = append(items, m.item("[x] "+path+"（选择以移除）", func(m *uiModel) tea.Cmd {
			paths := []string{}
			for _, existing := range m.codexProxyDraft.SettingsPaths {
				if existing != path {
					paths = append(paths, existing)
				}
			}
			m.codexProxyDraft.SettingsPaths = paths
			m.codexProxyTargetMenu()
			return nil
		}))
	}
	items = append(items, m.item("添加 / 指定 settings.json 路径", func(m *uiModel) tea.Cmd {
		m.ask("目标 IDE 的 settings.json 绝对路径（仅此文件）", func(m *uiModel, path string) tea.Cmd {
			if !filepath.IsAbs(path) || filepath.Base(path) != "settings.json" || strings.ContainsAny(path, "\x00\r\n") {
				m.err = fmt.Errorf("请输入以 settings.json 结尾的绝对路径")
				return nil
			}
			path = filepath.Clean(path)
			if !hasString(m.codexProxyDraft.SettingsPaths, path) {
				m.codexProxyDraft.SettingsPaths = append(m.codexProxyDraft.SettingsPaths, path)
			}
			m.codexProxyTargetMenu()
			return nil
		})
		m.backTo = uiShow((*uiModel).codexProxyTargetMenu)
		return nil
	}))
	reason := ""
	if len(m.codexProxyDraft.SettingsPaths) == 0 {
		reason = "请指定目标 IDE 的 settings.json，避免修改错误的 IDE"
	}
	label := "预览并确认代理设置"
	if m.codexProxyForInstall {
		label = "加入部署计划（最终预览后确认）"
	}
	items = append(items, m.choice(label, reason, func(m *uiModel) tea.Cmd {
		opt := m.codexProxyDraft
		opt.SettingsPaths = append([]string(nil), opt.SettingsPaths...)
		plan, err := m.app.PlanCodexProxy(opt, m.codexProxyRoots())
		if err != nil {
			m.err = err
			return nil
		}
		if m.codexProxyForInstall {
			m.options.CodexProxy = &opt
			m.installComponents()
			return nil
		}
		return m.confirm(plan.Summary(), false, func() tea.Msg {
			if m.actions.ConfigureProxy == nil {
				return unavailable()
			}
			opt.Yes = true
			return uiResult{err: m.actions.ConfigureProxy(m.ctx, opt), text: "代理配置已同步；请在后台空闲时重启服务，并重载 IDE"}
		})
	}))
	m.menu("Codex 网络代理 · 确认目标 IDE", m.codexProxyBack(), items...)
	m.note = "代理：" + redactNetworkURL(m.codexProxyDraft.URL) + "\n同步 Codex .env 和下列 IDE 代理字段；其他配置保留。\n这些 IDE 中其他遵循 HTTP 代理设置的扩展也会受影响。下载代理在「下载设置」中单独选择。"
	for _, target := range m.app.CodexProxyTargets(m.codexProxyRoots()) {
		if target.Reason != "" {
			m.note += "\n需要指定路径：" + target.Root + " · " + target.Reason
		}
	}
}
