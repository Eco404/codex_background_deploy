package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type uiResult struct {
	text               string
	err                error
	inventory          *Inventory
	coreUpdate         uiCoreUpdate
	backups            []Backup
	resume             uiRoute
	deploymentComplete bool
}
type uiCancelMsg struct{}
type uiRoute func(*uiModel) tea.Cmd

func uiShow(show func(*uiModel)) uiRoute {
	return func(m *uiModel) tea.Cmd { show(m); return nil }
}

type uiItem struct {
	label    string
	action   func(*uiModel) tea.Cmd
	disabled string
}

// Only presentation state is restored when leaving an input or confirmation.
// Menus render again from current selections and refreshed deployment state.
type uiPage struct {
	screen, title, detail, note, input, inputLabel string
	items                                          []uiItem
	cursor                                         int
	err                                            error
	onInput                                        func(*uiModel, string) tea.Cmd
	backTo, refreshTo                              uiRoute
	resultOutput                                   string
	deploymentComplete                             bool
}
type uiModel struct {
	uiPage
	ctx                        context.Context
	app                        *App
	actions                    UIActions
	inventory                  Inventory
	coreUpdate                 uiCoreUpdate
	busy                       bool
	resultTo                   uiRoute
	refreshNeeded              bool
	pending                    func() tea.Msg
	confirmStage               int
	destructive                bool
	options                    InstallOptions
	roots                      []string
	selected                   map[string]bool
	component, componentAction string
	componentOptions           ComponentOptions
	componentForInstall        bool
	pendingCodexApp            *ComponentOptions
	backups                    []Backup
	width, height, scroll      int
	manualScroll               bool
	progress                   *uiProgress
	started                    time.Time
	frame                      int
	networkReady               bool
	networkDraft               NetworkOptions
	networkNext, networkBack   uiRoute
	codexProxyDraft            CodexProxyOptions
	codexProxyForInstall       bool
	parentCtx                  context.Context
	cancel                     context.CancelFunc
	cancelling                 bool
	quitAfterResult            bool
	startupNotice              string
}

var uiTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("81"))
var uiSelected = lipgloss.NewStyle().Foreground(lipgloss.Color("120"))
var uiError = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
var uiNotice = lipgloss.NewStyle().Foreground(lipgloss.Color("120"))

