package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CodexProxyOptions configures runtime traffic independently from download proxies.
// SettingsPaths is an explicit override, never a request to edit every discovered IDE.
type CodexProxyOptions struct {
	URL           string
	SettingsPaths []string
	Yes, DryRun   bool
}
type IDEProxyTarget struct{ Product, Root, Path, Reason string }
type proxyValue struct {
	Present bool   `json:"present"`
	Raw     string `json:"raw,omitempty"`
}
type codexProxyFile struct {
	Path     string                `json:"path"`
	Kind     string                `json:"kind"`
	Existed  bool                  `json:"existed"`
	BackupID string                `json:"backup_id,omitempty"`
	Applied  map[string]proxyValue `json:"applied"`
}
type CodexProxyState struct {
	URL   string           `json:"url"`
	Files []codexProxyFile `json:"files"`
}
type proxyEdit struct {
	Metadata       *ConfigFileMetadata
	State          codexProxyFile
	Before, After  []byte
	Mode           os.FileMode
	Exists, Remove bool
}
type CodexProxyPlan struct {
	URL, EnvPath  string
	SettingsPaths []string
	Permissions   []string
	edits         []proxyEdit
	restoring     bool
}

func ValidateCodexProxyURL(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\x00\r\n\t '\"`$\\") {
		return errors.New("代理地址需为单行 http:// 或 https:// URL；特殊凭据请使用百分号编码")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("代理地址无效；Codex 与 IDE 共用配置仅支持 http:// 或 https:// 主机[:端口]")
	}
	if u.Port() != "" {
		p, e := strconv.Atoi(u.Port())
		if e != nil || p < 1 || p > 65535 {
			return errors.New("代理端口须为 1–65535")
		}
	}
	return nil
}
func redactedCodexProxy(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "（地址无效）"
	}
	if u.User != nil {
		u.User = nil
		return strings.Replace(u.String(), "://", "://***@", 1)
	}
	return u.String()
}
func (p CodexProxyPlan) Summary() string {
	verb := "设置"
	if p.restoring {
		verb = "恢复本工具修改前的代理字段"
	}
	s := "Codex 运行代理: " + verb
	if !p.restoring {
		s += " " + redactedCodexProxy(p.URL)
	}
	s += "\nCodex 环境文件: " + p.EnvPath + "\n"
	for _, path := range p.SettingsPaths {
		s += "IDE 代理配置: " + path + "\n"
	}
	for _, note := range p.Permissions {
		s += note + "\n"
	}
	if !p.restoring {
		s += "同步大小写 HTTP_PROXY / HTTPS_PROXY / ALL_PROXY；合并 NO_PROXY 并保留本地回环。\nIDE: http.proxy、http.proxySupport=override、http.fetchAdditionalSupport=true。\n"
	}
	return s + "影响所选 IDE 实例的扩展网络请求；不改认证、模型或其他 IDE。\n配置后请在空闲时重启 Codex 后台，并重载 IDE 窗口；不会自动重启。"
}
func (a *App) CodexProxyTargets(roots []string) []IDEProxyTarget {
	home := a.P.Home
	config := filepath.Join(home, ".config")
	// XDG belongs to the selected user's environment, not an arbitrary --home.
	if actual, _ := os.UserHomeDir(); actual == home && filepath.IsAbs(os.Getenv("XDG_CONFIG_HOME")) {
		config = filepath.Clean(os.Getenv("XDG_CONFIG_HOME"))
	}
	mappings := map[string]IDEProxyTarget{}
	add := func(root, product, path string) {
		mappings[filepath.Clean(root)] = IDEProxyTarget{product, filepath.Clean(root), path, ""}
	}
	add(filepath.Join(home, ".local/share/code-server/extensions"), "code-server", filepath.Join(home, ".local/share/code-server/User/settings.json"))
	if actual, _ := os.UserHomeDir(); actual == home && filepath.IsAbs(os.Getenv("XDG_DATA_HOME")) {
		base := filepath.Join(os.Getenv("XDG_DATA_HOME"), "code-server")
		add(filepath.Join(base, "extensions"), "code-server", filepath.Join(base, "User/settings.json"))
	}
	for _, name := range []string{".vscode-server", ".vscode-server-insiders"} {
		add(filepath.Join(home, name, "extensions"), "VS Code Remote", filepath.Join(home, name, "data/Machine/settings.json"))
	}
	for root, product := range map[string]string{".vscode": "Code", ".vscode-insiders": "Code - Insiders", ".vscode-oss": "Code - OSS", ".vscode-codium": "VSCodium"} {
		add(filepath.Join(home, root, "extensions"), product, filepath.Join(config, product, "User/settings.json"))
	}
	var out []IDEProxyTarget
	seen := map[string]bool{}
	for _, root := range roots {
		root = filepath.Clean(root)
		if seen[root] {
			continue
		}
		seen[root] = true
		if x, ok := mappings[root]; ok {
			out = append(out, x)
		} else {
			out = append(out, IDEProxyTarget{Product: "自定义 IDE", Root: root, Reason: "无法从此扩展目录可靠确定用户数据路径，请明确指定 settings.json（自定义 --user-data-dir 也须指定）"})
		}
	}
	return out
}
func proxyReadFile(path, kind string) ([]byte, os.FileMode, bool, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "\x00\r\n") {
		return nil, 0, false, errors.New("代理配置必须使用规范的绝对路径")
	}
	if err := checkParents(path); err != nil {
		return nil, 0, false, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if kind == "settings" {
			return []byte("{\n}\n"), 0600, false, nil
		}
		return nil, 0600, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return nil, 0, false, fmt.Errorf("配置不是普通文件或超过 4 MiB: %s", path)
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrPermission) {
		return nil, 0, false, fmt.Errorf("当前用户无法读取代理配置 %s；请先为运行 Codex 的用户恢复此文件的读取权限，再重试（不通过提权绕过运行时读取要求）", path)
	}
	return b, info.Mode().Perm(), true, err
}

