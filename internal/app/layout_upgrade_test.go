package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func oldV4Fixture(t *testing.T, layout int, controlled bool) (*App, []byte) {
	t.Helper()
	a := engineApp(t)
	a.S.Installed, a.S.MaintenanceVersion = true, layout
	a.S.Backend, a.S.EntrypointDir = "container", filepath.Join(a.P.Home, "entrypoint.d")
	a.S.Codex = Candidate{Path: filepath.Join(a.P.Home, "external-codex"), Source: "reused", Version: "external", Compatible: true}
	engineFile(t, a.S.Codex.Path, "external environment")
	engineFile(t, a.P.Binary(), "#!/bin/sh\nprintf '4.2.2\\n'\n")
	hash, _ := Hash(a.P.Binary())
	a.S.Files = []ManagedFile{{Path: a.P.Binary(), Hash: hash, Kind: "binary"}}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if controlled {
		if _, err := a.setRuntimeIntent("stopped", "normal", "", true); err != nil {
			t.Fatal(err)
		}
		if err := a.finishRuntimeMaintenance(false); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(a.P.Home, "extensions", "openai.chatgpt-fixture", "bin", "linux", "codex")
	engineFile(t, entry, string(a.hookContent("abcd")))
	state := map[string]any{}
	if err := json.Unmarshal([]byte(engineRead(t, a.P.StateFile())), &state); err != nil {
		t.Fatal(err)
	}
	state["data_id"] = "original-directory"
	state["bindings"] = []map[string]any{{"id": "abcd", "entry": entry, "root": filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(entry)))), "hash": HashBytes(a.hookContent("abcd")), "backup_id": "aa", "version": "fixture"}}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	engineFile(t, a.P.StateFile(), string(raw))
	if err := a.Reload(); err != nil {
		t.Fatal(err)
	}
	a.RunCommand = func(_ context.Context, name string, args, _ []string) ([]byte, error) {
		if name == a.P.Binary() {
			if len(args) == 1 && args[0] == "--version" {
				return []byte("4.2.2\n"), nil
			}
			if len(args) > 4 && args[4] == "stop" && !controlled {
				return nil, nil
			}
		}
		return nil, errors.New("unexpected fixture command")
	}
	return a, raw
}

func TestV4LayoutUpdatePreservesDeploymentAndStoppedIntent(t *testing.T) {
	for _, layout := range []int{0, 2} {
		t.Run(map[int]string{0: "early-v4", 2: "v4.2"}[layout], func(t *testing.T) {
			a, _ := oldV4Fixture(t, layout, layout == 2)
			oldRoot := a.oldLayoutRoot()
			layoutBackupFixture(t, a, oldRoot, "aa", "extension-original", "binding:abcd", "old plugin executable", false)
			layoutBackupFixture(t, a, oldRoot, "bb", "component", "component:branding", "old icon", false)
			a.S.Components["branding"] = &Component{Status: "installed", Backups: []string{"bb"}}
			if err := a.Save(); err != nil {
				t.Fatal(err)
			}
			entry := a.S.Bindings[0].Entry
			beforeEntry := engineRead(t, entry)
			if err := a.Update(context.Background(), "", false); err != nil {
				t.Fatal(err)
			}
			if a.S.MaintenanceVersion != 3 || !a.S.Installed || len(a.S.Bindings) != 1 || a.S.Bindings[0].ID != "abcd" {
				t.Fatalf("deployment not preserved: %+v", a.S)
			}
			if engineRead(t, entry) != beforeEntry || engineRead(t, a.S.Codex.Path) != "external environment" {
				t.Fatal("upgrade changed plugin entry or reused CLI")
			}
			if err := a.VerifyBackup("bb"); err != nil {
				t.Fatal("component original was not preserved:", err)
			}
			backup, err := a.ReadBackup("aa")
			if err != nil || backup.Ref != "" {
				t.Fatalf("plugin original still required: %+v %v", backup, err)
			}
			control, err := a.readRuntimeControl()
			if err != nil || control.Desired != "stopped" || control.Mode != "normal" || a.hasPending() {
				t.Fatalf("stopped intent not retained: %+v %v", control, err)
			}
			if layout == 2 {
				if _, err := os.Stat(backupMetadata(oldRoot, "bb")); !os.IsNotExist(err) {
					t.Fatal("registered old recovery metadata remains in runtime")
				}
			}
			if err := os.RemoveAll(a.P.Installer); err != nil {
				t.Fatal(err)
			}
			service := *a
			service.RuntimeProcess = true
			if service.pendingBlocksCoreStart() || service.checkLayout() != nil {
				t.Fatal("upgraded service still depends on installer data")
			}
		})
	}
}

func TestV4LayoutSwitchFailureRestoresRawState(t *testing.T) {
	a, original := oldV4Fixture(t, 2, true)
	oldBinary := engineRead(t, a.P.Binary())
	layoutBackupFixture(t, a, a.oldLayoutRoot(), "aa", "extension-original", "binding:abcd", "original", false)
	engineFile(t, a.S.EntrypointDir, "block adapter installation")
	err := a.Update(context.Background(), "", false)
	if err == nil || strings.Contains(err.Error(), "恢复未完成") {
		t.Fatalf("expected failed switch with successful recovery: %v", err)
	}
	if engineRead(t, a.P.StateFile()) != string(original) || engineRead(t, a.P.Binary()) != oldBinary {
		t.Fatal("old program/state were not restored byte-for-byte")
	}
	if a.hasPending() || a.S.MaintenanceVersion != 2 {
		t.Fatal("recovery did not complete")
	}
	if engineRead(t, backupContent(a.oldLayoutRoot(), "aa")) != "original" {
		t.Fatal("failed upgrade lost old plugin recovery data")
	}
}