func RunUI(ctx context.Context, a *App, actions UIActions, startupNotices ...string) error {
	progress := &uiProgress{app: a}
	out, stderr := a.Out, a.Err
	a.Out, a.Err = progress, progress
	defer func() { a.Out, a.Err = out, stderr }()
	m := &uiModel{ctx: ctx, parentCtx: ctx, app: a, actions: actions, selected: map[string]bool{}, progress: progress, startupNotice: strings.Join(startupNotices, "\n")}
	m.home()
	program := tea.NewProgram(m, tea.WithAltScreen(), tea.WithoutSignalHandler())
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			program.Send(uiCancelMsg{})
		case <-done:
		}
	}()
	_, err := program.Run()
	return err
}
func (m *uiModel) Init() tea.Cmd { return tea.Batch(m.discover(uiShow((*uiModel).home)), uiTick()) }
func (m *uiModel) discover(resume uiRoute) tea.Cmd {
	m.startBusy("正在扫描环境")
	return func() tea.Msg {
		var inv Inventory
		var err error
		if m.actions.Inventory != nil {
			inv, err = m.actions.Inventory(m.ctx)
		} else {
			inv, err = m.app.Discover(m.ctx)
		}
		var update uiCoreUpdate
		if err == nil {
			update = m.app.coreUpdateStatus(m.ctx)
		}
		return uiResult{inventory: &inv, coreUpdate: update, err: err, resume: resume}
	}
}
func (m *uiModel) menu(title string, parent uiRoute, items ...uiItem) {
	m.uiPage = uiPage{screen: "menu", title: title, items: items, backTo: parent}
	m.scroll = 0
	m.manualScroll = false
}
func (m *uiModel) returnHere() uiRoute {
	page := m.uiPage
	page.err = nil
	return func(m *uiModel) tea.Cmd {
		m.uiPage = page
		m.pending = nil
		m.confirmStage = 0
		return nil
	}
}
func (m *uiModel) back() tea.Cmd {
	if m.backTo != nil {
		return m.backTo(m)
	}
	return nil
}
func (m *uiModel) leaveResult() tea.Cmd {
	resume := m.resultTo
	if resume == nil {
		resume = uiShow((*uiModel).home)
	}
	if m.refreshNeeded {
		m.refreshNeeded = false
		return m.discover(resume)
	}
	return resume(m)
}
func (m *uiModel) item(label string, fn func(*uiModel) tea.Cmd) uiItem {
	return uiItem{label: label, action: fn}
}
func (m *uiModel) choice(label, reason string, fn func(*uiModel) tea.Cmd) uiItem {
	if reason == "" {
		return m.item(label, fn)
	}
	return uiItem{label: label, disabled: reason, action: func(m *uiModel) tea.Cmd { m.err = fmt.Errorf("%s", reason); return nil }}
}
func (m *uiModel) home() {
	m.menu("Codex Background · "+Version, nil,
		m.item("部署管理", uiShow((*uiModel).deploymentMenu)),
		m.item("运行与维护", uiShow((*uiModel).maintenanceMenu)),
		m.item("备份与文件", uiShow((*uiModel).filesMenu)),
		m.item("退出", func(*uiModel) tea.Cmd { return tea.Quit }),
	)
	m.resultTo = uiShow((*uiModel).home)
	m.refreshTo = m.resultTo
}
func (m *uiModel) deploymentMenu() {
	items := []uiItem{}
	note := "首次部署：选择扩展目录、Codex 环境和后台方式，预览后确认安装。"
	if !m.app.S.Installed {
		items = append(items, m.choice("安装后台", m.mutationBlock(), func(m *uiModel) tea.Cmd {
			m.installWizard()
			return nil
		}))
	} else {
		note = "核心已安装。可在此管理组件和版本；检查服务或修复 Codex 插件后台连接请进入「运行与维护」。"
	}
	items = append(items, m.item("可选组件", uiShow((*uiModel).components)))
	items = append(items, m.item("下载设置 · 镜像源与代理", func(m *uiModel) tea.Cmd {
		return m.networkWizard(uiShow((*uiModel).deploymentMenu), uiShow((*uiModel).deploymentMenu))
	}))
	if m.app.S.Installed {
		items = append(items, m.item("Codex 网络代理 · .env 与 IDE", uiShow((*uiModel).codexProxyMenu)))
		rollbackReason := m.coreBlock()
		if rollbackReason == "" && m.app.S.CodexProxy != nil {
			rollbackReason = "请先在 Codex 网络代理中恢复修改前的设置"
		}
		if rollbackReason == "" && !m.rollbackAvailable() {
			rollbackReason = "没有可回滚的更新记录"
		}
		uninstallReason := m.coreBlock()
		if m.app.S.Components["codexapp"] != nil {
			uninstallReason = "先卸载或解除 CodexApp 对核心的引用"
		}
		items = append(items,
			m.choice("更新核心", m.updateBlock(), func(m *uiModel) tea.Cmd {
				if m.app.layoutUpgradeRequired() {
					return m.updateChoice("更新核心与目录布局；保留当前 Codex CLI 版本", "")
				}
				if m.app.S.Codex.Source != "managed" {
					return m.updateChoice("更新工具到当前安装包；继续复用现有 Codex", "")
				}
				return m.ask("本工具安装的 Codex CLI 目标版本（留空仅更新工具到当前安装包）", func(m *uiModel, s string) tea.Cmd {
					description := "更新工具到当前安装包"
					if s != "" {
						description += "，并更新本工具安装的 Codex CLI 至 " + s
					}
					return m.withNetwork(func(m *uiModel) tea.Cmd {
						return m.updateChoice(description+"\n"+m.app.Network.Summary(), s)
					})
				})
			}),
			m.item("更新历史 · 查看回滚事务 ID", func(m *uiModel) tea.Cmd { return m.history() }),
			m.choice("回滚核心", rollbackReason, func(m *uiModel) tea.Cmd {
				return m.ask("更新历史中的事务 ID（部署管理 → 更新历史可查看）", func(m *uiModel, s string) tea.Cmd {
					return m.forceChoice("回滚核心："+s, func(force bool) tea.Msg {
						if m.actions.Rollback == nil {
							return unavailable()
						}
						return uiResult{err: m.actions.Rollback(m.ctx, s, force), text: "回滚操作完成"}
					})
				})
			}),
			m.choice("卸载核心", uninstallReason, func(m *uiModel) tea.Cmd {
				return m.forceChoice("卸载核心并移除桥接入口；随后需重新安装 Codex 插件", func(force bool) tea.Msg {
					if m.actions.Uninstall == nil {
						return unavailable()
					}
					return uiResult{err: m.actions.Uninstall(m.ctx, force), text: "卸载操作完成"}
				})
			}),
		)
	}
	m.menu("部署管理", uiShow((*uiModel).home), items...)
	m.note = note
	m.resultTo = uiShow((*uiModel).deploymentMenu)
	m.refreshTo = m.resultTo
}
func (m *uiModel) maintenanceMenu() {
	items := []uiItem{
		m.choice("后台服务", func() string {
			if !m.app.S.Installed {
				return "核心后台尚未部署"
			}
			return ""
		}(), uiShow((*uiModel).serviceMenu)),
		m.item("只读诊断", func(m *uiModel) tea.Cmd { return m.readText(m.actions.Diagnose) }),
		m.choice("修复 Codex 插件后台连接", m.coreBlock(), func(m *uiModel) tea.Cmd {
			return m.confirm("检查已选择的 Codex 插件，让插件继续使用后台服务；必要时恢复后台连接所需的启动文件。", false, func() tea.Msg {
				if m.actions.Repair == nil {
					return unavailable()
				}
				return uiResult{err: m.actions.Repair(m.ctx), text: "Codex 插件后台连接配置修复完成；实际连接请在 IDE 中验证"}
			})
		}),
	}
	if m.app.hasPending() {
		items = append(items, m.item("恢复未完成事务", func(m *uiModel) tea.Cmd {
			return m.confirm("按操作记录将本工具管理的文件和服务恢复到中断前的状态", false, func() tea.Msg {
				if m.actions.Recover == nil {
					return unavailable()
				}
				return uiResult{err: m.actions.Recover(m.ctx), text: "事务恢复完成"}
			})
		}))
	}
	m.menu("运行与维护", uiShow((*uiModel).home), items...)
	m.resultTo = uiShow((*uiModel).maintenanceMenu)
	m.refreshTo = m.resultTo
}
func (m *uiModel) filesMenu() {
	relinkReason := m.app.legacyLayoutBlock()
	if m.app.hasPending() {
		relinkReason = "先恢复未完成事务，再重新关联目录"
	}
	m.menu("备份与文件", uiShow((*uiModel).home),
		m.item("备份管理", (*uiModel).loadBackups),
		m.choice("查看日志", m.app.logsUnavailableReason(), func(m *uiModel) tea.Cmd {
			m.startBusy("正在读取日志")
			return func() tea.Msg {
				if m.actions.Logs == nil {
					return uiResult{err: fmt.Errorf("日志功能不可用")}
				}
				return uiResult{text: m.actions.Logs()}
			}
		}),
		m.choice("清理日志、缓存和临时文件", m.cleanupBlock(), uiShow((*uiModel).dataMenu)),
		m.choice("重新关联安装器资料目录", relinkReason, func(m *uiModel) tea.Cmd {
			return m.ask("新安装器目录绝对路径（目录需已存在，可不含原 installer-data）", func(m *uiModel, target string) tea.Cmd {
				if !filepath.IsAbs(target) {
					m.err = fmt.Errorf("请输入安装器目录的绝对路径")
					return nil
				}
				return m.dataConfirm("relink", target)
			})
		}),
	)
	m.note = "安装器资料：" + m.app.P.Data + "\n后台运行数据：" + m.app.P.Runtime
	if m.app.S.MaintenanceVersion == 3 {
		m.note += "\ninstaller-data 保存安装器备份、日志与历史；删除不影响已安装服务。后台日志与自动维护资料留在运行目录。插件原入口不备份，解除接入后需重装插件。"
	} else if m.app.S.Installed {
		m.note += "\n检测到旧目录布局：Go 4.x 请先通过「部署管理 → 更新核心」升级，无需卸载；不支持 v3.x 及更早程序迁移。"
	}
	m.resultTo = uiShow((*uiModel).filesMenu)
	m.refreshTo = m.resultTo
}
func unavailable() tea.Msg { return uiResult{err: fmt.Errorf("此操作未配置")} }
func (m *uiModel) updateChoice(description, version string) tea.Cmd {
	title := description
	if m.app.layoutUpgradeRequired() {
		ctx := m.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		plan, err := m.app.LayoutUpgradePlan(ctx)
		if err != nil {
			m.err = err
			return nil
		}
		description += "\n" + plan
	}
	m.forceChoice(description, func(force bool) tea.Msg {
		if m.actions.Update == nil {
			return unavailable()
		}
		return uiResult{err: m.actions.Update(m.ctx, version, force), text: "更新操作完成"}
	})
	m.title = title
	wait := m.item("等待空闲后更新：最多等待 30 分钟", func(m *uiModel) tea.Cmd {
		return m.confirm(description+"\n在此界面等待连续空闲 10 秒，再重新检查并更新；最多等待 30 分钟。取消或超时不会强制切换。", false, func() tea.Msg {
			if m.actions.UpdateWhenIdle == nil {
				return unavailable()
			}
			return uiResult{err: m.actions.UpdateWhenIdle(m.ctx, version, 30*time.Minute), text: "空闲更新完成"}
		})
	})
	m.items = append(m.items[:1], append([]uiItem{wait}, m.items[1:]...)...)
	return nil
}
func (m *uiModel) forceChoice(description string, fn func(bool) tea.Msg) tea.Cmd {
	m.menu(description, m.returnHere(),
		m.item("安全执行：仅后台空闲时继续（默认）", func(m *uiModel) tea.Cmd {
			return m.confirm(description+"\n检查活跃任务；忙碌或无法确认空闲时拒绝执行。", false, func() tea.Msg { return fn(false) })
		}),
		m.item("强制执行：明确中断当前后台任务", func(m *uiModel) tea.Cmd {
			return m.confirm(description+"\n将绕过空闲检查，明确允许中断正在执行的任务。", true, func() tea.Msg { return fn(true) })
		}))
	return nil
}
func (m *uiModel) readText(fn func(context.Context) string) tea.Cmd {
	m.startBusy("正在读取状态")
	return func() tea.Msg {
		if fn == nil {
			return unavailable()
		}
		return uiResult{text: fn(m.ctx)}
	}
}
func (m *uiModel) ask(label string, fn func(*uiModel, string) tea.Cmd) tea.Cmd {
	m.backTo = m.returnHere()
	m.screen = "input"
	m.inputLabel = label
	m.input = ""
	m.onInput = fn
	m.err = nil
	return nil
}
func (m *uiModel) confirm(detail string, strong bool, fn func() tea.Msg) tea.Cmd {
	m.backTo = m.returnHere()
	m.screen = "confirm"
	m.detail = detail
	m.pending = fn
	m.confirmStage = 0
	m.destructive = strong
	m.err = nil
	return nil
}
func (m *uiModel) installWizard() {
	m.resultTo = uiShow((*uiModel).deploymentMenu)
	m.componentForInstall = false
	m.pendingCodexApp = nil
	m.options = InstallOptions{Yes: true, ComponentOptions: map[string]ComponentOptions{}}
	m.selected = map[string]bool{}
	m.roots = nil
	seen := map[string]bool{}
	for _, root := range m.inventory.ExtensionRoots {
		seen[root] = true
		m.roots = append(m.roots, root)
	}
	for _, ext := range m.inventory.Extensions {
		if !seen[ext.Root] {
			seen[ext.Root] = true
			m.roots = append(m.roots, ext.Root)
		}
	}
	sort.Strings(m.roots)
	m.rootMenu()
}
func (m *uiModel) rootMenu() {
	items := []uiItem{}
	for _, root := range m.roots {
		root := root
		mark := "[ ] "
		if m.selected[root] {
			mark = "[x] "
		}
		label := mark + root
		for _, ex := range m.inventory.Extensions {
			if ex.Root == root && ex.MissingEntry {
				label += "（安装时补建 Codex 入口）"
				break
			}
		}
		items = append(items, m.item(label, func(m *uiModel) tea.Cmd { m.selected[root] = !m.selected[root]; m.rootMenu(); return nil }))
	}
	items = append(items, m.item("添加扩展根目录", func(m *uiModel) tea.Cmd {
		return m.ask("扩展根目录绝对路径", func(m *uiModel, s string) tea.Cmd {
			if !strings.HasPrefix(s, "/") {
				m.err = fmt.Errorf("请输入绝对路径")
				return nil
			}
			m.roots = append(m.roots, s)
			m.selected[s] = true
			m.rootMenu()
			return nil
		})
	}), m.item("下一步：选择 Codex", func(m *uiModel) tea.Cmd {
		m.options.Roots = nil
		for _, root := range m.roots {
			if m.selected[root] {
				m.options.Roots = append(m.options.Roots, root)
			}
		}
		if len(m.options.Roots) == 0 {
			m.err = fmt.Errorf("请明确选择至少一个扩展根目录")
			return nil
		}
		m.codexMenu()
		return nil
	}))
	m.menu("安装 · 明确选择扩展目录（默认全不选）", uiShow((*uiModel).deploymentMenu), items...)
}
func (m *uiModel) codexMenu() {
	items := []uiItem{}
	for _, candidate := range m.inventory.Candidates["codex"] {
		c := candidate
		if !c.Compatible {
			continue
		}
		label := "复用 "
		if c.Source == "terminal" {
			label = "复用终端默认 Codex CLI · "
		}
		items = append(items, m.item(label+c.Version+" · "+c.Path, func(m *uiModel) tea.Cmd {
			m.options.CodexPath = c.Path
			m.options.CodexVersion = ""
			m.backendMenu()
			return nil
		}))
	}
	items = append(items, m.item("指定现有 Codex CLI 路径", func(m *uiModel) tea.Cmd {
		return m.ask("Codex CLI 绝对路径", func(m *uiModel, s string) tea.Cmd {
			if !strings.HasPrefix(s, "/") {
				m.err = fmt.Errorf("请输入绝对路径")
				return nil
			}
			m.options.CodexPath = s
			m.options.CodexVersion = ""
			m.backendMenu()
			return nil
		})
	}))
	if c := m.app.S.Components["codex-cli"]; c != nil && c.Status == "installed" {
		items = append(items, m.item("使用已登记的 Codex CLI · "+m.app.componentBinary("codex-cli"), func(m *uiModel) tea.Cmd {
			m.options.CodexPath, m.options.CodexVersion = "managed", ""
			m.backendMenu()
			return nil
		}))
	} else {
		for _, method := range []struct{ path, label string }{
			{"managed", "安装 Codex CLI（npm 全局安装）"},
			{"standalone", "安装 Codex CLI（独立版）"},
		} {
			items = append(items, m.item(method.label, func(m *uiModel) tea.Cmd {
				return m.ask("Codex CLI 版本（留空使用最新版）", func(m *uiModel, s string) tea.Cmd {
					m.options.CodexPath, m.options.CodexVersion = method.path, s
					m.backendMenu()
					return nil
				})
			}))
		}
	}
	m.menu("安装 · Codex CLI 运行时（优先复用兼容候选）", uiShow((*uiModel).rootMenu), items...)
}
func (m *uiModel) backendMenu() {
	items := []uiItem{}
	if m.inventory.Systemd {
		items = append(items, m.item("systemd 用户服务", func(m *uiModel) tea.Cmd {
			m.options.Backend = "systemd"
			m.options.EntrypointDir = ""
			m.installComponents()
			return nil
		}))
	}
	if m.inventory.Container {
		items = append(items, m.item("容器启动入口", func(m *uiModel) tea.Cmd {
			m.options.Backend = "container"
			m.options.Linger = false
			if m.inventory.EntrypointDir != "" {
				m.options.EntrypointDir = m.inventory.EntrypointDir
				m.installComponents()
				return nil
			}
			return m.ask("镜像实际执行的 entrypoint.d 绝对目录", func(m *uiModel, s string) tea.Cmd {
				if !strings.HasPrefix(s, "/") {
					m.err = fmt.Errorf("请输入绝对路径")
					return nil
				}
				m.options.EntrypointDir = s
				m.installComponents()
				return nil
			})
		}))
	}
	m.menu("安装 · 后台管理方式", uiShow((*uiModel).codexMenu), items...)
	if len(items) == 0 {
		m.err = fmt.Errorf("未发现可用后台；先检查 systemd 用户管理器或容器启动契约")
	}
}
func hasString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
func (m *uiModel) installComponents() {
	// Returning from an unfinished component form must not enable that component.
	configured := []string{}
	for _, name := range m.options.Components {
		if _, ok := m.options.ComponentOptions[name]; ok {
			configured = append(configured, name)
		}
	}
	m.options.Components = configured
	m.componentForInstall = false
	m.pendingCodexApp = nil
	names := m.componentNames()
	mark := "[x] "
	if m.options.NoAutoRestart {
		mark = "[ ] "
	}
	items := []uiItem{m.item(mark+"崩溃后自动重启（最多 5 次）", func(m *uiModel) tea.Cmd {
		m.options.NoAutoRestart = !m.options.NoAutoRestart
		m.installComponents()
		return nil
	})}
	if m.options.InstallsCodex() {
		options := m.options.codexShellOptions()
		items = append(items, m.item("Codex CLI · "+options.shellSummary(), func(m *uiModel) tea.Cmd {
			m.component = "codex-cli"
			m.componentAction = "install"
			m.componentForInstall = true
			m.componentOptions = options
			return m.shellMenu()
		}))
	}
	proxyMark := "[ ] "
	if m.options.CodexProxy != nil {
		proxyMark = "[x] "
	}
	items = append(items, m.item(proxyMark+"Codex 网络代理（同步 .env 与 IDE）", func(m *uiModel) tea.Cmd {
		if m.options.CodexProxy != nil {
			m.options.CodexProxy = nil
			m.installComponents()
			return nil
		}
		return m.beginCodexProxy(true)
	}))
	for _, name := range names {
		name := name
		mark := "[ ] "
		if hasString(m.options.Components, name) {
			mark = "[x] "
		}
		reason := m.componentInstallBlock(name, true)
		items = append(items, m.choice(mark+componentLabel(name), reason, func(m *uiModel) tea.Cmd {
			next := []string{}
			found := false
			for _, n := range m.options.Components {
				if n == name {
					found = true
				} else {
					next = append(next, n)
				}
			}
			if !found {
				next = append(next, name)
			}
			m.options.Components = next
			if !found {
				m.component = name
				m.componentAction = "install"
				m.componentOptions = ComponentOptions{Yes: true, ShellIntegration: true}
				m.componentForInstall = true
				m.componentCandidates()
				return nil
			}
			delete(m.options.ComponentOptions, name)
			m.installComponents()
			return nil
		}))
	}
	if m.options.Backend == "systemd" {
		mark := "[ ] "
		if m.options.Linger {
			mark = "[x] "
		}
		items = append(items, m.item(mark+"启用 linger（开机无需登录即可启动，注销后继续运行）", func(m *uiModel) tea.Cmd { m.options.Linger = !m.options.Linger; m.installComponents(); return nil }))
	}
	items = append(items, m.item("预览并确认", func(m *uiModel) tea.Cmd {
		return m.withNetwork(func(m *uiModel) tea.Cmd {
			description := fmt.Sprintf("操作：安装\n方式：%s\nCodex：%s 版本：%s\n扩展目录：\n  %s\n可选组件：%v", m.options.Backend, m.options.CodexPath, m.options.CodexVersion, strings.Join(m.options.Roots, "\n  "), m.options.Components)
			if m.options.InstallsCodex() {
				description += "\n" + m.app.codexInstallSummary(m.inventory, m.options)
				description += "\nCodex CLI · " + m.options.codexShellOptions().shellSummary()
			}
			if m.options.Backend == "systemd" {
				if m.options.Linger {
					description += "\nlinger：启用（开机无需登录即可启动，注销后继续运行）"
				} else {
					description += "\nlinger：不启用（保留系统现有设置；未开启时通常随用户登录启动）"
				}
			}
			if m.options.NoAutoRestart {
				description += "\n崩溃后自动重启：关闭；异常退出后需手动启动"
			} else {
				description += "\n崩溃后自动重启：开启，最多 5 次；连续协议健康 2 分钟后恢复额度。手动停止和维护期间不自动拉起。"
			}
			description += "\n" + m.app.Network.Summary()
			if m.options.CodexProxy != nil {
				plan, err := m.app.PlanCodexProxy(*m.options.CodexProxy, m.options.Roots)
				if err != nil {
					m.err = err
					return nil
				}
				description += "\n\n" + plan.Summary()
			} else {
				description += "\nCodex 网络代理：不修改现有 .env 和 IDE 设置"
			}
			for _, name := range m.options.Components {
				opt := m.options.ComponentOptions[name]
				if name == "branding" {
					description += "\ncode-server 图标目录：" + opt.MediaDir
					continue
				}
				if shellComponent(name) || opt.InstallNode {
					description += "\n" + name + " · " + opt.shellSummary()
				}
				if name == "marketplace" {
					description += "\n微软官方插件源：" + m.inventory.CodeServerProduct + "\n切换整个插件库，缺少插件源字段时自动添加，已是微软源则复用。手动重启 code-server 后生效。"
					continue
				}
				description += fmt.Sprintf("\n%s：path=%s version=%s port=%s password-file=%s 安装Node依赖=%v", name, opt.Path, opt.Version, opt.Port, opt.PasswordFile, opt.InstallNode)
				if name == "codexapp" && opt.PasswordFile == "" {
					description += "\n密码默认保存位置：" + m.app.CodexAppPasswordPath() + "（已有则保留，否则自动生成）"
				}
			}
			opts := m.options
			execute := func() tea.Msg {
				fn := m.actions.Install
				if fn == nil {
					return unavailable()
				}
				err := fn(m.ctx, opts)
				return uiResult{err: err, text: "安装操作完成；请检查扩展连接", deploymentComplete: err == nil}
			}
			return m.confirm(description, false, execute)
		})
	}))
	m.menu("安装 · 后台保护与可选组件（核心不依赖 Node）", uiShow((*uiModel).backendMenu), items...)
}
func componentLabel(name string) string {
	if name == "codex-cli" {
		return "Codex CLI"
	}
	if name == "branding" {
		return "code-server 图标替换 (branding)"
	}
	if name == "marketplace" {
		return "微软官方插件源 (marketplace)"
	}
	return name
}

