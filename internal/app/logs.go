package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type logInventory struct {
	label       string
	dir         string
	files       []os.FileInfo
	unavailable string
	warnings    []string
}

func inspectLogs(label, dir string) logInventory {
	result := logInventory{label: label, dir: dir}
	if err := checkParents(result.dir); err != nil {
		result.unavailable = "日志目录路径不安全：" + err.Error()
		return result
	}
	entries, err := os.ReadDir(result.dir)
	if os.IsNotExist(err) {
		result.unavailable = "日志目录不存在，暂无可查看的日志；已删除的日志不会恢复。"
		return result
	}
	if err != nil {
		result.unavailable = "无法读取日志目录：" + err.Error()
		return result
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			result.warnings = append(result.warnings, "无法读取日志文件信息："+entry.Name())
			continue
		}
		if !info.Mode().IsRegular() {
			continue // Do not offer directories, links, sockets, or special files.
		}
		if err := unix.Access(filepath.Join(result.dir, entry.Name()), unix.R_OK); err != nil {
			result.warnings = append(result.warnings, "日志文件不可读："+entry.Name())
			continue
		}
		result.files = append(result.files, info)
	}
	if len(result.files) == 0 {
		result.unavailable = "暂无日志；目录中没有可查看的普通日志文件。"
		if len(result.warnings) > 0 {
			result.unavailable = "日志文件不可读，请检查文件权限或稍后刷新。"
		}
	}
	return result
}

func (a *App) logInventories() []logInventory {
	return []logInventory{
		inspectLogs("服务日志", filepath.Join(a.P.Runtime, "logs")),
		inspectLogs("安装器日志", filepath.Join(a.P.Data, "logs")),
	}
}

func (a *App) logsUnavailableReason() string {
	var reasons []string
	for _, logs := range a.logInventories() {
		if len(logs.files) > 0 {
			return ""
		}
		reasons = append(reasons, logs.label+"："+logs.unavailable)
	}
	return strings.Join(reasons, "\n")
}

func (a *App) Logs() string {
	var text strings.Builder
	for i, logs := range a.logInventories() {
		if i > 0 {
			text.WriteByte('\n')
		}
		fmt.Fprintf(&text, "%s目录：%s\n", logs.label, logs.dir)
		text.WriteString("按本机日期分文件，每类最多保留 7 份，且仅保留当天及前 6 天；单文件不设大小上限。\n")
		if logs.unavailable != "" {
			text.WriteString(logs.unavailable + "\n")
		}
		for _, info := range logs.files {
			fmt.Fprintf(&text, "%s · %d bytes\n", info.Name(), info.Size())
		}
		for _, warning := range logs.warnings {
			text.WriteString(warning + "\n")
		}
	}
	return text.String()
}
