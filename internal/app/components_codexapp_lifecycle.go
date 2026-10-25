package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// CodexApp operations have their own recovery path. They must never stop or
// restore the core runtime, whose active conversations are independent of Web UI.
type codexAppTransaction struct {
	Root, Prefix, Working string
	Running, Enabled      bool
	Entries               []codexAppTxEntry
	Installer             *codexAppInstallProcess `json:",omitempty"`
}
type codexAppTxEntry struct {
	Path, OldHash, NewHash string
	Old, New               string
	Staging, Retired       string
	Touched                bool
}

var codexAppNPMFiles = []string{"package.json", "package-lock.json", "node_modules"}

func (a *App) requireCodexAppLifecycleRuntime(ctx context.Context) error {
	if !a.S.Installed {
		return nil
	}
	output, err := a.probeCodexAppCommand(ctx, nil, a.P.Binary(), "component-capabilities")
	if err != nil || strings.TrimSpace(string(output)) != "codexapp-lifecycle-v1" {
		return errors.New("已安装的核心管理程序不支持 CodexApp 更新事务；请先更新核心管理程序（不更新 Codex CLI 版本），再执行此操作")
	}
	return nil
}

func (a *App) partialManagedCodexApp(c *Component) bool {
	return c != nil && c.Ownership == "managed" && filepath.Clean(c.Path) == a.componentRoot("codexapp") && (c.Status == "failed" || c.Status == "installing")
}

func (a *App) hasCodexAppOwnedUnit(c *Component) bool {
	path := filepath.Join(a.P.Home, ".config", "systemd", "user", "codex-bg-codexapp.service")
	for _, f := range c.Files {
		if f.Path == path {
			return true
		}
	}
	return false
}

// A pending Web-only transaction does not prevent the independent Codex core
// from starting after a container rebuild. Corrupt/unknown journals still block.
func (a *App) pendingBlocksCoreStart() bool {
	b, err := os.ReadFile(filepath.Join(a.maintenanceRoot(), "transactions", "active.json"))
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	var tx Transaction
	return json.Unmarshal(b, &tx) != nil || tx.CodexApp == nil || !strings.HasPrefix(tx.Action, "codexapp-")
}

func (a *App) codexAppMaintenancePending() bool {
	b, err := os.ReadFile(filepath.Join(a.maintenanceRoot(), "transactions", "active.json"))
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	var tx Transaction
	return json.Unmarshal(b, &tx) != nil || strings.HasPrefix(tx.Action, "codexapp-")
}

