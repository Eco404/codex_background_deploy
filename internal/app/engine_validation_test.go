package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDataDirectoryIdentityIndependentOfOptionalDirectory(t *testing.T) {
	a := engineApp(t)
	if e := a.EnsureData(); e != nil {
		t.Fatal(e)
	}
	if e := a.Save(); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(a.P.Installer, "new")
	if e := os.MkdirAll(filepath.Join(path, "installer-data"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := a.DataAction(context.Background(), "relink", path); e != nil {
		t.Fatal(e)
	}
}
func TestCoreRefusesExtensionBinaryAsBackend(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	a.RunCommand = func(_ context.Context, n string, args, env []string) ([]byte, error) {
		if n == "systemctl" {
			return []byte("ok"), nil
		}
		if len(args) > 0 && args[0] == "--version" {
			return []byte("codex-cli 0.153.4"), nil
		}
		if len(args) > 0 && args[0] == "app-server" {
			return []byte("unix://"), nil
		}
		return nil, errors.New("unavailable")
	}
	_, _, e := a.PlanInstall(context.Background(), InstallOptions{Backend: "systemd", CodexPath: ex.Entry, Roots: []string{ex.Root}})
	if e == nil {
		t.Fatal("recursive hooked backend allowed")
	}
}
