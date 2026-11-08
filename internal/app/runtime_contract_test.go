package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const contractHelp = "--listen unix://socket --config --code-mode-host --analytics-default-enabled"

func TestRuntimeLaunchContractPreservesConfig(t *testing.T) {
	for _, test := range []struct {
		name, config string
		value        *bool
		source       string
	}{
		{"absent", "", nil, "default"},
		{"table", "[features]\ncode_mode_host=false\n", boolPointer(false), "config"},
		{"dotted", "features.code_mode_host = true\n", boolPointer(true), "config"},
		{"quoted", "[features]\n\"code_mode_host\" = false\n", boolPointer(false), "config"},
		{"inline", "features = { code_mode_host = false }\n", boolPointer(false), "config"},
		{"profile", "profile = 'work'\n[features]\ncode_mode_host=true\n[profiles.work.features]\ncode_mode_host=false\n", boolPointer(false), "config"},
		{"bad config", "features = [", nil, "config_unknown"},
		{"invalid feature", "[features]\ncode_mode_host='false'", nil, "config_unknown"},
		{"missing profile", "profile='work'", nil, "config_unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(test.config), 0600); err != nil {
				t.Fatal(err)
			}
			value, source := runtimeCodeModeConfig([]string{path})
			if !reflect.DeepEqual(value, test.value) || source != test.source {
				t.Fatalf("value=%v source=%s", value, source)
			}
		})
	}
}

func boolPointer(value bool) *bool { return &value }

