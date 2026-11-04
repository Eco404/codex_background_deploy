package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeMaintenanceDoesNotReadInstallerJournal(t *testing.T) {
	a := engineApp(t)
	engineFile(t, a.transactionFile(), "{broken installer-only data")
	service := *a
	service.RuntimeProcess = true
	if service.hasPending() || service.pendingBlocksCoreStart() || service.codexAppMaintenancePending() {
		t.Fatal("service inspected the disposable installer journal")
	}
	if pending, err := service.codexProxyMaintenancePending(); pending || err != nil {
		t.Fatalf("service proxy inspected installer data: %v %v", pending, err)
	}
	if !a.hasPending() {
		t.Fatal("explicit installer inspection ignored its corrupt journal")
	}
	if err := os.RemoveAll(a.P.Data); err != nil {
		t.Fatal(err)
	}
	if service.pendingBlocksCoreStart() {
		t.Fatal("deleted installer directory blocked service startup")
	}
	if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
		t.Fatalf("service recreated installer data: %v", err)
	}
}

func TestRuntimeMaintenanceSurvivesLostActiveJournal(t *testing.T) {
	for _, action := range []string{"update", "codex-proxy-configure", "codexapp-update"} {
		t.Run(action, func(t *testing.T) {
			a := engineApp(t)
			tx := &Transaction{ID: ID(), Action: action, Stage: "preparing"}
			if strings.HasPrefix(action, "codexapp-") {
				tx.CodexApp = &codexAppTransaction{}
			}
			if err := a.saveTx(tx); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(a.P.Data); err != nil {
				t.Fatal(err)
			}
			service := *a
			service.RuntimeProcess = true
			if !service.hasPending() {
				t.Fatal("missing installer journal erased the service maintenance gate")
			}
			if blocked := service.pendingBlocksCoreStart(); blocked == (tx.CodexApp != nil) {
				t.Fatalf("wrong core isolation for %s: blocked=%v", action, blocked)
			}
			if tx.CodexApp != nil && service.checkCodexAppStartupMaintenance() == nil {
				t.Fatal("Web started during interrupted Web maintenance")
			}
			pending, err := service.codexProxyMaintenancePending()
			if err != nil || pending != strings.HasPrefix(action, "codex-proxy-") {
				t.Fatalf("proxy maintenance lost: %v %v", pending, err)
			}
			if err := a.recoverLocked(context.Background()); err == nil || !strings.Contains(err.Error(), "事务已丢失") {
				t.Fatalf("recovery misreported missing transaction: %v", err)
			}
			if _, err := os.Stat(a.runtimeMaintenanceFile()); err != nil {
				t.Fatal("failed recovery removed safety gate", err)
			}
		})
	}
}

func TestRuntimeMaintenanceCompletedCleanupNeverReplaysRollback(t *testing.T) {
	for _, journalPresent := range []bool{true, false} {
		t.Run(map[bool]string{true: "journal-present", false: "journal-gone"}[journalPresent], func(t *testing.T) {
			a := engineApp(t)
			path := filepath.Join(a.P.Runtime, "keep-config")
			engineFile(t, path, "current value")
			tx := &Transaction{ID: ID(), Action: "update", Resources: []TxResource{{Path: path, Created: true, Hash: HashBytes([]byte("current value"))}}}
			if err := a.saveTx(tx); err != nil {
				t.Fatal(err)
			}
			m := maintenanceForTransaction(tx)
			m.Completed = true
			if err := a.saveRuntimeMaintenance(m); err != nil {
				t.Fatal(err)
			}
			if !journalPresent {
				if err := os.RemoveAll(a.P.Data); err != nil {
					t.Fatal(err)
				}
			}
			service := *a
			service.RuntimeProcess = true
			if service.hasPending() || service.pendingBlocksCoreStart() {
				t.Fatal("completed cleanup blocked the installed service")
			}
			if !a.hasPending() {
				t.Fatal("installer did not offer cleanup for the completed gate")
			}
			if err := a.recoverLocked(context.Background()); err != nil {
				t.Fatal(err)
			}
			if engineRead(t, path) != "current value" {
				t.Fatal("completed recovery replayed rollback")
			}
			if a.hasPending() {
				t.Fatal("completed cleanup left a pending gate")
			}
			if !journalPresent {
				if _, err := os.Stat(a.P.Data); !os.IsNotExist(err) {
					t.Fatal("cleanup recreated deleted installer data", err)
				}
			}
		})
	}
}

