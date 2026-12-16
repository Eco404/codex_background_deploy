package app

import (
	"encoding/json"
	"errors"
	"strings"
)

// Keep byte offsets while blanking comments; strip trailing commas outside strings.
func cleanJSONC(b []byte) ([]byte, error) {
	o := append([]byte{}, b...)
	in, escape := false, false
	for i := 0; i < len(o); i++ {
		c := o[i]
		if in {
			if escape {
				escape = false
			} else if c == '\\' {
				escape = true
			} else if c == '"' {
				in = false
			}
			continue
		}
		if c == '"' {
			in = true
			continue
		}
		if c == '/' && i+1 < len(o) && o[i+1] == '/' {
			o[i] = ' '
			i++
			for i < len(o) && o[i] != '\n' {
				o[i] = ' '
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(o) && o[i+1] == '*' {
			o[i] = ' '
			i++
			o[i] = ' '
			closed := false
			for i++; i < len(o); i++ {
				if o[i] == '*' && i+1 < len(o) && o[i+1] == '/' {
					o[i] = ' '
					i++
					o[i] = ' '
					closed = true
					break
				}
				if o[i] != '\n' {
					o[i] = ' '
				}
			}
			if !closed {
				return nil, errors.New("JSONC注释未闭合")
			}
		}
	}
	in = false
	escape = false
	for i, c := range o {
		if in {
			if escape {
				escape = false
			} else if c == '\\' {
				escape = true
			} else if c == '"' {
				in = false
			}
			continue
		}
		if c == '"' {
			in = true
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(o) && strings.ContainsRune(" \r\n\t", rune(o[j])) {
				j++
			}
			if j < len(o) && (o[j] == '}' || o[j] == ']') {
				o[i] = ' '
			}
		}
	}
	if !json.Valid(o) {
		return nil, errors.New("JSONC无效")
	}
	return o, nil
}

type jsonMember struct {
	key                    string
	start, end, valueStart int
}

func jsonMembers(b []byte) ([]jsonMember, int, error) {
	clean, e := cleanJSONC(b)
	if e != nil {
		return nil, 0, e
	}
	i := 0
	space := func() {
		for i < len(clean) && strings.ContainsRune(" \r\n\t", rune(clean[i])) {
			i++
		}
	}
	space()
	if i >= len(clean) || clean[i] != '{' {
		return nil, 0, errors.New("配置不是对象")
	}
	i++
	out := []jsonMember{}
	seen := map[string]bool{}
	for {
		space()
		if clean[i] == '}' {
			return out, i, nil
		}
		start := i
		d := json.NewDecoder(strings.NewReader(string(clean[i:])))
		var key string
		if e = d.Decode(&key); e != nil {
			return nil, 0, e
		}
		if seen[key] {
			return nil, 0, errors.New("JSONC重复键")
		}
		seen[key] = true
		i += int(d.InputOffset())
		space()
		if clean[i] != ':' {
			return nil, 0, errors.New("缺少冒号")
		}
		i++
		space()
		vs := i
		d = json.NewDecoder(strings.NewReader(string(clean[i:])))
		var raw json.RawMessage
		if e = d.Decode(&raw); e != nil {
			return nil, 0, e
		}
		i += int(d.InputOffset())
		out = append(out, jsonMember{key, start, i, vs})
		space()
		if clean[i] == ',' {
			i++
			continue
		}
		if clean[i] == '}' {
			return out, i, nil
		}
		return nil, 0, errors.New("配置成员分隔符无效")
	}
}

func removeJSONMember(out []byte, members []jsonMember, found, close int) []byte {
	m := members[found]
	start, end := m.start, m.end
	// Remove a following separator (including a trailing comma), or the
	// preceding separator for the last member. Comments outside the removed
	// member remain byte-for-byte intact.
	limit := close
	if found+1 < len(members) {
		limit = members[found+1].start
	}
	comma := jsonComma(out, m.end, limit)
	if comma >= 0 {
		out = append(out[:comma], out[comma+1:]...)
	} else if found > 0 {
		previous := members[found-1]
		i := jsonComma(out, previous.end, m.start)
		if i >= 0 {
			out = append(out[:i], out[i+1:]...)
			start--
			end--
		}
	}
	return append(out[:start], out[end:]...)
}

// Find punctuation only outside comments. Offset-preserving cleanJSONC intentionally
// blanks trailing commas as well, so it cannot distinguish them from comments.
func jsonComma(b []byte, start, end int) int {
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
