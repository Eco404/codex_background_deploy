package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func (a *App) Inspect(ctx context.Context) (Inventory, error) { return a.Discover(ctx) }
func (a *App) Status(ctx context.Context) string {
	inv, e := a.Discover(ctx)
	if e != nil {
		return e.Error()
	}
	status := "尚未接管"
	if a.S.Installed {
		status = "已安装"
	}
	text := fmt.Sprintf("目标 %s@%s\n部署 %s\n运行数据 %s\n安装器资料 %s\n", inv.User, inv.Host, status, a.P.Runtime, a.P.Data)
	for _, kind := range []string{"codex", "node", "conda", "codexapp"} {
		cs := inv.Candidates[kind]
		usable := "未发现兼容环境"
		for _, c := range cs {
			if c.Compatible {
				usable = c.Version + " · " + c.Path
				break
			}
		}
		text += kind + ": " + usable + "\n"
	}
	text += fmt.Sprintf("IDE: 发现%d个扩展，已绑定%d个入口\n", len(inv.Extensions), len(a.S.Bindings))
	if inv.Container && inv.CodeServerProduct != "" {
		text += "微软插件源: " + marketplaceSummary(a.S.Components["marketplace"]) + "\n"
	}
	if a.S.Installed {
		text += inv.RuntimeStatus.Summary(inv.ServiceState) + "\n"
		if inv.ServiceState == "running" || inv.ServiceState == "starting" || inv.ServiceState == "unknown" {
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if e = a.Health(c); e != nil {
				text += "协议检查: 不健康 · " + e.Error() + "\n"
			} else {
				text += "协议检查: initialize 正常（握手成功，插件功能未逐项验证）\n"
			}
		}
	}
	text += "Codex 运行代理: " + a.CurrentCodexProxySummary() + "\n"
	for _, warning := range a.maintenanceWarnings() {
		text += "警告: " + warning + "\n"
	}
	if a.hasPending() {
		text += "警告: 有未完成事务，执行 recover\n"
	}
	for _, name := range []string{"health", "extras"} {
		if name == "health" && inv.RuntimeStatus != nil && inv.RuntimeStatus.Recorded {
			continue
		}
		if raw, e := os.ReadFile(filepath.Join(a.P.Runtime, "run", name+".json")); e == nil {
			text += name + ": " + string(raw) + "\n"
		}
	}
	for _, b := range a.S.Bindings {
		text += b.Entry + " · " + a.bindingStatus(b) + "\n"
	}
	if raw, e := os.ReadFile(filepath.Join(a.P.Runtime, "run", "reconcile.json")); e == nil {
		text += "入口维护: " + string(raw) + "\n"
	}
	for _, w := range inv.Warnings {
		text += "警告: " + w + "\n"
	}
	return text
}
func (a *App) Diagnose(ctx context.Context) string {
	text := a.Status(ctx)
	if a.S.Installed {
		if profile, err := a.readRuntimeLaunchProfile(); err == nil {
			mode := "未确认"
			if profile.CodeModeHost != nil {
				mode = fmt.Sprint(*profile.CodeModeHost)
			}
			text += fmt.Sprintf("后台启动配置: originator=%s · code_mode_host=%s · 来源=%s\n", profile.Originator, mode, profile.CodeModeSource)
		} else {
			text += "后台启动配置: 当前进程无可验证的记录；不阻止插件连接\n"
		}
		text += "多窗口审计: " + filepath.Join(a.P.Runtime, "logs", "bridge-YYYY-MM-DD.log") + "（连接与请求元数据，不含聊天正文）\n"
		text += "兼容性: 启动差异和未知选项仅记录，不自动重启或阻止接入；编辑、分支及队列行为需独立验证\n"
	}
	if c := a.S.Components["marketplace"]; c != nil {
		if err := a.checkMarketplace(c); err != nil {
			text += "插件源异常: " + err.Error() + "\n"
		} else {
			text += "插件源: 配置已校验；运行中的 IDE 是否已重启需单独确认\n"
		}
	}
	for _, f := range a.S.Files {
		h, e := Hash(f.Path)
		if e != nil || h != f.Hash {
			text += "文件变化/缺失: " + f.Path + "\n"
		}
	}
	for name, component := range a.S.Components {
		if component == nil {
			text += "组件记录无效: " + name + "\n"
			continue
		}
		for _, id := range component.Backups {
			if err := a.VerifyBackup(id); err != nil {
				text += "组件恢复材料不可用: " + name + " · " + id + " · " + err.Error() + "\n"
			}
		}
	}
	if a.S.CodexProxy != nil {
		for _, f := range a.S.CodexProxy.Files {
			if f.BackupID != "" {
				if err := a.VerifyBackup(f.BackupID); err != nil {
					text += "代理恢复材料不可用: " + f.Path + " · " + err.Error() + "\n"
				}
			}
		}
	}
	return text + "模型请求: 未执行\n"
}
func (a *App) checkManaged() error {
	for _, f := range a.S.Files {
		h, e := Hash(f.Path)
		if e != nil {
			return e
		}
		if h != f.Hash {
			return fmt.Errorf("本工具管理的文件已被外部修改，保留现状: %s", f.Path)
		}
	}
	return nil
}
func (opt InstallOptions) InstallsCodex() bool {
	return opt.CodexPath == "managed" || opt.CodexPath == "standalone"
}

