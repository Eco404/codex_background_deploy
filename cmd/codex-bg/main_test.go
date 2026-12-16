package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"codex-bg/internal/app"
)

func TestInstallerRefreshesCachedBinaryAfterRepositoryUpdate(t *testing.T) {
	root := t.TempDir()
	dist := filepath.Join(root, "dist")
	if err := os.Mkdir(dist, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	script, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(root, "install.sh")
	write(entry, string(script))
	cached := filepath.Join(root, "codex-bg")
	write(cached, "#!/bin/sh\necho old\n")
	name := "codex-bg-linux-" + runtime.GOARCH
	release := "#!/bin/sh\necho updated\n"
	write(filepath.Join(dist, name), release)
	sums := filepath.Join(dist, "SHA256SUMS")
	write(sums, app.HashBytes([]byte(release))+"  "+name+"\n")

	start := func() os.FileInfo {
		t.Helper()
		out, err := exec.Command(entry, "--version").CombinedOutput()
		if err != nil || string(out) != "updated\n" {
			t.Fatalf("installer ran the wrong release: %q, %v", out, err)
		}
		info, err := os.Stat(cached)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	updated := start()
	if !os.SameFile(updated, start()) {
		t.Fatal("matching cached binary was replaced")
	}
	write(sums, app.HashBytes([]byte("next release"))+"  "+name+"\n")
	if out, err := exec.Command(entry, "--version").CombinedOutput(); err == nil || !strings.Contains(string(out), "Release checksum mismatch") {
		t.Fatalf("bad release was not rejected: %q, %v", out, err)
	}
	if data, err := os.ReadFile(cached); err != nil || string(data) != release {
		t.Fatalf("failed refresh lost the working binary: %v", err)
	}
}

func TestCoreUpdatePreviewAndUnconfirmedRunDoNotChangeDeployment(t *testing.T) {
	for _, layout := range []int{2, 3} {
		for _, mode := range []string{"preview", "unconfirmed"} {
			t.Run(fmt.Sprintf("layout%d-%s", layout, mode), func(t *testing.T) {
				root := t.TempDir()
				home, installer, runtimeDir := filepath.Join(root, "home"), filepath.Join(root, "installer"), filepath.Join(root, "runtime")
				a, err := app.New(home, installer, runtimeDir)
				if err != nil {
					t.Fatal(err)
				}
				a.S.Installed = true
				a.S.MaintenanceVersion = layout
				if err := a.Save(); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(a.P.Binary(), []byte("#!/bin/sh\nprintf '4.2.2\\n'\n"), 0700); err != nil {
					t.Fatal(err)
				}
				before, err := os.ReadFile(a.P.StateFile())
				if err != nil {
					t.Fatal(err)
				}
				stdin, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				r, w, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				oldIn, oldOut := os.Stdin, os.Stdout
				os.Stdin, os.Stdout = stdin, w
				defer func() { os.Stdin, os.Stdout = oldIn, oldOut; stdin.Close(); r.Close(); w.Close() }()
				args := []string{"--home", home, "--installer-dir", installer, "--runtime", runtimeDir, "update"}
				if mode == "preview" {
					args = append(args, "--dry-run")
				}
				runErr := run(context.Background(), args)
				w.Close()
				out, readErr := io.ReadAll(r)
				if runErr != nil || readErr != nil || (!strings.Contains(string(out), "更新") && !strings.Contains(string(out), "升级")) {
					t.Fatalf("update plan unavailable: %s %v %v", out, runErr, readErr)
				}
				after, err := os.ReadFile(a.P.StateFile())
				if err != nil || string(before) != string(after) {
					t.Fatalf("unapproved update changed state: %v", err)
				}
				if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
					t.Fatalf("unapproved update created archives: %v", err)
				}
				if layout == 2 {
					err := run(context.Background(), append(args, "--version", "0.153.4"))
					if err == nil || !strings.Contains(err.Error(), "先留空 Codex CLI 版本") {
						t.Fatalf("old layout allowed combined CLI update: %v", err)
					}
				}
			})
		}
	}
}

func TestOnlyDefaultInstallerStartupPreparesRecordedArchiveDirectory(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"status"}, {"doctor"}, {"logs"}, {"proxy-config", "show"}, {"backup", "list"}, {"data", "status"}, {"install", "--dry-run"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := t.TempDir()
			home, installer, runtimeDir := filepath.Join(root, "home"), filepath.Join(root, "bound-installer"), filepath.Join(root, "runtime")
			a, err := app.New(home, installer, runtimeDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Save(); err != nil {
				t.Fatal(err)
			}
			stdin, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			oldStdin := os.Stdin
			os.Stdin = stdin
			defer func() { os.Stdin = oldStdin; stdin.Close() }()
			// Cancel discovery to keep this routing test independent of software
			// installed on the test host. Preparation precedes the status scan.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			cli := []string{"--home", home, "--installer-dir", filepath.Join(root, "other-installer"), "--runtime", runtimeDir}
			_ = run(ctx, append(cli, args...))
			_, err = os.Stat(filepath.Join(installer, "installer-data"))
			if len(args) == 0 && err != nil {
				t.Fatalf("default installer startup did not recreate saved directory: %v", err)
			}
			if len(args) > 0 && !os.IsNotExist(err) {
				t.Fatalf("explicit command recreated disposable archive: %v", err)
			}
			for _, path := range []string{filepath.Join(root, "other-installer"), filepath.Join(runtimeDir, "maintenance")} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("startup created unrelated or missing necessary data: %s, %v", path, err)
				}
			}
		})
	}
}

