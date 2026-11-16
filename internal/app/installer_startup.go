package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// PrepareInstallerStartup is only for opening the installer. Runtime commands
// and read-only CLI queries must never recreate disposable installer data.
// The saved association takes precedence over the executable's current path.
func (a *App) PrepareInstallerStartup() (string, error) {
	state, err := os.Lstat(a.P.StateFile())
	if errors.Is(err, os.ErrNotExist) {
		// Expire existing installer logs without creating an installation.
		return a.installerLogCleanupNotice(), nil
	}
	if err != nil {
		return "", fmt.Errorf("无法检查已绑定的安装器目录：%w", err)
	}
	if !state.Mode().IsRegular() {
		return "", errors.New("部署状态不是普通文件，未自动创建安装器资料目录")
	}
	if err := checkParents(a.P.StateFile()); err != nil {
		return "", err
	}
	// Open the existing runtime directory's operation lock without MkdirAll:
	// missing installation data must not be replaced with an empty installation.
	lockPath := filepath.Join(a.P.Runtime, "operation.lock")
	fd, err := unix.Open(lockPath, unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return "", fmt.Errorf("无法锁定目录维护操作：%w", err)
	}
	lock := os.NewFile(uintptr(fd), lockPath)
	defer lock.Close()
	if info, err := lock.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", errors.New("目录维护锁不是可用的普通文件")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return "", errors.New("另一个管理操作正在运行，暂未自动准备安装器资料目录")
	}
	defer unix.Flock(fd, unix.LOCK_UN)
	if err := a.Reload(); err != nil {
		return "", fmt.Errorf("无法重新读取目录绑定：%w", err)
	}
	if a.layoutUpgradeRequired() {
		// Discovery reports update availability; startup leaves old data untouched.
		if a.hasPending() {
			return "存在未完成事务，请先在「运行与维护 → 恢复未完成事务」检查恢复要求。", nil
		}
		return "", nil
	}
	if err := a.checkLayout(); err != nil {
		return "", err
	}
	root := a.S.Installer
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" || strings.ContainsAny(root, "\x00\r\n") {
		return "", errors.New("记录的安装器目录不安全，未自动创建")
	}
	if a.P.Data != filepath.Join(root, "installer-data") {
		return "", errors.New("安装器资料目录和已记录的绑定不一致，未自动创建")
	}
	if Within(root, a.P.Runtime) || Within(a.P.Runtime, a.P.Data) {
		return "", errors.New("安装器资料目录不能包含运行目录，也不能放在运行目录内")
	}
	if err := checkParents(a.P.Data); err != nil {
		return "", err
	}
	_, err = os.Lstat(a.P.Data)
	created := errors.Is(err, os.ErrNotExist)
	if err != nil && !created {
		return "", fmt.Errorf("无法检查安装器资料目录：%w", err)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", fmt.Errorf("无法重建已绑定的安装器目录 %s：%w", root, err)
	}
	if err := a.ensureArtifacts(); err != nil {
		return "", fmt.Errorf("无法准备安装器资料目录 %s：%w", a.P.Data, err)
	}
	notice := ""
	if created {
		notice = "已按保存的绑定路径重新创建安装器资料目录：" + a.P.Data + "。已删除的备份、索引和安装日志不会恢复。"
	}
	return strings.TrimSpace(notice + "\n" + a.installerLogCleanupNotice()), nil
}

func (a *App) installerLogCleanupNotice() string {
	if err := pruneLogs(filepath.Join(a.P.Data, "logs"), time.Now(), "installer", "operations"); err != nil {
		return "部分过期安装日志暂未清理：" + err.Error()
	}
	return ""
}