func (a *App) checkCodexAppStartupMaintenance() error {
	b, err := os.ReadFile(filepath.Join(a.maintenanceRoot(), "transactions", "active.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var tx Transaction
	if err = json.Unmarshal(b, &tx); err != nil {
		return err
	}
	if strings.HasPrefix(tx.Action, "codexapp-") && tx.Stage != "verifying" && tx.Stage != "restoring" && tx.Stage != "completed" {
		return errors.New("CodexApp 正在维护，完成或 recover 后才能启动")
	}
	return nil
}

func (a *App) CodexAppExternalBlock() string {
	c := a.S.Components["codexapp"]
	if c == nil {
		return "尚未配置 CodexApp"
	}
	if _, err := a.codexAppPrefix(c); err != nil {
		return err.Error()
	}
	return ""
}

// Only local npm installations with one direct dependency can be changed.
// Never adopt a global prefix, an arbitrary script, or a mixed application.
func (a *App) codexAppPrefix(c *Component) (string, error) {
	var prefix string
	if c.Ownership == "managed" {
		prefix = a.componentRoot("codexapp")
		if filepath.Clean(c.Path) != prefix {
			return "", errors.New("CodexApp 安装路径与记录不一致")
		}
	} else if c.Ownership == "reused" {
		entry := filepath.Clean(c.Path)
		prefix = filepath.Dir(filepath.Dir(filepath.Dir(entry)))
		if entry != filepath.Join(prefix, "node_modules", ".bin", "codexapp") {
			return "", errors.New("仅支持独立 npm 目录中的 node_modules/.bin/codexapp；其他安装请使用原包管理器")
		}
	} else {
		return "", errors.New("CodexApp 安装归属不明确")
	}
	if prefix == a.P.Home || prefix == "/" || prefix == a.P.Runtime || filepath.Base(prefix) == "lib" {
		return "", errors.New("拒绝修改共享 HOME、运行目录或全局 npm 安装")
	}
	resolved, err := filepath.EvalSymlinks(prefix)
	if err != nil || resolved != prefix {
		return "", errors.New("CodexApp npm 目录不存在或包含符号链接")
	}
	var pkg map[string]json.RawMessage
	if err := readCodexAppJSON(filepath.Join(prefix, "package.json"), &pkg); err != nil {
		return "", err
	}
	var deps map[string]string
	if json.Unmarshal(pkg["dependencies"], &deps) != nil || len(deps) != 1 || deps["codexapp"] == "" {
		return "", errors.New("npm 目录并非 CodexApp 专用：必须仅声明 codexapp 一个直接依赖")
	}
	for _, field := range []string{"devDependencies", "optionalDependencies", "peerDependencies", "workspaces"} {
		if raw := strings.TrimSpace(string(pkg[field])); raw != "" && raw != "null" && raw != "{}" && raw != "[]" {
			return "", fmt.Errorf("npm 目录包含 %s，不能作为 CodexApp 专用目录管理", field)
		}
	}
	var scripts map[string]string
	_ = json.Unmarshal(pkg["scripts"], &scripts)
	for _, name := range []string{"preinstall", "install", "postinstall", "prepare", "prepublish", "preprepare", "postprepare"} {
		if scripts[name] != "" {
			return "", fmt.Errorf("npm 根项目包含自定义 %s 脚本，请使用原包管理器", name)
		}
	}
	var lock struct {
		LockfileVersion int                        `json:"lockfileVersion"`
		Packages        map[string]json.RawMessage `json:"packages"`
	}
	if err = readCodexAppJSON(filepath.Join(prefix, "package-lock.json"), &lock); err != nil {
		return "", err
	}
	if lock.LockfileVersion < 2 || lock.Packages["node_modules/codexapp"] == nil {
		return "", errors.New("CodexApp 需要可验证的 npm v2/v3 锁文件")
	}
	var root struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if json.Unmarshal(lock.Packages[""], &root) != nil || len(root.Dependencies) != 1 || root.Dependencies["codexapp"] != deps["codexapp"] {
		return "", errors.New("npm 锁文件与根依赖不一致")
	}
	moduleRoot := filepath.Join(prefix, "node_modules")
	if err = filepath.WalkDir(moduleRoot, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(prefix, path)
		if d.Type()&os.ModeSymlink != 0 {
			link, e := os.Readlink(path)
			if e != nil {
				return e
			}
			if filepath.IsAbs(link) || !Within(moduleRoot, filepath.Clean(filepath.Join(filepath.Dir(path), link))) {
				return fmt.Errorf("npm 目录包含越界符号链接：%s", path)
			}
			if d.Name() != ".bin" && filepath.Base(filepath.Dir(path)) != ".bin" {
				// Local linked package trees cannot be replaced as ordinary npm output.
				if _, exists := lock.Packages[filepath.ToSlash(rel)]; exists {
					return fmt.Errorf("npm 目录含链接包：%s", path)
				}
			}
		}
		if d.IsDir() && path != moduleRoot && (filepath.Base(filepath.Dir(path)) == "node_modules" || strings.HasPrefix(filepath.Base(filepath.Dir(path)), "@") && filepath.Base(filepath.Dir(filepath.Dir(path))) == "node_modules") {
			if d.Name() == ".bin" || strings.HasPrefix(d.Name(), "@") {
				return nil
			}
			if _, exists := lock.Packages[filepath.ToSlash(rel)]; !exists {
				return fmt.Errorf("npm 目录包含未登记的包或用户目录：%s", path)
			}
		}
		if filepath.Dir(path) == moduleRoot && !d.IsDir() && d.Name() != ".package-lock.json" {
			return fmt.Errorf("npm 目录包含额外文件：%s", path)
		}
		return nil
	}); err != nil {
		return "", err
	}
	entry, err := filepath.EvalSymlinks(codexappExecutable(c))
	if err != nil || !Within(filepath.Join(moduleRoot, "codexapp"), entry) {
		return "", errors.New("CodexApp 入口不属于该 npm 包")
	}
	if _, npm, err := codexAppPackage(entry); err != nil || !npm {
		return "", errors.New("CodexApp 包入口无法验证")
	}
	return prefix, nil
}

func readCodexAppJSON(path string, value any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 32<<20 {
		return fmt.Errorf("npm 文件不是可验证的普通文件：%s", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(b, value); err != nil {
		return fmt.Errorf("npm JSON 无效 %s: %w", path, err)
	}
	return nil
}

func (a *App) codexAppCurrentVersion(c *Component) (string, error) {
	entry, err := filepath.EvalSymlinks(codexappExecutable(c))
	if err != nil {
		return "", err
	}
	v, ok, err := codexAppPackage(entry)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("CodexApp npm 包版本无法确认")
	}
	return v, nil
}

func (a *App) codexAppLatest(ctx context.Context, requested string) (string, error) {
	if err := a.Network.Validate(); err != nil {
		return "", err
	}
	if requested == "" {
		requested = "latest"
	}
	if requested != "latest" && !codexAppPackageVersion.MatchString(requested) {
		return "", errors.New("CodexApp 版本必须是固定版本号，留空查询最新版")
	}
	n := a.Network.normalized()
	registry := "https://registry.npmjs.org"
	if n.UseMirrors {
		registry = n.NPMRegistry
	}
	child, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(child, http.MethodGet, strings.TrimRight(registry, "/")+"/codexapp/"+url.PathEscape(requested), nil)
	if err != nil {
		return "", err
	}
	client := a.networkClient()
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New(a.Network.redact(err.Error()))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("查询 CodexApp 版本失败：HTTP %d", resp.StatusCode)
	}
	var pkg struct{ Name, Version string }
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&pkg); err != nil {
		return "", err
	}
	if pkg.Name != "codexapp" || !codexAppPackageVersion.MatchString(pkg.Version) || requested != "latest" && pkg.Version != requested {
		return "", errors.New("npm 源返回的 CodexApp 版本无效或不匹配")
	}
	return pkg.Version, nil
}