func TestRemovedExtensionInstallerRejectsLegacyCommandsWithoutWrites(t *testing.T) {
	for _, args := range [][]string{
		{"extension", "install", "--yes"},
		{"migrate", "--yes"},
		{"cleanup-legacy-updater", "--yes"},
		{"install", "--extension-source", "marketplace", "--yes"},
		{"migrate", "--extension-source", "/old/plugin.vsix", "--yes"},
		{"extension", "install", "--source", "marketplace", "--yes"},
		{"extension", "install", "--code-server", "/existing/code-server", "--yes"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := t.TempDir()
			cli := []string{"--home", filepath.Join(root, "home"), "--installer-dir", filepath.Join(root, "installer"), "--runtime", filepath.Join(root, "runtime")}
			err := run(context.Background(), append(cli, args...))
			if err == nil || (!strings.Contains(err.Error(), "未知命令") && !strings.Contains(err.Error(), "未知选项")) {
				t.Fatalf("removed extension installer was not rejected: %v", err)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("unsupported command created files: %v %v", entries, err)
			}
		})
	}
}

func TestRemovedMigrationDependencyFlagRejected(t *testing.T) {
	for _, command := range []string{"install", "inspect", "component"} {
		t.Run(command, func(t *testing.T) {
			root := t.TempDir()
			args := []string{"--home", filepath.Join(root, "h"), "--installer-dir", filepath.Join(root, "i"), "--runtime", filepath.Join(root, "r"), command, "--migrate-codexapp", "--yes"}
			err := run(context.Background(), args)
			if err == nil || !strings.Contains(err.Error(), "未知选项") {
				t.Fatalf("migration flag ignored: %v", err)
			}
			files, err := os.ReadDir(root)
			if err != nil || len(files) != 0 {
				t.Fatalf("invalid command wrote files: %v %v", files, err)
			}
		})
	}
}

func TestAutoRestartDeploymentFlagCannotBeSilentlyIgnored(t *testing.T) {
	for _, command := range []string{"inspect", "status", "component", "update", "start", "stop", "serve", "proxy", "component-run", "autostart"} {
		t.Run(command, func(t *testing.T) {
			root := t.TempDir()
			args := []string{"--home", filepath.Join(root, "h"), "--installer-dir", filepath.Join(root, "i"), "--runtime", filepath.Join(root, "r"), command, "--no-auto-restart"}
			err := run(context.Background(), args)
			if err == nil || !strings.Contains(err.Error(), "仅用于 install") {
				t.Fatalf("deployment flag ignored: %v", err)
			}
			files, err := os.ReadDir(root)
			if err != nil || len(files) != 0 {
				t.Fatalf("invalid command wrote files: %v %v", files, err)
			}
		})
	}
}

