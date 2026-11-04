package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCodexAppNPMFixture(t *testing.T, prefix, version string) {
	t.Helper()
	write := func(rel, body string, mode os.FileMode) {
		t.Helper()
		if err := AtomicWrite(filepath.Join(prefix, rel), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", fmt.Sprintf(`{"name":"web-project","description":"keep metadata","dependencies":{"codexapp":%q}}`, version), 0600)
	write("package-lock.json", fmt.Sprintf(`{"lockfileVersion":3,"packages":{"":{"dependencies":{"codexapp":%q}},"node_modules/codexapp":{"version":%q}}}`, version, version), 0600)
	write("node_modules/codexapp/package.json", fmt.Sprintf(`{"name":"codexapp","version":%q,"bin":{"codexapp":"index.js"}}`, version), 0644)
	write("node_modules/codexapp/index.js", "#!/usr/bin/env node\n// "+version+"\n", 0755)
	if err := os.MkdirAll(filepath.Join(prefix, "node_modules", ".bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../codexapp/index.js", filepath.Join(prefix, "node_modules", ".bin", "codexapp")); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
}

func codexAppLifecycleFixture(t *testing.T, managed bool) (*App, string, *int) {
	t.Helper()
	a := componentTestApp(t)
	prefix := filepath.Join(a.P.Home, "apps", "codexapp")
	ownership := "reused"
	if managed {
		prefix = a.componentRoot("codexapp")
		ownership = "managed"
	}
	writeCodexAppNPMFixture(t, prefix, "0.1.90")
	node := filepath.Join(a.P.Home, "node", "bin", "node")
	for _, path := range []string{node, filepath.Join(filepath.Dir(node), "npm")} {
		if err := AtomicWrite(path, []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(prefix, "node_modules", ".bin", "codexapp")
	if managed {
		entry = prefix
	}
	a.S.Components["codexapp"] = &Component{Name: "codexapp", Path: entry, Version: "0.1.90", Ownership: ownership, Status: "installed", Options: map[string]string{"node": node, "port": "8214", "managed_runtime": "true"}}
	if err := AtomicWrite(filepath.Join(a.codexappRuntime(a.S.Components["codexapp"]), "password"), []byte("fixture-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.EnsureData(); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	queries := new(int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*queries++
		v := strings.TrimPrefix(r.URL.Path, "/codexapp/")
		if v == "latest" {
			v = "0.1.91"
		}
		fmt.Fprintf(w, `{"name":"codexapp","version":%q}`, v)
	}))
	t.Cleanup(server.Close)
	a.Network = DefaultNetworkOptions()
	a.Network.UseMirrors = true
	a.Network.NPMRegistry = server.URL
	a.Network.ProxyMode = "none"
	a.RunCommand = func(_ context.Context, name string, args, env []string) ([]byte, error) {
		if filepath.Base(name) == "npm" {
			if testEnv(env, "HOME") == a.P.Home || !Within(a.P.Data, testEnv(env, "HOME")) {
				t.Fatal("npm HOME was not isolated")
			}
			if testEnv(env, "npm_config_registry") != server.URL || !Within(a.P.Data, testEnv(env, "npm_config_cache")) {
				t.Fatal("npm registry/cache escaped selected maintenance paths")
			}
			stage := ""
			for i, arg := range args {
				if arg == "--prefix" {
					stage = args[i+1]
				}
			}
			version := strings.TrimPrefix(args[len(args)-1], "codexapp@")
			writeCodexAppNPMFixture(t, stage, version)
			return nil, nil
		}
		if name == node {
			if len(args) == 1 && args[0] == "--version" {
				return []byte("v24.11.0"), nil
			}
			if len(args) == 2 && args[1] == "--help" {
				return []byte("--port --password --no-login --no-tunnel --no-open"), nil
			}
		}
		return nil, fmt.Errorf("unexpected command: %s %v", name, args)
	}
	return a, prefix, queries
}

func TestCodexAppPlanOfflineAndExternalConsent(t *testing.T) {
	a, prefix, queries := codexAppLifecycleFixture(t, false)
	before, _ := codexAppTreeHash(prefix)
	if _, err := a.CodexAppOperationPlan(context.Background(), "update", ComponentOptions{}); err == nil {
		t.Fatal("external update needs separate consent")
	}
	plan, err := a.CodexAppOperationPlan(context.Background(), "update", ComponentOptions{ManageExternal: true})
	if err != nil || !strings.Contains(plan, "执行时查询") {
		t.Fatalf("offline plan: %s %v", plan, err)
	}
	if err = a.ManagedComponent(context.Background(), "update", "codexapp", ComponentOptions{ManageExternal: true, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if *queries != 0 {
		t.Fatal("dry run contacted registry")
	}
	if err = a.ManagedComponent(context.Background(), "update", "codexapp", ComponentOptions{ManageExternal: true}); err == nil {
		t.Fatal("missing mutation confirmation accepted")
	}
	after, _ := codexAppTreeHash(prefix)
	if before != after || a.hasPending() {
		t.Fatal("preview changed package or transaction")
	}
}

func TestCodexAppUpdateStoppedPreservesBridgeAndCleansTransactions(t *testing.T) {
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprint(managed), func(t *testing.T) {
			a, prefix, _ := codexAppLifecycleFixture(t, managed)
			c := a.S.Components["codexapp"]
			password := filepath.Join(a.codexappRuntime(c), "password")
			before, _ := os.ReadFile(password)
			node := c.Options["node"]
			if err := a.ManagedComponent(context.Background(), "update", "codexapp", ComponentOptions{ManageExternal: !managed, Yes: true}); err != nil {
				t.Fatal(err)
			}
			c = a.S.Components["codexapp"]
			if version, _ := a.codexAppCurrentVersion(c); version != "0.1.91" || c.Version != version {
				t.Fatal("installed package/version diverged")
			}
			after, _ := os.ReadFile(password)
			if string(before) != string(after) || c.Options["node"] != node || c.Options["port"] != "8214" {
				t.Fatal("runtime configuration changed")
			}
			if a.hasPending() {
				t.Fatal("successful update left transaction")
			}
			for _, glob := range []string{filepath.Join(a.P.Data, "tmp", "codexapp-update-*"), filepath.Join(a.maintenanceRoot(), "transactions", "codexapp-*"), filepath.Join(prefix, ".codex-bg-*")} {
				if paths, _ := filepath.Glob(glob); len(paths) != 0 {
					t.Fatalf("temporary package leftovers %v", paths)
				}
			}
		})
	}
}

func TestCodexAppSameVersionReadsActualPackage(t *testing.T) {
	a, _, _ := codexAppLifecycleFixture(t, false)
	a.S.Components["codexapp"].Version = "0.0.1"
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) {
		t.Fatal("same version launched subprocess")
		return nil, nil
	}
	if err := a.ManagedComponent(context.Background(), "update", "codexapp", ComponentOptions{Version: "0.1.90", ManageExternal: true, Yes: true}); err != nil {
		t.Fatal(err)
	}
	if a.S.Components["codexapp"].Version != "0.1.90" || a.hasPending() {
		t.Fatal("actual version not refreshed")
	}
}

func TestCodexAppPreparationFailureDoesNotStopAndCleans(t *testing.T) {
	a, prefix, _ := codexAppLifecycleFixture(t, false)
	before, _ := codexAppTreeHash(prefix)
	run := a.RunCommand
	a.RunCommand = func(ctx context.Context, name string, args, env []string) ([]byte, error) {
		if filepath.Base(name) == "npm" {
			return nil, errors.New("download failed")
		}
		return run(ctx, name, args, env)
	}
	if err := a.ManagedComponent(context.Background(), "update", "codexapp", ComponentOptions{ManageExternal: true, Yes: true}); err == nil {
		t.Fatal("failed download accepted")
	}
	after, _ := codexAppTreeHash(prefix)
	if before != after || a.hasPending() {
		t.Fatal("preparation failure changed live package or left transaction")
	}
	if paths, _ := filepath.Glob(filepath.Join(a.P.Data, "tmp", "codexapp-update-*")); len(paths) != 0 {
		t.Fatal("candidate temp left behind")
	}
}

func TestCodexAppDedicatedPrefixRejectsSharedAndUnknownResources(t *testing.T) {
	for _, kind := range []string{"mixed", "global", "untracked", "outside-link", "root-symlink"} {
		t.Run(kind, func(t *testing.T) {
			a, prefix, _ := codexAppLifecycleFixture(t, false)
			c := a.S.Components["codexapp"]
			switch kind {
			case "mixed":
				_ = AtomicWrite(filepath.Join(prefix, "package.json"), []byte(`{"dependencies":{"codexapp":"0.1.90","other":"1.0.0"}}`), 0600)
			case "global":
				c.Path = filepath.Join(prefix, "bin", "codexapp")
			case "untracked":
				_ = os.Mkdir(filepath.Join(prefix, "node_modules", "private-project"), 0700)
			case "outside-link":
				_ = os.Symlink(a.P.Home, filepath.Join(prefix, "node_modules", "codexapp", "outside"))
			case "root-symlink":
				alias := prefix + "-link"
				_ = os.Symlink(prefix, alias)
				c.Path = filepath.Join(alias, "node_modules", ".bin", "codexapp")
			}
			if _, err := a.codexAppPrefix(c); err == nil {
				t.Fatal("unsafe prefix accepted")
			}
		})
	}
}

func TestCodexAppUninstallKeepsExternalUserFilesAndNode(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(fmt.Sprint(remove), func(t *testing.T) {
			a, prefix, _ := codexAppLifecycleFixture(t, false)
			node := a.S.Components["codexapp"].Options["node"]
			userFile := filepath.Join(prefix, "sync-codex-auth.mjs")
			if err := os.WriteFile(userFile, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := a.ManagedComponent(context.Background(), "uninstall", "codexapp", ComponentOptions{ManageExternal: remove, Yes: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(userFile); err != nil {
				t.Fatal("external user file removed")
			}
			if _, err := os.Stat(node); err != nil {
				t.Fatal("Node removed")
			}
			_, err := os.Stat(filepath.Join(prefix, "node_modules"))
			if remove != os.IsNotExist(err) {
				t.Fatalf("external npm removal did not match opt-in: %v", err)
			}
			if remove {
				var pkg map[string]any
				if err = readCodexAppJSON(filepath.Join(prefix, "package.json"), &pkg); err != nil || pkg["description"] != "keep metadata" || pkg["dependencies"] != nil {
					t.Fatal("external package metadata damaged")
				}
			}
			if a.S.Components["codexapp"] != nil || a.hasPending() {
				t.Fatal("uninstall incomplete")
			}
		})
	}
}

func TestCodexAppUninstallProtectsNewRuntimeDataAndCleansPartialInstall(t *testing.T) {
	a, _, _ := codexAppLifecycleFixture(t, true)
	root := a.componentRoot("codexapp")
	user := filepath.Join(root, "user-project.txt")
	_ = os.WriteFile(user, []byte("private"), 0600)
	if err := a.ManagedComponent(context.Background(), "uninstall", "codexapp", ComponentOptions{Yes: true}); err == nil {
		t.Fatal("user runtime data deleted")
	}
	_ = os.Remove(user)
	_ = os.Remove(filepath.Join(root, "package-lock.json"))
	_ = os.RemoveAll(filepath.Join(root, "node_modules"))
	a.S.Components["codexapp"].Status = "failed"
	a.S.Backend = "systemd"
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if err := a.ManagedComponent(context.Background(), "uninstall", "codexapp", ComponentOptions{Yes: true}); err != nil {
		t.Fatalf("failed install cannot be cleaned: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("failed component runtime left behind")
	}
}

func TestCodexAppRecoverRenameInterruptionKeepsCore(t *testing.T) {
	for _, at := range []string{"before-move", "after-retire", "after-new", "external-change"} {
		t.Run(at, func(t *testing.T) {
			a, prefix, _ := codexAppLifecycleFixture(t, false)
			before, _ := codexAppTreeHash(prefix)
			tx, err := a.beginCodexAppTransaction("update", prefix, false, false)
			if err != nil {
				t.Fatal(err)
			}
			candidate := filepath.Join(t.TempDir(), "candidate")
			writeCodexAppNPMFixture(t, candidate, "0.1.91")
			if err = a.addCodexAppTxEntry(tx, filepath.Join(prefix, "node_modules"), filepath.Join(candidate, "node_modules")); err != nil {
				t.Fatal(err)
			}
			tx.Stage = "switching"
			if err = a.saveTx(tx); err != nil {
				t.Fatal(err)
			}
			r := tx.CodexApp.Entries[0]
			if at == "after-retire" || at == "after-new" {
				if err = os.Rename(r.Path, r.Retired); err != nil {
					t.Fatal(err)
				}
			}
			if at == "after-new" {
				if err = copyCodexAppPath(r.New, r.Path); err != nil {
					t.Fatal(err)
				}
			}
			if at == "external-change" {
				_ = os.WriteFile(filepath.Join(r.Path, "user-file"), []byte("preserve"), 0600)
			}
			controlBefore, _ := a.readRuntimeControl()
			if err = a.Recover(context.Background()); at == "external-change" {
				if err == nil || !a.hasPending() {
					t.Fatal("recovery overwrote external changes")
				}
				return
			} else if err != nil {
				t.Fatal(err)
			}
			controlAfter, _ := a.readRuntimeControl()
			b1, _ := json.Marshal(controlBefore)
			b2, _ := json.Marshal(controlAfter)
			if string(b1) != string(b2) {
				t.Fatal("component recovery changed core intent")
			}
			after, _ := codexAppTreeHash(prefix)
			if before != after || a.hasPending() {
				t.Fatal("interrupted update not completely restored")
			}
		})
	}
}

func TestCodexAppPendingDoesNotBlockCoreButBlocksWeb(t *testing.T) {
	a, prefix, _ := codexAppLifecycleFixture(t, false)
	tx, err := a.beginCodexAppTransaction("update", prefix, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.pendingBlocksCoreStart() {
		t.Fatal("Web transaction blocked core startup")
	}
	if !a.codexAppMaintenancePending() {
		t.Fatal("Web transaction did not block automatic Web startup")
	}
	if err = a.checkCodexAppStartupMaintenance(); err == nil {
		t.Fatal("Web started during incomplete package work")
	}
	tx.Stage = "verifying"
	_ = a.saveTx(tx)
	if err = a.checkCodexAppStartupMaintenance(); err != nil {
		t.Fatal("verified package cannot be started")
	}
	tx.CodexApp = nil
	if err = a.saveTx(tx); err == nil {
		t.Fatal("invalid transaction was accepted for persistence")
	}
	if a.pendingBlocksCoreStart() {
		t.Fatal("rejected malformed transaction changed the prior Web-only gate")
	}
	tx.Action = "update"
	_ = a.saveTx(tx)
	if a.codexAppMaintenancePending() {
		t.Fatal("core update blocked restarting unchanged CodexApp")
	}
}

func TestCodexAppSystemdStopPreservesEnablementAndUpdateRestoresOnFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			a, prefix, _ := codexAppLifecycleFixture(t, false)
			a.S.Backend = "systemd"
			c := a.S.Components["codexapp"]
			unit := filepath.Join(a.P.Home, ".config", "systemd", "user", "codex-bg-codexapp.service")
			body := []byte(a.codexappUnit())
			_ = AtomicWrite(unit, body, 0600)
			c.Files = []ManagedFile{{Path: unit, Hash: componentHash(body), Kind: "codexapp"}}
			_ = a.Save()
			run := a.RunCommand
			stopped, started := 0, 0
			enabled := true
			a.RunCommand = func(ctx context.Context, name string, args, env []string) ([]byte, error) {
				if name != "systemctl" {
					return run(ctx, name, args, env)
				}
				if strings.Contains(strings.Join(args, " "), " codex-bg.service") {
					t.Fatal("component lifecycle touched core systemd unit")
				}
				switch args[1] {
				case "is-active":
					return []byte("active"), nil
				case "is-enabled":
					return []byte("enabled"), nil
				case "stop":
					stopped++
				case "start":
					started++
					if fail && started == 1 {
						return nil, errors.New("new Web failed")
					}
				case "disable":
					enabled = false
				case "enable":
					enabled = true
				case "daemon-reload":
				default:
					t.Fatalf("unexpected systemd command: %v", args)
				}
				return nil, nil
			}
			err := a.ManagedComponent(context.Background(), "update", "codexapp", ComponentOptions{ManageExternal: true, Yes: true})
			if (err != nil) != fail {
				t.Fatalf("update result: %v", err)
			}
			if !enabled || stopped < 1 || started < 1 {
				t.Fatal("service enablement/running state not preserved")
			}
			version, _ := a.codexAppCurrentVersion(a.S.Components["codexapp"])
			expected := "0.1.91"
			if fail {
				expected = "0.1.90"
			}
			if version != expected {
				t.Fatal("failed update not restored")
			}
			if paths, _ := filepath.Glob(filepath.Join(prefix, ".codex-bg-*")); len(paths) != 0 {
				t.Fatal("retired trees not cleaned")
			}
		})
	}
}