func (opt InstallOptions) codexShellOptions() ComponentOptions {
	if options, ok := opt.ComponentOptions["codex-cli"]; ok {
		return options
	}
	return ComponentOptions{ShellIntegration: true}
}

func (a *App) PlanInstall(ctx context.Context, opt InstallOptions) (Inventory, InstallOptions, error) {
	inv, e := a.Discover(ctx)
	if e != nil {
		return inv, opt, e
	}
	if opt.Backend == "" || opt.Backend == "auto" {
		if inv.Systemd {
			opt.Backend = "systemd"
		} else if inv.Container {
			opt.Backend = "container"
		} else {
			return inv, opt, errors.New("无可用systemd；请明确配置支持启动钩子的容器环境")
		}
	}
	if opt.Backend != "systemd" && opt.Backend != "container" {
		return inv, opt, errors.New("后台必须为systemd或container")
	}
	if opt.Backend == "systemd" && !inv.Systemd {
		return inv, opt, errors.New("无法连接systemd用户管理器")
	}
	if opt.EntrypointDir == "" {
		opt.EntrypointDir = inv.EntrypointDir
	}
	if opt.EntrypointDir == "" {
		opt.EntrypointDir = filepath.Join(a.P.Home, "entrypoint.d")
	}
	if opt.CodexPath == "" {
		for _, c := range inv.Candidates["codex"] {
			if c.Compatible {
				opt.CodexPath = c.Path
				break
			}
		}
	}
	if opt.CodexPath == "" {
		return inv, opt, errors.New("未找到兼容的 Codex CLI，请指定已有路径，或用 --codex managed 通过 npm 全局安装")
	}
	if len(opt.Roots) == 0 {
		return inv, opt, errors.New("请明确选择扩展目录（--extension-root）；不会自动接管所有IDE")
	}
	for i, r := range opt.Roots {
		p, e := filepath.Abs(r)
		if e != nil {
			return inv, opt, e
		}
		if p == "/" || p == a.P.Home {
			return inv, opt, errors.New("扩展根目录范围过大")
		}
		if e = checkParents(p); e != nil {
			return inv, opt, e
		}
		opt.Roots[i] = p
		real, _ := filepath.EvalSymlinks(opt.CodexPath)
		if !opt.InstallsCodex() && (Within(p, opt.CodexPath) || (real != "" && Within(p, real))) {
			return inv, opt, errors.New("不能把将被接管的扩展目录内CLI作为后台；请选择独立CLI")
		}
	}
	fmt.Fprintf(a.Out, "后台: %s\nCodex: %s\n运行数据: %s\n安装器资料: %s\n", opt.Backend, opt.CodexPath, a.P.Runtime, a.P.Data)
	if opt.InstallsCodex() {
		options := opt.codexShellOptions()
		if _, err := options.shellTarget(); err != nil {
			return inv, opt, err
		}
		fmt.Fprintln(a.Out, a.codexInstallSummary(inv, opt))
		fmt.Fprintln(a.Out, "Codex CLI · "+options.shellSummary())
	}
	if opt.NoAutoRestart {
		fmt.Fprintln(a.Out, "崩溃后自动重启: 关闭；异常退出后等待手动启动")
	} else {
		fmt.Fprintln(a.Out, "崩溃后自动重启: 开启；最多 5 次，退避 2/4/8/16/30 秒，连续健康 2 分钟后重置")
	}
	a.progress("下载设置：%s", a.Network.Summary())
	for _, r := range opt.Roots {
		fmt.Fprintf(a.Out, "接管扩展根目录: %s\n", r)
	}
	if opt.Backend == "container" {
		fmt.Fprintf(a.Out, "启动钩子: %s/codex-bg.sh；需持久化运行/用户/维护目录并由镜像执行\n", opt.EntrypointDir)
	}
	if opt.CodexProxy != nil {
		p, err := a.PlanCodexProxy(*opt.CodexProxy, opt.Roots)
		if err != nil {
			return inv, opt, err
		}
		fmt.Fprintln(a.Out, p.Summary())
	}
	for _, name := range opt.Components {
		options := opt.ComponentOptions[name]
		if shellComponent(name) || options.InstallNode {
			if _, err := options.shellTarget(); err != nil {
				return inv, opt, err
			}
		}
		if name == "branding" {
			media, err := brandingDirectory(inv, options.MediaDir)
			if err != nil {
				return inv, opt, err
			}
			fmt.Fprintln(a.Out, "code-server 图标目录", media)
		}
		if name == "marketplace" {
			if e := a.planMarketplace(inv); e != nil {
				return inv, opt, e
			}
		}
	}
	return inv, opt, nil
}
func (a *App) validateCodex(ctx context.Context, path string) (Candidate, error) {
	p, e := filepath.Abs(path)
	if e != nil {
		return Candidate{}, e
	}
	real, e := filepath.EvalSymlinks(p)
	if e != nil {
		return Candidate{}, e
	}
	if real == a.P.Binary() {
		return Candidate{}, errors.New("不能把转接程序作为Codex")
	}
	f, e := os.Open(real)
	if e != nil {
		return Candidate{}, e
	}
	head := make([]byte, 2048)
	n, _ := f.Read(head)
	f.Close()
	if strings.Contains(string(head[:n]), "codex-bg") || strings.Contains(string(head[:n]), "codex-daemon-bridge") {
		return Candidate{}, errors.New("候选路径指向旧bridge而不是原始Codex")
	}
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	v, e := a.Run(c, real, "--version")
	if e != nil {
		return Candidate{}, e
	}
	help, e := a.Run(c, real, "app-server", "--help")
	if e != nil || !strings.Contains(string(help), "unix://") {
		return Candidate{}, errors.New("Codex不支持Unix app-server")
	}
	version := regexp.MustCompile(`(?m)^codex-cli [^\r\n]+`).FindString(string(v))
	if version == "" {
		return Candidate{}, errors.New("Codex版本输出无法识别")
	}
	return Candidate{Kind: "codex", Path: p, Version: version, Source: "reused", Compatible: true}, nil
}