func TestRuntimeMaintenanceRejectsMissingOrMismatchedRecovery(t *testing.T) {
	a := engineApp(t)
	tx := &Transaction{ID: ID(), Action: "update"}
	if err := a.saveTx(tx); err != nil {
		t.Fatal(err)
	}
	foreign := *tx
	foreign.ID = ID()
	raw, _ := json.Marshal(foreign)
	engineFile(t, a.transactionFile(), string(raw))
	if err := a.recoverLocked(context.Background()); err == nil {
		t.Fatal("mismatched transaction accepted")
	}
	m := maintenanceForTransaction(tx)
	m.Completed = true
	if err := a.saveRuntimeMaintenance(m); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverLocked(context.Background()); err == nil {
		t.Fatal("completed cleanup removed an unrelated transaction")
	}
	if _, err := os.Stat(a.runtimeMaintenanceFile()); err != nil {
		t.Fatal("mismatched cleanup removed marker", err)
	}
}

func TestRuntimeMaintenanceUnknownStateFailsClosed(t *testing.T) {
	for _, raw := range []string{"{broken", `{"schema":1,"id":"abc","action":"unknown"}`, `{"schema":1,"id":"abc","action":"codexapp-update","codexapp":false}`} {
		a := engineApp(t)
		a.RuntimeProcess = true
		engineFile(t, a.runtimeMaintenanceFile(), raw)
		if !a.hasPending() || !a.pendingBlocksCoreStart() || !a.codexAppMaintenancePending() || a.checkCodexAppStartupMaintenance() == nil {
			t.Fatalf("invalid runtime gate allowed startup: %s", raw)
		}
		if _, err := a.codexProxyMaintenancePending(); err == nil {
			t.Fatal("invalid runtime gate allowed proxy launch")
		}
	}
}

func TestRuntimeMaintenanceGatePrecedesFullJournal(t *testing.T) {
	a := engineApp(t)
	if err := os.MkdirAll(a.transactionFile(), 0700); err != nil {
		t.Fatal(err)
	}
	tx := &Transaction{ID: ID(), Action: "update"}
	if err := a.saveTx(tx); err == nil {
		t.Fatal("expected journal write failure")
	}
	m, err := a.readRuntimeMaintenance()
	if err != nil || m == nil || m.ID != tx.ID {
		t.Fatalf("failed journal write lost gate: %+v %v", m, err)
	}
	service := *a
	service.RuntimeProcess = true
	if err := service.saveTx(tx); err == nil {
		t.Fatal("service wrote installer transaction")
	}
}

func TestRuntimeMaintenanceRecoverySuffixCanPrecedeJournal(t *testing.T) {
	a, prefix, _ := codexAppLifecycleFixture(t, false)
	before, err := codexAppTreeHash(prefix)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := a.beginCodexAppTransaction("update", prefix, false, false)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate interruption after the runtime gate was written while the
	// installer's earlier journal still describes candidate preparation.
	m := maintenanceForTransaction(tx)
	m.Action += "-restored"
	m.Stage = "completed"
	if err = a.saveRuntimeMaintenance(m); err != nil {
		t.Fatal(err)
	}
	if err = a.recoverLocked(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, err := codexAppTreeHash(prefix)
	if err != nil || before != after || a.hasPending() {
		t.Fatalf("interrupted recovery did not preserve Web package and clear gate: %v", err)
	}
}
