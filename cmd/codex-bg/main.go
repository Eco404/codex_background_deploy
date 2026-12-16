package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"codex-bg/internal/app"
	"golang.org/x/term"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if e := run(ctx, os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, "错误:", e)
		var exit *exec.ExitError
		if errors.As(e, &exit) {
			os.Exit(exit.ExitCode())
		}
		os.Exit(1)
	}
}
func confirm(yes bool, message string) bool {
	if yes {
		return true
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprintln(os.Stderr, "非交互操作需要 --yes；未执行。")
		return false
	}
	fmt.Fprintf(os.Stderr, "%s\n输入 yes 确认: ", message)
	var reply string
	fmt.Fscanln(os.Stdin, &reply)
	return reply == "yes"
}
func run(ctx context.Context, args []string) error {
	// Queried by an installer before it creates a component transaction that
	// the independently installed runtime must know how to recover.
	if len(args) == 1 && args[0] == "component-capabilities" {
		fmt.Println("codexapp-lifecycle-v1")
		return nil
	}
	if len(args) == 1 && args[0] == "codex-proxy-capabilities" {
		fmt.Println("codex-proxy-v2")
		return nil
	}
	home, installer, runtimeDir := "", "", ""
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "--") {
		key := args[i]
		if key == "--version" {
			fmt.Println(app.Version)
			return nil
		}
		if key != "--home" && key != "--installer-dir" && key != "--runtime" {
			break
		}
		if i+1 >= len(args) {
			return errors.New("缺少路径参数")
		}
		switch key {
		case "--home":
			home = args[i+1]
		case "--installer-dir":
			installer = args[i+1]
		case "--runtime":
			runtimeDir = args[i+1]
		}
		i += 2
	}
	args = args[i:]
	a, e := app.New(home, installer, runtimeDir)
	if e != nil {
		return e
	}
	if len(args) == 0 {
		startupNotice, startupErr := a.PrepareInstallerStartup()
		if startupErr != nil {
			if startupNotice != "" {
				startupNotice += "\n"
			}
			startupNotice += "目录维护提示：" + startupErr.Error() + "。可继续查看状态或运行诊断。"
		}
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			if startupNotice != "" {
				fmt.Println(startupNotice)
			}
			fmt.Print(a.Status(ctx))
			return nil
		}
		return app.RunUI(ctx, a, app.UIActions{UpdateWhenIdle: a.UpdateWhenIdle, Inventory: func(c context.Context) (app.Inventory, error) {
			if err := a.Reload(); err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					return app.Inventory{}, err
				}
				a.S = app.State{Schema: 1, MaintenanceVersion: 3, Installer: a.P.Installer, CodexHome: filepath.Join(a.P.Home, ".codex"), Components: map[string]*app.Component{}}
				a.P.Data = filepath.Join(a.P.Installer, "installer-data")
			}
			return a.Discover(c)
		}, Status: a.Status, Install: a.Install, Diagnose: a.Diagnose, Repair: a.Reconcile, Recover: a.Recover, Service: a.Service, Update: a.Update, Rollback: a.Rollback, Uninstall: a.Uninstall, Component: a.ManagedComponent, Backups: a.Backups, BackupAction: a.BackupAction, DataAction: a.DataAction, Logs: a.Logs, ConfigureProxy: a.ConfigureCodexProxy, RestoreProxy: a.RestoreCodexProxy}, startupNotice)
	}
	command := args[0]
	args = args[1:]
	a.RuntimeProcess = command == "autostart" || command == "serve" || command == "component-run" || command == "proxy"
	for _, arg := range args {
		if arg == "--no-auto-restart" && command != "install" {
			return errors.New("--no-auto-restart 仅用于 install")
		}
		if arg == "--wait-idle" && command != "update" {
			return errors.New("--wait-idle 仅用于 update")
		}
		if arg == "--manage-external" && command != "component" {
			return errors.New("--manage-external 仅用于 component update/uninstall codexapp")
		}
		if (arg == "--codex-proxy" || arg == "--ide-settings") && command != "install" && command != "proxy-config" {
			return errors.New("--codex-proxy 和 --ide-settings 仅用于 install 或 proxy-config set")
		}
	}
	if command == "autostart" {
		if len(args) != 0 {
			return errors.New("autostart 不接受参数")
		}
		return a.AutoStart(ctx)
	}
	if command == "serve" {
		return a.Serve(ctx)
	}
	if command == "component-run" {
		if len(args) != 1 {
			return errors.New("component-run需要组件")
		}
		return a.RunComponent(ctx, args[0])
	}
	if command == "proxy" {
		binding := ""
		if len(args) >= 2 && args[0] == "--binding" {
			binding = args[1]
			args = args[2:]
		}
		if len(args) > 0 && args[0] == "--" {
			args = args[1:]
		}
		return a.Proxy(ctx, binding, args)
	}
	yes, force, dry, jsonOut := false, false, false, false
	var waitIdle time.Duration
	opt := app.InstallOptions{Backend: "auto"}
	cop := app.ComponentOptions{ShellIntegration: true}
	proxyOpt := app.CodexProxyOptions{}
	proxyFlags := false
	network := app.DefaultNetworkOptions()
	positional := []string{}
	for j := 0; j < len(args); j++ {
		arg := args[j]
		switch arg {
		case "--yes":
			yes = true
		case "--force":
			force = true
		case "--dry-run":
			dry = true
		case "--json":
			jsonOut = true
		case "--linger":
			opt.Linger = true
		case "--no-auto-restart":
			opt.NoAutoRestart = true
		case "--no-shell":
			cop.ShellIntegration = false
		case "--with-node":
			cop.InstallNode = true
		case "--configure":
			cop.Configure = true
		case "--manage-external":
			cop.ManageExternal = true
		case "--mirrors":
			network.UseMirrors = true
		case "--no-proxy":
			network.ProxyMode = "none"
		case "--wait-idle":
			if j+1 >= len(args) {
				return errors.New("--wait-idle 需要时限，例如 30m 或 24h")
			}
			j++
			waitIdle, e = time.ParseDuration(args[j])
			if e != nil || waitIdle <= 0 {
				return errors.New("--wait-idle 需要正数时限，例如 30m 或 24h")
			}
		case "--backend", "--codex", "--version", "--extension-root", "--entrypoint-dir", "--path", "--password-file", "--port", "--media-dir", "--shell", "--component", "--npm-registry", "--node-mirror", "--conda-mirror", "--proxy", "--codex-proxy", "--ide-settings":
			if j+1 >= len(args) {
				return fmt.Errorf("%s缺少参数", arg)
			}
			j++
			v := args[j]
			switch arg {
			case "--backend":
				opt.Backend = v
			case "--codex":
				opt.CodexPath = v
			case "--version":
				opt.CodexVersion = v
				cop.Version = v
			case "--extension-root":
				opt.Roots = append(opt.Roots, v)
			case "--entrypoint-dir":
				opt.EntrypointDir = v
			case "--path":
				cop.Path = v
			case "--password-file":
				cop.PasswordFile = v
			case "--port":
				cop.Port = v
			case "--media-dir":
				cop.MediaDir = v
			case "--shell":
				cop.Shell = v
			case "--component":
				opt.Components = append(opt.Components, v)
			case "--npm-registry":
				network.UseMirrors, network.NPMRegistry = true, v
			case "--node-mirror":
				network.UseMirrors, network.NodeMirror = true, v
			case "--conda-mirror":
				network.UseMirrors, network.CondaMirror = true, v
			case "--proxy":
				network.ProxyMode, network.Proxy = "custom", v
			case "--codex-proxy":
				proxyFlags = true
				proxyOpt.URL = v
			case "--ide-settings":
				proxyFlags = true
				proxyOpt.SettingsPaths = append(proxyOpt.SettingsPaths, v)
			}
		default:
			if strings.HasPrefix(arg, "--") {
				return fmt.Errorf("未知选项%s", arg)
			}
			positional = append(positional, arg)
		}
	}
	opt.Yes = yes
	proxyOpt.Yes, proxyOpt.DryRun = yes, dry
	if proxyFlags {
		if command != "install" && (command != "proxy-config" || len(positional) != 1 || positional[0] != "set") {
			return errors.New("--codex-proxy 和 --ide-settings 仅用于 install 或 proxy-config set")
		}
		if err := app.ValidateCodexProxyURL(proxyOpt.URL); err != nil {
			return err
		}
		if command == "install" {
			opt.CodexProxy = &proxyOpt
		}
	}
	if cop.ManageExternal && (command != "component" || len(positional) != 2 || positional[1] != "codexapp" || (positional[0] != "update" && positional[0] != "uninstall")) {
		return errors.New("--manage-external 仅用于 component update/uninstall codexapp")
	}
	opt.Force = force
	opt.DryRun = dry
	if waitIdle > 0 && force {
		return errors.New("--wait-idle 不能与 --force 同时使用")
	}
	cop.Yes = yes
	cop.DryRun = dry
	if err := network.Validate(); err != nil {
		return err
	}
	a.Network = network
	opt.ComponentOptions = map[string]app.ComponentOptions{}
	if opt.InstallsCodex() {
		opt.ComponentOptions["codex-cli"] = app.ComponentOptions{Shell: cop.Shell, ShellIntegration: cop.ShellIntegration}
	}
	for _, name := range opt.Components {
		opt.ComponentOptions[name] = cop
	}
	switch command {
	case "help", "--help", "-h":
		fmt.Print(help)
		return nil
	case "inspect":
		inv, e := a.Discover(ctx)
		if e != nil {
			return e
		}
		if jsonOut {
			return json.NewEncoder(os.Stdout).Encode(inv)
		}
		fmt.Print(a.Status(ctx))
		return nil
	case "status":
		fmt.Print(a.Status(ctx))
		return nil
	case "doctor":
		fmt.Print(a.Diagnose(ctx))
		return nil
	case "proxy-config":
		if len(positional) != 1 {
			return errors.New("proxy-config show|set|restore；set 需要 --codex-proxy URL，可用 --ide-settings 指定目标 settings.json")
		}
		switch positional[0] {
		case "show":
			fmt.Println(a.CurrentCodexProxySummary())
			return nil
		case "set":
			plan, err := a.PlanCodexProxy(proxyOpt, a.S.SelectedRoots)
			if err != nil {
				return err
			}
			fmt.Println(plan.Summary())
			if dry {
				return nil
			}
			if !confirm(yes, "同步上述 Codex 与 IDE 代理设置？已运行服务需空闲时重启，IDE 需重载。") {
				return nil
			}
			proxyOpt.Yes = true
			return a.ConfigureCodexProxy(ctx, proxyOpt)
		case "restore":
			plan, err := a.PlanRestoreCodexProxy()
			if err != nil {
				return err
			}
			fmt.Println(plan.Summary())
			if dry {
				return nil
			}
			if !confirm(yes, "恢复本工具修改前的代理字段？保留其他配置；不自动重启后台。") {
				return nil
			}
			return a.RestoreCodexProxy(ctx, true, false)
		default:
			return errors.New("proxy-config 仅支持 show、set 或 restore")
		}
	case "install":
		if !yes && !dry {
			if _, _, e = a.PlanInstall(ctx, opt); e != nil {
				return e
			}
			if !confirm(false, "确认上述部署计划？") {
				return nil
			}
			opt.Yes = true
		}
		return a.Install(ctx, opt)
	case "repair":
		if dry {
			return errors.New("repair 不支持 --dry-run；请用 doctor 只读检查")
		}
		if !confirm(yes, "检查并修复已选择的扩展入口？") {
			return nil
		}
		return a.Reconcile(ctx)
	case "recover":
		if !confirm(yes, "恢复未完成事务？可能重启本次管理的后台。") {
			return nil
		}
		return a.Recover(ctx)
	case "record-socket-owner":
		if dry {
			return errors.New("record-socket-owner 不支持 --dry-run；不会写入登记")
		}
		if !confirm(yes, "是否验证并登记本工具当前后台的 socket 归属？") {
			return nil
		}
		return a.RecordRuntimeSocketOwnership()
	case "start", "stop", "restart":
		if command != "start" && !confirm(yes, "此操作可能中断当前任务。") {
			return nil
		}
		return a.Service(ctx, command, force)
	case "update":
		if !a.S.Installed {
			return errors.New("核心后台尚未部署")
		}
		plan, err := a.LayoutUpgradePlan(ctx)
		if err != nil {
			return err
		}
		if plan != "" {
			if opt.CodexVersion != "" {
				return errors.New("请先留空 Codex CLI 版本完成核心布局升级，再单独更新 Codex CLI")
			}
			fmt.Println(plan)
		} else {
			fmt.Println("更新核心到当前安装包版本；切换前检查后台空闲，更新会短暂重启后台。")
		}
		if opt.CodexVersion != "" {
			fmt.Println("本工具安装的 Codex CLI 目标版本：" + opt.CodexVersion)
			fmt.Println(network.Summary())
		}
		if dry {
			fmt.Println("仅预览，未修改文件或服务；执行时会重新校验更新条件。")
			return nil
		}
		if !confirm(yes, "更新本工具及由它安装的 Codex CLI；空闲时切换，--force允许中断任务。") {
			return nil
		}
		if waitIdle > 0 {
			return a.UpdateWhenIdle(ctx, opt.CodexVersion, waitIdle)
		}
		return a.Update(ctx, opt.CodexVersion, force)
	case "rollback":
		if len(positional) != 1 {
			return errors.New("rollback需要history事务ID")
		}
		if !confirm(yes, "回退到指定升级前的版本？") {
			return nil
		}
		return a.Rollback(ctx, positional[0], force)
	case "uninstall":
		if !confirm(yes, "移除桥接入口并卸载核心，之后需重新安装 Codex 插件；外部环境、认证和会话保留。") {
			return nil
		}
		return a.Uninstall(ctx, force)
	case "component":
		if len(positional) == 1 && positional[0] == "list" {
			return json.NewEncoder(os.Stdout).Encode(a.S.Components)
		}
		if len(positional) != 2 {
			return errors.New("component list 或 component install/update/configure/start/stop/repair/uninstall/status NAME")
		}
		if positional[0] != "list" && positional[0] != "status" && positional[0] != "plan" && !dry {
			if positional[1] == "codexapp" && (positional[0] == "update" || positional[0] == "uninstall") {
				preview, err := a.CodexAppOperationPlan(ctx, positional[0], cop)
				if err != nil {
					return err
				}
				fmt.Println(preview)
			}
			if positional[0] == "install" && (positional[1] == "marketplace" || positional[1] == "branding") {
				if err := a.ManagedComponent(ctx, "plan", positional[1], cop); err != nil {
					return err
				}
			}
			if (positional[0] == "install" && positional[1] != "marketplace" && positional[1] != "branding") || (positional[0] == "update" && positional[1] == "codexapp") || cop.InstallNode {
				fmt.Println(network.Summary())
			}
			if !confirm(yes, "确认组件操作："+strings.Join(positional, " ")) {
				return nil
			}
			cop.Yes = true
		}
		return a.ManagedComponent(ctx, positional[0], positional[1], cop)
	case "backup":
		if len(positional) < 1 {
			return errors.New("backup list/show/path/verify/restore/delete/prune [ID]")
		}
		action := positional[0]
		id := ""
		if len(positional) > 1 {
			id = positional[1]
		}
		if action == "delete" || action == "restore" || action == "prune" {
			if id != "" {
				_ = a.BackupAction(ctx, "show", id, false)
			}
			if !confirm(yes, "确认备份操作？--force 删除引用备份将失去恢复能力。") {
				return nil
			}
		}
		return a.BackupAction(ctx, action, id, force)
	case "data":
		if len(positional) == 0 {
			return a.DataAction(ctx, "status", "")
		}
		action := positional[0]
		target := ""
		if len(positional) > 1 {
			target = positional[1]
		}
		if action == "clean" || action == "relink" {
			if !confirm(yes, "确认维护资料操作？") {
				return nil
			}
		}
		return a.DataAction(ctx, action, target)
	case "logs":
		fmt.Print(a.Logs())
		return nil
	case "version":
		fmt.Println(app.Version)
		return nil
	default:
		return fmt.Errorf("未知命令%s；运行 help", command)
	}
}

