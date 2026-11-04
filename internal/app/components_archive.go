package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type codexReleaseArchive struct {
	Original string `json:"original"`
	Hash     string `json:"hash"`
}

type codexReleaseRestore struct {
	ID, Original, Staging string
}

func (a *App) codexReleasesRoot() string {
	return filepath.Join(a.componentRoot("codex-cli"), "packages-home", "packages", "standalone", "releases")
}

func (a *App) codexReleaseArchiveDir(original string) string {
	return filepath.Join(a.P.Data, "releases", "codex-cli", componentHash([]byte(original)))
}

// Only unused releases are installer history. Both the currently running
// selection and the previous selection of an unfinished update remain local.
func (a *App) archiveOldCodexPackages(c *Component) error {
	if a.RuntimeProcess {
		return errors.New("后台进程不能归档安装器的 Codex CLI 历史版本")
	}
	if filepath.Clean(c.Path) != a.componentRoot("codex-cli") {
		return errors.New("不能归档工具管理目录以外的 Codex CLI")
	}
	root := filepath.Join(c.Path, "packages-home", "packages", "standalone")
	current, err := filepath.EvalSymlinks(filepath.Join(root, "current"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	releases := filepath.Join(root, "releases")
	if filepath.Dir(current) != releases {
		return errors.New("Codex CLI 当前版本指向工具管理目录之外")
	}
	protected := []string{current, a.S.Codex.Path}
	if raw, err := os.ReadFile(a.transactionFile()); err == nil {
		var tx Transaction
		if err = json.Unmarshal(raw, &tx); err != nil {
			return fmt.Errorf("无法确认未完成操作使用的 Codex CLI: %w", err)
		}
		protected = append(protected, tx.Previous.Codex.Path)
	} else if !os.IsNotExist(err) {
		return err
	}
	entries, err := os.ReadDir(releases)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".codex-bg-release-") {
			continue
		}
		path := filepath.Join(releases, entry.Name())
		inUse := false
		for _, selected := range protected {
			if selected != "" && Within(path, selected) {
				inUse = true
			}
		}
		if inUse {
			continue
		}
		if err = a.archiveCodexRelease(path); err != nil {
			return err
		}
	}
	return nil
}

func validateCodexReleaseTree(root string) error {
	if err := checkParents(root); err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		link, err := os.Readlink(path)
		if err != nil {
			return err
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil || filepath.IsAbs(link) || !Within(root, target) {
			return fmt.Errorf("Codex CLI 版本包含无法独立恢复的链接: %s", path)
		}
		return nil
	})
}

