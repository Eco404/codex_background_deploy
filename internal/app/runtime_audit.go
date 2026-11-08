package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

const (
	runtimeAuditQueue        = 64
	runtimeAuditFrameLimit   = 128 << 10
	runtimeAuditPendingLimit = 512
)

type runtimeAuditEvent struct {
	sequence  uint64
	epoch     uint64
	direction string
	data      []byte
	at        time.Time
	delivered bool
	duration  time.Duration
	failure   string
}

type runtimeAuditMessage struct {
	id               string
	method           string
	kind             string
	code             *int
	start            time.Time
	requestDirection string
	requestStarted   time.Time
	initialized      bool
	serverVersion    string
}

// Audit work is bounded and independent of transport. Slow storage or a full
// observation queue loses diagnostics, never a protocol message.
type runtimeAudit struct {
	id, binding string
	sink        io.WriteCloser
	queue       chan runtimeAuditEvent
	stop        chan string
	done        chan struct{}
	once        sync.Once
	sequence    atomic.Uint64
	dropped     atomic.Uint64
	oversized   atomic.Uint64
	gap         atomic.Uint64
	setup       func(*runtimeAudit)
	connected   func(*runtimeAudit)
}

func newRuntimeAudit(sink io.WriteCloser, binding string, setup func(*runtimeAudit)) *runtimeAudit {
	a := &runtimeAudit{id: ID(), binding: binding, sink: sink, queue: make(chan runtimeAuditEvent, runtimeAuditQueue), stop: make(chan string, 1), done: make(chan struct{}), setup: setup}
	go a.run()
	return a
}

func (a *App) startRuntimeAudit(binding string, args []string) *runtimeAudit {
	// Only retain the one caller environment field needed for this comparison.
	env := []string{"CODEX_INTERNAL_ORIGINATOR_OVERRIDE=" + os.Getenv("CODEX_INTERNAL_ORIGINATOR_OVERRIDE")}
	opened := time.Now().UTC()
	return newRuntimeAudit(a.RuntimeLog("bridge"), binding, func(log *runtimeAudit) {
		version := ""
		for _, b := range a.S.Bindings {
			if b.ID == binding {
				version = b.Version
				break
			}
		}
		log.write("connection_open", map[string]any{"observed_at": opened, "proxy_pid": os.Getpid(), "extension_version": version, "configured_cli_version": a.S.Codex.Version, "tool_version": Version})
		log.connected = func(log *runtimeAudit) {
			if err := a.runtimeRecordConnection(binding); err != nil {
				log.write("connection_record_unavailable", map[string]any{"action": "continue"})
			}
		}
		for _, difference := range a.runtimeLaunchDifferences(args, env) {
			log.write("startup_difference", map[string]any{"difference": difference, "action": "continue"})
		}
	})
}

func (a *runtimeAudit) enqueue(e runtimeAuditEvent) {
	if a == nil {
		return
	}
	select {
	case <-a.done:
		return
	default:
	}
	select {
	case a.queue <- e:
	default:
		a.dropped.Add(1)
		a.gap.Add(1)
	}
}

func (a *runtimeAudit) observe(direction string, data []byte) uint64 {
	if a == nil {
		return 0
	}
	if len(data) > runtimeAuditFrameLimit {
		a.oversized.Add(1)
		a.gap.Add(1)
		return 0
	}
	seq := a.sequence.Add(1)
	a.enqueue(runtimeAuditEvent{sequence: seq, epoch: a.gap.Load(), direction: direction, data: append([]byte(nil), data...), at: time.Now()})
	return seq
}

func (a *runtimeAudit) forwarded(sequence uint64, direction string, started time.Time, err error) {
	if a == nil || sequence == 0 {
		return
	}
	a.enqueue(runtimeAuditEvent{sequence: sequence, epoch: a.gap.Load(), direction: direction, delivered: true, at: time.Now(), duration: time.Since(started), failure: runtimeTransportFailure(err)})
}

func (a *runtimeAudit) close(reason string) {
	if a == nil {
		return
	}
	a.once.Do(func() { a.stop <- reason })
	// Process exit must not wait indefinitely on logging I/O.
	select {
	case <-a.done:
	case <-time.After(100 * time.Millisecond):
	}
}

func runtimeTransportFailure(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, io.ErrClosedPipe):
		return "closed_pipe"
	case errors.Is(err, os.ErrNotExist):
		return "socket_missing"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, io.ErrShortWrite):
		return "short_write"
	case websocket.CloseStatus(err) != -1:
		return "websocket_close_" + strconv.Itoa(int(websocket.CloseStatus(err)))
	default:
		return "io_error"
	}
}

func (a *runtimeAudit) write(event string, fields map[string]any) {
	fields["time"], fields["event"] = time.Now().UTC(), event
	fields["connection_id"], fields["binding_id"] = a.id, a.binding
	raw, _ := json.Marshal(fields)
	_, _ = a.sink.Write(append(raw, '\n'))
}

func runtimeAuditID(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	// Keep numeric and string IDs distinct. Long or unusual IDs are correlated
	// by digest, so arbitrary client content cannot become a log field.
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if len(s) <= 128 && runtimeAuditToken(s) {
			return "s:" + s
		}
		return "sha256:" + HashBytes(raw)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return "n:" + n.String()
	}
	return "sha256:" + HashBytes(raw)
}

func runtimeAuditToken(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_./-", r) {
			continue
		}
		return false
	}
	return true
}