var _ = filepath.Separator

const help = `Codex 后台管理 4.2
无参数：状态首页和交互向导；非交互：只读状态。
全局参数（命令前）：--home DIR --installer-dir DIR --runtime DIR

inspect [--json] | status | doctor | logs
install --extension-root DIR [--codex PATH|managed|standalone] [--backend auto|systemd|container]
  managed 使用 npm 全局安装，standalone 使用独立版。两者默认最新，可传 --version 指定版本。
  [--entrypoint-dir DIR] [--component NAME] [--linger] [--no-auto-restart] [--dry-run] [--yes]
  [--codex-proxy http(s)://HOST:PORT] [--ide-settings /absolute/settings.json]
  崩溃后默认最多自动重启 5 次；--no-auto-restart 关闭部署的自动恢复
  Codex 代理默认不配置；启用时同步 CODEX_HOME/.env 与所选 IDE 的代理字段
proxy-config show
proxy-config set --codex-proxy URL [--ide-settings PATH ...] [--dry-run] [--yes]
proxy-config restore [--dry-run] [--yes]
  持久代理与下载用的 --proxy 独立；影响目标 IDE 的其他扩展，不自动重启
repair | recover | start | stop | restart [--yes] [--force]
update [--version VERSION] [--wait-idle 30m] [--dry-run] [--yes] [--force]
  Go 4.x 可直接升级目录布局；v3.x 及更早程序不支持迁移
  --wait-idle: 在当前进程等待连续空闲，超时退出；不能与 --force 同用
rollback TRANSACTION_ID [--yes] [--force]
record-socket-owner [--yes] # 不重启，仅校验并登记当前 socket 归属
uninstall [--yes] [--force]
component install|update|configure|start|stop|repair|uninstall|status|plan NAME [--path PATH] [--version VERSION]
  [--shell bash|zsh | --no-shell] [--password-file FILE] [--port PORT] [--configure] [--dry-run] [--yes]
  configure codex-cli|node|miniconda: 配置或修复终端集成，--no-shell 关闭
  install branding [--media-dir DIR]: 替换 code-server 容器图标
  update codexapp: 版本留空查询最新版；保留密码、端口与桥接，失败恢复原版本
  update/uninstall codexapp --manage-external: 明确允许修改已复用的专用 npm 安装
  uninstall codexapp: 默认保留外部程序包，仅停止 Web 并解除引用
  marketplace: 仅 code-server 容器，选择微软官方插件源；不安装插件
  install --component marketplace 可与核心一起选择
安装/组件/更新下载选项（仅本次操作，不修改全局配置）：
  --mirrors [--npm-registry URL] [--node-mirror URL] [--conda-mirror URL]
  [--proxy http(s)://HOST:PORT|socks5://HOST:PORT | --no-proxy]
默认国内镜像：npm/Node 使用华为云；Miniconda 使用中科大。
backup list|show|path|verify|restore|delete|prune [ID] [--force] [--yes]
data status|path|clean logs|cache|tmp|relink INSTALLER_DIR [--yes]

外部环境默认只复用；强删备份不可恢复；状态/诊断不会启动服务或请求模型。
`
