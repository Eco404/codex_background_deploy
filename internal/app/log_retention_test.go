package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestDailyLogsRetainSevenDatesAndOnlyOwnFiles(t *testing.T) {
	a := engineApp(t)
	log := a.RuntimeLog("bridge").(*rotatingLog)
	now := time.Date(2026, 11, 1, 23, 59, 0, 0, time.FixedZone("fixture", 8*3600))
	log.now = func() time.Time { return now }
	engineFile(t, filepath.Join(log.root, "bridge.log"), "previous log")
	engineFile(t, filepath.Join(log.root, "bridge.log.1"), "previous rotation")
	for _, name := range []string{"bridge.log", "bridge.log.1"} {
		if err := os.Chtimes(filepath.Join(log.root, name), now, now); err != nil {
			t.Fatal(err)
		}
	}
	unrelated := []string{"bridge-invalid.log", "bridge-2026-11-99.log", "bridge.log.2", "app-server-2026-01-01.log", "bridge-other-2026-01-01.log"}
	for _, name := range unrelated {
		engineFile(t, filepath.Join(log.root, name), "retain")
	}
	for i := 0; i < 10; i++ {
		_, _ = log.Write([]byte(fmt.Sprintf("date %d\n", i)))
		now = now.Add(24 * time.Hour)
	}
	files, err := filepath.Glob(filepath.Join(log.root, "bridge-2026-11-*.log"))
	if err != nil || len(files) != 8 { // Seven valid dates plus the unknown invalid date.
		t.Fatalf("wrong retention result: %v %v", files, err)
	}
	for day := 1; day <= 10; day++ {
		path := filepath.Join(log.root, fmt.Sprintf("bridge-2026-11-%02d.log", day))
		_, err := os.Stat(path)
		if (day <= 3 && !os.IsNotExist(err)) || (day > 3 && err != nil) {
			t.Errorf("wrong retained date %d: %v", day, err)
		}
	}
	for _, name := range []string{"bridge.log", "bridge.log.1"} {
		if _, err := os.Stat(filepath.Join(log.root, name)); !os.IsNotExist(err) {
			t.Fatalf("legacy stream file was not counted in retention: %s", name)
		}
	}
	for _, name := range unrelated {
		if b, err := os.ReadFile(filepath.Join(log.root, name)); err != nil || string(b) != "retain" {
			t.Errorf("unrelated file changed: %s %q %v", name, b, err)
		}
	}
}

func TestDailyLogHasNoFileSizeLimit(t *testing.T) {
	a := engineApp(t)
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	root := filepath.Join(a.P.Runtime, "logs")
	path := filepath.Join(root, "bridge-2026-11-08.log")
	payload := bytes.Repeat([]byte("x"), 17<<20)
	// A single large write and subsequent writers must all append in full.
	for _, data := range [][]byte{payload, []byte("same day\n"), []byte("still recording\n")} {
		log := a.RuntimeLog("bridge").(*rotatingLog)
		log.now = func() time.Time { return now }
		if n, err := log.Write(data); n != len(data) || err != nil || log.DroppedWrites() != 0 {
			t.Fatalf("write was not recorded: %d %v dropped=%d", n, err, log.DroppedWrites())
		}
	}
	raw, err := os.ReadFile(path)
	want := append(payload, []byte("same day\nstill recording\n")...)
	if err != nil || !bytes.Equal(raw, want) {
		t.Fatalf("large daily log was truncated: bytes=%d want=%d err=%v", len(raw), len(want), err)
	}
}

func TestDailyLogsExpireByCalendarDateEvenBelowFileLimit(t *testing.T) {
	dst, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, now := range []time.Time{
		time.Date(2026, 11, 8, 0, 5, 0, 0, time.FixedZone("fixture", 8*3600)),
		time.Date(2026, 3, 10, 0, 5, 0, 0, dst),
	} {
		t.Run(now.Format("2006-01-02 MST"), func(t *testing.T) {
			a := engineApp(t)
			log := a.RuntimeLog("bridge").(*rotatingLog)
			log.now = func() time.Time { return now }
			first := now.AddDate(0, 0, -6)
			fileName := func(date time.Time) string { return "bridge-" + date.Format("2006-01-02") + ".log" }
			keep := []string{fileName(first), "bridge.log"}
			remove := []string{fileName(first.AddDate(0, 0, -1)), fileName(now.AddDate(0, 0, 1)), "bridge.log.1"}
			for _, name := range append(keep, remove...) {
				engineFile(t, filepath.Join(log.root, name), "existing")
			}
			for name, date := range map[string]time.Time{"bridge.log": first, "bridge.log.1": first.AddDate(0, 0, -1)} {
				if err := os.Chtimes(filepath.Join(log.root, name), date, date); err != nil {
					t.Fatal(err)
				}
			}
			_, _ = log.Write([]byte("today\n"))
			for _, name := range keep {
				if got := engineRead(t, filepath.Join(log.root, name)); got != "existing" {
					t.Fatalf("recent file changed: %s %q", name, got)
				}
			}
			for _, name := range remove {
				if _, err := os.Stat(filepath.Join(log.root, name)); !os.IsNotExist(err) {
					t.Errorf("out-of-range file remains: %s %v", name, err)
				}
			}
			if got := engineRead(t, filepath.Join(log.root, fileName(now))); got != "today\n" {
				t.Fatalf("current log not written: %q", got)
			}
		})
	}
}

