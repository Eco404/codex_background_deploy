package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexRollbackReleaseStaysInRuntimeAfterInstallerRemoval(t *testing.T) {
	a := componentTestApp(t)
	if err := os.MkdirAll(a.P.Data, 0700); err != nil {
		t.Fatal(err)
	}
	root := a.componentRoot("codex-cli")
	standalone := filepath.Join(root, "packages-home", "packages", "standalone")
	old := filepath.Join(standalone, "releases", "old")
	current := filepath.Join(standalone, "releases", "current")
	if err := AtomicWrite(filepath.Join(old, "codex"), []byte("old-release"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWrite(filepath.Join(current, "codex"), []byte("current-release"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(current, filepath.Join(standalone, "current")); err != nil {
		t.Fatal(err)
	}
	if err := a.archiveOldCodexPackages(&Component{Path: root}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(old, "codex"))
	if err != nil || string(b) != "old-release" {
		t.Fatalf("rollback release unavailable after installer removal: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(old)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Clean(resolved), filepath.Clean(a.P.Runtime)+string(os.PathSeparator)) {
		t.Fatalf("rollback release moved outside runtime: %s", resolved)
	}
}