func (a *App) CodexAppOperationPlan(ctx context.Context, action string, opt ComponentOptions) (string, error) {
	c := a.S.Components["codexapp"]
	if c == nil {
		return "", errors.New("尚未配置 CodexApp")
	}
	if action != "update" && action != "uninstall" {
		return "", errors.New("CodexApp 预览仅支持更新或卸载")
	}
	if action == "uninstall" && c.Ownership == "reused" && !opt.ManageExternal {
		if err := a.checkCodexAppRuntimeFiles(c); err != nil {
			return "", err
		}
		return fmt.Sprintf("解除 CodexApp 接入并停止本工具启动的 Web 服务。\n保留外部程序：%s\n删除本工具的密码、端口配置和服务文件；保留 Codex 会话、Node 和核心后台。", c.Path), nil
	}
	if c.Ownership == "reused" && !opt.ManageExternal {
		return "", errors.New("此 CodexApp 来自外部 npm 安装；更新需显式选择管理该安装（--manage-external）")
	}
	prefix, err := a.codexAppPrefix(c)
	if action == "uninstall" && a.partialManagedCodexApp(c) {
		prefix, err = c.Path, nil
	}
	if err != nil {
		return "", err
	}
	if action == "uninstall" {
		if err = a.checkCodexAppRuntimeFiles(c); err != nil {
			return "", err
		}
		return fmt.Sprintf("卸载 CodexApp：%s\n停止本工具启动的 Web 服务，删除专用 npm 包与依赖、密码及服务配置。\n外部根目录的其他文件和 package.json 中的其他字段保留。\n保留 Codex 会话、Node 和核心后台。", prefix), nil
	}
	current, err := a.codexAppCurrentVersion(c)
	if err != nil {
		return "", err
	}
	version := opt.Version
	if version == "" || version == "latest" {
		version = "最新版（执行时查询）"
	} else if !codexAppPackageVersion.MatchString(version) {
		return "", errors.New("CodexApp 版本必须是固定版本号，留空查询最新版")
	}
	if version == current {
		return fmt.Sprintf("CodexApp 已是所选版本 %s；无需更新。", current), nil
	}
	return fmt.Sprintf("CodexApp %s → %s\n安装目录：%s\n先准备和验证新版本，再短暂停止 Web 服务并切换；失败恢复原版本。\n保留密码、端口、Node、桥接设置及原来的启动状态；不重启核心后台。", current, version, prefix), nil
}

