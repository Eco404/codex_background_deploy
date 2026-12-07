package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type auditBuffer struct{ bytes.Buffer }

func (*auditBuffer) Close() error { return nil }

func finishAudit(t *testing.T, a *runtimeAudit) {
	t.Helper()
	a.close("test_complete")
	select {
	case <-a.done:
	case <-time.After(time.Second):
		t.Fatal("audit did not finish")
	}
}

func auditRecords(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	var result []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("invalid audit JSON: %v", err)
		}
		result = append(result, record)
	}
	return result
}

func TestRuntimeAuditCorrelatesDirectionsAndOmitsBodies(t *testing.T) {
	sink := &auditBuffer{}
	a := newRuntimeAudit(sink, "extension", nil)
	frames := []struct{ direction, data string }{
		{"client_to_server", `{"id":1,"method":"turn/start","params":{"input":[{"text":"private-prompt"}]}}`},
		{"server_to_client", `{"id":1,"method":"item/commandExecution/requestApproval","params":{"command":"private-command"}}`},
		{"client_to_server", `{"id":1,"result":{"decision":"private-result"}}`},
		{"server_to_client", `{"id":1,"error":{"code":-32601,"message":"private-error"}}`},
		{"client_to_server", `{"id":"1","method":"initialize","params":{}}`},
		{"server_to_client", `{"id":"1","result":{"userAgent":"private-identity"}}`},
		{"server_to_client", `{"method":"item/delta","params":{"delta":"private-delta"}}`},
	}
	for _, f := range frames {
		seq := a.observe(f.direction, []byte(f.data))
		a.forwarded(seq, f.direction, time.Now(), nil)
	}
	finishAudit(t, a)
	if strings.Contains(sink.String(), "private-") {
		t.Fatal("payload leaked into metadata audit")
	}
	replies := map[string]string{}
	initialized := false
	for _, r := range auditRecords(t, sink.Bytes()) {
		if r["event"] == "response_forwarded" {
			replies[r["direction"].(string)+":"+r["request_id"].(string)] = r["method"].(string)
		}
		if r["event"] == "client_initialized" {
			initialized = true
		}
	}
	if replies["client_to_server:n:1"] != "item/commandExecution/requestApproval" || replies["server_to_client:n:1"] != "turn/start" || replies["server_to_client:s:1"] != "initialize" || !initialized {
		t.Fatalf("bad direction/id correlation: %v initialized=%v", replies, initialized)
	}
}

type blockedAuditSink struct {
	auditBuffer
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockedAuditSink) Write(b []byte) (int, error) {
	s.once.Do(func() { close(s.started); <-s.release })
	return s.auditBuffer.Write(b)
}

func TestRuntimeAuditFullQueueAndBlockedStorageNeverBlockProducer(t *testing.T) {
	sink := &blockedAuditSink{started: make(chan struct{}), release: make(chan struct{})}
	a := newRuntimeAudit(sink, "extension", func(a *runtimeAudit) { a.write("connection_open", map[string]any{}) })
	<-sink.started
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			a.observe("client_to_server", []byte(`{"id":1,"method":"thread/read"}`))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		close(sink.release)
		t.Fatal("logging stalled producer")
	}
	if a.dropped.Load() == 0 {
		close(sink.release)
		t.Fatal("queue not bounded")
	}
	close(sink.release)
	finishAudit(t, a)
	if !strings.Contains(sink.String(), "queue_dropped") {
		t.Fatal("lost diagnostics not reported")
	}
}