func TestWaitIdleRejectsUnsafeOrMisplacedFlagsWithoutWrites(t *testing.T) {
	for _, args := range [][]string{
		{"update", "--wait-idle", "1m", "--force", "--yes"},
		{"update", "--wait-idle", "0", "--yes"},
		{"update", "--wait-idle", "-1h", "--yes"},
		{"update", "--wait-idle"},
		{"start", "--wait-idle", "1m", "--yes"},
		{"serve", "--wait-idle", "1m"},
		{"update", "--dry-run", "--yes"},
		{"record-socket-owner", "--dry-run", "--yes"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := t.TempDir()
			cli := []string{"--home", filepath.Join(root, "h"), "--installer-dir", filepath.Join(root, "i"), "--runtime", filepath.Join(root, "r")}
			if err := run(context.Background(), append(cli, args...)); err == nil {
				t.Fatal("unsafe arguments accepted")
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("invalid command wrote files: %v %v", entries, err)
			}
		})
	}
}

func TestExternalComponentFlagIsScopedToCodexAppMaintenance(t *testing.T) {
	for _, args := range [][]string{
		{"install", "--manage-external", "--yes"},
		{"update", "--manage-external", "--yes"},
		{"serve", "--manage-external"},
		{"proxy", "--manage-external"},
		{"component", "install", "codexapp", "--manage-external", "--yes"},
		{"component", "update", "node", "--manage-external", "--yes"},
		{"component", "uninstall", "node", "--manage-external", "--yes"},
		{"component", "configure", "codexapp", "--manage-external", "--yes"},
		{"component", "list", "--manage-external"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := t.TempDir()
			base := []string{"--home", filepath.Join(root, "home"), "--installer-dir", filepath.Join(root, "installer"), "--runtime", filepath.Join(root, "runtime")}
			err := run(context.Background(), append(base, args...))
			if err == nil || !strings.Contains(err.Error(), "仅用于 component update/uninstall codexapp") {
				t.Fatalf("external write authorization accepted outside its scope: %v", err)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("invalid command changed filesystem: %v %v", entries, err)
			}
		})
	}
}

func TestComponentCapabilitiesDoesNotInitializeRuntime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := run(context.Background(), []string{"component-capabilities"}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("capability query created installation files: %v %v", entries, err)
	}
}

func TestCodexProxyCapabilityDoesNotInitializeRuntime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := run(context.Background(), []string{"codex-proxy-capabilities"}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("proxy capability query wrote files: %v %v", entries, err)
	}
}

func TestCodexProxyFlagsRejectWrongScopeAndUnsafeInput(t *testing.T) {
	for _, args := range [][]string{
		{"serve", "--codex-proxy", "http://127.0.0.1:7890"},
		{"component", "install", "node", "--ide-settings", "/data/settings.json"},
		{"proxy-config", "show", "--codex-proxy", "http://127.0.0.1:7890"},
		{"proxy-config", "restore", "--ide-settings", "/data/settings.json"},
		{"install", "--ide-settings", "/data/settings.json"},
		{"install", "--codex-proxy", "http://proxy:7890\nOTHER=value"},
		{"install", "--codex-proxy", "socks5://proxy:7890"},
		{"proxy-config", "set", "--codex-proxy", ""},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := t.TempDir()
			base := []string{"--home", filepath.Join(root, "h"), "--installer-dir", filepath.Join(root, "i"), "--runtime", filepath.Join(root, "r")}
			if err := run(context.Background(), append(base, args...)); err == nil {
				t.Fatal("invalid proxy arguments were accepted")
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("invalid proxy flags changed filesystem: %v %v", entries, err)
			}
		})
	}
}

func TestCodexProxyPreviewAndUnconfirmedSetAreReadOnly(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "h")
	settings := filepath.Join(home, ".config/Code/User/settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0700); err != nil {
		t.Fatal(err)
	}
	original := "{ // user configuration\n \"editor.fontSize\": 16,\n}\n"
	if err := os.WriteFile(settings, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--home", home, "--installer-dir", filepath.Join(root, "i"), "--runtime", filepath.Join(root, "r"), "proxy-config", "set", "--codex-proxy", "http://127.0.0.1:7890", "--ide-settings", settings}
	if err := run(context.Background(), append(append([]string{}, base...), "--dry-run")); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = stdin
	defer func() { os.Stdin = oldStdin; stdin.Close() }()
	if err := run(context.Background(), base); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(settings)
	if string(data) != original {
		t.Fatal("preview or missing confirmation modified settings")
	}
	for _, path := range []string{filepath.Join(home, ".codex/.env"), filepath.Join(root, "r"), filepath.Join(root, "i")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("preview created %s", path)
		}
	}
}
