package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func (a *App) npmNode(inv Inventory, requested ComponentOptions) string {
	if requested.Path == "managed" {
		return ""
	}
	if requested.Path != "" {
		return requested.Path
	}
	if node := a.componentBinary("node"); node != "" {
		return node
	}
	for _, c := range inv.Candidates["node"] {
		if c.Compatible && executable(filepath.Join(filepath.Dir(c.Path), "npm")) {
			return c.Path
		}
	}
	return ""
}

func (a *App) codexInstallSummary(inv Inventory, opt InstallOptions) string {
	if c := a.S.Components["codex-cli"]; c != nil {
		return "使用已登记的 Codex CLI：" + a.componentBinary("codex-cli")
	}
	version := strings.TrimPrefix(opt.CodexVersion, "v")
	if version == "" {
		version = "latest"
	}
	if opt.CodexPath == "standalone" {
		return "安装独立版 Codex CLI：" + version
	}
	node := a.npmNode(inv, opt.ComponentOptions["node"])
	if node == "" {
		node = "先安装 Node 和 npm"
	}
	return "npm install -g @openai/codex@" + version + "\nNode：" + node
}

func (a *App) installGlobalCodex(ctx context.Context, version string, nodeOptions ComponentOptions) error {
	version = strings.TrimPrefix(version, "v")
	if version != "" && version != "latest" && !componentVersion.MatchString(version) {
		return errors.New("请输入 Codex CLI 版本号或 latest")
	}
	inv, err := a.Discover(ctx)
	if err != nil {
		return err
	}
	node := a.npmNode(inv, nodeOptions)
	if node == "" || nodeOptions.Path != "" {
		nodeOptions.Yes = true
		if node == "" {
			nodeOptions.Path = "managed"
		}
		if err := a.ComponentAction(ctx, "install", "node", nodeOptions); err != nil {
			return fmt.Errorf("准备 npm 所需 Node：%w", err)
		}
		node = a.componentBinary("node")
	}
	nodeDir := filepath.Dir(node)
	npm := filepath.Join(nodeDir, "npm")
	if !executable(npm) {
		return fmt.Errorf("所选 Node 缺少 npm：%s", npm)
	}
	if err := a.ensureArtifacts(); err != nil {
		return err
	}
	env := map[string]string{"PATH": nodeDir + ":" + os.Getenv("PATH")}
	out, err := a.componentRun(ctx, env, npm, "prefix", "-g")
	if err != nil {
		return err
	}
	prefix := strings.TrimSpace(string(out))
	if !filepath.IsAbs(prefix) {
		return fmt.Errorf("npm 全局目录无效：%q", prefix)
	}
	cli := filepath.Join(prefix, "bin", "codex")
	args := []string{"install", "-g", "--no-audit", "--no-fund"}
	if !executable(cli) && unix.Access(prefix, unix.W_OK) != nil && directoryExists(prefix) {
		prefix = filepath.Join(a.P.Home, ".local")
		cli = filepath.Join(prefix, "bin", "codex")
		args = append(args, "--prefix", prefix)
		a.progress("npm 系统目录不可写，本次全局安装使用 %s", prefix)
	}
	if !executable(cli) {
		pkg := "@openai/codex"
		if version != "" {
			pkg += "@" + version
		}
		if _, err := a.installRun(ctx, env, npm, append(args, pkg)...); err != nil {
			return err
		}
	}
	out, err = a.componentRun(ctx, env, cli, "--version")
	if err != nil {
		return err
	}
	actual, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "codex-cli ")
	if !ok || (version != "" && version != "latest" && actual != version) {
		return fmt.Errorf("npm 全局入口 %s 返回 %q，与所选 Codex CLI 版本不符", cli, strings.TrimSpace(string(out)))
	}
	help, err := a.componentRun(ctx, env, cli, "app-server", "--help")
	if err != nil || !strings.Contains(string(help), "unix://") {
		return errors.New("npm 全局 Codex CLI 不支持 Unix app-server")
	}
	// The package belongs to npm. Only the shell integration is removed locally.
	a.S.Components["codex-cli"] = &Component{
		Name: "codex-cli", Path: cli, Ownership: "reused", Status: "installed", Version: actual,
		Options: map[string]string{"npm": npm, "node": node},
	}
	return a.Save()
}

func codexBinDirs(c *Component) []string {
	dirs := []string{filepath.Dir(c.Path)}
	if c.Ownership == "managed" {
		return []string{filepath.Join(c.Path, "bin")}
	}
	if node := c.Options["node"]; node != "" && filepath.Dir(node) != dirs[0] {
		dirs = append(dirs, filepath.Dir(node))
	}
	return dirs
}
