package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReinstallDiscoversDetachedExtension(t *testing.T) {
	a := componentTestApp(t)
	ctx := context.Background()
	root := filepath.Join(a.P.Home, ".local/share/code-server/extensions")
	dir := filepath.Join(root, "openai.chatgpt-1.0-linux-x64")
	entry := filepath.Join(dir, "bin/linux-x86_64/codex")
	engineFile(t, filepath.Join(dir, "package.json"), `{"publisher":"openai","name":"chatgpt"}`)
	engineFile(t, entry, "original")
	a.S.SelectedRoots = []string{root}
	if err := a.Attach(ctx, Extension{Root: root, Directory: dir, Entry: entry}); err != nil {
		t.Fatal(err)
	}
	if err := a.DetachRoot(ctx, root); err != nil {
		t.Fatal(err)
	}
	inv, err := a.Discover(ctx)
	if err != nil || !hasString(inv.ExtensionRoots, root) || len(inv.Extensions) != 1 || !inv.Extensions[0].MissingEntry {
		t.Fatalf("missing detached extension: %v %v", inv.Extensions, err)
	}
	m := &uiModel{app: a, inventory: inv}
	m.installWizard()
	if !hasString(m.roots, root) || m.selected[root] {
		t.Fatal("extension root must be listed and unchecked")
	}
	if err := a.Attach(ctx, inv.Extensions[0]); err != nil {
		t.Fatal(err)
	}
	if !executable(entry) || len(a.S.Bindings) != 1 || engineRead(t, entry) != string(a.hookContent(a.S.Bindings[0].ID)) {
		t.Fatal("reinstall failed to recreate bridge")
	}
}