func (p *CodexProxyPlan) addEdit(edit proxyEdit) error {
	metadata, err := configFileMetadata(edit.State.Path)
	if err != nil {
		return err
	}
	if (metadata != nil) != edit.Exists || metadata != nil && os.FileMode(metadata.Mode) != edit.Mode {
		return fmt.Errorf("代理配置在检查期间发生变化: %s", edit.State.Path)
	}
	note, err := configPermissionNote(edit.State.Path, metadata)
	if err != nil {
		return err
	}
	edit.Metadata = metadata
	p.edits = append(p.edits, edit)
	if note != "" {
		p.Permissions = append(p.Permissions, note)
	}
	return nil
}
func (a *App) PlanCodexProxy(opt CodexProxyOptions, roots []string) (CodexProxyPlan, error) {
	p := CodexProxyPlan{URL: opt.URL, EnvPath: filepath.Join(a.S.CodexHome, ".env")}
	if err := ValidateCodexProxyURL(opt.URL); err != nil {
		return p, err
	}
	settings := append([]string{}, opt.SettingsPaths...)
	if len(settings) == 0 {
		for _, x := range a.CodexProxyTargets(roots) {
			if x.Path == "" {
				return p, fmt.Errorf("%s: %s", x.Root, x.Reason)
			}
			settings = append(settings, x.Path)
		}
	}
	if len(settings) == 0 {
		return p, errors.New("请选择 IDE settings.json；代理必须同步配置 Codex 与所选 IDE")
	}
	seen := map[string]bool{p.EnvPath: true}
	for _, path := range settings {
		if filepath.Base(path) != "settings.json" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return p, errors.New("IDE 配置需为 settings.json 的绝对路径")
		}
		if !seen[path] {
			seen[path] = true
			p.SettingsPaths = append(p.SettingsPaths, path)
		}
	}
	old := map[string]codexProxyFile{}
	if a.S.CodexProxy != nil {
		for _, f := range a.S.CodexProxy.Files {
			if f.BackupID != "" {
				if err := a.VerifyBackup(f.BackupID); err != nil {
					return p, fmt.Errorf("代理恢复材料不可用: %s", f.Path)
				}
			}
			old[f.Path] = f
			if !seen[f.Path] {
				return p, errors.New("已配置的 IDE 路径不能隐式丢弃；请先恢复代理设置，再选择新的目标")
			}
		}
	}
	paths := append([]string{p.EnvPath}, p.SettingsPaths...)
	for i, path := range paths {
		kind := "settings"
		if i == 0 {
			kind = "env"
		}
		before, mode, exists, err := proxyReadFile(path, kind)
		if err != nil {
			return p, err
		}
		desired, err := proxyDesired(before, kind, opt.URL)
		if err != nil {
			return p, fmt.Errorf("无法检查代理配置 %s: %w", path, err)
		}
		current, err := proxyFields(before, kind, desired)
		if err != nil {
			return p, fmt.Errorf("无法检查代理配置 %s: %w", path, err)
		}
		state := codexProxyFile{Path: path, Kind: kind, Existed: exists, Applied: desired}
		if previous, ok := old[path]; ok {
			if err := proxyVerifyFields(current, previous.Applied); err != nil {
				return p, fmt.Errorf("代理字段已被外部修改，保留 %s；请先手动核对: %w", path, err)
			}
			state.Existed = previous.Existed
			state.BackupID = previous.BackupID
		}
		after, err := proxyPatch(before, kind, desired)
		if err != nil {
			return p, err
		}
		if err = p.addEdit(proxyEdit{State: state, Before: before, After: after, Mode: mode, Exists: exists}); err != nil {
			return p, err
		}
	}
	return p, nil
}
func (a *App) CurrentCodexProxySummary() string {
	if a.S.CodexProxy == nil {
		return "未由本工具配置（保留现有环境）"
	}
	s := redactedCodexProxy(a.S.CodexProxy.URL)
	for _, f := range a.S.CodexProxy.Files {
		s += "\n  " + f.Path
	}
	for _, f := range a.S.CodexProxy.Files {
		b, _, _, err := proxyReadFile(f.Path, f.Kind)
		if err == nil {
			var current map[string]proxyValue
			current, err = proxyFields(b, f.Kind, f.Applied)
			if err == nil {
				err = proxyVerifyFields(current, f.Applied)
			}
		}
		if err != nil {
			s += " · 配置缺失或字段已变化"
			break
		}
	}
	return s
}
func (a *App) checkCodexProxyCapability(ctx context.Context) error {
	if !a.S.Installed {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := a.Run(c, a.P.Binary(), "codex-proxy-capabilities")
	if err != nil || strings.TrimSpace(string(raw)) != "codex-proxy-v2" {
		return errors.New("已安装的后台管理程序不支持完整的代理权限恢复；请先在空闲时更新核心管理程序至 4.2.1 或更新版本（update，不指定 Codex 版本），再配置代理")
	}
	return nil
}
func (a *App) ConfigureCodexProxy(ctx context.Context, opt CodexProxyOptions) (err error) {
	plan, err := a.PlanCodexProxy(opt, a.S.SelectedRoots)
	if err != nil {
		return err
	}
	if opt.DryRun {
		fmt.Fprintln(a.Out, plan.Summary())
		return nil
	}
	if !opt.Yes {
		return errors.New("未确认代理配置")
	}
	if !a.S.Installed {
		return errors.New("后台尚未安装；请在安装流程中设置代理")
	}
	unlock, err := a.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err = a.checkCodexProxyCapability(ctx); err != nil {
		return err
	}
	plan, err = a.PlanCodexProxy(opt, a.S.SelectedRoots)
	if err != nil {
		return err
	}
	t, err := a.begin("codex-proxy-configure")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, a.recoverCodexProxy(t))
		}
	}()
	if err = a.applyCodexProxy(t, plan); err != nil {
		return err
	}
	return a.commit(t)
}

