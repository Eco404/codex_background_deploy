package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func scanRoot(root string) ([]Extension, error) {
	var out []Extension
	entries, e := os.ReadDir(root)
	if errors.Is(e, os.ErrNotExist) {
		return out, nil
	}
	if e != nil {
		return nil, e
	}
	for _, x := range entries {
		if !x.IsDir() || !strings.HasPrefix(x.Name(), "openai.chatgpt-") {
			continue
		}
		dir := filepath.Join(root, x.Name())
		platforms, e := os.ReadDir(filepath.Join(dir, "bin"))
		if e != nil {
			continue
		}
		for _, p := range platforms {
			if !p.IsDir() {
				continue
			}
			entry := filepath.Join(dir, "bin", p.Name(), "codex")
			i, e := os.Lstat(entry)
			if e != nil || !i.Mode().IsRegular() {
				continue
			}
			f, e := os.Open(entry)
			if e != nil {
				return nil, e
			}
			head := make([]byte, 2048)
			n, _ := f.Read(head)
			f.Close()
			s := string(head[:n])
			out = append(out, Extension{Root: root, Directory: dir, Entry: entry, Version: strings.TrimPrefix(x.Name(), "openai.chatgpt-"), Hooked: strings.Contains(s, Marker), ForeignHook: bridgeEntry(s)})
		}
	}
	return out, nil
}
func (a *App) hookContent(id string) []byte {
	return []byte("#!/bin/sh\n# " + Marker + "\nexec " + shellQuote(a.P.Binary()) + " --home " + shellQuote(a.P.Home) + " --runtime " + shellQuote(a.P.Runtime) + " proxy --binding " + shellQuote(id) + " -- \"$@\"\n")
}

const forkPlacementAsset = "app-initial-99c4646c2225.js"

func (a *App) patchForkPlacement(ex Extension) error {
	const original = "if(n===void 0||r===void 0)return{status:`not-ready`,reason:`execution-config-loading`};let i=DJ"
	const fixed = "if(e.accountId()!=null&&(n===void 0||r===void 0))return{status:`not-ready`,reason:`execution-config-loading`};let i=DJ"
	webview := filepath.Join(ex.Directory, "webview", "assets", forkPlacementAsset)
	if err := a.patchForkBundle(webview, 2231335, original, fixed); err != nil {
		return err
	}
	if ex.Version != "26.1120.50957" && !strings.HasPrefix(ex.Version, "26.1120.50957-") {
		return nil
	}
	const hostOriginal = `if(r===void 0||n===void 0)return{status:"not-ready",reason:"execution-config-loading"};let o=jit`
	const hostFixed = `if(e.accountId()!=null&&(r===void 0||n===void 0))return{status:"not-ready",reason:"execution-config-loading"};let o=jit`
	return a.patchForkBundle(filepath.Join(ex.Directory, "out", "extension.js"), 3425256, hostOriginal, hostFixed)
}

func (a *App) patchForkBundle(path string, stockSize int64, original, fixed string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// The stock 26.1120.50957 bundle has this size. Reconciliation can skip
	// reading the larger patched bundle on every scan.
	if !info.Mode().IsRegular() || info.Size() != stockSize {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Contains(data, []byte(original)) {
		return nil
	}
	return a.ReplaceBytes(path, bytes.Replace(data, []byte(original), []byte(fixed), 1), info.Mode().Perm())
}

// Attach connects a stable native entry and applies the matching webview fix. Extension packages are public,
// reinstallable resources, so their original executables are never backed up.
func (a *App) Attach(ctx context.Context, ex Extension) error {
	if e := checkParents(ex.Entry); e != nil {
		return e
	}
	initial, e := os.Lstat(ex.Entry)
	if e != nil {
		return e
	}
	if !initial.Mode().IsRegular() || initial.Mode()&0111 == 0 {
		return fmt.Errorf("入口不是可执行的普通文件: %s", ex.Entry)
	}
	h, e := Hash(ex.Entry)
	if e != nil {
		return e
	}
	index := -1
	for i, b := range a.S.Bindings {
		if b.Entry != ex.Entry {
			continue
		}
		if h == b.Hash {
			return a.patchForkPlacement(ex)
		}
		index = i
		break
	}
	// Scan results can be stale by the time the operation lock is acquired.
	// Inspect the current file before accepting an update or a new binding.
	head := readPrefix(ex.Entry, 2048)
	if strings.Contains(head, Marker) {
		return fmt.Errorf("入口已有桥接标记但与当前所有权记录不符，保留: %s", ex.Entry)
	}
	if bridgeEntry(head) {
		return fmt.Errorf("入口属于其他桥接程序；请先重新安装 Codex 插件: %s", ex.Entry)
	}
	// Extension managers copy large executables asynchronously. Do not replace
	// a file which is still being installed, even if its directory already exists.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(200 * time.Millisecond):
	}
	stable, e := os.Lstat(ex.Entry)
	if e != nil {
		return e
	}
	if !stable.Mode().IsRegular() || !os.SameFile(initial, stable) || initial.Size() != stable.Size() || !initial.ModTime().Equal(stable.ModTime()) {
		return fmt.Errorf("扩展入口仍在变化，稍后重试: %s", ex.Entry)
	}
	if current, e := Hash(ex.Entry); e != nil || current != h {
		return fmt.Errorf("扩展入口仍在变化，稍后重试: %s", ex.Entry)
	}
	if e := a.EnsureData(); e != nil {
		return e
	}
	id := ID()
	content := a.hookContent(id)
	binding := Binding{ID: id, Root: ex.Root, Entry: ex.Entry, Version: ex.Version, Hash: HashBytes(content)}
	// Persist ownership before replacement. An interrupted operation can safely
	// retain a native entry or remove only the exact wrapper recorded here.
	previous := append([]Binding(nil), a.S.Bindings...)
	if index >= 0 {
		a.S.Bindings[index] = binding
	} else {
		a.S.Bindings = append(a.S.Bindings, binding)
	}
	if e = a.Save(); e != nil {
		a.S.Bindings = previous
		return e
	}
	if current, e := Hash(ex.Entry); e != nil || current != h {
		return fmt.Errorf("扩展入口仍在变化，稍后重试: %s", ex.Entry)
	}
	if e = a.ReplaceBytes(ex.Entry, content, stable.Mode().Perm()); e != nil {
		return e
	}
	a.event("entry_attached", ex.Entry)
	return a.patchForkPlacement(ex)
}

