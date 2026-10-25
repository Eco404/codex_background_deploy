package app

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

func (m *uiModel) codexAppMaintenanceOptions() tea.Cmd {
	c := m.app.S.Components["codexapp"]
	if c == nil {
		m.err = fmt.Errorf("CodexApp 尚未登记，请刷新后安装")
		return nil
	}
	if m.componentAction == "update" {
		if c.Ownership != "reused" {
			return m.codexAppUpdateVersion()
		}
		m.menu("更新 CodexApp · 已有 npm 安装", m.componentParent(),
			m.choice("更新现有安装（允许修改此 npm 目录）", m.app.CodexAppExternalBlock(), func(m *uiModel) tea.Cmd {
				m.componentOptions.ManageExternal = true
				return m.codexAppUpdateVersion()
			}))
		m.note = "此程序由其他方式安装，更新需要明确选择。\n入口：" + c.Path + "\n仅更新 CodexApp；保留密码、端口、Node 与后台连接。"
		return nil
	}
	if c.Ownership != "reused" {
		return m.componentConfirm()
	}
	m.menu("卸载 CodexApp · 选择范围", m.componentParent(),
		m.item("停止 Web 并解除引用（保留程序包）", func(m *uiModel) tea.Cmd {
			m.componentOptions.ManageExternal = false
			return m.componentConfirm()
		}),
		m.choice("同时卸载现有 npm 程序包", m.app.CodexAppExternalBlock(), func(m *uiModel) tea.Cmd {
			m.componentOptions.ManageExternal = true
			return m.componentConfirm()
		}))
	m.note = "入口：" + c.Path + "\n两种方式都会停止本工具启动的 Web 服务并清理其配置。Codex 后台、认证和会话保留。"
	return nil
}

func (m *uiModel) codexAppUpdateVersion() tea.Cmd {
	m.ask("CodexApp 目标版本（留空查询最新版）", func(m *uiModel, version string) tea.Cmd {
		version = strings.TrimSpace(version)
		if version != "" && version != "latest" && !componentVersion.MatchString(version) {
			m.err = fmt.Errorf("请输入明确版本号，或留空查询最新版")
			return nil
		}
		m.componentOptions.Version = version
		return m.componentConfirm()
	})
	m.backTo = m.componentParent()
	return nil
}