func (a *runtimeAudit) run() {
	defer close(a.done)
	defer a.sink.Close()
	if a.setup != nil {
		a.setup(a)
	}
	pending := map[string]runtimeAuditMessage{}
	deliveries := map[uint64]runtimeAuditMessage{}
	var malformed, notifications, trackingLost uint64
	var lastDropped, lastOversized, lastSinkDrops uint64
	var lastMalformed, lastTrackingLost, epoch uint64
	refreshEpoch := func() {
		if current := a.gap.Load(); current != epoch {
			clear(pending)
			clear(deliveries)
			epoch = current
			a.write("audit_gap", map[string]any{"reason": "observation_skipped", "epoch": epoch})
		}
	}
	summary := func(force bool) {
		refreshEpoch()
		dropped, oversized := a.dropped.Load(), a.oversized.Load()
		sinkDrops := uint64(0)
		if sink, ok := a.sink.(interface{ DroppedWrites() uint64 }); ok {
			sinkDrops = sink.DroppedWrites()
		}
		if force || dropped != lastDropped || oversized != lastOversized || sinkDrops != lastSinkDrops || malformed != lastMalformed || trackingLost != lastTrackingLost {
			a.write("audit_summary", map[string]any{"queue_dropped": dropped, "oversized_skipped": oversized, "sink_dropped": sinkDrops, "malformed_skipped": malformed, "notifications": notifications, "tracking_lost": trackingLost, "pending_requests": len(pending)})
			lastDropped, lastOversized, lastSinkDrops = dropped, oversized, sinkDrops
			lastMalformed, lastTrackingLost = malformed, trackingLost
		}
	}
	handle := func(e runtimeAuditEvent) {
		if e.direction == "connect" {
			event := "transport_connected"
			if e.failure != "" {
				event = "transport_connect_failed"
			}
			a.write(event, map[string]any{"observed_at": e.at.UTC(), "connect_ms": e.duration.Milliseconds(), "failure": e.failure})
			if a.connected != nil && e.failure == "" {
				a.connected(a)
			}
			return
		}
		refreshEpoch()
		if e.epoch != epoch {
			return
		}
		if e.delivered {
			m, ok := deliveries[e.sequence]
			if !ok {
				return
			}
			delete(deliveries, e.sequence)
			fields := map[string]any{"sequence": e.sequence, "direction": e.direction, "request_id": m.id, "method": m.method, "write_ms": e.duration.Milliseconds(), "failure": e.failure}
			if m.code != nil {
				fields["error_code"] = *m.code
			}
			if !m.requestStarted.IsZero() {
				fields["elapsed_ms"] = e.at.Sub(m.requestStarted).Milliseconds()
			}
			a.write(m.kind+"_forwarded", fields)
			if m.initialized && e.failure == "" {
				a.write("client_initialized", map[string]any{"scope": "handshake_only", "app_server_version": m.serverVersion})
			}
			return
		}
		var envelope struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(e.data, &envelope) != nil {
			malformed++
			clear(pending)
			clear(deliveries)
			return
		}
		if e.epoch != a.gap.Load() {
			return
		}
		id := runtimeAuditID(envelope.ID)
		if id == "" {
			notifications++
			return
		}
		m := runtimeAuditMessage{id: id, start: e.at}
		if envelope.Method != "" {
			m.kind, m.method, m.requestDirection, m.requestStarted = "request", envelope.Method, e.direction, e.at
			if !runtimeAuditToken(m.method) {
				m.method = "unrecognized"
			}
			if len(pending) >= runtimeAuditPendingLimit {
				trackingLost++
				clear(pending)
				clear(deliveries)
				a.write("audit_gap", map[string]any{"reason": "pending_limit"})
				return
			} else {
				pending[e.direction+":"+id] = m
			}
		} else if len(envelope.Result) != 0 || envelope.Error != nil {
			m.kind = "response"
			opposite := "client_to_server"
			if e.direction == opposite {
				opposite = "server_to_client"
			}
			key := opposite + ":" + id
			if request, ok := pending[key]; ok {
				m.method, m.requestDirection, m.requestStarted = request.method, request.requestDirection, request.start
				delete(pending, key)
			}
			if envelope.Error != nil {
				m.code = &envelope.Error.Code
			}
			if m.method == "initialize" && m.requestDirection == "client_to_server" && m.code == nil {
				var result struct {
					UserAgent string `json:"userAgent"`
				}
				if json.Unmarshal(envelope.Result, &result) == nil && result.UserAgent != "" {
					m.initialized = true
					m.serverVersion = discoveryVersion.FindString(result.UserAgent)
				}
			}
		} else {
			malformed++
			clear(pending)
			clear(deliveries)
			return
		}
		if len(deliveries) >= runtimeAuditPendingLimit {
			trackingLost++
			clear(pending)
			clear(deliveries)
			a.write("audit_gap", map[string]any{"reason": "delivery_limit"})
			return
		} else {
			deliveries[e.sequence] = m
		}
		fields := map[string]any{"sequence": e.sequence, "direction": e.direction, "request_id": id, "method": m.method, "observed_at": e.at.UTC()}
		if m.code != nil {
			fields["error_code"] = *m.code
		}
		if m.kind == "response" && !m.requestStarted.IsZero() {
			fields["elapsed_ms"] = e.at.Sub(m.requestStarted).Milliseconds()
		}
		a.write(m.kind+"_observed", fields)
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case e := <-a.queue:
			handle(e)
		case <-tick.C:
			summary(false)
		case reason := <-a.stop:
			// The queue is bounded; drain only that many entries even if an output
			// goroutine is still completing as transport shuts down.
			for n := 0; n < runtimeAuditQueue; n++ {
				select {
				case e := <-a.queue:
					handle(e)
				default:
					n = runtimeAuditQueue
				}
			}
			summary(true)
			a.write("connection_close", map[string]any{"reason": reason, "pending_requests": len(pending)})
			return
		}
	}
}
