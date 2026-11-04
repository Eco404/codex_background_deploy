package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeLogWriteFailureDoesNotCloseChildOutput(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(filepath.Join(a.P.Runtime, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	// /dev/full accepts open but rejects writes with ENOSPC.
	if err := os.Symlink("/dev/full", filepath.Join(a.P.Runtime, "logs", "child.log")); err != nil {
		t.Fatal(err)
	}
	log := a.RuntimeLog("child")
	defer log.Close()
	message := []byte("child keeps running\n")
	if n, err := log.Write(message); n != len(message) || err != nil {
		t.Fatalf("optional log failure reached child output: %d %v", n, err)
	}
}

func TestRuntimeLogsContinueAfterInstallerDeletionAndRebinding(t *testing.T) {
	a := engineApp(t)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	log := a.RuntimeLog("app-server")
	defer log.Close()
	_, _ = log.Write([]byte("before deletion\n"))
	if err := os.RemoveAll(a.P.Data); err != nil {
		t.Fatal(err)
	}
	_, _ = log.Write([]byte("after deletion\n"))
	if directoryExists(a.P.Data) {
		t.Fatal("runtime logging recreated installer data")
	}
	a.S.Installer = filepath.Join(a.P.Home, "new-installer")
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	_, _ = log.Write([]byte("after rebinding\n"))
	raw, err := os.ReadFile(filepath.Join(a.P.Runtime, "logs", "app-server.log"))
	if err != nil || !strings.Contains(string(raw), "before deletion\nafter deletion\nafter rebinding\n") {
		t.Fatalf("runtime logs stopped or followed installer binding: %s %v", raw, err)
	}
	if directoryExists(a.S.Installer) {
		t.Fatal("runtime logging created the rebound installer directory")
	}
}

func TestOperationLogsFollowProducerAndInstallerLogsStayOptional(t *testing.T) {
	a := engineApp(t)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	a.event("installer-operation", "fixture")
	a.RuntimeProcess = true
	a.event("service-operation", "fixture")
	for _, item := range []struct{ root, want, unwanted string }{
		{a.P.Data, "installer-operation", "service-operation"},
		{a.P.Runtime, "service-operation", "installer-operation"},
	} {
		raw, err := os.ReadFile(filepath.Join(item.root, "logs", "operations.log"))
		if err != nil || !strings.Contains(string(raw), item.want) || strings.Contains(string(raw), item.unwanted) {
			t.Fatalf("operation logged to wrong owner: %s %v", raw, err)
		}
	}
	if err := os.RemoveAll(a.P.Data); err != nil {
		t.Fatal(err)
	}
	log := a.InstallerLog("installer")
	_, _ = log.Write([]byte("optional\n"))
	_ = log.Close()
	if directoryExists(a.P.Data) {
		t.Fatal("installer logger recreated missing optional data")
	}
	if _, err := os.Stat(filepath.Join(a.P.Runtime, "logs", "installer.log")); !os.IsNotExist(err) {
		t.Fatal("installer logger fell back to runtime data")
	}
}