func TestDailyLogsLimitIncludesRecentUndatedFiles(t *testing.T) {
	a := engineApp(t)
	log := a.RuntimeLog("bridge").(*rotatingLog)
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	log.now = func() time.Time { return now }
	for day := 2; day <= 7; day++ {
		engineFile(t, filepath.Join(log.root, fmt.Sprintf("bridge-2026-11-%02d.log", day)), "recent")
	}
	for i, name := range []string{"bridge.log", "bridge.log.1"} {
		path := filepath.Join(log.root, name)
		engineFile(t, path, "recent")
		mtime := now.AddDate(0, 0, -i)
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = log.Write([]byte("current\n"))
	files, err := os.ReadDir(log.root)
	if err != nil || len(files) != 7 {
		t.Fatalf("file count limit not enforced: %v %v", files, err)
	}
	for _, name := range []string{"bridge.log", "bridge.log.1", "bridge-2026-11-04.log", "bridge-2026-11-05.log", "bridge-2026-11-06.log", "bridge-2026-11-07.log", "bridge-2026-11-08.log"} {
		if _, err := os.Stat(filepath.Join(log.root, name)); err != nil {
			t.Errorf("newest file missing: %s %v", name, err)
		}
	}
}

func TestDailyLogCleanupOfInactiveStreams(t *testing.T) {
	a := engineApp(t)
	root := filepath.Join(a.P.Runtime, "logs")
	now := time.Now()
	oldName := func(name string) string { return name + "-" + now.AddDate(0, 0, -7).Format("2006-01-02") + ".log" }
	streams := []string{"bridge", "app-server", "startup", "operations", "codexapp"}
	for _, name := range streams {
		engineFile(t, filepath.Join(root, oldName(name)), "expired")
	}
	installerLog := filepath.Join(a.P.Data, "logs", oldName("installer"))
	engineFile(t, installerLog, "installer archive")
	unknownLog := filepath.Join(root, oldName("unrelated"))
	engineFile(t, unknownLog, "unrelated")
	ctx, cancel := context.WithCancel(context.Background())
	done, ready := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		a.runtimeWatchWith(ctx, 20*time.Millisecond, func() (*fsnotify.Watcher, error) {
			close(ready)
			return nil, errors.New("watcher unavailable")
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("runtime watcher did not start")
	}
	for _, name := range streams {
		if _, err := os.Stat(filepath.Join(root, oldName(name))); !os.IsNotExist(err) {
			t.Errorf("startup left expired stream: %s %v", name, err)
		}
	}
	// An idle stream must also expire on a maintenance tick, without log writes.
	path := filepath.Join(root, oldName("codexapp"))
	engineFile(t, path, "expired")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("periodic cleanup did not expire an idle stream")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if engineRead(t, installerLog) != "installer archive" || engineRead(t, unknownLog) != "unrelated" {
		t.Fatal("runtime cleanup changed installer or unrelated files")
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 1 {
		t.Fatalf("cleanup created log files: %v %v", files, err)
	}
}

func TestDailyLogCleanupDoesNotRecreateMissingDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing", "logs")
	if err := pruneLogs(root, time.Now(), "bridge"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(root)); !os.IsNotExist(err) {
		t.Fatalf("cleanup created missing directory: %v", err)
	}
}

func TestDailyLogContendedDirectoryDoesNotWaitAcrossProcesses(t *testing.T) {
	const fixtureEnv = "CODEX_BG_LOG_CONTENTION_FIXTURE"
	if root := os.Getenv(fixtureEnv); root != "" {
		log := &rotatingLog{root: root, name: "bridge"}
		if n, err := log.Write([]byte("optional")); n != 8 || err != nil || log.DroppedWrites() != 1 {
			t.Fatalf("contended write escaped or was not counted: %d %v %d", n, err, log.DroppedWrites())
		}
		return
	}
	root := t.TempDir()
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDailyLogContendedDirectoryDoesNotWaitAcrossProcesses$")
	cmd.Env = append(os.Environ(), fixtureEnv+"="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("contended logging blocked or failed: %s %v", out, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("contended logger created artifacts: %v %v", entries, err)
	}
}

func TestDailyInstallerLogFollowsRelinkWithoutRecreatingArchives(t *testing.T) {
	a := engineApp(t)
	if err := a.ensureArtifacts(); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	log := a.InstallerLog("installer").(*rotatingLog)
	_, _ = log.Write([]byte("old binding\n"))
	a.S.Installer = filepath.Join(a.P.Home, "new-installer")
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	_, _ = log.Write([]byte("missing binding\n"))
	if directoryExists(a.S.Installer) || log.DroppedWrites() != 1 {
		t.Fatal("logger recreated archives or did not report unavailable storage")
	}
	root := filepath.Join(a.S.Installer, "installer-data")
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	_, _ = log.Write([]byte("new binding\n"))
	b, err := os.ReadFile(dailyLogPath(root, "installer"))
	if err != nil || string(b) != "new binding\n" {
		t.Fatalf("log did not follow new installer binding: %s %v", b, err)
	}
	b, err = os.ReadFile(dailyLogPath(a.P.Data, "installer"))
	if err != nil || strings.Contains(string(b), "new binding") || strings.Contains(string(b), "missing binding") {
		t.Fatalf("log wrote into old binding: %s %v", b, err)
	}
}