func TestRuntimeLaunchContractMergesSelectedProfile(t *testing.T) {
	dir := t.TempDir()
	system, user := filepath.Join(dir, "system.toml"), filepath.Join(dir, "user.toml")
	if err := os.WriteFile(system, []byte("profile='work'\n[profiles.work.features]\ncode_mode_host=false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, []byte("[features]\ncode_mode_host=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	value, source := runtimeCodeModeConfig([]string{system, user})
	if value == nil || *value || source != "config" {
		t.Fatalf("selected profile lost across configuration layers: %v %s", value, source)
	}
}

func contractFixture(t *testing.T) (*App, string, string) {
	t.Helper()
	home := runtimeTestDir(t)
	codexHome := filepath.Join(home, ".codex")
	a := &App{P: Paths{Home: home, Runtime: filepath.Join(home, "runtime"), Socket: filepath.Join(home, "s.sock")}}
	if err := os.MkdirAll(codexHome, 0700); err != nil {
		t.Fatal(err)
	}
	return a, codexHome, home
}

func TestRuntimeLaunchContractDefaultAndUnsupportedFlags(t *testing.T) {
	a, codexHome, home := contractFixture(t)
	args, env, profile := a.runtimePrepareLaunch(codexHome, home, contractHelp, []string{"UNCHANGED=value", "CODEX_INTERNAL_ORIGINATOR_OVERRIDE=old"})
	if !reflect.DeepEqual(args, []string{"-c", "features.code_mode_host=true", "app-server", "--listen", "unix://" + a.P.Socket, "--analytics-default-enabled"}) || !reflect.DeepEqual(env, []string{"UNCHANGED=value", "CODEX_INTERNAL_ORIGINATOR_OVERRIDE=codex_vscode"}) || profile.CodeModeHost == nil || !*profile.CodeModeHost {
		t.Fatalf("launch contract not applied: %+v %v %v", profile, args, env)
	}
	args, _, profile = a.runtimePrepareLaunch(codexHome, home, "--listen unix://socket", nil)
	if len(args) != 3 || profile.AnalyticsDefaultEnabled || profile.CodeModeHost != nil {
		t.Fatalf("unsupported optional flags supplied: %v %+v", args, profile)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("[features]\ncode_mode_host=false\n[analytics]\nenabled=false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args, _, profile = a.runtimePrepareLaunch(codexHome, home, contractHelp, nil)
	if strings.Contains(strings.Join(args, " "), "features.code_mode_host") || profile.CodeModeHost == nil || *profile.CodeModeHost {
		t.Fatalf("explicit false overridden: %v %+v", args, profile)
	}
}

func TestRuntimeLaunchContractUnknownConfigDoesNotOverride(t *testing.T) {
	a, codexHome, home := contractFixture(t)
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("not valid TOML"), 0600); err != nil {
		t.Fatal(err)
	}
	args, _, profile := a.runtimePrepareLaunch(codexHome, home, contractHelp, nil)
	if strings.Contains(strings.Join(args, " "), "features.code_mode_host") || profile.CodeModeSource != "config_unknown" {
		t.Fatalf("unknown config overridden: %v %+v", args, profile)
	}
}

func installContractSnapshot(t *testing.T, a *App, profile runtimeLaunchProfile) {
	t.Helper()
	start, err := runtimeProcessStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	boot, err := runtimeBootID()
	if err != nil {
		t.Fatal(err)
	}
	profile.Child = runtimeChild{PID: os.Getpid(), Start: start, BootID: boot}
	profile.Generation = "contract"
	if err = os.MkdirAll(a.P.Runtime, 0700); err != nil {
		t.Fatal(err)
	}
	_, err = a.updateRuntimeControl("initial", func(c *runtimeControl) error {
		c.Generation, c.Child = profile.Generation, &profile.Child
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = writeJSON(a.runtimeLaunchProfileFile(), profile); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeLaunchContractAuditsWithoutSecrets(t *testing.T) {
	a, codexHome, home := contractFixture(t)
	_, _, profile := a.runtimePrepareLaunch(codexHome, home, contractHelp, nil)
	installContractSnapshot(t, a, profile)
	args := []string{"-c", "features.code_mode_host=true", "app-server", "--analytics-default-enabled"}
	if diff := a.runtimeLaunchDifferences(args, []string{"CODEX_INTERNAL_ORIGINATOR_OVERRIDE=codex_vscode"}); len(diff) != 0 {
		t.Fatalf("matching launch reported: %+v", diff)
	}
	args = []string{"-c", "features.code_mode_host=false", "--config=model_provider=SECRET_A", "app-server", "--ws-token-file=SECRET_B", "--code-mode-host", "SECRET_C"}
	diff := a.runtimeLaunchDifferences(args, []string{"CODEX_INTERNAL_ORIGINATOR_OVERRIDE=SECRET_D", "API_KEY=SECRET_E"})
	raw, _ := json.Marshal(diff)
	if strings.Contains(string(raw), "SECRET") || len(diff) != 5 || diff[0].Requested != "false" || diff[0].Effective != "true" {
		t.Fatalf("incorrect/redaction failure: %s", raw)
	}
	if _, err := a.updateRuntimeControl("contract", func(c *runtimeControl) error { c.Child.Start = "old"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.readRuntimeLaunchProfile(); err == nil {
		t.Fatal("accepted stale snapshot")
	}
	if diff = a.runtimeLaunchDifferences(args, nil); diff[0].Status != "unavailable" {
		t.Fatalf("stale profile not reported: %+v", diff)
	}
}

func TestRuntimeLaunchHelpUnavailableIsAdvisory(t *testing.T) {
	a, codexHome, home := contractFixture(t)
	help := runtimeLaunchHelp(context.Background(), filepath.Join(home, "missing-cli"), home, nil)
	args, env, profile := a.runtimePrepareLaunch(codexHome, home, help, nil)
	if len(args) != 3 || profile.HelpObserved || len(env) != 1 {
		t.Fatalf("help failure altered fallback launch: %v %v %+v", args, env, profile)
	}
}

func TestRuntimeLaunchSnapshotFailureDoesNotStopChild(t *testing.T) {
	a, cli, policy := restartFixture(t, "exec sleep 30", false)
	if err := os.Mkdir(a.runtimeLaunchProfileFile(), 0700); err != nil {
		t.Fatal(err)
	}
	policy.health = func(context.Context) error { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.superviseCodex(ctx, cli, a.P.Home, a.P.Home, policy) }()
	c := waitRestartControl(t, a, func(c runtimeControl) bool { return c.Status == "running" && c.Child != nil })
	if _, err := runtimeProcessStart(c.Child.PID); err != nil {
		t.Fatalf("advisory snapshot failure stopped child: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not stop after test cancellation")
	}
}
