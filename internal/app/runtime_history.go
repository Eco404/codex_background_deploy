package app

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// The initialize reply identifies the server on this connection, independently
// of the CLI currently selected by the user's shell.
func paginatedServer(frame []byte) (supported, initialized bool) {
	var reply struct {
		Result struct {
			UserAgent string `json:"userAgent"`
		} `json:"result"`
	}
	if json.Unmarshal(frame, &reply) != nil || reply.Result.UserAgent == "" {
		return false, false
	}
	product, _, _ := strings.Cut(reply.Result.UserAgent, " ")
	_, version, _ := strings.Cut(product, "/")
	core, _, _ := strings.Cut(version, "-")
	fields := strings.Split(core, ".")
	if len(fields) != 3 {
		return false, true
	}
	major, e1 := strconv.Atoi(fields[0])
	minor, e2 := strconv.Atoi(fields[1])
	_, e3 := strconv.Atoi(fields[2])
	return e1 == nil && e2 == nil && e3 == nil && (major > 0 || major == 0 && minor >= 172), true
}

func paginateThreadStart(frame []byte) []byte {
	// Most frames carry no history selection. Escaped property names are valid JSON.
	if !bytes.Contains(frame, []byte("historyMode")) && !bytes.ContainsRune(frame, '\\') {
		return frame
	}
	var req map[string]json.RawMessage
	if json.Unmarshal(frame, &req) != nil || len(req["id"]) == 0 || string(req["id"]) == "null" {
		return frame
	}
	var method string
	if json.Unmarshal(req["method"], &method) != nil || method != "thread/start" {
		return frame
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(req["params"], &params) != nil {
		return frame
	}
	var mode, source string
	if json.Unmarshal(params["historyMode"], &mode) != nil || mode != "legacy" || string(params["ephemeral"]) == "true" {
		return frame
	}
	if raw := params["threadSource"]; raw != nil && (json.Unmarshal(raw, &source) != nil || source != "" && source != "user") {
		return frame
	}
	params["historyMode"] = json.RawMessage(`"paginated"`)
	// RawMessage preserves unknown fields and full precision for numeric IDs.
	req["params"], _ = json.Marshal(params)
	out, _ := json.Marshal(req)
	return out
}
