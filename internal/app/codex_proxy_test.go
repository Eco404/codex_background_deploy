package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func proxyTestApp(t *testing.T) (*App, CodexProxyOptions) {
	t.Helper()
	a := engineApp(t)
	a.S.Installed = true
	a.S.SelectedRoots = []string{filepath.Join(a.P.Home, ".vscode-server/extensions")}
	a.RunCommand = func(_ context.Context, name string, args, env []string) ([]byte, error) {
		if name == a.P.Binary() && len(args) == 1 && args[0] == "codex-proxy-capabilities" {
			return []byte("codex-proxy-v2\n"), nil
		}
		return nil, errors.New("unexpected command; proxy must not restart core")
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	return a, CodexProxyOptions{URL: "http://proxy.example:7890", Yes: true}
}
func TestCodexProxyTargetsOnlySelectedIDEs(t *testing.T) {
	a := engineApp(t)
	for _, tc := range []struct{ root, path string }{
		{".local/share/code-server/extensions", ".local/share/code-server/User/settings.json"},
		{".vscode-server/extensions", ".vscode-server/data/Machine/settings.json"},
		{".vscode-server-insiders/extensions", ".vscode-server-insiders/data/Machine/settings.json"},
		{".vscode/extensions", ".config/Code/User/settings.json"},
		{".vscode-insiders/extensions", ".config/Code - Insiders/User/settings.json"},
		{".vscode-oss/extensions", ".config/Code - OSS/User/settings.json"},
		{".vscode-codium/extensions", ".config/VSCodium/User/settings.json"},
	} {
		got := a.CodexProxyTargets([]string{filepath.Join(a.P.Home, tc.root)})
		if len(got) != 1 || got[0].Path != filepath.Join(a.P.Home, tc.path) {
			t.Fatalf("%s: %#v", tc.root, got)
		}
	}
	got := a.CodexProxyTargets([]string{"/custom/extensions"})
	if got[0].Path != "" || got[0].Reason == "" {
		t.Fatalf("guessed custom root: %#v", got)
	}
	if _, err := a.PlanCodexProxy(CodexProxyOptions{URL: "http://localhost:7890"}, []string{"/custom/extensions"}); err == nil {
		t.Fatal("custom root silently resolved")
	}
	if _, err := a.PlanCodexProxy(CodexProxyOptions{URL: "http://localhost:7890", SettingsPaths: []string{filepath.Join(a.P.Home, "custom/settings.json")}}, []string{"/custom/extensions"}); err != nil {
		t.Fatal(err)
	}
}
func TestCodexProxyURLAndSummaryRedactCredentials(t *testing.T) {
	for _, raw := range []string{"socks5://localhost:1", "http://host:99999", "http://host/path", "http://host\nEVIL=1", "http://name:pa'ss@host:1", "http://host?password=bad"} {
		if ValidateCodexProxyURL(raw) == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	a := engineApp(t)
	p, err := a.PlanCodexProxy(CodexProxyOptions{URL: "http://alice:s%40cret@proxy.example:7890", SettingsPaths: []string{filepath.Join(a.P.Home, "IDE/settings.json")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.Summary(), "alice") || strings.Contains(p.Summary(), "s%40cret") || !strings.Contains(p.Summary(), "***") {
		t.Fatal("credentials leaked")
	}
}
func TestCodexProxyJSONCPreservesCommentsAndOtherSettings(t *testing.T) {
	for _, original := range []string{
		"{\n// head\n\"editor.fontSize\": 14 // keep, comment\n}\n",
		"{\"editor.fontSize\":14/*,comment*/}\n",
		"{\"editor.fontSize\":14, // keep, trailing\n}\n",
		"{/*empty,comment*/}\n",
		"{\"http.proxy\": \"http://old:1\", /* middle */ \"keep\":true,}\n",
	} {
		desired, _ := proxyDesired(nil, "settings", "http://localhost:7890")
		old, err := proxyFields([]byte(original), "settings", desired)
		if err != nil {
			t.Fatal(err)
		}
		after, err := proxyPatch([]byte(original), "settings", desired)
		if err != nil {
			t.Fatalf("patch %q: %v", original, err)
		}
		current, err := proxyFields(after, "settings", desired)
		if err != nil || proxyVerifyFields(current, desired) != nil {
			t.Fatalf("fields invalid %s", after)
		}
		restored, err := proxyPatch(after, "settings", old)
		if err != nil {
			t.Fatalf("restore %s: %v", after, err)
		}
		if strings.Contains(original, "keep, comment") && !bytes.Contains(restored, []byte("keep, comment")) {
			t.Fatalf("comment lost: %s", restored)
		}
		if strings.Contains(original, "middle") && !bytes.Contains(restored, []byte("middle")) {
			t.Fatalf("comment lost: %s", restored)
		}
		clean, _ := cleanJSONC(restored)
		originalClean, _ := cleanJSONC([]byte(original))
		var x, y map[string]any
		json.Unmarshal(clean, &x)
		json.Unmarshal(originalClean, &y)
		xb, _ := json.Marshal(x)
		yb, _ := json.Marshal(y)
		if !bytes.Equal(xb, yb) {
			t.Fatalf("restore mismatch %s / %s", restored, original)
		}
	}
}
func TestCodexProxyEnvPreservesSettingsAndMergesBypass(t *testing.T) {
	original := []byte("# authentication stays\nOPENAI_API_KEY='private'\nexport HTTP_PROXY=http://old:1 # old proxy\nNO_PROXY=internal,.example\nno_proxy=service,internal\n")
	desired, err := proxyDesired(original, "env", "http://localhost:7890")
	if err != nil {
		t.Fatal(err)
	}
	old, err := proxyFields(original, "env", desired)
	if err != nil {
		t.Fatal(err)
	}
	after, err := proxyPatch(original, "env", desired)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(after, []byte("OPENAI_API_KEY='private'")) || !bytes.Contains(after, []byte("internal,.example,service,localhost,127.0.0.1,::1")) {
		t.Fatalf("unexpected env %s", after)
	}
	restored, err := proxyPatch(after, "env", old)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, original) {
		t.Fatalf("restore mismatch %q", restored)
	}
	for _, raw := range []string{"HTTP_PROXY=http://one\nHTTP_PROXY=http://two\n", "HTTP_PROXY='first\nsecond'\n"} {
		if _, err := proxyDesired([]byte(raw), "env", "http://localhost:1"); err == nil {
			t.Fatalf("accepted ambiguous env %q", raw)
		}
	}
}
func TestCodexProxyDryRunConfirmationAndRecoveryMaterials(t *testing.T) {
	a, opt := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	settings := a.CodexProxyTargets(a.S.SelectedRoots)[0].Path
	engineFile(t, env, "KEEP=1\n")
	engineFile(t, settings, "{// comment\n\"editor.fontSize\":14\n}\n")
	opt.DryRun = true
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	if a.S.CodexProxy != nil || engineRead(t, env) != "KEEP=1\n" {
		t.Fatal("dry run wrote")
	}
	opt.DryRun = false
	opt.Yes = false
	if err := a.ConfigureCodexProxy(context.Background(), opt); err == nil {
		t.Fatal("no confirmation accepted")
	}
	opt.Yes = true
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	if len(a.S.Files) != 0 {
		t.Fatal("user config incorrectly registered for deletion")
	}
	for _, f := range a.S.CodexProxy.Files {
		b, err := a.ReadBackup(f.BackupID)
		if err != nil || !Within(a.maintenanceRoot(), b.DataPath) || !a.backupReferenced(b) {
			t.Fatalf("backup not in installer storage: %#v %v", b, err)
		}
	}
	// Other user settings added after deployment must survive restoration.
	b := engineRead(t, settings)
	b = strings.Replace(b, "\"editor.fontSize\":14", "\"editor.fontSize\":20, \"workbench.colorTheme\":\"dark\"", 1)
	engineFile(t, settings, b)
	engineFile(t, env, engineRead(t, env)+"LATER=2\n")
	if err := a.RestoreCodexProxy(context.Background(), true, false); err != nil {
		t.Fatal(err)
	}
	if got := engineRead(t, env); got != "KEEP=1\nLATER=2\n" {
		t.Fatalf("env restore: %q", got)
	}
	got := engineRead(t, settings)
	if strings.Contains(got, "http.proxy") || !strings.Contains(got, "dark") || !strings.Contains(got, "20") || !strings.Contains(got, "// comment") {
		t.Fatalf("settings restore: %s", got)
	}
	if a.S.CodexProxy != nil || a.hasPending() {
		t.Fatal("restore incomplete")
	}
}
func TestCodexProxyExternalChangesAndMissingOriginalBlockRestore(t *testing.T) {
	a, opt := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	engineFile(t, env, "KEEP=1\n")
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	original := engineRead(t, env)
	engineFile(t, env, strings.Replace(original, "HTTP_PROXY='http://proxy.example:7890'", "HTTP_PROXY='http://outside:9'", 1))
	if err := a.RestoreCodexProxy(context.Background(), true, false); err == nil {
		t.Fatal("overwrote external proxy change")
	}
	engineFile(t, env, original)
	id := a.S.CodexProxy.Files[0].BackupID
	if err := a.DeleteBackup(id, true); err != nil {
		t.Fatal(err)
	}
	if err := a.RestoreCodexProxy(context.Background(), true, false); err == nil {
		t.Fatal("missing original ignored")
	}
}
func TestCodexProxyInterruptedOperationRestoresWithoutRuntimeCommands(t *testing.T) {
	a, opt := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	engineFile(t, env, "KEEP=1\n")
	control, err := a.readRuntimeControl()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(control)
	p, err := a.PlanCodexProxy(opt, a.S.SelectedRoots)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := a.begin("codex-proxy-configure")
	if err != nil {
		t.Fatal(err)
	}
	p.edits = p.edits[:1]
	if err = a.applyCodexProxy(tx, p); err != nil {
		t.Fatal(err)
	}
	// This represents SIGKILL after the first persisted file mutation.
	if err = a.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := engineRead(t, env); got != "KEEP=1\n" {
		t.Fatalf("not recovered %q", got)
	}
	control, err = a.readRuntimeControl()
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(control)
	if !bytes.Equal(before, after) || a.S.CodexProxy != nil || a.hasPending() {
		t.Fatal("proxy recovery changed runtime or left state")
	}
}
func TestCodexProxyCreatesThenRemovesOnlyEmptyFiles(t *testing.T) {
	a, opt := proxyTestApp(t)
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	paths := []string{}
	for _, f := range a.S.CodexProxy.Files {
		paths = append(paths, f.Path)
	}
	if err := a.RestoreCodexProxy(context.Background(), true, false); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("created empty file retained %s", p)
		}
	}
}
func TestCodexProxyEnvironmentUsesLatestDiskStateAndOverridesInheritance(t *testing.T) {
	a, opt := proxyTestApp(t)
	old := a.S
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	a.S = old // A supervisor may still have its pre-configuration in-memory snapshot.
	got, err := a.CodexProxyEnvironment([]string{"HTTP_PROXY=http://old:1", "OTHER=value"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasString(got, "HTTP_PROXY="+opt.URL) || !hasString(got, "OTHER=value") || hasString(got, "HTTP_PROXY=http://old:1") {
		t.Fatalf("wrong env %#v", got)
	}
}
func TestCodexProxyCapabilityRefusesOldManagerBeforeMutation(t *testing.T) {
	for _, capability := range []string{"4.1.0", "codex-proxy-v1"} {
		t.Run(capability, func(t *testing.T) {
			a, opt := proxyTestApp(t)
			a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) { return []byte(capability), nil }
			if err := a.ConfigureCodexProxy(context.Background(), opt); err == nil || !strings.Contains(err.Error(), "更新核心") {
				t.Fatalf("guard missing %v", err)
			}
			if a.S.CodexProxy != nil || a.hasPending() {
				t.Fatal("old manager guard mutated")
			}
		})
	}
}

func TestCodexProxyInstallFailureRestoresBothFiles(t *testing.T) {
	a := engineApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	settings := filepath.Join(a.P.Home, ".vscode-server/data/Machine/settings.json")
	engineFile(t, env, "KEEP=1\n")
	engineFile(t, settings, "{\"keep\":true}\n")
	cli := filepath.Join(a.P.Home, "cli")
	engineFile(t, cli, "original native cli")
	observedBeforeStart := false
	a.RunCommand = func(_ context.Context, name string, args, envs []string) ([]byte, error) {
		if name == cli && len(args) == 1 && args[0] == "--version" {
			return []byte("codex-cli 1.0.0"), nil
		}
		if name == cli && len(args) == 2 {
			return []byte("app-server --listen unix://"), nil
		}
		if name == "systemctl" {
			if len(args) > 1 && args[1] == "start" {
				observedBeforeStart = strings.Contains(engineRead(t, env), "HTTP_PROXY") && strings.Contains(engineRead(t, settings), "http.proxy")
				return nil, errors.New("simulated service start failure")
			}
			return nil, nil
		}
		return nil, errors.New("unexpected external command")
	}
	opt := InstallOptions{Backend: "systemd", CodexPath: cli, Roots: []string{filepath.Join(a.P.Home, ".vscode-server/extensions")}, Yes: true, CodexProxy: &CodexProxyOptions{URL: "http://localhost:7890"}}
	if err := a.installCore(context.Background(), opt); err == nil || !strings.Contains(err.Error(), "simulated service") {
		t.Fatalf("expected service failure %v", err)
	}
	if !observedBeforeStart {
		t.Fatal("proxy files were not applied before service start")
	}
	if got := engineRead(t, env); got != "KEEP=1\n" {
		t.Fatalf("env not rolled back %q", got)
	}
	if got := engineRead(t, settings); got != "{\"keep\":true}\n" {
		t.Fatalf("settings not rolled back %q", got)
	}
	if a.S.Installed || a.S.CodexProxy != nil || a.hasPending() {
		t.Fatal("failed install left proxy state")
	}
}
func TestCodexProxyUninstallRestoresFieldsBeforeStoppingCore(t *testing.T) {
	a, opt := proxyTestApp(t)
	a.S.Backend = "systemd"
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(a.S.CodexHome, ".env")
	engineFile(t, env, "KEEP=1\n")
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	stopped := false
	a.RunCommand = func(_ context.Context, name string, args, envs []string) ([]byte, error) {
		if name == "systemctl" {
			if len(args) > 1 && args[1] == "stop" {
				stopped = true
				if engineRead(t, env) != "KEEP=1\n" {
					t.Fatal("core stopped before proxy restore")
				}
			}
			return nil, nil
		}
		return nil, errors.New("unexpected command")
	}
	if err := a.Uninstall(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if !stopped || a.S.CodexProxy != nil || engineRead(t, env) != "KEEP=1\n" {
		t.Fatal("uninstall incomplete")
	}
}
func TestCodexProxyJSONCDuplicateKeysFailBeforeAnyWrite(t *testing.T) {
	a, opt := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	engineFile(t, env, "KEEP=1\n")
	settings := a.CodexProxyTargets(a.S.SelectedRoots)[0].Path
	engineFile(t, settings, "{\"http.proxy\":\"one\",\"http.proxy\":\"two\"}\n")
	if err := a.ConfigureCodexProxy(context.Background(), opt); err == nil {
		t.Fatal("duplicate keys accepted")
	}
	if engineRead(t, env) != "KEEP=1\n" || a.hasPending() {
		t.Fatal("invalid settings left partial proxy")
	}
}
func TestCodexProxyUpdatePreservesOriginalAndRefusesCoreDowngrade(t *testing.T) {
	a, opt := proxyTestApp(t)
	env := filepath.Join(a.S.CodexHome, ".env")
	engineFile(t, env, "HTTPS_PROXY=http://before:7\n")
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	originalBackup := a.S.CodexProxy.Files[0].BackupID
	opt.URL = "https://new.example:7891"
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	if a.S.CodexProxy.Files[0].BackupID != originalBackup {
		t.Fatal("update discarded original recovery")
	}
	if err := a.Rollback(context.Background(), "abcdef", true); err == nil || !strings.Contains(err.Error(), "proxy-config restore") {
		t.Fatalf("unsafe downgrade permitted %v", err)
	}
	if err := a.RestoreCodexProxy(context.Background(), true, false); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, env) != "HTTPS_PROXY=http://before:7\n" {
		t.Fatal("update restore not original")
	}
}

func TestCodexProxyEnvSkipsUnrelatedMultilineValues(t *testing.T) {
	raw := []byte("NOTE='first\nHTTP_PROXY=not_a_proxy\nlast'\nKEEP=1\n")
	desired, err := proxyDesired(raw, "env", "http://localhost:7890")
	if err != nil {
		t.Fatal(err)
	}
	patched, err := proxyPatch(raw, "env", desired)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(patched, raw) {
		t.Fatal("unrelated multiline setting altered")
	}
	fields, err := parseProxyEnv(patched)
	if err != nil {
		t.Fatal(err)
	}
	if fields["HTTP_PROXY"].value != "http://localhost:7890" {
		t.Fatal("multiline assignment confused parser")
	}
}

func TestCodexProxyEnvironmentClearsStaleSelectionAfterRestore(t *testing.T) {
	a, opt := proxyTestApp(t)
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	stale := a.S
	if err := a.RestoreCodexProxy(context.Background(), true, false); err != nil {
		t.Fatal(err)
	}
	raw := engineRead(t, a.P.StateFile())
	if strings.Contains(raw, "codex_proxy") {
		t.Fatal("fixture must omit the optional state field")
	}
	a.S = stale
	base := []string{"HTTP_PROXY=http://inherited:1", "OTHER=untouched"}
	got, err := a.CodexProxyEnvironment(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "\n") != strings.Join(base, "\n") {
		t.Fatalf("stale proxy selection reused: %#v", got)
	}
	if a.S.CodexProxy == nil {
		t.Fatal("read-only environment lookup mutated supervisor snapshot")
	}
}
func TestCodexProxyRollbackRechecksSelectionAfterLockReload(t *testing.T) {
	a, opt := proxyTestApp(t)
	if err := a.ConfigureCodexProxy(context.Background(), opt); err != nil {
		t.Fatal(err)
	}
	tx := Transaction{ID: "abcdef", Action: "update", Previous: a.S}
	raw, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}
	engineFile(t, filepath.Join(a.P.Data, "history", "abcdef.json"), string(raw))
	a.S.CodexProxy = nil // Deployment completed in another process after this snapshot.
	if err := a.Rollback(context.Background(), "abcdef", true); err == nil || !strings.Contains(err.Error(), "proxy-config restore") {
		t.Fatalf("rollback ignored freshly reloaded proxy state: %v", err)
	}
	if a.hasPending() {
		t.Fatal("blocked rollback created a maintenance transaction")
	}
}
func TestCodexProxyEnvironmentBlocksUnknownOrPartialTransactions(t *testing.T) {
	for _, raw := range []string{"{", "null", "{}", `{"Action":"codex-proxy-configure"}`} {
		t.Run(raw, func(t *testing.T) {
			a, _ := proxyTestApp(t)
			engineFile(t, filepath.Join(a.maintenanceRoot(), "transactions", "active.json"), raw)
			if _, err := a.CodexProxyEnvironment([]string{"OTHER=value"}); err == nil {
				t.Fatal("uncertain transaction allowed a new child")
			}
		})
	}
	t.Run("unreadable record", func(t *testing.T) {
		a, _ := proxyTestApp(t)
		if err := os.MkdirAll(filepath.Join(a.maintenanceRoot(), "transactions", "active.json"), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := a.CodexProxyEnvironment(nil); err == nil {
			t.Fatal("unreadable transaction treated as absent")
		}
	})
	t.Run("ordinary installation", func(t *testing.T) {
		a, _ := proxyTestApp(t)
		engineFile(t, filepath.Join(a.maintenanceRoot(), "transactions", "active.json"), `{"ID":"abcdef","Action":"install"}`)
		if _, err := a.CodexProxyEnvironment([]string{"OTHER=value"}); err != nil {
			t.Fatal(err)
		}
	})
}