// Previous values are recovery material and live only in installer backups.
// Runtime state keeps current applied fields so service startup has no archive dependency.
func (a *App) originalProxyFields(f codexProxyFile) (map[string]proxyValue, error) {
	if !f.Existed {
		absent := map[string]proxyValue{}
		for key := range f.Applied {
			absent[key] = proxyValue{}
		}
		return absent, nil
	}
	b, err := a.ReadBackup(f.BackupID)
	if err != nil {
		return nil, err
	}
	if b.Original != f.Path || b.Kind != "codex-proxy" {
		return nil, errors.New("代理原件关联不匹配")
	}
	if err := a.VerifyBackup(b.ID); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(b.DataPath)
	if err != nil {
		return nil, err
	}
	return proxyFields(raw, f.Kind, f.Applied)
}

func (a *App) planRestoreCodexProxy() (CodexProxyPlan, error) {
	p := CodexProxyPlan{EnvPath: filepath.Join(a.S.CodexHome, ".env"), restoring: true}
	if a.S.CodexProxy == nil {
		return p, nil
	}
	for _, f := range a.S.CodexProxy.Files {
		if f.BackupID != "" {
			if err := a.VerifyBackup(f.BackupID); err != nil {
				return p, fmt.Errorf("代理原件缺失 %s: %w", f.Path, err)
			}
		}
		before, mode, exists, err := proxyReadFile(f.Path, f.Kind)
		if err != nil {
			return p, err
		}
		current, err := proxyFields(before, f.Kind, f.Applied)
		if err != nil {
			return p, err
		}
		if err = proxyVerifyFields(current, f.Applied); err != nil {
			return p, fmt.Errorf("代理字段已被外部修改，拒绝覆盖 %s", f.Path)
		}
		original, err := a.originalProxyFields(f)
		if err != nil {
			return p, err
		}
		after, err := proxyPatch(before, f.Kind, original)
		if err != nil {
			return p, err
		}
		remove := !f.Existed && proxyDocumentEmpty(after, f.Kind)
		if err = p.addEdit(proxyEdit{State: f, Before: before, After: after, Mode: mode, Exists: exists, Remove: remove}); err != nil {
			return p, err
		}
		if f.Kind == "settings" {
			p.SettingsPaths = append(p.SettingsPaths, f.Path)
		}
	}
	return p, nil
}
func (a *App) RestoreCodexProxy(ctx context.Context, yes, dry bool) (err error) {
	plan, err := a.planRestoreCodexProxy()
	if err != nil {
		return err
	}
	if dry || a.S.CodexProxy == nil {
		fmt.Fprintln(a.Out, plan.Summary())
		return nil
	}
	if !yes {
		return errors.New("未确认恢复代理")
	}
	unlock, err := a.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err = a.checkCodexProxyCapability(ctx); err != nil {
		return err
	}
	return a.restoreCodexProxyLocked()
}
func (a *App) restoreCodexProxyLocked() (err error) {
	if a.S.CodexProxy == nil {
		return nil
	}
	p, err := a.planRestoreCodexProxy()
	if err != nil {
		return err
	}
	t, err := a.begin("codex-proxy-restore")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, a.recoverCodexProxy(t))
		}
	}()
	if err = a.applyCodexProxy(t, p); err != nil {
		return err
	}
	return a.commit(t)
}
func sortedProxyKeys(fields map[string]proxyValue) []string {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
func proxyVerifyFields(got, want map[string]proxyValue) error {
	for k, v := range want {
		if got[k] != v {
			return fmt.Errorf("%s 已变化", k)
		}
	}
	return nil
}
func proxyDocumentEmpty(b []byte, kind string) bool {
	if kind == "env" {
		return strings.TrimSpace(string(b)) == ""
	}
	clean, err := cleanJSONC(b)
	if err != nil {
		return false
	}
	var m map[string]json.RawMessage
	// Comments added by the user also count as data to preserve.
	return json.Unmarshal(clean, &m) == nil && len(m) == 0 && !strings.Contains(string(b), "//") && !strings.Contains(string(b), "/*")
}

// PlanRestoreCodexProxy validates without creating state or changing files.
func (a *App) PlanRestoreCodexProxy() (CodexProxyPlan, error) { return a.planRestoreCodexProxy() }

// Read only the fresh on-disk selection, without replacing the supervisor's
// in-memory state. Codex's dotenv loader does not override inherited variables.
func (a *App) CodexProxyEnvironment(base []string) ([]string, error) {
	state := a.S
	raw, err := os.ReadFile(a.P.StateFile())
	if err == nil {
		// Decode into a zero value: omitted optional fields must clear a stale
		// supervisor snapshot after a separate process restores the proxy.
		var stored State
		if json.Unmarshal(raw, &stored) != nil {
			return nil, errors.New("无法读取 Codex 代理配置状态")
		}
		state = stored
	} else if !errors.Is(err, os.ErrNotExist) || state.CodexProxy != nil {
		return nil, errors.New("Codex 代理配置状态不可用")
	}
	pending, err := a.codexProxyMaintenancePending()
	if err != nil {
		return nil, err
	}
	if pending {
		return nil, errors.New("Codex 代理配置事务尚未完成，请先 recover")
	}
	if state.CodexProxy == nil {
		return base, nil
	}
	path := filepath.Join(state.CodexHome, ".env")
	registered := false
	for _, f := range state.CodexProxy.Files {
		if f.Kind == "env" && f.Path == path {
			registered = true
			break
		}
	}
	if !registered {
		return nil, errors.New("Codex 代理环境文件登记无效")
	}
	b, _, exists, err := proxyReadFile(path, "env")
	if err != nil || !exists {
		return nil, errors.New("Codex 代理环境文件不可用")
	}
	fields, err := parseProxyEnv(b)
	if err != nil {
		return nil, errors.New("Codex 代理环境文件无效，请检查 .env")
	}
	out := append([]string{}, base...)
	for _, key := range codexProxyEnvKeys {
		value, ok := fields[key]
		if !ok {
			continue
		}
		if strings.ContainsAny(value.value, "\x00\r\n") {
			return nil, errors.New("Codex 代理环境文件含无效值")
		}
		out = setEnv(out, key, value.value)
	}
	return out, nil
}
