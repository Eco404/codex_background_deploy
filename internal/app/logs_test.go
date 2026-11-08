package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogsDistinguishesMissingEmptyAndUnreadableDirectories(t *testing.T) {
	a := engineApp(t)
	if text := a.Logs(); !strings.Contains(text, "日志目录不存在") || !strings.Contains(text, a.P.Data) {
		t.Fatalf("missing logs have unfriendly message: %s", text)
	}
	if directoryExists(a.P.Data) {
		t.Fatal("logs query recreated deleted archives")
	}
	dir := filepath.Join(a.P.Data, "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if text := a.Logs(); !strings.Contains(text, "暂无日志") {
		t.Fatalf("empty logs are not distinguished: %s", text)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	engineFile(t, dir, "not a directory")
	if text := a.Logs(); !strings.Contains(text, "无法读取日志目录") {
		t.Fatalf("unreadable logs are not distinguished: %s", text)
	}
}

func TestLogsOnlyListsReadableRegularFilesAndMenuFollowsAvailability(t *testing.T) {
	a := engineApp(t)
	m := &uiModel{app: a, ctx: context.Background(), actions: UIActions{Logs: a.Logs}}
	assertDisabled := func(want bool) {
		t.Helper()
		m.filesMenu()
		for _, item := range m.items {
			if item.label == "查看日志" {
				if (item.disabled != "") != want {
					t.Fatalf("log menu availability differs: %q, disabled=%v", item.disabled, want)
				}
				return
			}
		}
		t.Fatal("missing log menu entry")
	}
	assertDisabled(true)
	dir := filepath.Join(a.P.Data, "logs")
	if err := os.MkdirAll(filepath.Join(dir, "subdirectory"), 0700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(a.P.Home, "outside.log")
	engineFile(t, other, "not a tool log")
	if err := os.Symlink(other, filepath.Join(dir, "linked.log")); err != nil {
		t.Fatal(err)
	}
	assertDisabled(true)
	engineFile(t, filepath.Join(dir, "bridge.log"), "log")
	assertDisabled(false)
	text := a.Logs()
	if !strings.Contains(text, "bridge.log · 3 bytes") || strings.Contains(text, "linked.log") || strings.Contains(text, "subdirectory") {
		t.Fatalf("log index includes unsupported entries: %s", text)
	}
}

func TestLogsUnreadableFilesAndDirectoryDisableMenu(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can bypass file read permissions")
	}
	// Some workspace mounts ignore mode-bit access checks. tmpfs provides a
	// native permission fixture; this temporary test directory is always removed.
	root, err := os.MkdirTemp("/dev/shm", "codex-bg-log-permission-")
	if err != nil {
		t.Skipf("native permission fixture unavailable: %v", err)
	}
	dir := filepath.Join(root, "logs")
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0700)
		_ = os.RemoveAll(root)
	})
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bridge.log")
	if err := os.WriteFile(path, []byte("log"), 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{P: Paths{Data: root, Runtime: filepath.Join(root, "runtime")}}
	if err := os.Chmod(path, 0000); err != nil {
		t.Fatal(err)
	}
	if text := a.Logs(); !strings.Contains(text, "日志文件不可读") {
		t.Fatalf("unreadable file was offered as a log: %s", text)
	}
	m := &uiModel{app: a}
	m.filesMenu()
	for _, item := range m.items {
		if item.label == "查看日志" && item.disabled == "" {
			t.Fatal("unreadable log file leaves menu enabled")
		}
	}
	if err := os.Chmod(dir, 0000); err != nil {
		t.Fatal(err)
	}
	if text := a.Logs(); !strings.Contains(text, "无法读取日志目录") {
		t.Fatalf("unreadable directory was not identified: %s", text)
	}
	if a.logsUnavailableReason() == "" {
		t.Fatal("unreadable directory leaves menu enabled")
	}
}

func TestLogsRemainAvailableWithOnlyServiceLogs(t *testing.T) {
	a := engineApp(t)
	log := a.RuntimeLog("app-server")
	_, _ = log.Write([]byte("running\n"))
	_ = log.Close()
	if a.logsUnavailableReason() != "" {
		t.Fatal("missing installer logs disabled readable service logs")
	}
	text := a.Logs()
	for _, want := range []string{"服务日志目录：" + filepath.Join(a.P.Runtime, "logs"), "安装器日志目录：" + filepath.Join(a.P.Data, "logs"), filepath.Base(dailyLogPath(a.P.Runtime, "app-server")) + " · 8 bytes", "日志目录不存在", "最多保留 7 份", "当天及前 6 天", "单文件不设大小上限"} {
		if !strings.Contains(text, want) {
			t.Fatalf("combined log index missing %q: %s", want, text)
		}
	}
	if directoryExists(a.P.Data) {
		t.Fatal("service log query recreated installer data")
	}
}

func TestUIBackupListLabelsRecoveryUseAndMissingContent(t *testing.T) {
	a := engineApp(t)
	current := Backup{ID: "a1", Kind: "configuration", DataPath: filepath.Join(a.P.Data, "backups/a1/content")}
	history := Backup{ID: "b2", Kind: "configuration", DataPath: filepath.Join(a.P.Data, "backups/b2/content")}
	missing := Backup{ID: "c3", Kind: "configuration", Deleted: true}
	a.S.Components["fixture"] = &Component{Backups: []string{current.ID, missing.ID}}
	engineFile(t, current.DataPath, "original configuration")
	engineFile(t, history.DataPath, "previous configuration")
	m := &uiModel{app: a, backups: []Backup{current, history, missing}}
	m.backupMenu()
	for i, want := range []string{"当前恢复所需", "历史备份", "当前恢复所需 · 内容缺失"} {
		if !strings.Contains(m.items[i].label, want) {
			t.Fatalf("backup row lacks use/content status: %s", m.items[i].label)
		}
	}
}
