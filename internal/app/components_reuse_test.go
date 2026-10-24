package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexAppCommandMatchesOnlyExecutedEntry(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "index.js")
	alias := filepath.Join(root, "codexapp")
	other := filepath.Join(root, "other.js")
	for _, path := range []string{target, other} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		argv []string
		want bool
	}{
		{"direct", []string{target, "--port", "8214"}, true},
		{"symlink", []string{alias}, true},
		{"node", []string{"/usr/bin/node", alias, "--port", "8214"}, true},
		{"nodejs", []string{"nodejs", target}, true},
		{"node separator", []string{"node", "--", target}, true},
		{"node flags", []string{"node", "--inspect", "--max-old-space-size=1024", target}, true},
		{"node preload then entry", []string{"node", "--require", other, target}, true},
		{"installer path", []string{"/runtime/codex-bg", "component", "install", "codexapp", "--path", alias, "--configure"}, false},
		{"other node script argument", []string{"node", other, "--path", alias}, false},
		{"node preload", []string{"node", "--require", target, other}, false},
		{"node import", []string{"node", "--import", target, other}, false},
		{"node eval", []string{"node", "--eval", "setInterval(()=>{},1000)", target}, false},
		{"node inline eval", []string{"node", "--eval=setInterval(()=>{},1000)", target}, false},
		{"node short eval", []string{"node", "-esetInterval(()=>{},1000)", target}, false},
		{"node syntax check", []string{"node", "--check", target}, false},
		{"node unknown option value", []string{"node", "--title", target, other}, false},
		{"path substring", []string{target + ".old"}, false},
		{"missing node script", []string{"node", "--"}, false},
		{"empty", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexappCommandMatches(tc.argv, target); got != tc.want {
				t.Fatalf("matched executed entry = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexAppExternalRunningIgnoresInstallerPath(t *testing.T) {
	if os.Getenv("CODEX_BG_TEST_INSTALLER_PATH_HELPER") == "1" {
		time.Sleep(time.Minute)
		return
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("requires procfs")
	}
	target := filepath.Join(t.TempDir(), "codexapp")
	if err := os.WriteFile(target, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	// Keep a separate installer process alive while the component supervisor
	// scans /proc. The original bug mistook its --path value for a running app.
	child := exec.Command(os.Args[0], "-test.run=^TestCodexAppExternalRunningIgnoresInstallerPath$", "--", "component", "install", "codexapp", "--path", target, "--configure")
	child.Env = append(os.Environ(), "CODEX_BG_TEST_INSTALLER_PATH_HELPER=1")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	a := componentTestApp(t)
	c := &Component{Name: "codexapp", Path: target, Ownership: "reused"}
	running, err := a.codexappExternalRunning(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if running {
		t.Fatal("installer --path argument mistaken for an external CodexApp")
	}
	if _, _, err := componentIdentity(child.Process.Pid); err != nil {
		t.Fatal("installer process was stopped")
	}
}
