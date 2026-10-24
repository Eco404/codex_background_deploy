package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeLogWriteFailureDoesNotCloseChildOutput(t *testing.T) {
	a := engineApp(t)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	// /dev/full accepts open but rejects writes with ENOSPC.
	if err := os.Symlink("/dev/full", filepath.Join(a.P.Data, "logs", "child.log")); err != nil {
		t.Fatal(err)
	}
	log := a.RuntimeLog("child")
	defer log.Close()
	message := []byte("child keeps running\n")
	if n, err := log.Write(message); n != len(message) || err != nil {
		t.Fatalf("optional log failure reached child output: %d %v", n, err)
	}
}
