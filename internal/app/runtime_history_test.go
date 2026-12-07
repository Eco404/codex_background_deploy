package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPaginatePluginThreadStart(t *testing.T) {
	frame := `{ "id":9007199254740997,"method":"thread/start","params":{"threadSource":"user","historyMode":"legacy","config":{"historyMode":"legacy"},"testUnknown":9007199254740999} }`
	got := paginateThreadStart([]byte(frame))
	var req struct {
		ID     uint64
		Params struct {
			HistoryMode string
			TestUnknown uint64
			Config      struct{ HistoryMode string }
		}
	}
	if err := json.Unmarshal(got, &req); err != nil || req.ID != 9007199254740997 || req.Params.TestUnknown != 9007199254740999 || req.Params.HistoryMode != "paginated" || req.Params.Config.HistoryMode != "legacy" {
		t.Fatalf("incorrect forwarded request: %s (%v)", got, err)
	}
	for _, unchanged := range []string{
		strings.Replace(frame, `"user"`, `"automation"`, 1),
		strings.Replace(frame, `"user"`, `"user","ephemeral":true`, 1),
		strings.Replace(frame, "thread/start", "thread/resume", 1),
		strings.Replace(frame, "thread/start", "thread/fork", 1),
		strings.Replace(frame, `"historyMode":"legacy",`, "", 1),
		strings.Replace(frame, `"legacy"`, `"paginated"`, 1),
		frame[:len(frame)-1],
	} {
		if got := string(paginateThreadStart([]byte(unchanged))); got != unchanged {
			t.Fatalf("changed passthrough frame: %s", got)
		}
	}
}

func TestPaginatedServerHandshake(t *testing.T) {
	for version, want := range map[string]bool{"0.172.0": true, "0.174.0": true, "0.100.0": false, "unknown": false} {
		ok, seen := paginatedServer([]byte(`{"id":1,"result":{"userAgent":"codex_vscode/` + version + ` (linux)"}}`))
		if !seen || ok != want {
			t.Fatalf("server %s: %v %v", version, ok, seen)
		}
	}
}
