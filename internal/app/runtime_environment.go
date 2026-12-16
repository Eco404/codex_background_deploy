package app

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func (a *App) prepareRuntimeEnvironment() error {
	path := filepath.Join(a.P.Runtime, "run", "tmp")
	if err := checkParents(path); err != nil {
		return err
	}
	return os.MkdirAll(path, 0700)
}

// Installed services inherit user settings but never installer-owned caches or
// build tools. PATH and path-list cache variables keep unrelated user entries.
func (a *App) serviceEnvironment(home, codexHome string, extra map[string]string) []string {
	env := map[string]string{}
	for _, item := range os.Environ() {
		if key, value, ok := strings.Cut(item, "="); ok {
			env[key] = value
		}
	}
	if a.S.Codex.Source == "terminal" {
		// npm launchers use /usr/bin/env node, including in systemd services.
		dirs := []string{filepath.Dir(a.S.Codex.Path)}
		if cli := a.S.Components["codex-cli"]; cli != nil && cli.Path == a.S.Codex.Path && cli.Options["npm"] != "" {
			dirs = codexBinDirs(cli)
		}
		env["PATH"] = strings.Join(dirs, ":") + ":" + env["PATH"]
	}
	for key, value := range extra {
		env[key] = value
	}
	installerRoots := []string{a.P.Data, filepath.Join(a.P.Installer, "installer-data")}
	if filepath.IsAbs(a.S.Installer) {
		installerRoots = append(installerRoots, filepath.Join(a.S.Installer, "installer-data"))
	}
	installerPath := func(value string) bool {
		if !filepath.IsAbs(value) {
			return false
		}
		for _, root := range installerRoots {
			if filepath.IsAbs(root) && Within(root, value) {
				return true
			}
		}
		return false
	}
	goBuildEnvironment := false
	for _, key := range []string{"npm_config_cache", "NPM_CONFIG_CACHE", "PIP_CACHE_DIR", "CONDA_PKGS_DIRS", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTMPDIR", "PATH"} {
		value, present := env[key]
		if !present {
			continue
		}
		paths := []string{value}
		if key == "GOPATH" || key == "CONDA_PKGS_DIRS" || key == "PATH" {
			paths = filepath.SplitList(value)
		}
		kept := make([]string, 0, len(paths))
		removed := false
		for _, path := range paths {
			if installerPath(path) {
				removed = true
				continue
			}
			kept = append(kept, path)
		}
		if !removed {
			continue
		}
		if strings.HasPrefix(key, "GO") {
			goBuildEnvironment = true
		}
		if len(kept) == 0 {
			delete(env, key)
		} else {
			env[key] = strings.Join(kept, string(os.PathListSeparator))
		}
	}
	if goBuildEnvironment && env["GOTOOLCHAIN"] == "local" {
		delete(env, "GOTOOLCHAIN")
	}
	if buildRoot := env["CODEX_BG_BUILD_ROOT"]; filepath.IsAbs(buildRoot) && installerPath(filepath.Join(buildRoot, "installer-data")) {
		delete(env, "CODEX_BG_BUILD_ROOT")
	}
	env["HOME"], env["CODEX_HOME"] = home, codexHome
	tmp := filepath.Join(a.P.Runtime, "run", "tmp")
	env["TMPDIR"], env["TMP"], env["TEMP"] = tmp, tmp, tmp
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+env[key])
	}
	return result
}
