package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var codexProxyEnvKeys = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy", "NO_PROXY", "no_proxy"}
var codexProxyEnvAssignment = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=(.*)$`)

type proxyEnvLine struct {
	index      int
	raw, value string
}

func parseProxyEnv(raw []byte) (map[string]proxyEnvLine, error) {
	if strings.ContainsRune(string(raw), '\x00') {
		return nil, errors.New(".env 含 NUL 字节")
	}
	wanted := map[string]bool{}
	for _, k := range codexProxyEnvKeys {
		wanted[k] = true
	}
	out := map[string]proxyEnvLine{}
	lines := strings.Split(string(raw), "\n")
	skipThrough := -1
	for i, line := range lines {
		if i <= skipThrough {
			continue
		}
		line = strings.TrimSuffix(line, "\r")
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		match := codexProxyEnvAssignment.FindStringSubmatch(line)
		if match == nil {
			for k := range wanted {
				if trim == k || strings.HasPrefix(trim, k+" ") {
					return nil, errors.New(".env 代理赋值格式含糊")
				}
			}
			continue
		}
		rawValue := strings.TrimSpace(match[2])
		value, err := proxyEnvValue(rawValue)
		if !wanted[match[1]] && err != nil && len(rawValue) > 0 && (rawValue[0] == '\'' || rawValue[0] == '"') && proxyClosingQuote(rawValue, 1, rawValue[0]) < 0 {
			// Valid unrelated multiline values are preserved and skipped. A
			// line inside one must never be interpreted as a proxy assignment.
			found := false
			for j := i + 1; j < len(lines); j++ {
				if end := proxyClosingQuote(lines[j], 0, rawValue[0]); end >= 0 {
					tail := strings.TrimSpace(lines[j][end+1:])
					if tail != "" && !strings.HasPrefix(tail, "#") {
						break
					}
					skipThrough = j
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf(".env 第 %d 行的多行值未明确闭合", i+1)
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf(".env 第 %d 行含多行或含糊的赋值，未修改", i+1)
		}
		if !wanted[match[1]] {
			continue
		}
		if _, ok := out[match[1]]; ok {
			return nil, fmt.Errorf(".env 代理键 %s 重复，未修改", match[1])
		}
		out[match[1]] = proxyEnvLine{i, line, value}
	}
	return out, nil
}
func proxyEnvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if raw[0] == '\'' || raw[0] == '"' {
		quote := raw[0]
		end := -1
		for i := 1; i < len(raw); i++ {
			if quote == '"' && raw[i] == '\\' {
				i++
				continue
			}
			if raw[i] == quote {
				end = i
				break
			}
		}
		if end < 0 {
			return "", errors.New("多行值")
		}
		tail := strings.TrimSpace(raw[end+1:])
		if tail != "" && !strings.HasPrefix(tail, "#") {
			return "", errors.New("引号后的内容含糊")
		}
		if quote == '\'' {
			return raw[1:end], nil
		}
		decoded, err := strconv.Unquote(raw[:end+1])
		return decoded, err
	}
	if i := strings.Index(raw, "#"); i >= 0 {
		raw = raw[:i]
	}
	if strings.HasSuffix(strings.TrimSpace(raw), "\\") || strings.ContainsAny(raw, "'\"") {
		return "", errors.New("多行或含糊赋值")
	}
	return strings.TrimSpace(raw), nil
}
func proxyDesired(before []byte, kind, proxy string) (map[string]proxyValue, error) {
	out := map[string]proxyValue{}
	if kind == "settings" {
		b, _ := json.Marshal(proxy)
		out["http.proxy"] = proxyValue{true, string(b)}
		out["http.proxySupport"] = proxyValue{true, `"override"`}
		out["http.fetchAdditionalSupport"] = proxyValue{true, "true"}
		return out, nil
	}
	env, err := parseProxyEnv(before)
	if err != nil {
		return nil, err
	}
	bypass := []string{}
	seen := map[string]bool{}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		raw := env[key].value
		if strings.ContainsAny(raw, "$`'\"\\\r\n") {
			return nil, errors.New("NO_PROXY 含变量引用或复杂表达式，请先改为明确的主机列表")
		}
		for _, item := range strings.Split(raw, ",") {
			item = strings.TrimSpace(item)
			if item != "" && !seen[item] {
				seen[item] = true
				bypass = append(bypass, item)
			}
		}
	}
	for _, item := range []string{"localhost", "127.0.0.1", "::1"} {
		if !seen[item] {
			seen[item] = true
			bypass = append(bypass, item)
		}
	}
	for _, key := range codexProxyEnvKeys {
		value := proxy
		if strings.EqualFold(key, "no_proxy") {
			value = strings.Join(bypass, ",")
		}
		out[key] = proxyValue{true, key + "='" + value + "'"}
	}
	return out, nil
}
func proxyFields(raw []byte, kind string, keys map[string]proxyValue) (map[string]proxyValue, error) {
	out := map[string]proxyValue{}
	if kind == "env" {
		env, err := parseProxyEnv(raw)
		if err != nil {
			return nil, err
		}
		for key := range keys {
			if line, ok := env[key]; ok {
				out[key] = proxyValue{true, line.raw}
			} else {
				out[key] = proxyValue{}
			}
		}
		return out, nil
	}
	members, _, err := jsonMembers(raw)
	if err != nil {
		return nil, err
	}
	for key := range keys {
		out[key] = proxyValue{}
	}
	for _, m := range members {
		if _, ok := keys[m.key]; ok {
			out[m.key] = proxyValue{true, string(raw[m.valueStart:m.end])}
		}
	}
	return out, nil
}
func proxyPatch(raw []byte, kind string, values map[string]proxyValue) ([]byte, error) {
	if kind == "env" {
		env, err := parseProxyEnv(raw)
		if err != nil {
			return nil, err
		}
		lines := strings.Split(string(raw), "\n")
		remove := map[int]bool{}
		for _, key := range sortedProxyKeys(values) {
			value := values[key]
			if old, ok := env[key]; ok {
				if value.Present {
					ending := ""
					if strings.HasSuffix(lines[old.index], "\r") {
						ending = "\r"
					}
					lines[old.index] = value.Raw + ending
				} else {
					remove[old.index] = true
				}
			} else if value.Present {
				if len(lines) > 0 && lines[len(lines)-1] == "" {
					lines = append(lines[:len(lines)-1], value.Raw, "")
				} else {
					lines = append(lines, value.Raw, "")
				}
			}
		}
		out := make([]string, 0, len(lines))
		for i, line := range lines {
			if !remove[i] {
				out = append(out, line)
			}
		}
		return []byte(strings.Join(out, "\n")), nil
	}
	out := append([]byte{}, raw...)
	for _, key := range sortedProxyKeys(values) {
		value := values[key]
		members, close, err := jsonMembers(out)
		if err != nil {
			return nil, err
		}
		found := -1
		for i, m := range members {
			if m.key == key {
				found = i
				break
			}
		}
		if found >= 0 {
			m := members[found]
			if value.Present {
				out = append(append(append([]byte{}, out[:m.valueStart]...), []byte(value.Raw)...), out[m.end:]...)
				continue
			}
			start, end := m.start, m.end
			// Remove a following separator (including a trailing comma), or the
			// preceding separator for the last member. Comments outside the removed
			// member remain byte-for-byte intact.
			limit := close
			if found+1 < len(members) {
				limit = members[found+1].start
			}
			comma := proxyJSONComma(out, m.end, limit)
			if comma >= 0 {
				out = append(out[:comma], out[comma+1:]...)
			} else if found > 0 {
				previous := members[found-1]
				i := proxyJSONComma(out, previous.end, m.start)
				if i >= 0 {
					out = append(out[:i], out[i+1:]...)
					start--
					end--
				}
			}
			out = append(out[:start], out[end:]...)
		} else if value.Present {
			if len(members) > 0 {
				last := members[len(members)-1]
				hasComma := proxyJSONComma(out, last.end, close) >= 0
				if !hasComma {
					out = append(out[:last.end], append([]byte{','}, out[last.end:]...)...)
					close++
				}
			}
			keyJSON, _ := json.Marshal(key)
			insertion := []byte("\n  " + string(keyJSON) + ": " + value.Raw + "\n")
			out = append(out[:close], append(insertion, out[close:]...)...)
		}
		if _, _, err := jsonMembers(out); err != nil {
			return nil, errors.New("无法安全修改 JSONC 代理字段")
		}
	}
	return out, nil
}

// Find punctuation only outside comments. Offset-preserving cleanJSONC intentionally
// blanks trailing commas as well, so it cannot distinguish them from comments.
func proxyJSONComma(b []byte, start, end int) int {
	for i := start; i < end; i++ {
		if b[i] == '/' && i+1 < end {
			if b[i+1] == '/' {
				for i < end && b[i] != '\n' {
					i++
				}
				continue
			}
			if b[i+1] == '*' {
				i += 2
				for i+1 < end && !(b[i] == '*' && b[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		if b[i] == ',' {
			return i
		}
	}
	return -1
}

func proxyClosingQuote(raw string, start int, quote byte) int {
	for i := start; i < len(raw); i++ {
		if quote == '"' && raw[i] == '\\' {
			i++
			continue
		}
		if raw[i] == quote {
			return i
		}
	}
	return -1
}
