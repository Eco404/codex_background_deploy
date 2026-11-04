package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestComponentsHelperProcess(t *testing.T) {
	if os.Getenv("CODEX_BG_COMPONENT_HELPER") != "1" {
		return
	}
	var home, root string
	for i := 0; i < len(os.Args)-1; i++ {
		switch os.Args[i] {
		case "--home":
			home = os.Args[i+1]
		case "--runtime":
			root = os.Args[i+1]
		}
	}
	a, err := New(home, "", root)
	if err != nil {
		os.Exit(31)
	}
	a.P.Socket = os.Getenv("CODEX_BG_COMPONENT_TEST_SOCKET")
	if err = a.RunComponent(context.Background(), "codexapp"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(32)
	}
	os.Exit(0)
}

func TestComponentsDetachedCodexAppSurvivesCallerAndRestarts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node HTTP fixture unavailable")
	}
	a := componentTestApp(t)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	a.P.Socket = runtimeFixture(t, runtimeResponder("idle"))
	if err = a.componentDirs(); err != nil {
		t.Fatal(err)
	}
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := "#!/bin/sh\nexec " + shellQuote(testBinary) + " -test.run=^TestComponentsHelperProcess$ -- \"$@\"\n"
	if err = AtomicWrite(a.P.Binary(), []byte(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_BG_COMPONENT_HELPER", "1")
	t.Setenv("CODEX_BG_COMPONENT_TEST_SOCKET", a.P.Socket)
	root := a.componentRoot("codexapp")
	entry := filepath.Join(root, "node_modules", ".bin", "codexapp")
	fixture := `const http=require('node:http');const fs=require('node:fs');const cp=require('node:child_process');const a=process.argv;console.log('credential:',a[a.indexOf('--password')+1]);const child=cp.spawn(process.execPath,['-e','setInterval(()=>{},1000)'],{stdio:'ignore'});fs.writeFileSync('grandchild.pid',String(child.pid));http.createServer((q,r)=>r.end('fixture')).listen(Number(a[a.indexOf('--port')+1]),'127.0.0.1');setInterval(()=>console.log('fixture-alive'),100);`
	if err = AtomicWrite(entry, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	if err = AtomicWrite(filepath.Join(root, "password"), []byte("private-test-password"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	listener.Close()
	c := &Component{Name: "codexapp", Path: root, Ownership: "managed", Status: "installed", Options: map[string]string{"node": node, "port": port}}
	a.S.Components["codexapp"] = c
	if err = a.Save(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.StopComponent(context.Background(), "codexapp") })
	caller, cancel := context.WithCancel(context.Background())
	if err = a.StartComponent(caller, "codexapp"); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	var first componentProcess
	b, err := os.ReadFile(filepath.Join(root, "process.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &first); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	client := http.Client{Timeout: time.Second}
	response, err := client.Get("http://127.0.0.1:" + port)
	if err != nil {
		t.Fatalf("caller cancellation killed detached app: %v", err)
	}
	response.Body.Close()
	// Unexpected child death is restarted by the detached long-lived supervisor.
	if err = syscall.Kill(first.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	var restarted componentProcess
	deadline := time.Now().Add(7 * time.Second)
	for time.Now().Before(deadline) {
		b, _ = os.ReadFile(filepath.Join(root, "process.json"))
		_ = json.Unmarshal(b, &restarted)
		if restarted.PID != first.PID && componentProcessMatches(restarted) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if restarted.PID == first.PID || !componentOwnerMatches(restarted) {
		t.Fatal("detached supervisor did not restart child")
	}
	grandRaw, err := os.ReadFile(filepath.Join(root, "grandchild.pid"))
	if err != nil {
		t.Fatal(err)
	}
	grandPID, _ := strconv.Atoi(strings.TrimSpace(string(grandRaw)))
	if err = a.StopComponent(context.Background(), "codexapp"); err != nil {
		t.Fatal(err)
	}
	if componentOwnerMatches(restarted) || componentProcessMatches(restarted) {
		t.Fatal("managed processes remain after stop")
	}
	if _, _, err = componentIdentity(grandPID); err == nil {
		t.Fatal("child process group descendants remain after stop")
	}
	if _, err = os.Stat(filepath.Join(root, "process.json")); !os.IsNotExist(err) {
		t.Fatal("PID record not cleaned")
	}
	logs, err := os.ReadFile(filepath.Join(a.P.Runtime, "logs", "codexapp.log"))
	if err != nil || !strings.Contains(string(logs), "fixture-alive") {
		t.Fatal("detached logs missing")
	}
	if strings.Contains(string(logs), "private-test-password") || !strings.Contains(string(logs), "credential: [REDACTED]") {
		t.Fatal("child credential output was not redacted")
	}
}

func TestComponentRuntimeEnvironmentIsIndependentOfInstallerData(t *testing.T) {
	a := componentTestApp(t)
	if err := os.MkdirAll(a.P.Data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	env := a.componentRuntimeEnv(map[string]string{"CODEXUI_CODEX_COMMAND": filepath.Join(a.P.Runtime, "codex")})
	values := make(map[string]string, len(env))
	for _, item := range env {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			values[key] = value
		}
	}
	tmp := filepath.Join(a.P.Runtime, "run", "tmp")
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if values[key] != tmp {
			t.Fatalf("%s points outside runtime: %q", key, values[key])
		}
	}
	for _, key := range []string{"npm_config_cache", "PIP_CACHE_DIR", "CONDA_PKGS_DIRS"} {
		if _, ok := values[key]; ok {
			t.Fatalf("installer cache leaked into runtime environment: %s=%s", key, values[key])
		}
	}
	if err := a.prepareComponentRuntime(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Fatalf("runtime temp directory was not prepared: %v", err)
	}
	if _, err := os.Stat(a.P.Installer); !os.IsNotExist(err) {
		t.Fatalf("runtime recreated the removed installer: %v", err)
	}
}

func TestDetachedCodexAppStartsAfterInstallerRemoval(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node HTTP fixture unavailable")
	}
	a := componentTestApp(t)
	if err = os.MkdirAll(a.P.Installer, 0700); err != nil {
		t.Fatal(err)
	}
	if err = a.componentDirs(); err != nil {
		t.Fatal(err)
	}
	a.P.Socket = runtimeFixture(t, runtimeResponder("idle"))
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := "#!/bin/sh\nexec " + shellQuote(testBinary) + " -test.run=^TestComponentsHelperProcess$ -- \"$@\"\n"
	if err = AtomicWrite(a.P.Binary(), []byte(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_BG_COMPONENT_HELPER", "1")
	t.Setenv("CODEX_BG_COMPONENT_TEST_SOCKET", a.P.Socket)
	root := a.componentRoot("codexapp")
	entry := filepath.Join(root, "node_modules", ".bin", "codexapp")
	fixture := `const fs=require('node:fs');const path=require('node:path');const http=require('node:http');fs.writeFileSync(path.join(process.env.TMPDIR,'codexapp-fixture'),'ready');fs.writeFileSync('environment.json',JSON.stringify(process.env));http.createServer((q,r)=>r.end('ready')).listen(Number(process.argv[process.argv.indexOf('--port')+1]),'127.0.0.1');`
	if err = AtomicWrite(entry, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	if err = AtomicWrite(filepath.Join(root, "password"), []byte("fixture-password"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	listener.Close()
	a.S.Components["codexapp"] = &Component{Name: "codexapp", Path: root, Ownership: "managed", Status: "installed", Options: map[string]string{"node": node, "port": port}}
	if err = a.Save(); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.StopComponent(context.Background(), "codexapp") })
	if err = a.StartComponent(context.Background(), "codexapp"); err != nil {
		t.Fatalf("CodexApp cannot start without installer directory: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(a.P.Runtime, "run", "tmp", "codexapp-fixture")); err != nil || string(raw) != "ready" {
		t.Fatalf("CodexApp runtime temporary storage unavailable: %q %v", raw, err)
	}
	var env map[string]string
	raw, err := os.ReadFile(filepath.Join(root, "environment.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"npm_config_cache", "PIP_CACHE_DIR", "CONDA_PKGS_DIRS"} {
		if env[key] != "" {
			t.Fatalf("installer cache leaked into CodexApp: %s=%s", key, env[key])
		}
	}
	if _, err = os.Stat(a.P.Installer); !os.IsNotExist(err) {
		t.Fatalf("starting CodexApp recreated installer directory: %v", err)
	}
}
