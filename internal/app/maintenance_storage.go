package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Working files follow the actor. Durable deployment state stays in Runtime;
// installer recovery originals and journals are disposable installer materials.
func (a *App) maintenanceRoot() string {
	if a.RuntimeProcess {
		return filepath.Join(a.P.Runtime, "maintenance")
	}
	return a.P.Data
}

func (a *App) checkLayout() error {
	if a.S.MaintenanceVersion != 3 {
		return errors.New("此部署尚未使用当前目录布局；Go 4.x 请先更新核心，v3 及以前不提供迁移")
	}
	return nil
}

func (a *App) artifactsAvailable() bool {
	return checkParents(a.P.Data) == nil && directoryExists(a.P.Data) && unix.Access(a.P.Data, unix.W_OK|unix.X_OK) == nil
}

// Explicit installation/download/relink operations and installer startup create optional files.
// A deleted installer directory is never silently recreated by a running service.
func (a *App) ensureArtifacts() error {
	if err := checkParents(a.P.Data); err != nil {
		return err
	}
	root := filepath.Dir(a.P.Data)
	if !directoryExists(root) {
		return fmt.Errorf("安装器目录不存在 %s；请用 data relink DIR 关联现存目录后再下载或保存日志", root)
	}
	if Within(root, a.P.Runtime) || Within(a.P.Runtime, a.P.Data) {
		return errors.New("安装器资料目录不能包含运行目录，也不能放在运行目录内")
	}
	for _, n := range []string{"backups", "logs", "cache", "tmp", "history", "reports", "transactions", "releases"} {
		path := filepath.Join(a.P.Data, n)
		if err := checkParents(path); err != nil {
			return err
		}
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
	}
	return nil
}

// Completed history is optional. A disappearing archive must not leave a
// successful service switch in maintenance mode with an active transaction.
func (a *App) archiveHistory(t *Transaction, raw []byte) {
	if a.artifactsAvailable() {
		if err := AtomicWrite(filepath.Join(a.P.Data, "history", t.ID+".json"), raw, 0600); err != nil {
			a.event("history_unavailable", err.Error())
		}
	}
}