func TestRuntimeAuditUnparseableOrLargeFramesStillForward(t *testing.T) {
	frames := []string{`not-json`, `{"id":7,"method":"turn/start","params":{"input":"` + strings.Repeat("x", runtimeAuditFrameLimit) + `"}}`}
	socket := runtimeFixture(t, func(ctx context.Context, c *websocket.Conn) {
		c.SetReadLimit(64 << 20)
		for {
			_, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			if c.Write(ctx, websocket.MessageText, b) != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := runtimeConnect(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	in, w := io.Pipe()
	out, writer := io.Pipe()
	sink := &auditBuffer{}
	audit := newRuntimeAudit(sink, "extension", nil)
	result := make(chan error, 1)
	go func() { result <- runtimeProxyStreams(ctx, c, in, writer, audit, false); writer.Close() }()
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), runtimeAuditFrameLimit*2)
	for _, frame := range frames {
		if _, err := io.WriteString(w, frame+"\n"); err != nil {
			t.Fatal(err)
		}
		if !scanner.Scan() || scanner.Text() != frame {
			t.Fatal("audit modified or rejected raw frame")
		}
	}
	w.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	finishAudit(t, audit)
	if audit.oversized.Load() != 2 {
		t.Fatalf("oversized count=%d", audit.oversized.Load())
	}
	if strings.Contains(sink.String(), "not-json") || strings.Contains(sink.String(), strings.Repeat("x", 100)) {
		t.Fatal("skipped payload leaked")
	}
}

func TestRuntimeProxyTwoWindowsSameIDsAndIndependentDisconnect(t *testing.T) {
	socket := runtimeFixture(t, func(ctx context.Context, c *websocket.Conn) {
		for {
			_, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			var r struct {
				ID     int    `json:"id"`
				Params string `json:"params"`
			}
			json.Unmarshal(b, &r)
			reply, _ := json.Marshal(map[string]any{"id": r.ID, "result": r.Params})
			if c.Write(ctx, websocket.MessageText, reply) != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	type window struct {
		input  *io.PipeWriter
		output *bufio.Scanner
		result chan error
		audit  *runtimeAudit
		sink   *auditBuffer
	}
	open := func() *window {
		c, err := runtimeConnect(ctx, socket)
		if err != nil {
			t.Fatal(err)
		}
		r, w := io.Pipe()
		out, writer := io.Pipe()
		sink := &auditBuffer{}
		audit := newRuntimeAudit(sink, "same-binding", nil)
		x := &window{w, bufio.NewScanner(out), make(chan error, 1), audit, sink}
		go func() { x.result <- runtimeProxyStreams(ctx, c, r, writer, audit, false); writer.Close() }()
		return x
	}
	w1, w2 := open(), open()
	defer w1.input.Close()
	defer w2.input.Close()
	for _, pair := range []struct {
		w     *window
		value string
	}{{w1, "first"}, {w2, "second"}} {
		io.WriteString(pair.w.input, `{"id":1,"method":"thread/read","params":"`+pair.value+`"}`+"\n")
	}
	for _, pair := range []struct {
		w     *window
		value string
	}{{w1, "first"}, {w2, "second"}} {
		if !pair.w.output.Scan() || !strings.Contains(pair.w.output.Text(), pair.value) {
			t.Fatal("cross-window reply")
		}
	}
	w1.input.Close()
	if err := <-w1.result; err != nil {
		t.Fatal(err)
	}
	io.WriteString(w2.input, "{\"id\":1,\"method\":\"thread/read\",\"params\":\"still-running\"}\n")
	if !w2.output.Scan() || !strings.Contains(w2.output.Text(), "still-running") {
		t.Fatal("other window interrupted")
	}
	w2.input.Close()
	if err := <-w2.result; err != nil {
		t.Fatal(err)
	}
	finishAudit(t, w1.audit)
	finishAudit(t, w2.audit)
	if w1.audit.id == w2.audit.id {
		t.Fatal("connection IDs reused")
	}
}

func TestRuntimeProxyRecordFailureAndUnknownContractStillConnect(t *testing.T) {
	a := &App{P: Paths{Runtime: t.TempDir()}, S: State{Bindings: []Binding{{ID: "a1"}}}}
	a.P.Socket = runtimeFixture(t, runtimeResponder("idle"))
	if err := os.WriteFile(filepath.Join(a.P.Runtime, "connections"), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old; r.Close(); w.Close() }()
	out, writer := io.Pipe()
	a.Out = writer
	defer out.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- a.Proxy(ctx, "a1", []string{"-c", "unknown.secret=do-not-log", "app-server"})
		writer.Close()
	}()
	io.WriteString(w, "{\"id\":1,\"method\":\"initialize\",\"params\":{}}\n")
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() || !strings.Contains(scanner.Text(), `"id":1`) {
		t.Fatal("advisory failure blocked connection")
	}
	w.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dailyLogPath(a.P.Runtime, "bridge"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("connection_record_unavailable")) || !bytes.Contains(raw, []byte("startup_difference")) || bytes.Contains(raw, []byte("do-not-log")) {
		t.Fatalf("missing/redaction-invalid audit: %s", raw)
	}
}

func TestRuntimeAuditGapInvalidatesReusedRequestID(t *testing.T) {
	sink := &auditBuffer{}
	a := newRuntimeAudit(sink, "extension", nil)
	a.observe("client_to_server", []byte(`{"id":1,"method":"initialize"}`))
	// The missing large response and the next large request use the same ID.
	// Neither can be parsed by audit; a later reply must not inherit initialize.
	a.observe("server_to_client", bytes.Repeat([]byte("x"), runtimeAuditFrameLimit+1))
	a.observe("client_to_server", bytes.Repeat([]byte("y"), runtimeAuditFrameLimit+1))
	seq := a.observe("server_to_client", []byte(`{"id":1,"result":{}}`))
	a.forwarded(seq, "server_to_client", time.Now(), nil)
	finishAudit(t, a)
	if strings.Contains(sink.String(), "client_initialized") {
		t.Fatal("audit gap created false initialization success")
	}
	if !strings.Contains(sink.String(), "audit_gap") {
		t.Fatal("missing explicit gap")
	}
	for _, r := range auditRecords(t, sink.Bytes()) {
		if r["event"] == "response_observed" && r["method"] != "" {
			t.Fatal("stale request correlation")
		}
	}
}

func TestRuntimeAuditInvalidInitializationDoesNotClaimSuccess(t *testing.T) {
	for _, response := range []string{`{"id":1,"result":null}`, `{"id":1,"result":{}}`, `{"id":1,"error":{"code":-32603}}`} {
		sink := &auditBuffer{}
		a := newRuntimeAudit(sink, "extension", nil)
		a.observe("client_to_server", []byte(`{"id":1,"method":"initialize"}`))
		seq := a.observe("server_to_client", []byte(response))
		a.forwarded(seq, "server_to_client", time.Now(), nil)
		finishAudit(t, a)
		if strings.Contains(sink.String(), "client_initialized") {
			t.Fatalf("invalid initialization claimed success: %s", response)
		}
	}
}

func TestRuntimeAuditTrackingLimitRecovers(t *testing.T) {
	sink := &auditBuffer{}
	a := newRuntimeAudit(sink, "extension", nil)
	// Deliver into the worker's bounded queue at its processing pace, without
	// transport completion events, to exercise the outstanding-delivery limit.
	for i := 0; i <= runtimeAuditPendingLimit; i++ {
		a.queue <- runtimeAuditEvent{sequence: uint64(i + 1), direction: "server_to_client", data: []byte(`{"id":1,"result":{}}`), at: time.Now()}
	}
	a.queue <- runtimeAuditEvent{sequence: 10000, direction: "client_to_server", data: []byte(`{"id":2,"method":"thread/read"}`), at: time.Now()}
	a.queue <- runtimeAuditEvent{sequence: 10000, direction: "client_to_server", delivered: true, at: time.Now()}
	a.queue <- runtimeAuditEvent{sequence: 10001, direction: "server_to_client", data: []byte(`{"id":2,"result":{}}`), at: time.Now()}
	a.queue <- runtimeAuditEvent{sequence: 10001, direction: "server_to_client", delivered: true, at: time.Now()}
	finishAudit(t, a)
	recovered := false
	for _, r := range auditRecords(t, sink.Bytes()) {
		if r["event"] == "response_forwarded" && r["method"] == "thread/read" {
			recovered = true
		}
	}
	if !recovered || !strings.Contains(sink.String(), "delivery_limit") {
		t.Fatal("delivery observation did not recover after capacity gap")
	}
}

func TestRuntimeAuditConnectFailureHasTimingWithoutConnectionRecord(t *testing.T) {
	a := &App{P: Paths{Runtime: runtimeTestDir(t)}, S: State{Bindings: []Binding{{ID: "a1"}}}}
	a.P.Socket = filepath.Join(a.P.Runtime, "missing.sock")
	if err := a.Proxy(context.Background(), "a1", []string{"app-server"}); err == nil {
		t.Fatal("missing socket unexpectedly connected")
	}
	raw, err := os.ReadFile(dailyLogPath(a.P.Runtime, "bridge"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range auditRecords(t, raw) {
		if r["event"] == "transport_connect_failed" {
			found = r["failure"] == "socket_missing" && r["connect_ms"] != nil && r["observed_at"] != nil
		}
	}
	if !found {
		t.Fatalf("missing failure timing: %s", raw)
	}
	if _, err := os.Stat(filepath.Join(a.P.Runtime, "connections", "a1.json")); !os.IsNotExist(err) {
		t.Fatal("failed dial recorded as successful connection")
	}
}
