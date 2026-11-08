package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

const runtimeIDEOriginator = "codex_vscode"

// The snapshot describes this process's launch, not the requirements of whichever
// window connected most recently. It contains no arbitrary arguments or env.
type runtimeLaunchProfile struct {
	Schema                  int          `json:"schema"`
	Generation              string       `json:"generation"`
	Child                   runtimeChild `json:"child"`
	Originator              string       `json:"originator"`
	CodeModeHost            *bool        `json:"code_mode_host,omitempty"`
	CodeModeSource          string       `json:"code_mode_source"`
	AnalyticsDefaultEnabled bool         `json:"analytics_default_enabled"`
	HelpObserved            bool         `json:"help_observed"`
}

type runtimeLaunchDifference struct {
	Name      string `json:"name"`
	Requested string `json:"requested,omitempty"`
	Effective string `json:"effective,omitempty"`
	Status    string `json:"status"`
}

func runtimeLaunchHelp(ctx context.Context, binary, home string, env []string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "app-server", "--help")
	cmd.Dir, cmd.Env = home, env
	cmd.WaitDelay = 100 * time.Millisecond
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(output)
}

// Only the feature default is supplied by the tool. Explicit user/system
// configuration remains owned by Codex and is never rewritten here.
func runtimeCodeModeConfig(paths []string) (*bool, string) {
	config := map[string]any{}
	var merge func(map[string]any, map[string]any)
	merge = func(base, layer map[string]any) {
		for key, value := range layer {
			incoming, isTable := value.(map[string]any)
			existing, wasTable := base[key].(map[string]any)
			if isTable && wasTable {
				merge(existing, incoming)
			} else {
				base[key] = value
			}
		}
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, "config_unknown"
		}
		var layer map[string]any
		if toml.Unmarshal(data, &layer) != nil {
			return nil, "config_unknown"
		}
		merge(config, layer)
	}
	var value *bool
	source := "default"
	read := func(layer map[string]any) bool {
		features, exists := layer["features"]
		if !exists {
			return true
		}
		table, ok := features.(map[string]any)
		if !ok {
			return false
		}
		feature, exists := table["code_mode_host"]
		if !exists {
			return true
		}
		enabled, ok := feature.(bool)
		if !ok {
			return false
		}
		value, source = &enabled, "config"
		return true
	}
	if !read(config) {
		return nil, "config_unknown"
	}
	if selected, exists := config["profile"]; exists {
		name, ok := selected.(string)
		if !ok {
			return nil, "config_unknown"
		}
		profiles, _ := config["profiles"].(map[string]any)
		profile, ok := profiles[name].(map[string]any)
		if !ok || !read(profile) {
			return nil, "config_unknown"
		}
	}
	return value, source
}

func (a *App) runtimePrepareLaunch(codexHome, runtimeHome, help string, env []string) ([]string, []string, runtimeLaunchProfile) {
	profile := runtimeLaunchProfile{Schema: 1, Originator: runtimeIDEOriginator, HelpObserved: help != ""}
	profile.CodeModeHost, profile.CodeModeSource = runtimeCodeModeConfig([]string{"/etc/codex/config.toml", filepath.Join(codexHome, "config.toml")})
	for _, path := range []string{"/etc/codex/requirements.toml", "/etc/codex/managed_config.toml"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			profile.CodeModeHost, profile.CodeModeSource = nil, "config_unknown"
			break
		}
	}
	// A different CODEX_HOME or ancestor project configuration may contribute
	// another layer. Leave its resolution to Codex instead of overriding it.
	for dir := filepath.Clean(runtimeHome); filepath.IsAbs(dir); dir = filepath.Dir(dir) {
		path := filepath.Join(dir, ".codex", "config.toml")
		if path != filepath.Join(codexHome, "config.toml") {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				profile.CodeModeHost, profile.CodeModeSource = nil, "config_unknown"
				break
			}
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	args := []string{"app-server", "--listen", "unix://" + a.P.Socket}
	if profile.CodeModeSource == "default" && strings.Contains(help, "--config") && strings.Contains(help, "--code-mode-host") {
		enabled := true
		profile.CodeModeHost = &enabled
		args = append([]string{"-c", "features.code_mode_host=true"}, args...)
	} else if profile.CodeModeSource == "default" {
		profile.CodeModeSource = "capability_unknown"
	}
	profile.AnalyticsDefaultEnabled = strings.Contains(help, "--analytics-default-enabled")
	if profile.AnalyticsDefaultEnabled {
		args = append(args, "--analytics-default-enabled")
	}
	resultEnv := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, "CODEX_INTERNAL_ORIGINATOR_OVERRIDE=") {
			resultEnv = append(resultEnv, entry)
		}
	}
	resultEnv = append(resultEnv, "CODEX_INTERNAL_ORIGINATOR_OVERRIDE="+runtimeIDEOriginator)
	return args, resultEnv, profile
}

