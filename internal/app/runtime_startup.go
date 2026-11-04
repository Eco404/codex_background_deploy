package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Startup failures happen before the Codex restart loop. Preserve the most
// recent failure in runtime data even when the disposable installer is gone.
// Successful launches must not overwrite this evidence; current health/control
// remain the authoritative indication of whether the service is now running.
type RuntimeStartupFailure struct {
	Time       time.Time `json:"time"`
	Generation string    `json:"generation,omitempty"`
	Stage      string    `json:"stage"`
	Code       string    `json:"code"`
	Errno      string    `json:"errno,omitempty"`
	PID        int       `json:"pid"`
	BootID     string    `json:"boot_id,omitempty"`
}

type runtimeStartupError struct {
	code string
	err  error
}

func (e *runtimeStartupError) Error() string { return e.err.Error() }
func (e *runtimeStartupError) Unwrap() error { return e.err }
func runtimeStartupCause(code string, err error) error {
	return &runtimeStartupError{code: code, err: err}
}

func (a *App) runtimeStartupFailureFile() string {
	return filepath.Join(a.P.Runtime, "run", "startup-failure.json")
}

func (a *App) readRuntimeStartupFailure() *RuntimeStartupFailure {
	raw, err := os.ReadFile(a.runtimeStartupFailureFile())
	if err != nil {
		return nil
	}
	var failure RuntimeStartupFailure
	if json.Unmarshal(raw, &failure) != nil || failure.Time.IsZero() || failure.Code == "" || failure.Stage == "" {
		return nil
	}
	return &failure
}

func (a *App) runtimeStartupAttemptFailure(generation string, after time.Time) error {
	failure := a.readRuntimeStartupFailure()
	if failure == nil || failure.Generation != generation || failure.Time.Before(after) {
		return nil
	}
	return fmt.Errorf("后台启动失败：%s；记录：%s", failure.Summary(), a.runtimeStartupFailureFile())
}

func runtimeStartupDescription(code string) string {
	descriptions := map[string]string{
		"state_unavailable":             "无法读取后台安装状态",
		"run_directory_unavailable":     "无法使用后台运行目录",
		"supervisor_lock_unavailable":   "无法取得后台监督锁",
		"socket_path_too_long":          "后台 socket 路径超过 Linux 长度限制",
		"control_unavailable":           "后台运行意图缺失或无效",
		"socket_recovery_failed":        "无法恢复上次后台遗留的 socket",
		"socket_evidence_unavailable":   "socket 缺少可靠的归属记录，已保留原文件",
		"socket_owner_unavailable":      "旧 socket 的进程仍在运行或无法确认已退出",
		"socket_child_changed":          "当前子进程与 socket 归属记录不一致",
		"socket_entry_changed":          "socket 入口身份发生变化，已保留原文件",
		"socket_link_changed":           "socket 链接目标发生变化，已保留原文件",
		"socket_target_changed":         "socket 目标身份发生变化，已保留原文件",
		"socket_target_unknown":         "无法确认 socket 目标文件的身份",
		"socket_not_inactive":           "socket 仍有监听器或无法确认已停止",
		"process_identity_unavailable":  "无法核实监督进程的身份",
		"boot_identity_unavailable":     "无法读取本次内核启动标识",
		"supervisor_record_unavailable": "无法登记监督进程",
		"supervisor_exec_failed":        "无法启动已安装的后台监督程序",
		"service_start_failed":          "systemd 无法启动后台服务",
		"proxy_configuration_failed":    "Codex 代理配置不完整或无法读取，请恢复或重新配置",
		"supervision_failed":            "后台监督流程异常退出",
	}
	if text := descriptions[code]; text != "" {
		return text
	}
	return "后台启动失败"
}

func (f *RuntimeStartupFailure) Summary() string {
	if f == nil {
		return ""
	}
	text := fmt.Sprintf("%s（%s/%s）", runtimeStartupDescription(f.Code), f.Stage, f.Code)
	if f.Errno != "" {
		text += "：" + f.Errno
	}
	return text
}

func (a *App) recordRuntimeStartupFailure(generation, stage string, err error) {
	if err == nil || runtimeSupervisorError(err) == nil {
		return
	}
	// Do not let an older process label a newly stopped/upgraded generation as
	// failed. This is evidence only; retry counters and intent are never changed.
	if generation != "" {
		if c, readErr := a.readRuntimeControl(); readErr == nil && c.Generation != generation {
			return
		}
	}
	code := stage
	var cause *runtimeStartupError
	if errors.As(err, &cause) {
		code = cause.code
	}
	boot, _ := runtimeBootID()
	failure := RuntimeStartupFailure{Time: time.Now().UTC(), Generation: generation, Stage: stage, Code: code, PID: os.Getpid(), BootID: boot}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		failure.Errno = errno.Error()
	}
	// Only static descriptions and errno are persisted, never raw exec output,
	// paths or URL credentials from an arbitrary error chain.
	fields := map[string]any{"generation": failure.Generation, "stage": failure.Stage, "code": failure.Code, "errno": failure.Errno, "pid": failure.PID, "boot_id": failure.BootID}
	a.runtimeStatus("startup-failure", fields)
	detail := map[string]any{"event": "runtime_startup_failed", "failure": failure, "description": runtimeStartupDescription(code)}
	if stage == "socket_recovery_failed" {
		if proof, proofErr := a.readRuntimeSocketOwnership(); proofErr == nil {
			detail["previous_boot_id"], detail["recorded_entry"] = proof.Supervisor.BootID, proof.Entry
			if proof.Target != nil {
				detail["recorded_target"] = proof.Target
				if target, statErr := runtimeSocketStat(proof.TargetPath); statErr == nil {
					detail["observed_target"] = runtimeSocketFileFrom(runtimeSocketIdentityFrom(target))
				}
			}
		}
		if entry, statErr := os.Lstat(a.P.Socket); statErr == nil {
			if st, ok := entry.Sys().(*syscall.Stat_t); ok {
				detail["observed_entry"] = runtimeSocketFileFrom(runtimeSocketIdentityFrom(st))
			}
		}
	}
	if raw, marshalErr := json.Marshal(detail); marshalErr == nil {
		log := a.RuntimeLog("startup")
		_, _ = log.Write(append(raw, '\n'))
		_ = log.Close()
	}
}