func TestV4LayoutPreparationRecoveryKeepsLaterOldState(t *testing.T) {
	a, raw := oldV4Fixture(t, 2, true)
	layout := &layoutUpgrade{RawState: raw, FromVersion: "4.2.2", OldRoot: a.oldLayoutRoot(), HadControl: true}
	a.S.MaintenanceVersion = 3
	tx, err := a.beginWithLayout("update", layout)
	if err != nil {
		t.Fatal(err)
	}
	// The old watcher may have saved a newer binding after the installer died
	// during preparation. Recovery must not rewind it without a runtime switch.
	var changed map[string]any
	_ = json.Unmarshal(raw, &changed)
	changed["old_watcher_record"] = "keep new state"
	latest, _ := json.Marshal(changed)
	engineFile(t, a.P.StateFile(), string(latest))
	if err := a.Reload(); err != nil {
		t.Fatal(err)
	}
	if tx.LayoutUpgrade == nil || !a.hasPending() {
		t.Fatal("upgrade journal was not persisted atomically")
	}
	if err := a.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, a.P.StateFile()) != string(latest) || a.hasPending() {
		t.Fatal("preparation recovery overwrote later state or left a pending operation")
	}
}

func TestV4LayoutUpdateRejectsUnsupportedVersionAndOldTransactions(t *testing.T) {
	for _, reason := range []string{"v3", "unknown-version", "pending", "cli-version", "bad-backup"} {
		t.Run(reason, func(t *testing.T) {
			a, raw := oldV4Fixture(t, 2, true)
			version := ""
			switch reason {
			case "v3", "unknown-version":
				a.RunCommand = func(context.Context, string, []string, []string) ([]byte, error) {
					return []byte(map[string]string{"v3": "3.9.0", "unknown-version": "unrecognized"}[reason]), nil
				}
			case "pending":
				engineFile(t, filepath.Join(a.oldLayoutRoot(), "transactions", "active.json"), "unfinished")
			case "cli-version":
				version = "0.163.0"
			case "bad-backup":
				b := layoutBackupFixture(t, a, a.oldLayoutRoot(), "aa", "component", "component:branding", "original", false)
				engineFile(t, b.DataPath, "changed")
			}
			if err := a.Update(context.Background(), version, false); err == nil {
				t.Fatal("invalid update was accepted")
			}
			if engineRead(t, a.P.StateFile()) != string(raw) {
				t.Fatal("rejected update changed state")
			}
			if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
				t.Fatal("rejected update created installer data")
			}
		})
	}
}

func TestV4LayoutBusyOrUnknownDoesNotSwitch(t *testing.T) {
	for _, status := range []string{"active", "unknown"} {
		t.Run(status, func(t *testing.T) {
			a, state := oldV4Fixture(t, 2, true)
			a.P.Socket = runtimeFixture(t, runtimeResponder(status))
			control := engineRead(t, a.runtimeControlFile())
			if err := a.Update(context.Background(), "", false); !errors.Is(err, errUpdateBusy) {
				t.Fatalf("busy/unknown deployment was not deferred: %v", err)
			}
			if engineRead(t, a.P.StateFile()) != string(state) || engineRead(t, a.runtimeControlFile()) != control {
				t.Fatal("busy check changed installed state or control")
			}
			if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
				t.Fatal("busy update created installer materials")
			}
		})
	}
}

func TestV4LayoutInitialJournalWriteFailureLeavesNoGate(t *testing.T) {
	a, state := oldV4Fixture(t, 2, true)
	if err := os.MkdirAll(a.transactionFile(), 0700); err != nil {
		t.Fatal(err)
	}
	tx := &Transaction{ID: ID(), Action: "update", Previous: a.S, LayoutUpgrade: &layoutUpgrade{RawState: state, FromVersion: "4.2.2", OldRoot: a.oldLayoutRoot(), HadControl: true}}
	if err := a.saveTx(tx); err == nil {
		t.Fatal("unwritable journal was accepted")
	}
	if _, err := os.Stat(a.runtimeMaintenanceFile()); !os.IsNotExist(err) {
		t.Fatal("failed journal write created a maintenance gate")
	}
	if err := os.Remove(a.transactionFile()); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, a.P.StateFile()) != string(state) || a.hasPending() {
		t.Fatal("failed initial journal write changed state or orphaned a gate")
	}
}

func TestV4LayoutInitialGateFailureKeepsRecoverableJournal(t *testing.T) {
	a, state := oldV4Fixture(t, 2, true)
	layout := &layoutUpgrade{RawState: state, FromVersion: "4.2.2", OldRoot: a.oldLayoutRoot(), HadControl: true}
	if err := os.MkdirAll(a.runtimeMaintenanceFile(), 0700); err != nil {
		t.Fatal(err)
	}
	tx := &Transaction{ID: ID(), Action: "update", Previous: a.S, LayoutUpgrade: layout}
	if err := a.saveTx(tx); err == nil {
		t.Fatal("gate failure was not reported")
	}
	if err := a.checkRecoveryLayout(); err != nil {
		t.Fatal("failed gate write lost its recovery record:", err)
	}
	if err := os.Remove(a.runtimeMaintenanceFile()); err != nil {
		t.Fatal(err)
	}
	if err := a.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if engineRead(t, a.P.StateFile()) != string(state) || a.hasPending() {
		t.Fatal("initial gate recovery changed old state or left pending metadata")
	}
}