// A core update is run from the user's terminal and can pick up a changed PATH.
func (a *App) refreshTerminalCodex(ctx context.Context) error {
	cli := a.S.Codex
	terminal, err := exec.LookPath("codex")
	if err != nil {
		return nil
	}
	real, _ := filepath.EvalSymlinks(terminal)
	// Old installations saved the resolved release path, including releases
	// that the external installer has since removed.
	legacy := cli.Source == "reused" && (cli.Path == real || !executable(cli.Path) || Within(filepath.Join(a.P.Home, ".codex/packages/standalone/releases"), cli.Path))
	if cli.Source != "terminal" && !legacy {
		return nil
	}
	for _, root := range a.S.SelectedRoots {
		if Within(root, real) {
			return errors.New("终端 codex 指向已选择的扩展目录，请选择独立的 CLI")
		}
	}
	c, err := a.validateCodex(ctx, terminal)
	if err != nil {
		return err
	}
	c.Source = "terminal"
	a.S.Codex = c
	return nil
}

func (a *App) Install(ctx context.Context, opt InstallOptions) (err error) {
	a.progress("阶段 1/5 · 检查环境与安装计划")
	_, opt, e := a.PlanInstall(ctx, opt)
	if e != nil {
		return e
	}
	if opt.DryRun {
		return nil
	}
	if !opt.Yes {
		return errors.New("未确认计划")
	}
	if a.S.Installed {
		return errors.New("已经安装；更新用update，重新扫描入口用repair")
	}
	if e = a.installCore(ctx, opt); e != nil {
		return e
	}
	return a.installExtras(ctx, opt)
}
func (a *App) installExtras(ctx context.Context, opt InstallOptions) error {
	if opt.InstallsCodex() && canConfigureShell(a.S.Components["codex-cli"]) {
		options := opt.codexShellOptions()
		if options.ShellIntegration {
			options.Yes = true
			a.progress("配置 Codex CLI 终端入口")
			if err := a.ManagedComponent(ctx, "configure", "codex-cli", options); err != nil {
				return fmt.Errorf("核心已就绪，Codex CLI 终端配置失败：%w", err)
			}
			if a.S.Components["codex-cli"].Options["shell_file"] != "" {
				a.progress("重新打开终端后可使用 codex 命令")
			}
		}
	}
	for _, name := range opt.Components {
		a.progress("可选组件 · %s", name)
		co, ok := opt.ComponentOptions[name]
		if !ok {
			co = ComponentOptions{ShellIntegration: true}
		}
		co.Yes = true
		if e := a.ManagedComponent(ctx, "install", name, co); e != nil {
			return fmt.Errorf("核心已就绪，可选组件 %s 失败: %w", name, e)
		}
	}
	return nil
}
func (a *App) ManagedComponent(ctx context.Context, action, name string, opt ComponentOptions) error {
	if action == "status" || action == "list" || action == "plan" || opt.DryRun {
		return a.ComponentAction(ctx, action, name, opt)
	}
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	if a.hasPending() {
		return errors.New("先recover未完成事务")
	}
	if name == "codexapp" {
		if err := a.CheckCodexAppReady(ctx, action, opt); err != nil {
			return err
		}
	}
	if name == "codexapp" && opt.InstallNode && (action == "install" || action == "configure") {
		if e = a.ComponentAction(ctx, "install", "node", ComponentOptions{Path: "managed", ShellIntegration: opt.ShellIntegration, Shell: opt.Shell, Yes: opt.Yes}); e != nil {
			return e
		}
	}
	if name == "codexapp" && !opt.InstallNode && (action == "install" || action == "configure") && a.S.Components["node"] == nil {
		inv, err := a.Discover(ctx)
		if err != nil {
			return err
		}
		for _, c := range inv.Candidates["node"] {
			var major int
			fmt.Sscanf(strings.TrimPrefix(c.Version, "v"), "%d", &major)
			if c.Compatible && major >= 20 && executable(filepath.Join(filepath.Dir(c.Path), "npm")) {
				if err = a.ComponentAction(ctx, "install", "node", ComponentOptions{Path: c.Path, ShellIntegration: false, Yes: opt.Yes}); err != nil {
					return err
				}
				break
			}
		}
	}
	if err := a.ComponentAction(ctx, action, name, opt); err != nil {
		return err
	}
	return a.archiveUnusedBackups()
}
func (a *App) installCore(ctx context.Context, opt InstallOptions) (err error) {
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	if a.S.Installed {
		return errors.New("核心已被其他操作安装，请刷新状态")
	}
	if e = a.ensureArtifacts(); e != nil {
		return e
	}
	t, e := a.begin("install")
	if e != nil {
		return e
	}
	defer func() {
		if err != nil {
			a.event("install_failed", err.Error())
			if re := a.recoverLocked(context.Background()); re != nil {
				err = fmt.Errorf("%w；自动恢复未完成: %v", err, re)
			}
		}
	}()
	if e = a.installCoreLocked(ctx, opt, t); e != nil {
		return e
	}
	if e = a.commit(t); e != nil {
		return e
	}
	a.event("installed", a.S.Backend)
	a.progress("阶段 5/5 · 核心安装完成")
	fmt.Fprintln(a.Out, "后台已安装；请Reload Window，首页会显示实际入口连接。")
	return nil
}

