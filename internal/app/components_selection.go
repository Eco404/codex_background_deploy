package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type codexSelectionLink struct{ path, target string }

// A core rollback restores the managed CLI's visible selection as well as its
// pinned server executable. Otherwise component version checks still execute
// the newer release and a later update refuses the inconsistent selection.
func (a *App) managedCodexSelection(ctx context.Context, previous State) ([]codexSelectionLink, error) {
	if previous.Codex.Source != "managed" {
		return nil, nil
	}
	c := previous.Components["codex-cli"]
	if c == nil || c.Ownership != "managed" || c.Path != a.componentRoot("codex-cli") || c.Version == "" || c.Version != previous.Codex.Version {
		return nil, errors.New("回退的 Codex CLI 组件记录与后台版本不一致")
	}
	releases := a.codexReleasesRoot()
	if !Within(releases, previous.Codex.Path) {
		return nil, errors.New("回退的 Codex CLI 不在工具安装目录内")
	}
	rel, err := filepath.Rel(releases, previous.Codex.Path)
	if err != nil || !strings.ContainsRune(rel, os.PathSeparator) {
		return nil, errors.New("回退的 Codex CLI 版本路径无效")
	}
	release := filepath.Join(releases, strings.Split(rel, string(os.PathSeparator))[0])
	if err = validateCodexReleaseTree(release); err != nil {
		return nil, err
	}
	binaryRel, _ := filepath.Rel(release, previous.Codex.Path)
	current := filepath.Join(filepath.Dir(releases), "current")
	links := []codexSelectionLink{
		{current, release},
		{filepath.Join(c.Path, "bin", "codex"), filepath.Join(current, binaryRel)},
		{filepath.Join(c.Path, "bin", "codex-code-mode-host"), ""},
	}
	for _, hostRel := range []string{filepath.Join(filepath.Dir(binaryRel), "codex-code-mode-host"), filepath.Join("bin", "codex-code-mode-host")} {
		if executable(filepath.Join(release, hostRel)) {
			links[2].target = filepath.Join(current, hostRel)
			break
		}
	}
	for _, link := range links {
		if err = a.checkCodexSelectionLink(link.path); err != nil {
			return nil, err
		}
	}
	if err = a.ensureArtifacts(); err != nil {
		return nil, err
	}
	validation, err := os.MkdirTemp(filepath.Join(a.P.Data, "tmp"), "codex-rollback-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(validation)
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	output, err := a.componentRun(checkCtx, map[string]string{"HOME": validation, "CODEX_HOME": validation, "BASH_ENV": "", "ENV": ""}, previous.Codex.Path, "--version")
	if err != nil || strings.TrimSpace(string(output)) != "codex-cli "+c.Version {
		return nil, fmt.Errorf("回退的 Codex CLI 版本验证失败，需要 %s", c.Version)
	}
	return links, nil
}

// Existing selectors must already belong to this managed component. Never
// replace a user's ordinary file or a link to an external installation.
func (a *App) checkCodexSelectionLink(path string) error {
	if err := checkParents(filepath.Dir(path)); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("Codex CLI 选择入口已被外部文件替换，保留原文件: %s", path)
	}
	target, err := os.Readlink(path)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	current := filepath.Join(filepath.Dir(a.codexReleasesRoot()), "current")
	if !Within(a.codexReleasesRoot(), target) && !Within(current, target) {
		return fmt.Errorf("Codex CLI 选择入口指向外部环境，未覆盖: %s", path)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		if !Within(a.codexReleasesRoot(), resolved) {
			return fmt.Errorf("Codex CLI 选择入口实际指向外部环境，未覆盖: %s", path)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (a *App) restoreManagedCodexSelection(ctx context.Context, previous State) error {
	links, err := a.managedCodexSelection(ctx, previous)
	if err != nil {
		return err
	}
	for _, link := range links {
		if err = a.checkCodexSelectionLink(link.path); err != nil {
			return err
		}
		if link.target == "" {
			if err = os.Remove(link.path); err != nil && !os.IsNotExist(err) {
				return err
			}
			if err == nil {
				if err = syncCodexSelectionDirectory(link.path); err != nil {
					return err
				}
			}
			continue
		}
		if err = a.replaceCodexSelectionLink(link); err != nil {
			return err
		}
	}
	if len(links) > 0 {
		return a.verifyManagedCodexSelection(ctx, previous.Components["codex-cli"])
	}
	return nil
}

// The existing recovery journal also owns short-lived symlink replacements.
// An interrupted selection remains covered by the active core transaction;
// Recover can repeat all selectors before committing the restored State.
func (a *App) replaceCodexSelectionLink(link codexSelectionLink) error {
	if err := os.MkdirAll(filepath.Dir(link.path), 0700); err != nil {
		return err
	}
	id := ID()
	tmp := filepath.Join(filepath.Dir(link.path), ".codex-bg-replace-"+id)
	journal := filepath.Join(a.maintenanceRoot(), "transactions", "replacements", id+".json")
	raw, _ := json.Marshal(replacementRecord{Target: link.path, Temporary: tmp, Symlink: true})
	if err := AtomicWrite(journal, raw, 0600); err != nil {
		return err
	}
	if err := os.Symlink(link.target, tmp); err != nil {
		_ = os.Remove(journal)
		return err
	}
	defer func() {
		if err := os.Remove(tmp); err == nil || os.IsNotExist(err) {
			_ = os.Remove(journal)
		}
	}()
	if err := os.Rename(tmp, link.path); err != nil {
		return err
	}
	return syncCodexSelectionDirectory(link.path)
}

func syncCodexSelectionDirectory(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