func TestHooksContinueAfterInstallerDirectoryDeleted(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	if err := a.Attach(context.Background(), ex); err != nil {
		t.Fatal(err)
	}
	a.S.Installed = true
	a.S.SelectedRoots = []string{ex.Root}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(a.P.Installer); err != nil {
		t.Fatal(err)
	}
	a.RuntimeProcess = true
	// Merely observing an existing wrapper needs no backups or installer files.
	if err := a.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	engineFile(t, ex.Entry, "new native extension executable")
	newEntry := filepath.Join(ex.Root, "openai.chatgpt-2", "bin", "linux", "codex")
	engineFile(t, newEntry, "new package native executable")
	if err := a.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(a.S.Bindings) != 2 {
		t.Fatalf("updated extension was not connected: %+v", a.S.Bindings)
	}
	for _, b := range a.S.Bindings {
		if hash, err := Hash(b.Entry); err != nil || hash != b.Hash {
			t.Fatalf("background did not install its wrapper: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(a.P.Runtime, "maintenance", "backups")); !os.IsNotExist(err) {
		t.Fatal("background created plugin backups")
	}
	if _, err := os.Stat(a.P.Installer); !os.IsNotExist(err) {
		t.Fatalf("background recreated deleted installer directory: %v", err)
	}
}

func TestDetachExtensionOnlyRemovesVerifiedWrapper(t *testing.T) {
	for _, change := range []string{"unchanged", "native-update", "missing", "edited-wrapper", "foreign-wrapper", "symlink"} {
		t.Run(change, func(t *testing.T) {
			a := engineApp(t)
			ex := engineExtension(t, a)
			userFile := filepath.Join(ex.Directory, "user-settings.json")
			engineFile(t, userFile, "keep user data")
			if err := a.Attach(context.Background(), ex); err != nil {
				t.Fatal(err)
			}
			a.S.SelectedRoots = []string{ex.Root}
			binding := a.S.Bindings[0]
			switch change {
			case "native-update":
				engineFile(t, ex.Entry, "new native executable")
			case "missing":
				if err := os.Remove(ex.Entry); err != nil {
					t.Fatal(err)
				}
			case "edited-wrapper":
				engineFile(t, ex.Entry, engineRead(t, ex.Entry)+"\n# edited externally")
			case "foreign-wrapper":
				engineFile(t, ex.Entry, "#!/bin/sh\n# codex-daemon-bridge\nexit 0\n")
			case "symlink":
				if err := os.Remove(ex.Entry); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(userFile, ex.Entry); err != nil {
					t.Fatal(err)
				}
			}
			var output bytes.Buffer
			a.Out = &output
			err := a.DetachRoot(context.Background(), ex.Root)
			conflict := change == "edited-wrapper" || change == "foreign-wrapper" || change == "symlink"
			if conflict {
				if err == nil || len(a.S.Bindings) != 1 || a.S.Bindings[0].ID != binding.ID {
					t.Fatalf("conflict not preserved: %v %+v", err, a.S.Bindings)
				}
				if _, err := os.Lstat(ex.Entry); err != nil {
					t.Fatal("conflicting entry was removed")
				}
			} else {
				if err != nil || len(a.S.Bindings) != 0 || len(a.S.SelectedRoots) != 0 {
					t.Fatalf("detach failed: %v %+v", err, a.S.Bindings)
				}
				if change == "native-update" {
					if engineRead(t, ex.Entry) != "new native executable" {
						t.Fatal("native update changed during detach")
					}
				} else if _, err := os.Lstat(ex.Entry); !os.IsNotExist(err) {
					t.Fatal("entry should remain missing after detach")
				}
				if (change == "unchanged") != strings.Contains(output.String(), "重新安装 Codex 插件") {
					t.Fatalf("incorrect reinstall notice: %s", output.String())
				}
			}
			if engineRead(t, userFile) != "keep user data" {
				t.Fatal("detach changed an unrelated extension file")
			}
		})
	}
}

func TestDetachRootPreflightsAllBindingsBeforeRemovingAny(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	if err := a.Attach(context.Background(), ex); err != nil {
		t.Fatal(err)
	}
	other := ex
	other.Entry = filepath.Join(ex.Root, "openai.chatgpt-2", "bin", "linux", "codex")
	engineFile(t, other.Entry, "new version")
	if err := a.Attach(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	engineFile(t, other.Entry, engineRead(t, other.Entry)+"\n# user edit")
	if err := a.DetachRoot(context.Background(), ex.Root); err == nil {
		t.Fatal("edited second wrapper did not block detach")
	}
	if hash, err := Hash(ex.Entry); err != nil || hash != a.S.Bindings[0].Hash {
		t.Fatal("preflight conflict removed the first wrapper")
	}
}

func TestAttachChecksCurrentEntryInsteadOfStaleDiscovery(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	engineFile(t, ex.Entry, "#!/bin/sh\n# "+Marker+"\nexit 0")
	if err := a.Attach(context.Background(), ex); err == nil {
		t.Fatal("stale discovery allowed adopting another wrapper")
	}
	if len(a.S.Bindings) != 0 {
		t.Fatal("unowned wrapper persisted as a binding")
	}
}

func TestAttachOwnershipSaveFailureLeavesNativeEntry(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	if err := os.MkdirAll(a.P.StateFile(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.Attach(context.Background(), ex); err == nil {
		t.Fatal("state write failure ignored")
	}
	if engineRead(t, ex.Entry) != "original-v1" || len(a.S.Bindings) != 0 {
		t.Fatal("native entry changed without durable ownership")
	}
}

func TestAttachPatchesAccountlessForkPlacement(t *testing.T) {
	a := engineApp(t)
	ex := engineExtension(t, a)
	ex.Version = "future-version"
	hostPath := filepath.Join(ex.Directory, "out", "chunks", "fork.cjs")
	const hostStock = "let r=h.readSetting('sidebarCustomSectionsEnabled'),n=h.readSetting('useAppServerCustomSections');if(r===void 0||n===void 0)return{status:'not-ready',reason:'execution-config-loading'}"
	path := filepath.Join(ex.Directory, "webview", "assets", "new-name.mjs")
	const stock = "const enabled = ctx.readSetting('useAppServerCustomSections'); const sections = ctx.readSetting('sidebarCustomSectionsEnabled'); if (sections === undefined || enabled === undefined) { return {status: 'not-ready', reason: 'execution-config-loading'} }"
	patched := strings.Replace(stock, "sections === undefined || enabled === undefined", "ctx.accountId()!=null&&(sections === undefined || enabled === undefined)", 1)
	for _, stage := range []string{"first attach", "extension restored", "repeat scan"} {
		if stage != "repeat scan" {
			engineFile(t, path, stock)
			engineFile(t, hostPath, hostStock)
		}
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Attach(context.Background(), ex); err != nil {
			t.Fatal(err)
		}
		if engineRead(t, hostPath) != strings.Replace(hostStock, "if(r===void 0||n===void 0)", "if(h.accountId()!=null&&(r===void 0||n===void 0))", 1) {
			t.Fatalf("%s: host fork placement was not patched", stage)
		}
		if engineRead(t, path) != patched {
			t.Fatalf("%s: wrong fork placement condition", stage)
		}
		after, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if stage == "repeat scan" && !os.SameFile(before, after) {
			t.Fatal("repeat scan rewrote patched bundle")
		}
	}
}
