package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type layoutRuntimeFixture struct {
	app           *App
	originalState []byte
	oldHash       string
	originalFiles map[string]string
	initialPID    int
}

// An opt-in executable is copied before use. Every manager invocation receives
// an isolated HOME/runtime, and its only Codex process is the local RPC fixture.
func newLayoutRuntimeFixture(t *testing.T, failAdapter bool) *layoutRuntimeFixture {
	t.Helper()
	source := os.Getenv("CB_TEST_OLD_MANAGER")
	if source == "" {
		t.Skip("set CB_TEST_OLD_MANAGER to a Go 4.x manager executable")
	}
	layout := 2
	if value := os.Getenv("CB_TEST_OLD_LAYOUT"); value != "" {
		var err error
		layout, err = strconv.Atoi(value)
		if err != nil || (layout != 0 && layout != 2) {
			t.Fatal("CB_TEST_OLD_LAYOUT must be 0 or 2")
		}
	}
	uncontrolled := os.Getenv("CB_TEST_OLD_NO_CONTROL") == "1"
	t.Setenv("CODEX_BG_RUNTIME_INTEGRATION_HELPER", "1")
	root := runtimeTestDir(t)
	a, err := New(filepath.Join(root, "h"), filepath.Join(root, "i"), filepath.Join(root, "r"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{a.P.Home, a.P.Installer, a.P.Runtime, a.S.CodexHome} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyFile(source, a.P.Binary(), 0700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	codex := filepath.Join(a.P.Home, "codex-fixture")
	if err := copyFile(self, codex, 0700); err != nil {
		t.Fatal(err)
	}
	a.Out, a.Err = io.Discard, io.Discard
	a.S.Installed, a.S.MaintenanceVersion, a.S.Backend = true, layout, "container"
	a.S.EntrypointDir = filepath.Join(a.P.Home, "entrypoint.d")
	a.S.Codex = Candidate{Kind: "codex", Path: codex, Version: "codex-cli 0.163.0", Source: "reused", Compatible: true}
	if !uncontrolled {
		enabled := true
		a.S.AutoRestart = &enabled
	}
	node := filepath.Join(a.P.Home, "external-node")
	engineFile(t, node, "#!/bin/sh\nexit 0\n")
	a.S.Components["node"] = &Component{Name: "node", Path: node, Version: "fixture", Ownership: "reused", Status: "installed"}
	ex := engineExtension(t, a)
	entry := a.hookContent("abcd")
	engineFile(t, ex.Entry, string(entry))
	a.S.Bindings = []Binding{{ID: "abcd", Root: ex.Root, Entry: ex.Entry, Version: "fixture", Hash: HashBytes(entry)}}
	a.S.SelectedRoots = []string{ex.Root}
	oldHash, err := Hash(a.P.Binary())
	if err != nil {
		t.Fatal(err)
	}
	a.S.Files = []ManagedFile{{Path: a.P.Binary(), Hash: oldHash, Kind: "binary"}}
	if failAdapter {
		engineFile(t, a.S.EntrypointDir, "adapter parent is a regular file")
	} else {
		adapter := filepath.Join(a.S.EntrypointDir, "codex-bg.sh")
		content := "#!/bin/sh\n# isolated old container hook\nexit 0\n"
		engineFile(t, adapter, content)
		a.S.Files = append(a.S.Files, ManagedFile{Path: adapter, Hash: HashBytes([]byte(content)), Kind: "entrypoint"})
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal([]byte(engineRead(t, a.P.StateFile())), &state); err != nil {
		t.Fatal(err)
	}
	state["data_id"] = "integration-original-directory"
	state["bindings"].([]any)[0].(map[string]any)["backup_id"] = "aa"
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	engineFile(t, a.P.StateFile(), string(raw))
	if err := a.Reload(); err != nil {
		t.Fatal(err)
	}
	oldRoot := a.oldLayoutRoot()
	engineFile(t, filepath.Join(oldRoot, "directory-id"), "integration-original-directory\n")
	layoutBackupFixture(t, a, oldRoot, "aa", "extension-original", "binding:abcd", "original plugin executable", false)
	if !uncontrolled {
		a.S.Installed = false
		if _, err := a.setRuntimeIntent("running", "normal", "", true); err != nil {
			t.Fatal(err)
		}
		a.S.Installed = true
	}
	fixture := &layoutRuntimeFixture{app: a, originalState: raw, oldHash: oldHash, originalFiles: map[string]string{
		ex.Entry: string(entry), node: engineRead(t, node),
		filepath.Join(a.S.CodexHome, "config.toml"):                            "model = \"isolated-fixture\"\n[analytics]\nenabled = false\n",
		filepath.Join(a.S.CodexHome, ".env"):                                   "HTTPS_PROXY=http://127.0.0.1:9\n",
		filepath.Join(a.P.Home, ".local/share/code-server/User/settings.json"): "{\"http.proxy\":\"http://127.0.0.1:9\",\"editor.fontSize\":15}\n",
	}}
	for path, content := range fixture.originalFiles {
		engineFile(t, path, content)
	}
	logPath := filepath.Join(root, "old-manager.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	if err := a.prepareRuntimeEnvironment(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(a.P.Binary(), "--home", a.P.Home, "--runtime", a.P.Runtime, "serve")
	cmd.Env = a.serviceEnvironment(a.P.Home, a.S.CodexHome, map[string]string{"PWD": a.P.Home})
	cmd.Dir, cmd.Stdout, cmd.Stderr = a.P.Home, log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	fixture.initialPID = cmd.Process.Pid
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if err := a.stopRuntimeFor(stopCtx, "normal", ""); err != nil {
			t.Errorf("isolated runtime cleanup: %v", err)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("initial isolated supervisor needed forced cleanup")
		}
		deadline := time.Now().Add(2 * time.Second)
		for len(layoutRuntimeProcesses(a)) != 0 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if leftovers := layoutRuntimeProcesses(a); len(leftovers) > 0 {
			for _, pid := range leftovers {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			t.Errorf("isolated deployment left live processes: %v", leftovers)
		}
		if t.Failed() {
			if raw, err := os.ReadFile(logPath); err == nil {
				t.Logf("old manager output: %s", raw)
			}
		}
	})
	ready, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for {
		healthErr := a.Health(ready)
		controlReady := uncontrolled
		if !uncontrolled {
			control, err := a.readRuntimeControl()
			controlReady = err == nil && control.Status == "running" && control.Child != nil
		}
		if healthErr == nil && controlReady {
			break
		}
		select {
		case <-done:
			t.Fatal("old supervisor exited before becoming ready")
		default:
		}
		if err := runtimeWait(ready, 30*time.Millisecond); err != nil {
			t.Fatalf("old supervisor never became ready: %v", healthErr)
		}
	}
	return fixture
}

func layoutRuntimeProcesses(a *App) []int {
	entries, _ := os.ReadDir("/proc")
	var found []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if _, err := runtimeProcessStart(pid); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := bytes.Split(raw, []byte{0})
		if len(args) > 0 && (string(args[0]) == a.P.Binary() || string(args[0]) == a.S.Codex.Path) {
			found = append(found, pid)
		}
	}
	return found
}

func TestLayoutUpgradeRealOldManager(t *testing.T) {
	for _, failAdapter := range []bool{false, true} {
		t.Run(map[bool]string{false: "upgrade", true: "failed-switch-restores-old"}[failAdapter], func(t *testing.T) {
			fixture := newLayoutRuntimeFixture(t, failAdapter)
			a := fixture.app
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			err := a.Update(ctx, "", false)
			if failAdapter {
				if err == nil || strings.Contains(err.Error(), "恢复未完成") {
					t.Fatalf("adapter failure did not restore old deployment: %v", err)
				}
				if actual := engineRead(t, a.P.StateFile()); actual != string(fixture.originalState) {
					t.Fatal("failed switch did not restore complete original state")
				}
				if got, err := Hash(a.P.Binary()); err != nil || got != fixture.oldHash {
					t.Fatalf("failed switch did not restore original executable: %v", err)
				}
				if _, err := os.Stat(backupContent(a.oldLayoutRoot(), "aa")); err != nil {
					t.Fatal("failed switch lost old extension recovery original:", err)
				}
			} else {
				if err != nil {
					t.Fatal("real old manager upgrade failed:", err)
				}
				candidateHash, err := Hash("/proc/self/exe")
				if err != nil {
					t.Fatal(err)
				}
				if got, err := Hash(a.P.Binary()); err != nil || got != candidateHash || a.S.MaintenanceVersion != 3 {
					t.Fatalf("candidate/layout was not installed: %s %v", got, err)
				}
			}
			if a.hasPending() {
				t.Fatal("completed operation still has a pending transaction")
			}
			if err := a.Health(ctx); err != nil {
				t.Fatal("service is not healthy after operation:", err)
			}
			supervisor, err := a.runtimeReadPID()
			if err != nil || !runtimeValidPID(supervisor) || supervisor.PID == fixture.initialPID {
				t.Fatalf("supervisor did not complete a real process switch: %+v %v", supervisor, err)
			}
			for path, want := range fixture.originalFiles {
				if got := engineRead(t, path); got != want {
					t.Fatalf("original configuration/environment changed: %s", path)
				}
			}
			if a.S.Components["node"].Ownership != "reused" || a.S.Codex.Source != "reused" || a.S.Bindings[0].ID != "abcd" {
				t.Fatal("resource ownership or plugin identity changed")
			}
			if !failAdapter {
				if err := os.RemoveAll(a.P.Installer); err != nil {
					t.Fatal(err)
				}
				if err := a.Health(ctx); err != nil {
					t.Fatal("removing installer interrupted service:", err)
				}
				service := *a
				service.RuntimeProcess = true
				if err := service.Reconcile(ctx); err != nil {
					t.Fatal("runtime reconciliation depends on deleted installer:", err)
				}
				if _, err := os.Stat(a.P.Installer); !os.IsNotExist(err) {
					t.Fatal("runtime recreated installer directory")
				}
				if after, err := a.runtimeReadPID(); err != nil || after.PID != supervisor.PID {
					t.Fatal("installer removal caused a supervisor restart")
				}
			}
			t.Log(fmt.Sprintf("isolated old manager: %s; layout: %d; adapter failure: %t", os.Getenv("CB_TEST_OLD_MANAGER"), a.S.MaintenanceVersion, failAdapter))
		})
	}
}