func (m *uiModel) components() {
	items := []uiItem{}
	names := m.componentNames()
	if canConfigureShell(m.app.S.Components["codex-cli"]) {
		names = append([]string{"codex-cli"}, names...)
	}
	for _, name := range names {
		name := name
		items = append(items, m.item(componentLabel(name), func(m *uiModel) tea.Cmd {
			m.component = name
			m.componentForInstall = false
			m.componentOptions = ComponentOptions{Yes: true, ShellIntegration: true}
			m.componentMenu()
			return nil
		}))
	}
	m.menu("可选组件 · 默认不安装", uiShow((*uiModel).deploymentMenu), items...)
	m.resultTo = uiShow((*uiModel).components)
	m.refreshTo = m.resultTo
}
func (m *uiModel) componentMenu() {
	items := []uiItem{}
	actions := []string{"install"}
	c := m.app.S.Components[m.component]
	if c != nil {
		actions = []string{"uninstall"}
		if c.Status == "installed" {
			actions = append([]string{"repair"}, actions...)
			if m.component == "codexapp" {
				actions = append([]string{"update"}, actions...)
			}
		}
		if m.component == "codexapp" && (c.Status == "installed" || c.Status == "available") {
			actions = append([]string{"configure"}, actions...)
		}
		if canConfigureShell(c) {
			actions = append([]string{"configure"}, actions...)
		}
		if m.component == "codex-cli" && m.app.S.Installed {
			actions = []string{"configure"}
		}
	}
	for _, action := range actions {
		action := action
		labels := map[string]string{"install": "安装 / 复用", "repair": "校验组件", "uninstall": "卸载 / 解除引用", "configure": "修改配置", "update": "更新 CodexApp"}
		if shellComponent(m.component) {
			labels["configure"] = "配置 / 修复终端集成"
		}
		if m.component == "codexapp" {
			labels["uninstall"] = "卸载 CodexApp"
		}
		if m.component == "marketplace" {
			labels["install"] = "启用 / 复用微软官方插件源"
			labels["repair"] = "校验并重新应用插件源"
			labels["uninstall"] = "恢复原插件源 / 解除引用"
			if c != nil && c.Ownership == "reused" {
				labels["repair"] = "校验已有插件源"
			}
		}
		reason := m.componentActionBlock(action)
		items = append(items, m.choice(labels[action], reason, func(m *uiModel) tea.Cmd {
			m.componentAction = action
			m.componentForInstall = false
			m.componentOptions = ComponentOptions{Yes: true, ShellIntegration: true}
			m.pendingCodexApp = nil
			if action == "configure" {
				if shellComponent(m.component) {
					m.componentOptions.Shell = c.Options["shell_pending"]
					if rc := c.Options["shell_file"]; rc != "" && m.componentOptions.Shell == "" {
						m.componentOptions.Shell = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(rc), "."), "rc")
					}
					return m.shellMenu()
				}
				return m.codexAppOptions()
			}
			if m.component == "codexapp" && (action == "update" || action == "uninstall") {
				return m.codexAppMaintenanceOptions()
			}
			if action == "uninstall" || action == "repair" {
				return m.componentConfirm()
			}
			m.componentCandidates()
			return nil
		}))
	}
	m.menu("组件 · "+componentLabel(m.component), uiShow((*uiModel).components), items...)
	if c != nil {
		m.note = "状态：" + c.Status + " · " + c.Ownership + "\n路径：" + c.Path
		if shellComponent(m.component) {
			m.note += "\n" + shellStatus(c)
		}
	}
	m.resultTo = uiShow((*uiModel).componentMenu)
}
func (m *uiModel) componentParent() uiRoute {
	if m.componentForInstall {
		return uiShow((*uiModel).installComponents)
	}
	return uiShow((*uiModel).componentMenu)
}
func (m *uiModel) componentCandidates() {
	if m.component == "apti" || m.component == "marketplace" {
		m.componentConfirm()
		return
	}
	if m.component == "branding" {
		prompt := "请输入 code-server 图标目录（包含 favicon.ico 的 media 绝对路径）"
		if m.inventory.MediaDir != "" {
			prompt = "图标目录（留空使用 " + m.inventory.MediaDir + "）"
		}
		m.ask(prompt, func(m *uiModel, s string) tea.Cmd {
			media, err := brandingDirectory(m.inventory, s)
			if err != nil {
				m.err = err
				return nil
			}
			m.componentOptions.MediaDir = media
			return m.componentConfirm()
		})
		m.backTo = m.componentParent()
		return
	}
	items := []uiItem{}
	kind := m.component
	if kind == "miniconda" {
		kind = "conda"
	}
	for _, candidate := range m.inventory.Candidates[kind] {
		c := candidate
		if !c.Compatible {
			continue
		}
		items = append(items, m.item("复用 "+c.Version+" · "+c.Path, func(m *uiModel) tea.Cmd {
			m.componentOptions.Path = c.Path
			m.componentOptions.ShellIntegration = false
			if m.component == "codexapp" {
				return m.codexAppOptions()
			}
			return m.componentConfirm()
		}))
	}
	items = append(items, m.item("指定复用路径", func(m *uiModel) tea.Cmd {
		return m.ask("组件绝对路径", func(m *uiModel, s string) tea.Cmd {
			if !strings.HasPrefix(s, "/") {
				m.err = fmt.Errorf("请输入绝对路径")
				return nil
			}
			m.componentOptions.Path = s
			m.componentOptions.ShellIntegration = false
			if m.component == "codexapp" {
				return m.codexAppOptions()
			}
			return m.componentConfirm()
		})
	}), m.item("单独安装一份", func(m *uiModel) tea.Cmd {
		return m.ask("版本（留空使用默认）", func(m *uiModel, s string) tea.Cmd {
			m.componentOptions.Version = s
			m.componentOptions.Path = "managed"
			m.componentOptions.ShellIntegration = true
			if m.component == "codexapp" {
				return m.codexAppOptions()
			}
			return m.componentConfirm()
		})
	}))
	m.menu("组件 · "+m.component+" · 优先复用", m.componentParent(), items...)
}
func (m *uiModel) codexAppOptions() tea.Cmd {
	return m.ask("WebUI 密码文件绝对路径（留空保留现有密码，首次自动生成）", func(m *uiModel, s string) tea.Cmd {
		if s != "" && !filepath.IsAbs(s) {
			m.err = fmt.Errorf("请输入密码文件绝对路径")
			return nil
		}
		m.componentOptions.PasswordFile = s
		m.componentOptions.Configure = true
		return m.ask("WebUI 端口（留空使用默认）", func(m *uiModel, s string) tea.Cmd { m.componentOptions.Port = s; return m.componentConfirm() })
	})
}
func (m *uiModel) componentConfirm() tea.Cmd {
	if m.component == "codexapp" && (m.componentAction == "install" || m.componentAction == "configure") && !m.componentOptions.InstallNode && !m.codexAppNodeReady() {
		if m.app.S.Components["node"] != nil {
			m.menu("CodexApp · 已登记的 Node 不兼容", m.componentParent(), m.item("前往 Node 组件管理", func(m *uiModel) tea.Cmd {
				m.component = "node"
				m.componentForInstall = false
				m.componentMenu()
				return nil
			}))
			m.note = "已登记的 Node 版本低于 20 或缺少 npm。请先解除该引用，再选择兼容 Node；重复安装不会替换已有环境。"
			return nil
		}
		m.menu("CodexApp · 缺少 Node >=20 与同目录 npm", uiShow((*uiModel).componentCandidates),
			m.item("同时安装 Node（替换不兼容的 Node 选择，确认后安装）", func(m *uiModel) tea.Cmd {
				if m.componentForInstall {
					kept := []string{}
					for _, name := range m.options.Components {
						if name != "node" {
							kept = append(kept, name)
						}
					}
					m.options.Components = kept
					delete(m.options.ComponentOptions, "node")
				}
				m.componentOptions.InstallNode = true
				m.componentOptions.ShellIntegration = true
				return m.shellMenu()
			}),
			m.item("返回选择已有 Node", func(m *uiModel) tea.Cmd {
				if m.componentForInstall {
					saved := m.componentOptions
					m.pendingCodexApp = &saved
					if !hasString(m.options.Components, "node") {
						m.options.Components = append(m.options.Components, "node")
					}
				}
				m.component = "node"
				m.componentAction = "install"
				m.componentOptions = ComponentOptions{Yes: true, ShellIntegration: true}
				m.componentCandidates()
				return nil
			}))
		return nil
	}
	if shellComponent(m.component) && m.componentAction == "install" && m.componentOptions.Path == "managed" {
		return m.shellMenu()
	}
	return m.finishComponentOptions()
}

