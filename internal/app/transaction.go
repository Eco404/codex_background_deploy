package app

import (
	"encoding/json"
	"errors"
	"os"
	"time"
)

type TxResource struct {
	ConfigMetadata       *ConfigFileMetadata `json:",omitempty"`
	ConfigFile           bool                `json:",omitempty"`
	Path, BackupID, Hash string
	Created              bool
	Deleted              bool
}
type Transaction struct {
	ID, Action      string
	Started         time.Time
	Previous        State
	Resources       []TxResource
	NewBindings     []string
	Stage           string
	PreviousControl *runtimeControl      `json:",omitempty"`
	CodexApp        *codexAppTransaction `json:",omitempty"`
	LayoutUpgrade   *layoutUpgrade       `json:",omitempty"`
}

func (a *App) saveTx(t *Transaction) error {
	if a.RuntimeProcess {
		return errors.New("后台自动维护不能创建安装器事务")
	}
	b, e := json.MarshalIndent(t, "", "  ")
	if e != nil {
		return e
	}
	// Record the service gate before the detailed journal. A process killed
	// during either write must not expose a partly switched deployment as ready.
	// Old 4.x cannot interpret that gate. Persist its full conversion journal
	// first so even a failed initial gate write is recoverable.
	if t.LayoutUpgrade != nil {
		if e = AtomicWrite(a.transactionFile(), b, 0600); e != nil {
			return e
		}
		return a.saveRuntimeMaintenance(maintenanceForTransaction(t))
	}
	if e = a.saveRuntimeMaintenance(maintenanceForTransaction(t)); e != nil {
		return e
	}
	return AtomicWrite(a.transactionFile(), b, 0600)
}
func (a *App) begin(action string) (*Transaction, error) {
	return a.beginWithLayout(action, nil)
}

func (a *App) beginWithLayout(action string, layout *layoutUpgrade) (*Transaction, error) {
	if e := a.EnsureData(); e != nil {
		return nil, e
	}
	if a.hasPending() {
		return nil, errors.New("存在未完成操作，先 recover")
	}
	raw, _ := json.Marshal(a.S)
	var old State
	_ = json.Unmarshal(raw, &old)
	if layout != nil {
		if err := json.Unmarshal(layout.RawState, &old); err != nil {
			return nil, err
		}
	}
	control, e := a.readRuntimeControl()
	if e != nil {
		return nil, e
	}
	if a.S.Installed && control.Mode != "normal" {
		return nil, errors.New("后台处于维护状态，请先 recover")
	}
	if layout != nil && !layout.HadControl && !layout.WasRunning {
		control.Desired, control.Status = "stopped", "stopped"
	}
	t := &Transaction{ID: ID(), Action: action, Started: time.Now().UTC(), Previous: old, PreviousControl: &control, LayoutUpgrade: layout}
	return t, a.saveTx(t)
}
func (a *App) txWrite(t *Transaction, path string, data []byte, mode os.FileMode, kind string) error {
	r := TxResource{Path: path, Hash: HashBytes(data), Created: true}
	if _, e := os.Lstat(path); e == nil {
		b, e := a.BackupFile(path, "transaction", t.ID)
		if e != nil {
			return e
		}
		r.BackupID = b.ID
		r.Created = false
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	t.Resources = append(t.Resources, r)
	if e := a.saveTx(t); e != nil {
		return e
	}
	if e := a.ReplaceBytes(path, data, mode); e != nil {
		return e
	}
	for i, f := range a.S.Files {
		if f.Path == path {
			a.S.Files[i] = ManagedFile{Path: path, Hash: r.Hash, Kind: kind}
			return a.Save()
		}
	}
	a.S.Files = append(a.S.Files, ManagedFile{Path: path, Hash: r.Hash, Kind: kind})
	return a.Save()
}
func (a *App) commit(t *Transaction) error {
	b, e := json.MarshalIndent(t, "", "  ")
	if e != nil {
		return e
	}
	a.archiveHistory(t, b)
	bs, e := a.Backups()
	if e != nil {
		return e
	}
	for _, backup := range bs {
		if backup.Ref == t.ID {
			backup.Ref = ""
			if t.Action == "update" {
				backup.Ref = "rollback:" + t.ID
			}
			if e = a.SaveBackup(backup); e != nil {
				return e
			}
		}
	}
	control, e := a.readRuntimeControl()
	if e != nil {
		return e
	}
	if control.Operation == t.ID {
		requireRunning := a.S.Installed && (t.Action == "install" || t.PreviousControl == nil || (t.PreviousControl.Desired == "running" && t.PreviousControl.Status != "failed" && t.PreviousControl.Status != "exhausted"))
		if e = a.finishRuntimeMaintenance(requireRunning); e != nil {
			return e
		}
	}
	completed := maintenanceForTransaction(t)
	completed.Completed = true
	if e = a.saveRuntimeMaintenance(completed); e != nil {
		return e
	}
	if e = a.finishCompletedTransaction(t.ID); e != nil {
		return e
	}
	return a.archiveUnusedBackups()
}