func (a *App) runtimeLaunchProfileFile() string {
	return filepath.Join(a.P.Runtime, "run", "launch-profile.json")
}

func (a *App) readRuntimeLaunchProfile() (runtimeLaunchProfile, error) {
	var profile runtimeLaunchProfile
	data, err := os.ReadFile(a.runtimeLaunchProfileFile())
	if err != nil {
		return profile, err
	}
	if json.Unmarshal(data, &profile) != nil || profile.Schema != 1 || profile.Originator != runtimeIDEOriginator {
		return runtimeLaunchProfile{}, errors.New("launch profile unavailable")
	}
	control, err := a.readRuntimeControl()
	if err != nil || control.Child == nil || *control.Child != profile.Child || control.Generation != profile.Generation {
		return runtimeLaunchProfile{}, errors.New("launch profile is not current")
	}
	start, err := runtimeProcessStart(profile.Child.PID)
	boot, bootErr := runtimeBootID()
	if err != nil || start != profile.Child.Start || bootErr != nil || boot != profile.Child.BootID {
		return runtimeLaunchProfile{}, errors.New("launch process is not current")
	}
	return profile, nil
}

// Unknown values can contain tokens, URLs or user text. Report only recognized
// option/key names; arbitrary values never enter the audit trail.
func runtimeContractName(name string) string {
	if len(name) == 0 || len(name) > 96 {
		return "unrecognized_option"
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.", r)) {
			return "unrecognized_option"
		}
	}
	return name
}

func (a *App) runtimeLaunchDifferences(args, env []string) []runtimeLaunchDifference {
	profile, err := a.readRuntimeLaunchProfile()
	var diffs []runtimeLaunchDifference
	if err != nil {
		diffs = append(diffs, runtimeLaunchDifference{Name: "launch_profile", Status: "unavailable"})
	}
	add := func(name, wanted, actual string) {
		status := "different"
		if err != nil || actual == "unknown" {
			actual, status = "unknown", "not_verified"
		} else if wanted == actual {
			return
		}
		diffs = append(diffs, runtimeLaunchDifference{Name: name, Requested: wanted, Effective: actual, Status: status})
	}
	codeMode := "unknown"
	if profile.CodeModeHost != nil {
		codeMode = strconv.FormatBool(*profile.CodeModeHost)
	}
	config := func(value string) {
		key, raw, _ := strings.Cut(value, "=")
		key, raw = strings.TrimSpace(key), strings.TrimSpace(raw)
		if key == "features.code_mode_host" && (raw == "true" || raw == "false") {
			add(key, raw, codeMode)
		} else {
			diffs = append(diffs, runtimeLaunchDifference{Name: "config:" + runtimeContractName(key), Status: "not_applied"})
		}
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "app-server", arg == "--stdio":
		case arg == "--analytics-default-enabled":
			add(arg, "true", strconv.FormatBool(profile.AnalyticsDefaultEnabled))
		case arg == "-c" || arg == "--config":
			if i+1 < len(args) {
				i++
				config(args[i])
			}
		case strings.HasPrefix(arg, "--config="):
			config(strings.TrimPrefix(arg, "--config="))
		case strings.HasPrefix(arg, "-c") && len(arg) > 2:
			config(strings.TrimPrefix(arg, "-c"))
		case arg == "--enable" || arg == "--disable":
			if i+1 < len(args) {
				i++
				config("features." + args[i] + "=" + strconv.FormatBool(arg == "--enable"))
			}
		case strings.HasPrefix(arg, "--enable=") || strings.HasPrefix(arg, "--disable="):
			flag, feature, _ := strings.Cut(arg, "=")
			config("features." + feature + "=" + strconv.FormatBool(flag == "--enable"))
		case strings.HasPrefix(arg, "-"):
			name, _, _ := strings.Cut(arg, "=")
			diffs = append(diffs, runtimeLaunchDifference{Name: runtimeContractName(name), Status: "not_applied"})
		}
	}
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "CODEX_INTERNAL_ORIGINATOR_OVERRIDE="); ok {
			if value != "codex_vscode" && value != "codex-bg" && value != "code-server" {
				value = "other"
			}
			add("CODEX_INTERNAL_ORIGINATOR_OVERRIDE", value, profile.Originator)
		}
	}
	return diffs
}