func (m *uiModel) shellMenu() tea.Cmd {
	back := uiShow((*uiModel).componentCandidates)
	if m.componentAction == "configure" || m.component == "codex-cli" {
		back = m.componentParent()
	}
	mark := "[ ] "
	if m.componentOptions.ShellIntegration {
		mark = "[x] "
		if m.componentOptions.Shell == "" {
			m.componentOptions.Shell = detectShell()
		}
	}
	items := []uiItem{m.item(mark+"启用终端集成", func(m *uiModel) tea.Cmd {
		m.componentOptions.ShellIntegration = !m.componentOptions.ShellIntegration
		return m.shellMenu()
	})}
	if m.componentOptions.ShellIntegration {
		for _, shell := range []string{"bash", "zsh"} {
			items = append(items, m.item("选择 "+shell+"（~/."+shell+"rc）", func(m *uiModel) tea.Cmd {
				m.componentOptions.Shell = shell
				return m.shellMenu()
			}))
		}
	}
	items = append(items, m.item("继续预览", func(m *uiModel) tea.Cmd { return m.finishComponentOptions() }))
	m.menu("组件 · shell 集成", back, items...)
	m.note = m.componentOptions.shellSummary()
	if m.component == "codex-cli" {
		m.note = "Codex CLI · " + m.note
	}
	return nil
}
func (m *uiModel) codexAppNodeReady() bool {
	if m.app != nil && m.app.S.Components["node"] != nil {
		c := m.app.S.Components["node"]
		var major int
		fmt.Sscanf(strings.TrimPrefix(c.Version, "v"), "%d", &major)
		return c.Status == "installed" && major >= 20 && executable(filepath.Join(filepath.Dir(m.app.componentBinary("node")), "npm"))
	}
	if m.componentForInstall && hasString(m.options.Components, "node") {
		opt := m.options.ComponentOptions["node"]
		if opt.Path == "managed" {
			if opt.Version == "" {
				return true
			}
			var major int
			fmt.Sscanf(strings.TrimPrefix(opt.Version, "v"), "%d", &major)
			return major >= 20
		}
		for _, candidate := range m.inventory.Candidates["node"] {
			var major int
			fmt.Sscanf(strings.TrimPrefix(candidate.Version, "v"), "%d", &major)
			if candidate.Path == opt.Path && candidate.Compatible && major >= 20 && executable(filepath.Join(filepath.Dir(candidate.Path), "npm")) {
				return true
			}
		}
		return false
	}
	for _, candidate := range m.inventory.Candidates["node"] {
		var major int
		fmt.Sscanf(strings.TrimPrefix(candidate.Version, "v"), "%d", &major)
		if candidate.Compatible && major >= 20 && executable(filepath.Join(filepath.Dir(candidate.Path), "npm")) {
			return true
		}
	}
	return false
}
func (m *uiModel) finishComponentOptions() tea.Cmd {
	if m.componentForInstall {
		m.options.ComponentOptions[m.component] = m.componentOptions
		if m.component == "node" && m.pendingCodexApp != nil {
			ordered := []string{"node"}
			for _, name := range m.options.Components {
				if name != "node" {
					ordered = append(ordered, name)
				}
			}
			m.options.Components = ordered
			m.component = "codexapp"
			m.componentOptions = *m.pendingCodexApp
			m.pendingCodexApp = nil
			return m.componentConfirm()
		}
		m.componentForInstall = false
		m.installComponents()
		return nil
	}
	name, action, opts := m.component, m.componentAction, m.componentOptions
	next := func(m *uiModel) tea.Cmd {
		detail := fmt.Sprintf("组件 %s · %s\n路径：%s\n版本：%s\n端口：%s\n同时安装 Node：%v", name, action, opts.Path, opts.Version, opts.Port, opts.InstallNode)
		if shellComponent(name) && (action == "install" || action == "configure") || opts.InstallNode {
			detail += "\n" + opts.shellSummary()
		}
		if name == "codex-cli" && action == "configure" {
			detail = "Codex CLI · " + opts.shellSummary() + "\n命令路径：" + m.app.componentBinary(name) + "\n重新打开终端后生效。"
		}
		if name == "branding" {
			media := opts.MediaDir
			if c := m.app.S.Components[name]; c != nil {
				media = c.Options["media"]
			}
			detail = componentLabel(name) + " · " + action + "\n图标目录：" + media
		}
		if name == "codexapp" && (action == "update" || action == "uninstall") {
			var err error
			detail, err = m.app.CodexAppOperationPlan(m.ctx, action, opts)
			if err != nil {
				m.err = err
				return nil
			}
		}
		if name == "marketplace" {
			detail = "组件 微软官方插件源 (marketplace) · " + action
			target := m.inventory.CodeServerProduct
			if c := m.app.S.Components[name]; c != nil {
				target = c.Options["product"]
			}
			detail += "\n目标：" + target
			switch action {
			case "install":
				detail += "\n切换此 code-server 的整个插件库，缺少插件源字段时自动添加，已是微软源则复用。\n恢复所需的原配置保存在 installer-data，卸载时恢复原插件源。需要手动重启 code-server 后生效。"
			case "uninstall":
				detail += "\n恢复备份中的原插件源；需要重启 code-server 后生效。"
				if c := m.app.S.Components[name]; c != nil && c.Ownership == "reused" {
					detail = "解除已有微软插件源的引用，保留插件库配置。\n目标：" + target
				}
			case "repair":
				detail += "\n校验配置与恢复备份；仅当恢复为已备份的原插件源时重新应用微软源。\n未知外部改动将保留。重新应用后需要手动重启 code-server。"
				if c := m.app.S.Components[name]; c != nil && c.Ownership == "reused" {
					detail = "校验已复用的微软插件源；保留外部配置，不重新应用。\n目标：" + target
				}
			}
		}
		if name == "codexapp" && (action == "install" || action == "configure") && opts.PasswordFile == "" {
			detail += "\n密码：保留现有密码；首次自动生成\n密码文件：" + m.app.CodexAppPasswordPath()
		}
		if (action == "install" && name != "marketplace" && name != "branding") || (action == "update" && name == "codexapp") || opts.InstallNode {
			detail += "\n" + m.app.Network.Summary()
		}
		return m.confirm(detail, action == "uninstall", func() tea.Msg {
			if m.actions.Component == nil {
				return unavailable()
			}
			return uiResult{err: m.actions.Component(m.ctx, action, name, opts), text: "组件操作完成"}
		})
	}
	if (action == "install" && name != "marketplace" && name != "branding") || (action == "update" && name == "codexapp") || opts.InstallNode {
		return m.withNetwork(next)
	}
	return next(m)
}
func (m *uiModel) serviceMenu() {
	items := []uiItem{m.item("只读状态", func(m *uiModel) tea.Cmd { return m.readText(m.actions.Status) })}
	for _, name := range []string{"start", "stop", "restart"} {
		name := name
		label := map[string]string{"start": "启动", "stop": "停止", "restart": "重启"}[name]
		items = append(items, m.choice(label, m.serviceBlock(name), func(m *uiModel) tea.Cmd {
			operation := func(force bool) tea.Msg {
				if m.actions.Service == nil {
					return unavailable()
				}
				return uiResult{err: m.actions.Service(m.ctx, name, force), text: "后台操作完成"}
			}
			if name == "start" {
				description := "启动后台服务"
				if m.inventory.ServiceState == "exhausted" || m.inventory.ServiceState == "failed" {
					description += "；清除本次失败状态并恢复自动重启额度"
				}
				return m.confirm(description, false, func() tea.Msg { return operation(false) })
			}
			if name == "stop" && m.inventory.ServiceState == "retrying" {
				return m.confirm("停止自动重试并保持后台停止；以后需明确选择启动。", false, func() tea.Msg { return operation(false) })
			}
			return m.forceChoice("后台服务："+label, operation)
		}))
	}
	m.menu("后台服务", uiShow((*uiModel).maintenanceMenu), items...)
	if m.app.S.Installed {
		m.note = m.runtimeSummary()
	}
	m.resultTo = uiShow((*uiModel).serviceMenu)
	m.refreshTo = m.resultTo
}

