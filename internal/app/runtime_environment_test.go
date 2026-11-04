package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func injectInstallerEnvironment(t *testing.T, a *App) {
	t.Helper()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP", "npm_config_cache", "NPM_CONFIG_CACHE", "PIP_CACHE_DIR", "CONDA_PKGS_DIRS", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTMPDIR"} {
		t.Setenv(key, filepath.Join(a.P.Data, "cache", key))
	}
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("CODEX_BG_BUILD_ROOT", a.P.Installer)
	t.Setenv("PATH", filepath.Join(a.P.Data, "cache", "toolchain", "go", "bin")+":/usr/bin:/bin")
	t.Setenv("PROJECT_SETTING", "keep-project-value")
	t.Setenv("HTTP_PROXY", "http://fixture.invalid:3128")
}

func TestServiceEnvironmentDropsInstallerPathsAndPreservesUserConfiguration(t *testing.T) {
	a := componentTestApp(t)
	injectInstallerEnvironment(t, a)
	userCache := filepath.Join(a.P.Home, "user-cache")
	t.Setenv("CONDA_PKGS_DIRS", filepath.Join(a.P.Data, "cache", "conda")+":"+userCache)
	env := a.serviceEnvironment(a.P.Home, a.S.CodexHome, map[string]string{"PWD": a.P.Home})
	tmp := filepath.Join(a.P.Runtime, "run", "tmp")
	for key, want := range map[string]string{"TMPDIR": tmp, "TMP": tmp, "TEMP": tmp, "HOME": a.P.Home, "CODEX_HOME": a.S.CodexHome, "PWD": a.P.Home, "PATH": "/usr/bin:/bin", "CONDA_PKGS_DIRS": userCache, "PROJECT_SETTING": "keep-project-value", "HTTP_PROXY": "http://fixture.invalid:3128"} {
		if got := testEnv(env, key); got != want {
			t.Fatalf("%s changed unexpectedly: got %q, want %q", key, got, want)
		}
	}
	for _, key := range []string{"npm_config_cache", "NPM_CONFIG_CACHE", "PIP_CACHE_DIR", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTMPDIR", "GOTOOLCHAIN", "CODEX_BG_BUILD_ROOT"} {
		if value := testEnv(env, key); value != "" {
			t.Fatalf("installer environment leaked: %s=%s", key, value)
		}
	}
	// A user's independently configured caches and toolchain policy are not
	// installer data, even when the CLI inherits them from a project terminal.
	for _, key := range []string{"npm_config_cache", "NPM_CONFIG_CACHE", "PIP_CACHE_DIR", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTMPDIR"} {
		t.Setenv(key, filepath.Join(userCache, key))
	}
	t.Setenv("GOTOOLCHAIN", "go1.24.9")
	env = a.serviceEnvironment(a.P.Home, a.S.CodexHome, nil)
	for _, key := range []string{"npm_config_cache", "NPM_CONFIG_CACHE", "PIP_CACHE_DIR", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTMPDIR"} {
		if testEnv(env, key) != filepath.Join(userCache, key) {
			t.Fatalf("independent user cache changed: %s", key)
		}
	}
	if testEnv(env, "GOTOOLCHAIN") != "go1.24.9" {
		t.Fatal("user toolchain policy changed")
	}
	// CodexApp prepends its selected Node directory through extra PATH. Apply
	// that override before filtering so it cannot reintroduce installer tools.
	nodeBin := filepath.Join(a.P.Home, "node", "bin")
	env = a.componentRuntimeEnv(map[string]string{"PATH": nodeBin + ":" + os.Getenv("PATH")})
	if got := testEnv(env, "PATH"); got != nodeBin+":/usr/bin:/bin" {
		t.Fatalf("component PATH override reintroduced installer tools: %q", got)
	}
}

func TestProxyPassthroughUsesRuntimeTempAfterInstallerDeletion(t *testing.T) {
	a := componentTestApp(t)
	cli := filepath.Join(a.P.Home, "fixture-cli")
	engineFile(t, cli, "#!/bin/sh\n[ -d \"$TMPDIR\" ] || exit 11\nprintf '%s\\n' \"$TMPDIR\" \"$TMP\" \"$TEMP\" \"$PIP_CACHE_DIR\" \"$GOCACHE\" \"$PROJECT_SETTING\" \"$HTTP_PROXY\"\npwd\n")
	a.S.Codex.Path = cli
	injectInstallerEnvironment(t, a)
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	a.Out, a.Err = &output, &output
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Proxy(context.Background(), "", []string{"--version"}); err != nil {
		t.Fatalf("passthrough failed: %v\n%s", err, output.String())
	}
	tmp := filepath.Join(a.P.Runtime, "run", "tmp")
	want := strings.Join([]string{tmp, tmp, tmp, "", "", "keep-project-value", "http://fixture.invalid:3128", workingDirectory, ""}, "\n")
	if output.String() != want {
		t.Fatalf("passthrough retained installer environment or changed project cwd:\n%s", output.String())
	}
	if directoryExists(a.P.Installer) {
		t.Fatal("passthrough recreated deleted installer directory")
	}
}