func (a *App) archiveCodexRelease(original string) error {
	if err := validateCodexReleaseTree(original); err != nil {
		return err
	}
	hash, err := codexAppTreeHash(original)
	if err != nil {
		return err
	}
	if err = a.ensureArtifacts(); err != nil {
		return err
	}
	target := a.codexReleaseArchiveDir(original)
	if err = checkParents(target); err != nil {
		return err
	}
	if _, err = os.Stat(target); os.IsNotExist(err) {
		staging, err := os.MkdirTemp(filepath.Join(a.P.Data, "tmp"), "codex-release-archive-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(staging)
		content := filepath.Join(staging, "content")
		if err = copyComponentTree(original, content); err != nil {
			return err
		}
		if copied, e := codexAppTreeHash(content); e != nil || copied != hash {
			return errors.New("Codex CLI 历史版本复制校验失败，保留运行目录原件")
		}
		if err = writeJSON(filepath.Join(staging, "release.json"), codexReleaseArchive{Original: original, Hash: hash}); err != nil {
			return err
		}
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err = os.Rename(staging, target); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	archived, err := a.readCodexReleaseArchive(original)
	if err != nil || archived.Hash != hash {
		return fmt.Errorf("Codex CLI 历史版本归档冲突，保留运行目录原件: %s", original)
	}
	if actual, err := codexAppTreeHash(original); err != nil || actual != hash {
		return errors.New("Codex CLI 版本在归档期间发生变化，保留原目录")
	}
	return os.RemoveAll(original)
}

func (a *App) readCodexReleaseArchive(original string) (codexReleaseArchive, error) {
	var archived codexReleaseArchive
	root := a.codexReleaseArchiveDir(original)
	if err := checkParents(filepath.Join(root, "release.json")); err != nil {
		return archived, err
	}
	raw, err := os.ReadFile(filepath.Join(root, "release.json"))
	if err != nil {
		return archived, fmt.Errorf("回退所需的 Codex CLI 版本资料缺失: %w", err)
	}
	if err = json.Unmarshal(raw, &archived); err != nil || archived.Original != original || archived.Hash == "" {
		return archived, errors.New("Codex CLI 历史版本记录无效")
	}
	content := filepath.Join(root, "content")
	if err = validateCodexReleaseTree(content); err != nil {
		return archived, err
	}
	if hash, err := codexAppTreeHash(content); err != nil || hash != archived.Hash {
		return archived, errors.New("Codex CLI 历史版本校验失败，未恢复")
	}
	return archived, nil
}

// Rollback calls this before altering service intent. Restored bytes are an
// ordinary runtime release, with no symlink or other dependency on archives.
func (a *App) restoreRollbackCodex(candidate string) error {
	if candidate == "" {
		return nil
	}
	if info, err := os.Stat(candidate); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return errors.New("回退目标 Codex CLI 不是可执行文件")
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return err
		}
		if Within(a.P.Data, candidate) || Within(a.P.Data, resolved) || (Within(a.codexReleasesRoot(), candidate) && !Within(a.codexReleasesRoot(), resolved)) {
			return errors.New("回退目标 Codex CLI 不能依赖可删除的安装器资料")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	releases := a.codexReleasesRoot()
	if !Within(releases, candidate) {
		return errors.New("回退目标 Codex CLI 不存在；复用的外部环境需自行补齐")
	}
	rel, err := filepath.Rel(releases, candidate)
	if err != nil || !strings.ContainsRune(rel, os.PathSeparator) {
		return errors.New("回退目标 Codex CLI 路径无效")
	}
	original := filepath.Join(releases, strings.Split(rel, string(os.PathSeparator))[0])
	if err = a.cleanupCodexReleaseRestores(); err != nil {
		return err
	}
	archived, err := a.readCodexReleaseArchive(original)
	if err != nil {
		return err
	}
	if _, err = os.Lstat(original); !os.IsNotExist(err) {
		return errors.New("Codex CLI 版本目录已存在但入口缺失；保留现场，未覆盖")
	}
	if err = checkParents(original); err != nil {
		return err
	}
	if err = os.MkdirAll(releases, 0700); err != nil {
		return err
	}
	id := ID()
	staging := filepath.Join(releases, ".codex-bg-release-"+id)
	journal := filepath.Join(a.P.Data, "tmp", "codex-release-restore-"+id+".json")
	if err = writeJSON(journal, codexReleaseRestore{ID: id, Original: original, Staging: staging}); err != nil {
		return err
	}
	if err = os.Mkdir(staging, 0700); err != nil {
		_ = os.Remove(journal)
		return err
	}
	defer func() {
		if os.RemoveAll(staging) == nil {
			_ = os.Remove(journal)
		}
	}()
	content := filepath.Join(staging, "content")
	if err = copyComponentTree(filepath.Join(a.codexReleaseArchiveDir(original), "content"), content); err != nil {
		return err
	}
	if hash, err := codexAppTreeHash(content); err != nil || hash != archived.Hash {
		return errors.New("Codex CLI 回退版本复制校验失败")
	}
	candidateRel, _ := filepath.Rel(original, candidate)
	if info, err := os.Stat(filepath.Join(content, candidateRel)); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return errors.New("Codex CLI 历史版本不包含所需的可执行入口")
	}
	return os.Rename(content, original)
}

func (a *App) cleanupCodexReleaseRestores() error {
	dir := filepath.Join(a.P.Data, "tmp")
	if err := checkParents(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "codex-release-restore-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		journal := filepath.Join(dir, entry.Name())
		if err = checkParents(journal); err != nil {
			return err
		}
		raw, err := os.ReadFile(journal)
		if err != nil {
			return err
		}
		var record codexReleaseRestore
		if err = json.Unmarshal(raw, &record); err != nil || !validID(record.ID) || entry.Name() != "codex-release-restore-"+record.ID+".json" || filepath.Dir(record.Original) != a.codexReleasesRoot() || record.Staging != filepath.Join(a.codexReleasesRoot(), ".codex-bg-release-"+record.ID) {
			return errors.New("Codex CLI 版本恢复临时文件记录无效，未清理")
		}
		if err = checkParents(record.Staging); err != nil {
			return err
		}
		if err = os.RemoveAll(record.Staging); err != nil {
			return err
		}
		if err = os.Remove(journal); err != nil {
			return err
		}
	}
	return nil
}
func copyComponentTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		if !info.Mode().IsRegular() {
			return errors.New("unexpected special file in Codex release")
		}
		return copyFile(path, target, info.Mode().Perm())
	})
}