func (m *uiModel) runtimeSummary() string {
	snapshot := m.inventory.RuntimeStatus
	if snapshot == nil {
		snapshot = m.app.readRuntimeStatus()
	}
	return snapshot.Summary(m.inventory.ServiceState)
}
func (m *uiModel) loadBackups() tea.Cmd {
	m.startBusy("正在读取备份")
	return func() tea.Msg {
		if m.actions.Backups == nil {
			return uiResult{err: fmt.Errorf("备份功能不可用"), resume: uiShow((*uiModel).filesMenu)}
		}
		backups, err := m.actions.Backups()
		return uiResult{backups: append([]Backup{}, backups...), err: err, resume: uiShow((*uiModel).filesMenu)}
	}
}
func (m *uiModel) backupMenu() {
	items := []uiItem{}
	prunable := false
	for _, backup := range m.backups {
		b := backup
		if !b.Deleted && !m.app.backupReferenced(b) {
			prunable = true
		}
		items = append(items, m.item(b.ID+" · "+m.app.backupAvailability(b)+" · "+b.Kind+" · "+b.Original, func(m *uiModel) tea.Cmd { m.backupDetails(b); return nil }))
	}
	reason := m.mutationBlock()
	if reason == "" && !prunable {
		reason = "没有无引用备份可清理"
	}
	items = append(items, m.choice("清理无引用备份", reason, func(m *uiModel) tea.Cmd { return m.backupConfirm("prune", "", false) }))
	m.menu("备份管理", uiShow((*uiModel).filesMenu), items...)
	if len(m.backups) == 0 {
		m.note = "暂无登记的备份。"
	}
	m.resultTo = (*uiModel).loadBackups
	m.refreshTo = m.resultTo
}
func (m *uiModel) history() tea.Cmd {
	m.startBusy("正在读取更新历史")
	data := m.app.P.Data
	layout := m.app.S.MaintenanceVersion
	return func() tea.Msg {
		entries, e := os.ReadDir(filepath.Join(data, "history"))
		if os.IsNotExist(e) {
			return uiResult{text: "暂无可用更新历史。日志与历史目录可能已删除；不影响已安装后台运行，但无法使用缺失的历史记录回滚。"}
		}
		if e != nil {
			return uiResult{err: e}
		}
		var text strings.Builder
		text.WriteString("更新历史（回滚使用事务 ID）\n")
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			raw, e := os.ReadFile(filepath.Join(data, "history", entry.Name()))
			if e != nil {
				return uiResult{err: e}
			}
			var record Transaction
			if e = json.Unmarshal(raw, &record); e != nil {
				return uiResult{err: fmt.Errorf("历史记录无法读取：%s", entry.Name())}
			}
			if record.Action == "update" {
				availability := "可按此 ID 请求回滚，执行前会校验恢复资料"
				if record.Previous.MaintenanceVersion != layout {
					availability = "目录布局升级记录，不支持跨布局回滚"
				}
				fmt.Fprintf(&text, "ID: %s\n时间: %s\n之前 Codex: %s\n回滚：%s\n\n", record.ID, record.Started.Format("2006-01-02 15:04:05"), record.Previous.Codex.Version, availability)
			}
		}
		return uiResult{text: text.String()}
	}
}
func (m *uiModel) backupDetails(b Backup) {
	detail := fmt.Sprintf("ID：%s\n状态：%s\n原路径：%s\n备份：%s\nSHA256：%s\n字节：%d\n引用：%s\n创建：%s", b.ID, m.app.backupAvailability(b), b.Original, b.DataPath, b.Hash, b.Size, b.Ref, b.Created.Format("2006-01-02 15:04:05"))
	if m.app.backupReferenced(b) {
		detail += "\n用途：恢复修改前的配置，保存在 installer-data；删除不影响当前运行，但无法再恢复原配置。"
	} else {
		detail += "\n用途：历史备份，删除后不影响当前运行，但不能再恢复此版本。"
	}
	items := []uiItem{}
	for _, action := range []string{"verify", "restore", "delete"} {
		action := action
		label := map[string]string{"verify": "校验", "restore": "恢复", "delete": "删除"}[action]
		reason := m.mutationBlock()
		if action == "verify" {
			reason = ""
		}
		if b.Deleted {
			reason = "备份内容已删除，无法校验或恢复"
		} else if _, e := os.Stat(b.DataPath); e != nil && action != "delete" {
			reason = "备份内容缺失或不可读"
		}
		if action == "delete" && m.app.backupReferenced(b) {
			reason = "仍用于恢复；如需放弃恢复，请使用强制删除"
		}
		if action == "restore" && m.app.backupReferenced(b) {
			reason = "备份仍被组件或配置引用，请通过对应维护操作恢复"
		}
		items = append(items, m.choice(label, reason, func(m *uiModel) tea.Cmd { return m.backupConfirm(action, b.ID, false) }))
	}
	if !b.Deleted && m.app.backupReferenced(b) {
		items = append(items, m.choice("强制删除（双确认）", m.mutationBlock(), func(m *uiModel) tea.Cmd { return m.backupConfirm("delete", b.ID, true) }))
	}
	m.menu("备份详情", (*uiModel).loadBackups, items...)
	m.note = detail
}
func (m *uiModel) backupConfirm(action, id string, force bool) tea.Cmd {
	return m.confirm(fmt.Sprintf("备份 %s：%s\nforce=%v", action, id, force), force, func() tea.Msg {
		if m.actions.BackupAction == nil {
			return unavailable()
		}
		return uiResult{err: m.actions.BackupAction(m.ctx, action, id, force), text: "备份操作完成"}
	})
}
func (m *uiModel) dataMenu() {
	items := []uiItem{}
	for _, target := range []string{"logs", "cache", "tmp"} {
		target := target
		label := map[string]string{"logs": "清理安装器日志", "cache": "清理无引用缓存", "tmp": "清理已结束操作的临时文件"}[target]
		items = append(items, m.item(label, func(m *uiModel) tea.Cmd {
			return m.dataConfirm("clean", target)
		}))
	}
	m.menu("文件清理", uiShow((*uiModel).filesMenu), items...)
	m.note = "只清理安装器目录下的日志、缓存和临时文件，不处理运行必需资料；备份通过「备份管理」单独处理。"
	m.resultTo = uiShow((*uiModel).dataMenu)
}
func (m *uiModel) dataConfirm(action, target string) tea.Cmd {
	detail := "重新关联安装器资料目录\n新安装器目录：" + target + "\n更改安装器资料位置；后台数据和日志保持原位置。新目录可以为空，备份与历史不会自动搬移，未复制的备份将无法用于恢复。"
	if action == "clean" {
		detail = "清理日志与历史文件\n目标：" + filepath.Join(m.app.P.Data, target)
	}
	return m.confirm(detail, true, func() tea.Msg {
		if m.actions.DataAction == nil {
			return unavailable()
		}
		return uiResult{err: m.actions.DataAction(m.ctx, action, target), text: "数据操作完成"}
	})
}