// Caller owns the management lock and transaction.
func (a *App) installCoreLocked(ctx context.Context, opt InstallOptions, t *Transaction) error {
	var e error
	candidate := Candidate{}
	a.progress("阶段 2/5 · 准备 Codex 运行环境")
	if opt.InstallsCodex() {
		if opt.CodexPath == "managed" && a.S.Components["codex-cli"] == nil {
			if err := a.installGlobalCodex(ctx, opt.CodexVersion, opt.ComponentOptions["node"]); err != nil {
				return err
			}
		}
		candidate, e = a.InstallManagedCodex(ctx, opt.CodexVersion)
	} else {
		candidate, e = a.validateCodex(ctx, opt.CodexPath)
		if path, err := exec.LookPath("codex"); err == nil && path == candidate.Path {
			candidate.Source = "terminal"
		}
	}
	if e != nil {
		return e
	}
	a.S.Codex = candidate
	a.progress("阶段 3/5 · 写入运行程序与后台配置")
	if err := os.MkdirAll(a.S.CodexHome, 0700); err != nil {
		return fmt.Errorf("创建 Codex 用户目录：%w", err)
	}
	a.S.Backend = opt.Backend
	a.S.EntrypointDir = opt.EntrypointDir
	a.S.Installer = a.P.Installer
	a.S.SelectedRoots = append([]string{}, opt.Roots...)
	a.S.PreviousRoots = nil
	autoRestart := !opt.NoAutoRestart
	a.S.AutoRestart = &autoRestart
	if e = a.Save(); e != nil {
		return e
	}
	mode := "installing"
	if _, e = a.setRuntimeIntent("stopped", mode, t.ID, true); e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	bin, e := os.ReadFile(exe)
	if e != nil {
		return e
	}
	if e = a.txWrite(t, a.P.Binary(), bin, 0755, "binary"); e != nil {
		return e
	}
	launcher := []byte("#!/bin/sh\nexec " + shellQuote(a.P.Binary()) + " --home " + shellQuote(a.P.Home) + " --runtime " + shellQuote(a.P.Runtime) + " proxy --binding codexapp -- \"$@\"\n")
	if e = a.txWrite(t, filepath.Join(a.P.Runtime, "codex"), launcher, 0755, "launcher"); e != nil {
		return e
	}
	if e = a.installAdapter(ctx, t); e != nil {
		return e
	}
	if opt.CodexProxy != nil {
		p, err := a.PlanCodexProxy(*opt.CodexProxy, opt.Roots)
		if err != nil {
			return err
		}
		if err = a.applyCodexProxy(t, p); err != nil {
			return err
		}
	}
	a.S.Installed = true
	if e = a.Save(); e != nil {
		return e
	}
	if _, e = a.setRuntimeIntent("running", mode, t.ID, true); e != nil {
		return e
	}
	if e = a.Start(ctx); e != nil {
		return e
	}
	a.progress("阶段 4/5 · 后台已就绪，配置选定扩展入口（不备份原插件，解除后需重装插件）")
	for _, r := range opt.Roots {
		exts, e := scanRoot(r)
		if e != nil {
			return e
		}
		for _, ex := range exts {
			if e = a.Attach(ctx, ex); e != nil {
				return e
			}
		}
	}
	if opt.Linger && a.S.Backend == "systemd" {
		v, e := a.Run(ctx, "loginctl", "show-user", os.Getenv("USER"), "-p", "Linger", "--value")
		if e != nil {
			return e
		}
		if strings.TrimSpace(string(v)) != "yes" {
			a.S.LingerOwned = true
			if e = a.Save(); e != nil {
				return e
			}
			if _, e = a.Run(ctx, "sudo", "loginctl", "enable-linger", os.Getenv("USER")); e != nil {
				return e
			}
		}
	}
	if e = a.Save(); e != nil {
		return e
	}
	return nil
}
func unitQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
}
func (a *App) installAdapter(ctx context.Context, t *Transaction) error {
	if a.S.Backend == "systemd" {
		path := filepath.Join(a.P.Home, ".config", "systemd", "user", "codex-bg.service")
		unit := "[Unit]\nDescription=Codex background manager\nStartLimitIntervalSec=300\nStartLimitBurst=5\n\n[Service]\nType=simple\nExecStart=" + unitQuote(a.P.Binary()) + " --home " + unitQuote(a.P.Home) + " --runtime " + unitQuote(a.P.Runtime) + " serve\nRestart=on-failure\nRestartSec=3\nTimeoutStopSec=25\nKillMode=control-group\nUMask=0077\nStandardOutput=null\nStandardError=null\n\n[Install]\nWantedBy=default.target\n"
		if _, e := os.Stat(path); e == nil && !a.S.Installed {
			return errors.New("已有同名外部服务，拒绝覆盖")
		}
		if e := a.txWrite(t, path, []byte(unit), 0644, "service"); e != nil {
			return e
		}
		if _, e := a.Run(ctx, "systemctl", "--user", "daemon-reload"); e != nil {
			return e
		}
		_, e := a.Run(ctx, "systemctl", "--user", "enable", "codex-bg.service")
		return e
	}
	p := filepath.Join(a.S.EntrypointDir, "codex-bg.sh")
	if _, e := os.Stat(p); e == nil && !a.S.Installed {
		return errors.New("容器钩子已被其他安装占用")
	}
	content := []byte("#!/bin/sh\n# codex-bg managed container startup\n" + shellQuote(a.P.Binary()) + " --home " + shellQuote(a.P.Home) + " --runtime " + shellQuote(a.P.Runtime) + " autostart || { printf 'Codex background failed; run codex-bg logs\\n' >&2; exit 0; }\n")
	return a.txWrite(t, p, content, 0755, "entrypoint")
}
func (a *App) Recover(ctx context.Context) error {
	unlock, e := a.lockOperation(a.checkRecoveryLayout)
	if e != nil {
		return e
	}
	defer unlock()
	return a.recoverLocked(ctx)
}
func (a *App) recoverLocked(ctx context.Context) error {
	maintenance, e := a.readRuntimeMaintenance()
	if e != nil {
		return e
	}
	if maintenance != nil && maintenance.Completed {
		return a.finishCompletedTransaction(maintenance.ID)
	}
	if e = checkParents(a.transactionFile()); e != nil {
		return e
	}
	raw, e := os.ReadFile(a.transactionFile())
	if errors.Is(e, os.ErrNotExist) {
		if maintenance != nil {
			return fmt.Errorf("操作 %s 尚未完成，但安装器事务已丢失: %s；无法自动恢复，后台维护保护保持不变", maintenance.ID, a.transactionFile())
		}
		control, err := a.readRuntimeControl()
		if err != nil {
			return err
		}
		if control.Mode != "normal" {
			return errors.New("后台仍处于维护状态，但安装器事务和维护摘要缺失；无法自动恢复")
		}
		return nil
	}
	if e != nil {
		return e
	}
	var t Transaction
	if e = json.Unmarshal(raw, &t); e != nil {
		return e
	}
	value := maintenanceForTransaction(&t)
	if e = value.validate(); e != nil {
		return e
	}
	// The compact gate is written first. Recovery can be interrupted while
	// changing an operation's final reporting suffix to "-restored", before
	// the full journal catches up; it is still the same recovery operation.
	if maintenance != nil && (maintenance.ID != t.ID || strings.TrimSuffix(maintenance.Action, "-restored") != strings.TrimSuffix(t.Action, "-restored") || maintenance.HasCodexApp != (t.CodexApp != nil)) {
		return errors.New("安装器事务与后台维护状态不一致，未执行恢复")
	}
	if maintenance == nil {
		if e = a.saveRuntimeMaintenance(value); e != nil {
			return e
		}
	}
	if t.LayoutUpgrade != nil {
		return a.recoverLayoutUpgrade(ctx, &t)
	}
	if strings.HasPrefix(t.Action, "codex-proxy-") {
		return a.recoverCodexProxy(&t)
	}
	if strings.HasPrefix(t.Action, "codexapp-") {
		unlock, err := a.codexAppLifecycleLock()
		if err != nil {
			return err
		}
		defer unlock()
		return a.recoverCodexApp(ctx, &t)
	}
	current, e := a.readRuntimeControl()
	if e != nil {
		return e
	}
	restoreRuntime := !t.Previous.Installed || t.Stage == "switching" || current.Operation == t.ID
	if restoreRuntime {
		if _, e = a.setRuntimeIntent("stopped", "recovering", t.ID, false); e != nil {
			return e
		}
	}
	// Restore bindings created by this transaction before dependencies disappear.
	old := map[string]bool{}
	for _, b := range t.Previous.Bindings {
		old[b.ID] = true
	}
	for _, b := range a.S.Bindings {
		if !old[b.ID] {
			if e = a.restoreBinding(b); e != nil {
				return e
			}
		}
	}
	if a.S.Installed && restoreRuntime {
		if e = a.Stop(ctx); e != nil {
			return e
		}
	}
	if e = a.restoreTransactionResources(&t); e != nil {
		return e
	}
	if a.S.Backend == "systemd" {
		if !t.Previous.Installed {
			_, e = a.Run(ctx, "systemctl", "--user", "disable", "codex-bg.service")
			if e != nil {
				return e
			}
		}
		if _, e = a.Run(ctx, "systemctl", "--user", "daemon-reload"); e != nil {
			return e
		}
	}
	if a.S.LingerOwned && !t.Previous.LingerOwned {
		if _, e = a.Run(ctx, "sudo", "loginctl", "disable-linger", os.Getenv("USER")); e != nil {
			return e
		}
	}
	// Keep explicitly installed components even when core selection fails.
	if e = a.restoreManagedCodexSelection(ctx, t.Previous); e != nil {
		return e
	}
	components := a.S.Components
	a.S = t.Previous
	if a.S.Components == nil {
		a.S.Components = map[string]*Component{}
	}
	for k, v := range components {
		if _, ok := a.S.Components[k]; !ok {
			a.S.Components[k] = v
		}
	}
	if e = a.Save(); e != nil {
		return e
	}
	if restoreRuntime {
		if e = a.restoreRuntimeIntent(ctx, &t); e != nil {
			return e
		}
	}
	if t.Action == "update" {
		t.Action = "update-restored"
	}
	return a.commit(&t)
}
func (a *App) Service(ctx context.Context, action string, force bool) error {
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	if !a.S.Installed {
		return errors.New("后台尚未安装；inspect可检查已有环境")
	}
	control, e := a.readRuntimeControl()
	if e != nil {
		return e
	}
	if a.hasPending() || control.Mode != "normal" {
		return errors.New("存在未完成维护；先 recover，不能启动或重置重试额度")
	}
	switch action {
	case "start":
		if control.Status == "stopping" || control.Status == "stop_failed" {
			return errors.New("停止尚未确认完成，请先重试 stop")
		}
		// Starting an already live supervisor is idempotent. Changing its
		// generation here would interrupt the very tasks we are preserving.
		if control.Desired == "running" && (control.Status == "running" || control.Status == "starting" || control.Status == "retrying") {
			live := false
			if a.S.Backend == "systemd" {
				_, e := a.Run(ctx, "systemctl", "--user", "is-active", "--quiet", "codex-bg.service")
				live = e == nil
			} else if p, e := a.runtimeReadPID(); e == nil {
				live = runtimeValidPID(p)
			}
			if live {
				return a.Start(ctx)
			}
		}
	case "stop", "restart":
		if !force && !a.runtimeKnownNotRunning() {
			busy, e := a.Busy(ctx)
			if e != nil {
				return fmt.Errorf("不能确认后台空闲；明确 --force 才能中断: %w", e)
			}
			if busy {
				return errors.New("存在活跃任务；稍后操作，或明确 --force 中断")
			}
		}
	default:
		return errors.New("未知服务操作")
	}
	if e := a.stopRuntimeFor(ctx, "normal", ""); e != nil {
		return e
	}
	if action == "start" || action == "restart" {
		if _, e := a.setRuntimeIntent("running", "normal", "", true); e != nil {
			return e
		}
		if a.S.Backend == "systemd" {
			if _, e := a.Run(ctx, "systemctl", "--user", "reset-failed", "codex-bg.service"); e != nil {
				return e
			}
		}
		return a.Start(ctx)
	}
	return nil
}
func (a *App) Update(ctx context.Context, version string, force bool) (err error) {
	if !a.S.Installed {
		return errors.New("尚未安装")
	}
	if a.layoutUpgradeRequired() {
		return a.updateV4Layout(ctx, version, force)
	}
	if e := a.checkManaged(); e != nil {
		return e
	}
	if version != "" && a.S.Codex.Source != "managed" {
		return errors.New("外部Codex只复用，不自动升级")
	}
	if !force && !a.runtimeKnownNotRunning() {
		b, e := a.Busy(ctx)
		if e != nil || b {
			return fmt.Errorf("%w：后台忙碌或无法确认空闲；更新未应用", errUpdateBusy)
		}
	}
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	return a.updateLocked(ctx, version, force, nil)
}