// bindingRemovable identifies our exact wrapper without following symlinks.
// Missing entries and replacement native executables belong to the extension
// manager and must be left alone. Modified or foreign wrappers are conflicts.
func (a *App) bindingRemovable(b Binding) (bool, error) {
	if e := checkParents(b.Entry); e != nil {
		return false, e
	}
	info, e := os.Lstat(b.Entry)
	if errors.Is(e, os.ErrNotExist) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("入口类型已变化，不能删除: %s", b.Entry)
	}
	h, e := Hash(b.Entry)
	if e != nil {
		return false, e
	}
	if h == b.Hash {
		return true, nil
	}
	head := readPrefix(b.Entry, 2048)
	if strings.Contains(head, Marker) || bridgeEntry(head) {
		return false, fmt.Errorf("入口有外部改动或属于其他桥接程序，不能删除: %s", b.Entry)
	}
	return false, nil
}

func (a *App) preflightDetachBinding(b Binding) error {
	_, err := a.bindingRemovable(b)
	return err
}

// restoreBinding releases the binding without a copy of the public extension.
// Reinstalling the Codex extension restores its native executable afterwards.
func (a *App) restoreBinding(b Binding) error {
	remove, e := a.bindingRemovable(b)
	if e != nil || !remove {
		return e
	}
	if e = os.Remove(b.Entry); e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	fmt.Fprintf(a.Out, "已移除本工具的插件启动入口；请重新安装 Codex 插件后继续使用: %s\n", b.Entry)
	a.event("entry_detached_reinstall_required", b.Entry)
	return nil
}
func (a *App) DetachRoot(ctx context.Context, root string) error {
	var keep []Binding
	// Check the whole scope before removing any wrapper. Never make an existing
	// external conflict worse by stopping its dependencies or partially detaching.
	for _, b := range a.S.Bindings {
		if b.Root != root {
			continue
		}
		if e := a.preflightDetachBinding(b); e != nil {
			return e
		}
	}
	for _, b := range a.S.Bindings {
		if b.Root != root {
			keep = append(keep, b)
			continue
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := a.restoreBinding(b); e != nil {
			return e
		}
	}
	a.S.Bindings = keep
	roots := []string{}
	for _, r := range a.S.SelectedRoots {
		if r != root {
			roots = append(roots, r)
		}
	}
	a.S.SelectedRoots = roots
	return a.Save()
}
func (a *App) Reconcile(ctx context.Context) error {
	unlock, e := a.Lock()
	if e != nil {
		return e
	}
	defer unlock()
	if e = a.Reload(); e != nil {
		return e
	}
	if !a.S.Installed {
		return nil
	}
	if a.hasPending() {
		return errors.New("有待恢复事务，暂停入口检查")
	}
	var issues []string
	for _, r := range a.S.SelectedRoots {
		exts, e := scanRoot(r)
		if e != nil {
			issues = append(issues, e.Error())
			continue
		}
		for _, ex := range exts {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			// Incomplete writes are not hooked until file identity and size remain stable.
			if e = a.Attach(ctx, ex); e != nil {
				issues = append(issues, e.Error())
			}
		}
	}
	if len(issues) > 0 {
		return errors.New(strings.Join(issues, "; "))
	}
	return nil
}