func (m *uiModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case uiCancelMsg:
		if !m.busy {
			return m, tea.Quit
		}
		m.quitAfterResult = true
		m.cancelling = true
		if m.cancel != nil {
			m.cancel()
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case uiTickMsg:
		m.frame++
		return m, uiTick()
	case uiResult:
		m.busy = false
		if m.cancel != nil {
			m.cancel()
			m.cancel = nil
			// Menu checks use the UI lifetime, not the completed worker's context.
			m.ctx = m.parentCtx
		}
		if m.quitAfterResult {
			return m, tea.Quit
		}
		m.err = msg.err
		if msg.inventory != nil && msg.err == nil {
			m.inventory = *msg.inventory
			m.coreUpdate = msg.coreUpdate
			if msg.resume != nil {
				return m, msg.resume(m)
			}
			return m, nil
		}
		if msg.backups != nil && msg.err == nil {
			m.backups = msg.backups
			m.backupMenu()
			return m, nil
		}
		if msg.err == nil && msg.resume != nil {
			return m, msg.resume(m)
		}
		m.screen = "result"
		m.backTo = (*uiModel).leaveResult
		m.detail = msg.text
		m.scroll, m.manualScroll = 0, false
		m.resultOutput = ""
		if m.progress != nil {
			m.resultOutput = strings.TrimSpace(m.progress.snapshot())
		}
		m.deploymentComplete = msg.deploymentComplete && msg.err == nil
		if m.deploymentComplete {
			m.resultTo = uiShow((*uiModel).home)
			m.refreshNeeded = true
		}
		m.pending = nil
		if msg.err != nil {
			m.detail = "操作未完成；请根据上方错误修复后重试。"
			if msg.resume != nil {
				m.resultTo = msg.resume
			}
		}
	case tea.KeyMsg:
		key := msg.String()
		if key == "ctrl+c" {
			if m.busy {
				if m.cancel != nil {
					m.cancelling = true
					m.cancel()
				}
				return m, nil
			}
			return m, tea.Quit
		}
		if m.busy {
			return m, nil
		}
		if key == "esc" {
			return m, m.back()
		}
		if key == "end" && m.screen == "result" && m.resultOutput != "" {
			m.manualScroll = false
			return m, nil
		}
		if key == "pgup" || key == "pgdown" {
			m.manualScroll = true
			_, h := m.dimensions()
			if key == "pgup" {
				m.scroll = max(0, m.scroll-max(1, h/2))
			} else {
				m.scroll += max(1, h/2)
			}
			return m, nil
		}
		switch m.screen {
		case "input":
			switch key {
			case "enter":
				m.err = nil
				return m, m.onInput(m, strings.TrimSpace(m.input))
			case "backspace", "ctrl+h":
				r := []rune(m.input)
				if len(r) > 0 {
					m.input = string(r[:len(r)-1])
				}
			case "ctrl+u":
				m.input = ""
			default:
				if msg.Type == tea.KeyRunes {
					m.input += string(msg.Runes)
				}
			}
		case "confirm":
			if key == "n" {
				return m, m.back()
			}
			if key == "y" {
				if m.destructive && m.confirmStage == 0 {
					m.confirmStage = 1
					return m, nil
				}
				m.startBusy("开始执行已确认的操作")
				m.refreshNeeded = true
				fn := m.pending
				return m, func() tea.Msg { return fn() }
			}
		case "result":
			if key == "enter" {
				return m, m.leaveResult()
			}
			if key == "q" {
				return m, tea.Quit
			}
		default:
			switch key {
			case "q":
				return m, tea.Quit
			case "r":
				if m.refreshTo != nil {
					return m, m.discover(m.refreshTo)
				}
			case "up", "k":
				m.manualScroll = false
				if m.cursor > 0 {
					m.cursor--
					m.err = nil
				}
			case "down", "j":
				m.manualScroll = false
				if m.cursor+1 < len(m.items) {
					m.cursor++
					m.err = nil
				}
			case "enter", " ":
				if len(m.items) > 0 {
					return m, m.items[m.cursor].action(m)
				}
			}
		}
	}
	return m, nil
}
func (m *uiModel) View() string {
	var b strings.Builder
	b.WriteString(uiTitle.Render(uiPlain(m.title)) + "\n\n")
	if m.busy {
		return m.progressView()
	}
	if m.err != nil && m.screen != "result" {
		b.WriteString(uiError.Render(uiPlain(m.err.Error())) + "\n\n")
	}
	footer := ""
	focus := -1
	switch m.screen {
	case "input":
		b.WriteString(uiPlain(m.inputLabel) + "\n> " + uiPlain(m.input) + "▏")
		footer = "Enter 继续 · Ctrl+U 清空 · Esc 返回上一步"
	case "confirm":
		b.WriteString(uiPlain(m.detail))
		if m.confirmStage == 1 {
			footer = "再次确认不可逆/中断操作：按 y 执行，n 取消"
		} else {
			footer = "确认继续？y / n（默认不执行） · Esc 返回"
		}
	case "result":
		if m.resultOutput != "" {
			b.WriteString("操作输出：\n" + uiPlain(m.resultOutput) + "\n\n")
		}
		if m.err != nil {
			b.WriteString(uiError.Render(uiPlain(m.err.Error())) + "\n\n")
		}
		b.WriteString(uiPlain(m.detail))
		footer = "Enter / Esc 返回所属菜单 · q 退出"
		if m.deploymentComplete {
			footer = "Enter / Esc 继续：刷新并返回主界面 · q 退出"
		}
		if m.resultOutput != "" {
			w, _ := m.dimensions()
			focus = strings.Count(ansi.Hardwrap(b.String(), max(1, w-2), true), "\n")
			footer += " · End 最新输出"
		}
	default:
		if strings.HasPrefix(m.title, "Codex Background") {
			if m.startupNotice != "" {
				b.WriteString(uiPlain(m.startupNotice) + "\n\n")
			}
			status := "未安装"
			if m.app.S.Installed {
				status = "已安装 · " + m.app.S.Backend
			}
			b.WriteString(status + "\n" + fmt.Sprintf("主机 %s · systemd=%v · container=%v\n", m.inventory.Host, m.inventory.Systemd, m.inventory.Container))
			if m.app.S.Installed {
				if m.coreUpdate.text != "" {
					style := uiNotice
					if m.coreUpdate.incompatible {
						style = uiError
					}
					b.WriteString(style.Render(m.coreUpdate.text) + "\n")
				}
				b.WriteString(uiPlain(m.runtimeSummary()) + "\n")
				b.WriteString(uiPlain("后台运行数据 "+m.app.P.Runtime+"\n安装器资料 "+m.app.P.Data) + "\n")
				if !m.app.layoutUpgradeRequired() {
					for _, warning := range m.app.maintenanceWarnings() {
						b.WriteString(uiError.Render(uiPlain(warning)) + "\n")
					}
				}
			}
			b.WriteByte('\n')
		}
		if m.note != "" {
			b.WriteString(uiPlain(m.note) + "\n\n")
		}
		for i, item := range m.items {
			line := "  " + uiPlain(item.label)
			if item.disabled != "" {
				line += " [不可用]"
			}
			if i == m.cursor {
				w, _ := m.dimensions()
				focus = strings.Count(ansi.Hardwrap(b.String(), max(1, w-2), true), "\n")
				line = uiSelected.Render("› " + strings.TrimPrefix(line, "  "))
			}
			b.WriteString(line + "\n")
		}
		footer = "↑↓ 选择 · Enter/空格 操作"
		if m.cursor < len(m.items) && m.items[m.cursor].disabled != "" {
			footer = "↑↓ 选择 · Enter/空格 查看不可用原因"
		}
		if m.backTo != nil {
			footer += " · Esc 返回上一级"
		}
		if m.refreshTo != nil {
			footer += " · r 刷新"
		}
		footer += " · q 退出"
	}
	return m.frameView(b.String(), footer, focus)
}