// Metadata directories may contain credentials created by this tool, but no
// other user data may be silently removed with a component.
func (a *App) checkCodexAppRuntimeFiles(c *Component) error {
	if c.Ownership == "reused" && c.Options["managed_runtime"] != "true" {
		return nil
	}
	root := a.codexappRuntime(c)
	allowed := map[string]bool{"password": true, "process.json": true, "supervisor.lock": true}
	if c.Ownership == "managed" {
		for _, name := range codexAppNPMFiles {
			allowed[name] = true
		}
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !allowed[entry.Name()] {
			return fmt.Errorf("CodexApp 目录包含额外数据，先移走后再卸载：%s", filepath.Join(root, entry.Name()))
		}
		if entry.Name() == "node_modules" {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("CodexApp 配置文件类型异常：%s", filepath.Join(root, entry.Name()))
		}
	}
	for _, f := range c.Files {
		b, err := os.ReadFile(f.Path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || componentHash(b) != f.Hash {
			return fmt.Errorf("CodexApp 文件已被外部修改：%s", f.Path)
		}
	}
	return nil
}

func (a *App) codexAppServiceState(ctx context.Context, c *Component) (running, enabled bool, err error) {
	if c.Ownership == "reused" && c.Options["managed_runtime"] != "true" {
		external, e := a.codexappExternalRunning(ctx, c)
		if e != nil {
			return false, false, e
		}
		if external {
			return false, false, errors.New("外部 CodexApp 仍在运行，请先通过原管理器停止")
		}
		return false, false, nil
	}
	if a.S.Backend == "systemd" {
		if a.partialManagedCodexApp(c) && !a.hasCodexAppOwnedUnit(c) {
			return false, false, nil
		}
		if err = a.verifyCodexAppUnit(c); err != nil {
			return
		}
		b, e := a.componentRun(ctx, nil, "systemctl", "--user", "is-active", "codex-bg-codexapp.service")
		status := strings.TrimSpace(string(b))
		if e != nil && status != "inactive" && status != "failed" && status != "unknown" {
			return false, false, e
		}
		if status != "active" && status != "inactive" && status != "failed" && status != "unknown" {
			return false, false, fmt.Errorf("CodexApp service state is %s; wait before updating", status)
		}
		running = status == "active"
		b, e = a.componentRun(ctx, nil, "systemctl", "--user", "is-enabled", "codex-bg-codexapp.service")
		status = strings.TrimSpace(string(b))
		if e != nil && status != "disabled" && status != "not-found" {
			return false, false, e
		}
		if status != "enabled" && status != "disabled" && status != "not-found" {
			return false, false, fmt.Errorf("unsupported CodexApp unit enablement: %s", status)
		}
		enabled = status == "enabled"
	} else {
		var p componentProcess
		b, e := os.ReadFile(filepath.Join(a.codexappRuntime(c), "process.json"))
		if e != nil && !os.IsNotExist(e) {
			return false, false, e
		}
		if e == nil {
			if err = json.Unmarshal(b, &p); err != nil {
				return
			}
			running = componentOwnerMatches(p)
			if !running && p.OwnerPID > 1 {
				if _, _, e := componentIdentity(p.OwnerPID); e == nil {
					return false, false, errors.New("CodexApp PID identity mismatch; refusing operation")
				}
			}
		}
	}
	external, e := a.codexappExternalRunning(ctx, c)
	if e != nil {
		return false, false, e
	}
	if external {
		return false, false, errors.New("存在未由本工具管理的 CodexApp 进程；请先通过原管理器停止")
	}
	return
}

func (a *App) verifyCodexAppUnit(c *Component) error {
	unit := filepath.Join(a.P.Home, ".config", "systemd", "user", "codex-bg-codexapp.service")
	for _, f := range c.Files {
		if f.Path != unit {
			continue
		}
		b, err := os.ReadFile(unit)
		if err != nil {
			return err
		}
		if componentHash(b) == f.Hash {
			return nil
		}
		return errors.New("CodexApp unit changed externally; refusing unknown service")
	}
	return errors.New("CodexApp systemd unit ownership is not recorded")
}

func (a *App) codexAppLifecycleLock() (func(), error) {
	if err := os.MkdirAll(a.P.Runtime, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(a.P.Runtime, "codexapp-operation.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("CodexApp 正在进行另一项操作")
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

func codexAppTreeHash(path string) (string, error) {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	h := sha256.New()
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		i, e := os.Lstat(p)
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(path, p)
		fmt.Fprintf(h, "%d:%s:%o:", len(rel), rel, i.Mode())
		if i.Mode()&os.ModeSymlink != 0 {
			link, e := os.Readlink(p)
			if e != nil {
				return e
			}
			fmt.Fprintf(h, "%d:%s", len(link), link)
			return nil
		}
		if i.IsDir() {
			return nil
		}
		if !i.Mode().IsRegular() {
			return fmt.Errorf("special file cannot be managed: %s", p)
		}
		f, e := os.Open(p)
		if e != nil {
			return e
		}
		defer f.Close()
		fmt.Fprintf(h, "%d:", i.Size())
		_, e = io.Copy(h, f)
		return e
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

func copyCodexAppPath(src, dst string) error {
	i, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if i.IsDir() {
		return copyComponentTree(src, dst)
	}
	if !i.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular npm metadata: %s", src)
	}
	return copyFile(src, dst, i.Mode().Perm())
}

func (a *App) addCodexAppTxEntry(t *Transaction, path, newPath string) error {
	x := t.CodexApp
	idx := fmt.Sprint(len(x.Entries))
	r := codexAppTxEntry{Path: path, Old: filepath.Join(x.Root, "old", idx), New: filepath.Join(x.Root, "new", idx), Staging: filepath.Join(filepath.Dir(path), ".codex-bg-"+t.ID+"-"+idx), Retired: filepath.Join(filepath.Dir(path), ".codex-bg-"+t.ID+"-"+idx+"-retired")}
	var err error
	r.OldHash, err = codexAppTreeHash(path)
	if err != nil {
		return err
	}
	if r.OldHash != "" {
		if err = copyCodexAppPath(path, r.Old); err != nil {
			return err
		}
		if h, e := codexAppTreeHash(r.Old); e != nil || h != r.OldHash {
			return errors.New("CodexApp old package changed while backing up")
		}
	}
	if newPath != "" {
		if err = copyCodexAppPath(newPath, r.New); err != nil {
			return err
		}
		r.NewHash, err = codexAppTreeHash(r.New)
		if err != nil {
			return err
		}
	}
	x.Entries = append(x.Entries, r)
	return a.saveTx(t)
}

func (a *App) switchCodexAppEntry(t *Transaction, index int, restore bool) error {
	r := &t.CodexApp.Entries[index]
	expected, target := r.OldHash, r.NewHash
	source := r.New
	retired := r.Retired
	if restore {
		expected, target, source = r.NewHash, r.OldHash, r.Old
		retired += "-restore"
	}
	current, err := codexAppTreeHash(r.Path)
	if err != nil {
		return err
	}
	if current == target {
		return os.RemoveAll(r.Staging)
	}
	if current != expected && current != "" {
		return fmt.Errorf("CodexApp 文件已被外部修改，保留以供处理：%s", r.Path)
	}
	if target != "" {
		h, err := codexAppTreeHash(source)
		if err != nil || h != target {
			return fmt.Errorf("CodexApp 恢复/候选文件校验失败：%s", source)
		}
		if err = os.RemoveAll(r.Staging); err != nil {
			return err
		}
		if err = copyCodexAppPath(source, r.Staging); err != nil {
			return err
		}
		if h, e := codexAppTreeHash(r.Staging); e != nil || h != target {
			return errors.New("CodexApp target staging verification failed")
		}
	}
	r.Touched = true
	if err = a.saveTx(t); err != nil {
		return err
	}
	if current != "" {
		if _, e := os.Lstat(retired); e == nil {
			return fmt.Errorf("CodexApp 临时替换路径已被占用：%s", retired)
		} else if !os.IsNotExist(e) {
			return e
		}
		// Never recursively remove the live tree. An interruption of RemoveAll
		// could leave an unrecognizable partial package. Both renames are on the
		// target filesystem and all temporary paths are in the durable journal.
		if err = os.Rename(r.Path, retired); err != nil {
			return err
		}
	}
	if target != "" {
		return os.Rename(r.Staging, r.Path)
	}
	return nil
}

func (a *App) beginCodexAppTransaction(action, prefix string, running, enabled bool) (*Transaction, error) {
	if err := a.EnsureData(); err != nil {
		return nil, err
	}
	if a.hasPending() {
		return nil, errors.New("存在未完成操作，先 recover")
	}
	data, err := json.Marshal(a.S)
	if err != nil {
		return nil, err
	}
	var previous State
	if err = json.Unmarshal(data, &previous); err != nil {
		return nil, err
	}
	t := &Transaction{ID: ID(), Action: "codexapp-" + action, Started: time.Now().UTC(), Previous: previous}
	t.CodexApp = &codexAppTransaction{Root: filepath.Join(a.maintenanceRoot(), "transactions", "codexapp-"+t.ID), Prefix: prefix, Running: running, Enabled: enabled}
	if action == "update" {
		t.CodexApp.Working = filepath.Join(a.P.Data, "tmp", "codexapp-update-"+t.ID)
	}
	t.Stage = "preparing"
	if err = a.saveTx(t); err != nil {
		return nil, err
	}
	for _, part := range []string{"old", "new"} {
		if err = os.MkdirAll(filepath.Join(t.CodexApp.Root, part), 0700); err != nil {
			return t, err
		}
	}
	return t, nil
}

func (a *App) finishCodexAppTransaction(t *Transaction) error {
	// Mark complete before dropping recovery bytes: interrupted cleanup is safe
	// to resume and can never misinterpret a committed package as rollback input.
	t.Stage = "completed"
	if err := a.saveTx(t); err != nil {
		return err
	}
	for _, r := range t.CodexApp.Entries {
		for _, path := range []string{r.Staging, r.Retired, r.Retired + "-restore"} {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	if t.CodexApp.Working != "" {
		if err := os.RemoveAll(t.CodexApp.Working); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(t.CodexApp.Root); err != nil {
		return err
	}
	return a.commit(t)
}

func (a *App) recoverCodexApp(ctx context.Context, t *Transaction) error {
	if t.CodexApp == nil {
		return errors.New("CodexApp transaction is missing its recovery record")
	}
	if err := stopCodexAppInstaller(ctx, t.CodexApp.Installer); err != nil {
		return err
	}
	t.CodexApp.Installer = nil
	if t.Stage == "completed" {
		return a.finishCodexAppTransaction(t)
	}
	if t.Stage != "preparing" {
		t.Stage = "recovering"
		if err := a.saveTx(t); err != nil {
			return err
		}
		c := t.Previous.Components["codexapp"]
		if c == nil {
			return errors.New("CodexApp transaction has no previous component")
		}
		// Restore only this component's state. Never overwrite current core
		// control state or any unrelated resource during component recovery.
		a.S.Components["codexapp"] = c
		if err := a.StopComponent(ctx, "codexapp"); err != nil {
			return err
		}
		for i := len(t.CodexApp.Entries) - 1; i >= 0; i-- {
			if err := a.switchCodexAppEntry(t, i, true); err != nil {
				return err
			}
		}
		if a.S.Backend == "systemd" && a.hasCodexAppOwnedUnit(c) {
			if _, err := a.componentRun(ctx, nil, "systemctl", "--user", "daemon-reload"); err != nil {
				return err
			}
			action := "disable"
			if t.CodexApp.Enabled {
				action = "enable"
			}
			if _, err := a.componentRun(ctx, nil, "systemctl", "--user", action, "codex-bg-codexapp.service"); err != nil {
				return err
			}
		}
		if err := a.Save(); err != nil {
			return err
		}
		t.Stage = "restoring"
		if err := a.saveTx(t); err != nil {
			return err
		}
		if t.CodexApp.Running {
			if err := a.startCodexAppVerified(ctx, c); err != nil {
				return err
			}
		}
	}
	t.Action += "-restored"
	return a.finishCodexAppTransaction(t)
}

func (a *App) startCodexAppVerified(ctx context.Context, c *Component) error {
	if err := a.StartComponent(ctx, "codexapp"); err != nil {
		return err
	}
	port, err := componentPort(c.Options["port"])
	if err != nil {
		return err
	}
	if a.RunCommand != nil {
		return nil
	} // injected process runner owns readiness in isolated tests
	return a.waitCodexAppReady(ctx, c, port)
}

func (a *App) updateCodexApp(ctx context.Context, opt ComponentOptions) (err error) {
	if err = a.requireCodexAppLifecycleRuntime(ctx); err != nil {
		return err
	}
	c := a.S.Components["codexapp"]
	if c == nil {
		return errors.New("尚未配置 CodexApp")
	}
	if c.Ownership == "reused" && !opt.ManageExternal {
		return errors.New("更新外部 CodexApp 需要 --manage-external")
	}
	prefix, err := a.codexAppPrefix(c)
	if err != nil {
		return err
	}
	current, err := a.codexAppCurrentVersion(c)
	if err != nil {
		return err
	}
	version, err := a.codexAppLatest(ctx, opt.Version)
	if err != nil {
		return err
	}
	if current == version {
		c.Version = current
		a.progress("CodexApp 已是 %s，无需更新。", version)
		return a.Save()
	}
	unlock, err := a.codexAppLifecycleLock()
	if err != nil {
		return err
	}
	defer unlock()
	running, enabled, err := a.codexAppServiceState(ctx, c)
	if err != nil {
		return err
	}
	node := c.Options["node"]
	if node == "" {
		node, err = a.codexAppProbeNode(ctx, codexappExecutable(c))
		if err != nil {
			return err
		}
	}
	if err = a.validateCodexAppNode(ctx, node); err != nil {
		return err
	}
	npm := filepath.Join(filepath.Dir(node), "npm")
	if !executable(npm) {
		return errors.New("所选 Node 缺少 npm")
	}
	if err = a.ensureArtifacts(); err != nil {
		return err
	}
	t, err := a.beginCodexAppTransaction("update", prefix, running, enabled)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			recovery, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			err = errors.Join(err, a.recoverCodexApp(recovery, t))
		}
	}()
	// Candidate downloads and npm's HOME/cache/tmp are disposable installer data.
	stage := t.CodexApp.Working
	if err = os.Mkdir(stage, 0700); err != nil {
		return err
	}
	home := filepath.Join(stage, "home")
	candidate := filepath.Join(stage, "package")
	for _, dir := range []string{home, candidate} {
		if err = os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	if err = copyFile(filepath.Join(prefix, "package.json"), filepath.Join(candidate, "package.json"), 0600); err != nil {
		return err
	}
	a.progress("[1/4] 准备 CodexApp %s；现有 Web 服务继续运行…", version)
	env := map[string]string{"PATH": filepath.Dir(node) + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME": home, "XDG_CACHE_HOME": filepath.Join(a.P.Data, "cache", "codexapp"), "npm_config_update_notifier": "false"}
	if err = a.installCodexAppCandidate(ctx, t, env, npm, "install", "--prefix", candidate, "--no-audit", "--no-fund", "--save-exact", "codexapp@"+version); err != nil {
		return err
	}
	probe := *a
	probe.S.Components = map[string]*Component{"node": {Name: "node", Path: node, Ownership: "reused"}}
	details, err := probe.probeCodexAppDetails(ctx, filepath.Join(candidate, "node_modules", ".bin", "codexapp"))
	if err != nil {
		return err
	}
	if details.Version != version {
		return errors.New("候选 CodexApp 版本与请求不一致")
	}
	check := &Component{Name: "codexapp", Path: filepath.Join(candidate, "node_modules", ".bin", "codexapp"), Ownership: "reused"}
	if _, err = a.codexAppPrefix(check); err != nil {
		return fmt.Errorf("候选 npm 目录无法安全管理：%w", err)
	}
	for _, name := range codexAppNPMFiles {
		if err = a.addCodexAppTxEntry(t, filepath.Join(prefix, name), filepath.Join(candidate, name)); err != nil {
			return err
		}
	}
	a.progress("[2/4] 新版本验证通过，短暂停止 CodexApp…")
	t.Stage = "switching"
	if err = a.saveTx(t); err != nil {
		return err
	}
	if err = a.StopComponent(ctx, "codexapp"); err != nil {
		return err
	}
	for i := range t.CodexApp.Entries {
		if err = a.switchCodexAppEntry(t, i, false); err != nil {
			return err
		}
	}
	c.Version = version
	if err = a.Save(); err != nil {
		return err
	}
	t.Stage = "verifying"
	if err = a.saveTx(t); err != nil {
		return err
	}
	a.progress("[3/4] 检查新版本及 Web 服务状态…")
	if running {
		if err = a.startCodexAppVerified(ctx, c); err != nil {
			return err
		}
	}
	if err = a.finishCodexAppTransaction(t); err != nil {
		return err
	}
	a.progress("[4/4] CodexApp 已更新为 %s；核心后台保持运行。", version)
	return nil
}

func (a *App) uninstallCodexApp(ctx context.Context, opt ComponentOptions) (err error) {
	if err = a.requireCodexAppLifecycleRuntime(ctx); err != nil {
		return err
	}
	c := a.S.Components["codexapp"]
	if c == nil {
		return nil
	}
	if err = a.checkCodexAppRuntimeFiles(c); err != nil {
		return err
	}
	prefix := ""
	removePackage := c.Ownership == "managed" || opt.ManageExternal
	if removePackage {
		if a.partialManagedCodexApp(c) {
			prefix = c.Path
		} else {
			prefix, err = a.codexAppPrefix(c)
		}
		if err != nil {
			return err
		}
	}
	unlock, err := a.codexAppLifecycleLock()
	if err != nil {
		return err
	}
	defer unlock()
	running, enabled, err := a.codexAppServiceState(ctx, c)
	if err != nil {
		return err
	}
	t, err := a.beginCodexAppTransaction("uninstall", prefix, running, enabled)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			recovery, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			err = errors.Join(err, a.recoverCodexApp(recovery, t))
		}
	}()
	if removePackage {
		for _, name := range codexAppNPMFiles {
			newPath := ""
			if name == "package.json" && c.Ownership == "reused" {
				var pkg map[string]json.RawMessage
				if err = readCodexAppJSON(filepath.Join(prefix, name), &pkg); err != nil {
					return err
				}
				delete(pkg, "dependencies")
				data, _ := json.MarshalIndent(pkg, "", "  ")
				newPath = filepath.Join(t.CodexApp.Root, "retained-package.json")
				if err = AtomicWrite(newPath, append(data, '\n'), 0600); err != nil {
					return err
				}
			}
			if err = a.addCodexAppTxEntry(t, filepath.Join(prefix, name), newPath); err != nil {
				return err
			}
		}
	}
	configured := c.Ownership == "managed" || c.Options["managed_runtime"] == "true"
	if configured {
		// Password is recovery-required only until successful uninstall.
		for _, name := range []string{"password", "supervisor.lock"} {
			if err = a.addCodexAppTxEntry(t, filepath.Join(a.codexappRuntime(c), name), ""); err != nil {
				return err
			}
		}
		for _, f := range c.Files {
			if err = a.addCodexAppTxEntry(t, f.Path, ""); err != nil {
				return err
			}
		}
	}
	t.Stage = "switching"
	if err = a.saveTx(t); err != nil {
		return err
	}
	if err = a.StopComponent(ctx, "codexapp"); err != nil {
		return err
	}
	if configured && a.S.Backend == "systemd" && a.hasCodexAppOwnedUnit(c) {
		if _, err = a.componentRun(ctx, nil, "systemctl", "--user", "disable", "codex-bg-codexapp.service"); err != nil {
			return err
		}
	}
	for i := range t.CodexApp.Entries {
		if err = a.switchCodexAppEntry(t, i, false); err != nil {
			return err
		}
	}
	if configured && a.S.Backend == "systemd" && a.hasCodexAppOwnedUnit(c) {
		if _, err = a.componentRun(ctx, nil, "systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
	}
	delete(a.S.Components, "codexapp")
	if err = a.Save(); err != nil {
		return err
	}
	if err = a.finishCodexAppTransaction(t); err != nil {
		return err
	}
	if configured {
		_ = os.Remove(a.codexappRuntime(c))
	} // Remove empty directory only, never new user files.
	a.progress("CodexApp 已卸载；Codex 会话、Node 和核心后台保留。")
	return nil
}
