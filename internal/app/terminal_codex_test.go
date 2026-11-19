package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTerminalCodexFollowsUserEntryAcrossUpdates(t *testing.T) {
	a := engineApp(t)
	a.RunCommand = nil
	ctx := context.Background()
	root := a.P.Home
	bin := filepath.Join(root, "bin")
	entry := filepath.Join(bin, "codex")
	old := filepath.Join(root, "releases", "one")
	newer := filepath.Join(root, "releases", "two")
	cli := func(path, version string) {
		engineFile(t, path, "#!/bin/sh\ncase \"$1\" in --version) echo 'codex-cli "+version+"' ;; app-server) echo 'unix://PATH' ;; esac\n")
	}
	cli(old, "1.0.0")
	cli(newer, "2.0.0")
	other := filepath.Join(root, "other", "codex")
	cli(other, "9.0.0")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(old, entry); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+filepath.Dir(other))
	opts := InstallOptions{Backend: "container", Roots: []string{filepath.Join(root, "extensions")}}
	_, plan, err := a.PlanInstall(ctx, opts)
	if err != nil || plan.CodexPath != entry {
		t.Fatalf("default = %q, %v", plan.CodexPath, err)
	}
	a.S.Codex = Candidate{Source: "reused", Path: old}
	if err := a.refreshTerminalCodex(ctx); err != nil {
		t.Fatal(err)
	}
	if a.S.Codex.Source != "terminal" || a.S.Codex.Path != entry {
		t.Fatalf("saved %+v", a.S.Codex)
	}
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(newer, entry); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(other))
	path, v, err := a.runtimeCodex(ctx)
	if err != nil || path != entry || v != "codex-cli 2.0.0" {
		t.Fatalf("service selected %s %s: %v", path, v, err)
	}
	a.S.Codex = Candidate{}
	t.Setenv("PATH", t.TempDir())
	if _, _, err := a.PlanInstall(ctx, opts); err == nil || !strings.Contains(err.Error(), "--codex managed") {
		t.Fatalf("missing CLI should require explicit install: %v", err)
	}
}
