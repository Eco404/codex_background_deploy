package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCodexGlobalInstall(t *testing.T) {
	a := componentTestApp(t)
	ctx := context.Background()
	bin := filepath.Join(a.P.Home, "node/bin")
	prefix := filepath.Join(a.P.Home, "global npm")
	cli := filepath.Join(prefix, "bin/codex")
	engineFile(t, filepath.Join(bin, "node"), "#!/bin/sh\necho v22.20.0\n")
	engineFile(t, filepath.Join(bin, "npm"), `#!/bin/sh
case "$1" in
prefix) echo "$TEST_PREFIX" ;;
install)
  [ "$2" = "-g" ] || exit 10
  for package in "$@"; do :; done
  [ "$package" = "@openai/codex" ] || exit 11
  mkdir -p "$TEST_PREFIX/bin"
  cp "$HOME/fixture" "$TEST_PREFIX/bin/codex" ;;
*) exit 12 ;;
esac
`)
	engineFile(t, filepath.Join(a.P.Home, "fixture"), `#!/bin/sh
command -v node >/dev/null || exit 13
case "$1" in
--version) echo 'codex-cli 1.0.0' ;;
app-server) echo 'unix://socket' ;;
esac
`)
	t.Setenv("TEST_PREFIX", prefix)
	t.Setenv("PATH", bin+":/bin")
	t.Setenv("NVM_DIR", "")
	t.Setenv("SHELL", "/bin/bash")
	if err := a.ComponentAction(ctx, "install", "codex-cli", ComponentOptions{ShellIntegration: true, Yes: true}); err != nil {
		t.Fatal(err)
	}
	candidate, err := a.InstallManagedCodex(ctx, "")
	if err != nil || candidate.Source != "terminal" || candidate.Path != cli {
		t.Fatalf("unexpected selection: %+v %v", candidate, err)
	}
	a.S.Codex = candidate
	t.Setenv("PATH", "/empty")
	if _, version, err := a.runtimeCodex(ctx); err != nil || version != "codex-cli 1.0.0" {
		t.Fatalf("runtime version %q, err=%v", version, err)
	}
	cmd := exec.Command("/bin/bash", "-c", `. "$HOME/.bashrc" && codex --version`)
	cmd.Env = []string{"HOME=" + a.P.Home, "PATH=/empty"}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "codex-cli 1.0.0\n" {
		t.Fatalf("terminal lookup %q, err=%v", out, err)
	}
	if err := a.ComponentAction(ctx, "uninstall", "codex-cli", ComponentOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cli); err != nil {
		t.Fatal(err)
	}
}