func (a *App) updateLocked(ctx context.Context, version string, force bool, layout *layoutUpgrade) (err error) {
	if !a.S.Installed {
		return errors.New("核心已被其他操作卸载")
	}
	if e := a.checkManaged(); e != nil {
		return e
	}
	t, e := a.beginWithLayout("update", layout)
	if e != nil {
		return e
	}
	defer func() {
		if err != nil {
			if re := a.recoverLocked(context.Background()); re != nil {
				err = fmt.Errorf("%w；恢复未完成 %v", err, re)
			}
		}
	}()
	if layout != nil {
		if e = a.importLayoutBackups(t); e != nil {
			return e
		}
	}
	if version == "" && layout == nil {
		if err := a.refreshTerminalCodex(ctx); err != nil {
			return err
		}
	}
	if version != "" {
		if a.S.Codex.Source != "managed" {
			return errors.New("外部Codex只复用，不自动升级；先选择工具管理版本")
		}
		c, e := a.InstallManagedCodex(ctx, version)
		if e != nil {
			return e
		}
		a.S.Codex = c
	}
	// Pin the bytes of this running Linux executable. A long idle wait must
	// not silently deploy a different build later placed at the same pathname.
	data, e := os.ReadFile("/proc/self/exe")
	if e != nil {
		return e
	}
	if !force && !(layout != nil && !layout.HadControl && !layout.WasRunning) && !a.runtimeKnownNotRunning() {
		busy, e := a.Busy(ctx)
		if e != nil || busy {
			return fmt.Errorf("%w：准备期间出现活跃任务或无法确认空闲，暂不切换", errUpdateBusy)
		}
	}
	t.Stage = "switching"
	if e = a.saveTx(t); e != nil {
		return e
	}
	if e = a.stopRuntimeFor(ctx, "updating", t.ID); e != nil {
		return e
	}
	if a.S.AutoRestart == nil {
		enabled := true
		a.S.AutoRestart = &enabled
	}
	if e = a.txWrite(t, a.P.Binary(), data, 0755, "binary"); e != nil {
		return e
	}
	// Older Go hooks invoked an explicit start on boot. Refresh them as part
	// of the same transaction so stopped/exhausted intent survives rebuilds.
	if e = a.installAdapter(ctx, t); e != nil {
		return e
	}
	if e = a.Save(); e != nil {
		return e
	}
	if e = a.resumeRuntimeAfterMaintenance(ctx, t.PreviousControl, "updating", t.ID); e != nil {
		return e
	}
	return a.commit(t)
}
func (a *App) Rollback(ctx context.Context, id string, force bool) error {
	if a.S.CodexProxy != nil {
		return errors.New("当前配置了 Codex 代理；请先 proxy-config restore 恢复代理，再回退核心，以免旧程序无法恢复代理配置")
	}
	if !validID(id) {
		return errors.New("rollback需history事务ID")
	}
	raw, e := os.ReadFile(filepath.Join(a.P.Data, "history", id+".json"))
	if e != nil {
		return e
	}
	var t Transaction
	if e = json.Unmarshal(raw, &t); e != nil {
		return e
	}
	if t.Action != "update" {
		return errors.New("只能回退update事务")
	}
	if !force && !a.runtimeKnownNotRunning() {
		busy, e := a.Busy(ctx)
		if e != nil || busy {
			return errors.New("无法确认空闲，未回退")
		}
	}
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	// Lock reloads persisted state: another confirmed proxy operation may have
	// completed after this command's initial read-only checks.
	if a.S.CodexProxy != nil {
		return errors.New("当前配置了 Codex 代理；请先 proxy-config restore 恢复代理，再回退核心，以免旧程序无法恢复代理配置")
	}
	if a.hasPending() {
		return errors.New("先恢复未完成事务")
	}
	// Rollback restores old files, but preserves the user's current running
	// intent and retry budget, not those from the historical update day.
	control, e := a.readRuntimeControl()
	if e != nil {
		return e
	}
	if control.Mode != "normal" {
		return errors.New("后台处于维护状态，请先 recover")
	}
	if t.Previous.MaintenanceVersion != a.S.MaintenanceVersion {
		return errors.New("此更新记录使用不同的目录布局，不能回退")
	}
	// The archive association may have changed since this update. Rolling back
	// program files must not point logs and historical metadata at an old path.
	t.Previous.Installer = a.S.Installer
	// Proxy configuration is independently maintained, not part of a core-version rollback.
	t.Previous.CodexProxy = a.S.CodexProxy
	// Validate and copy every historical recovery input before changing the
	// runtime intent. A missing installer archive must never leave the service
	// stopped with an incomplete rollback transaction.
	if e = a.preflightRollbackBackups(&t); e != nil {
		return e
	}
	if _, e = a.managedCodexSelection(ctx, t.Previous); e != nil {
		return e
	}
	t.PreviousControl = &control
	t.Stage = "switching"
	if e = a.saveTx(&t); e != nil {
		return e
	}
	if _, e = a.setRuntimeIntent("stopped", "rolling_back", t.ID, false); e != nil {
		return e
	}
	return a.recoverLocked(ctx)
}
func (a *App) Uninstall(ctx context.Context, force bool) error {
	if !a.S.Installed {
		return errors.New("未发现本工具管理的核心；不会删除外部环境")
	}
	if c := a.S.Components["codexapp"]; c != nil && c.Status == "installed" {
		return errors.New("CodexApp仍依赖核心；先停用或卸载该组件")
	}
	if e := a.checkManaged(); e != nil {
		return e
	}
	if !force && !a.runtimeKnownNotRunning() {
		busy, e := a.Busy(ctx)
		if e != nil || busy {
			return errors.New("后台忙碌或状态未知；未卸载")
		}
	}
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	if !a.S.Installed {
		return errors.New("核心已被其他操作卸载")
	}
	if e = a.checkManaged(); e != nil {
		return e
	}
	if a.hasPending() {
		return errors.New("先recover")
	}
	for _, b := range a.S.Bindings {
		if err := a.preflightDetachBinding(b); err != nil {
			return err
		}
	}
	if e = a.restoreCodexProxyLocked(); e != nil {
		return e
	}
	if _, e = a.setRuntimeIntent("stopped", "uninstalling", "", false); e != nil {
		return e
	}
	a.S.PreviousRoots = append([]string{}, a.S.SelectedRoots...)
	for _, r := range a.S.PreviousRoots {
		if e = a.DetachRoot(ctx, r); e != nil {
			return e
		}
	}
	if e := a.Stop(ctx); e != nil {
		return e
	}
	if a.S.Backend == "systemd" {
		if _, e := a.Run(ctx, "systemctl", "--user", "disable", "codex-bg.service"); e != nil {
			return e
		}
	}
	for _, f := range a.S.Files {
		if e := os.Remove(f.Path); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	if a.S.Backend == "systemd" {
		if _, e := a.Run(ctx, "systemctl", "--user", "daemon-reload"); e != nil {
			return e
		}
	}
	if a.S.LingerOwned {
		if _, e := a.Run(ctx, "sudo", "loginctl", "disable-linger", os.Getenv("USER")); e != nil {
			return e
		}
	}
	a.S.Installed = false
	a.S.Files = nil
	a.S.LingerOwned = false
	if _, e = a.setRuntimeIntent("stopped", "normal", "", false); e != nil {
		return e
	}
	if _, e = a.updateRuntimeControl("", func(c *runtimeControl) error { c.Status = "stopped"; c.Child = nil; return nil }); e != nil {
		return e
	}
	if e := a.Save(); e != nil {
		return e
	}
	// Components and their ownership records remain for separately selected cleanup.
	if len(a.S.Components) == 0 {
		for _, p := range []string{"run", "connections"} {
			if e := os.RemoveAll(filepath.Join(a.P.Runtime, p)); e != nil {
				return e
			}
		}
		// Keep the archive association and backup index accessible after core
		// removal. The operation lock also protects later backup management.
	}
	fmt.Fprintf(a.Out, "核心已卸载。请重新安装所选 Codex 插件以恢复其自带启动程序。安装器备份和历史保留在 %s，后台日志保留在 %s。\n", a.P.Data, filepath.Join(a.P.Runtime, "logs"))
	return nil
}
