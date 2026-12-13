package ui

import (
	"bytes"
	"encoding/json"
	"strings"
)

// rawLines locates elements of the recorded request inside the pretty-printed
// text the Raw request tab shows. Line numbers are 1-based; 0 means the
// element could not be located, so callers can leave its button out.
type rawLines struct {
	keys   map[string]int   // top-level key -> line of the key
	arrays map[string][]int // top-level key -> line of each element, for array values
}

// locateRawLines scans the display form of a recorded request body. Because
// that form is produced by json.Indent, its layout is fixed: top-level keys
// sit at two spaces of indent, array elements under them at four, and
// strings never contain a raw newline. A body that isn't a JSON object
// yields no locations.
func locateRawLines(body []byte) rawLines {
	loc := rawLines{keys: map[string]int{}, arrays: map[string][]int{}}
	pretty, ok := indentJSON(bytes.TrimSpace(body))
	if !ok {
		return loc
	}
	lines := strings.Split(string(pretty), "\n")
	if lines[0] != "{" {
		return loc
	}

	current, inArray := "", false
	for i, line := range lines {
		n := i + 1
		switch {
		case strings.HasPrefix(line, `  "`):
			var key string
			if err := json.NewDecoder(strings.NewReader(line[2:])).Decode(&key); err != nil {
				current, inArray = "", false
				continue
			}
			current, inArray = key, strings.HasSuffix(line, "[")
			loc.keys[key] = n
			delete(loc.arrays, key) // a repeated key: the last one wins, as when parsed
			if inArray {
				loc.arrays[key] = []int{}
			}
		case inArray && len(line) > 4 && strings.HasPrefix(line, "    ") && line[4] != ' ' && line[4] != ']' && line[4] != '}':
			loc.arrays[current] = append(loc.arrays[current], n)
		}
	}
	return loc
}

// Param is the line of a top-level key, e.g. a param.
func (l rawLines) Param(key string) int { return l.keys[key] }

// System is the line of the i-th system block. A system prompt recorded as a
// plain string has a single block, which maps to the `system` key's line.
func (l rawLines) System(i int) int {
	if _, isArray := l.arrays["system"]; !isArray && i == 0 {
		return l.keys["system"]
	}
	return l.element("system", i)
}

// Tool is the line of the i-th tool definition.
func (l rawLines) Tool(i int) int { return l.element("tools", i) }

// Message is the line of the i-th message.
func (l rawLines) Message(i int) int { return l.element("messages", i) }

func (l rawLines) element(key string, i int) int {
	if elems := l.arrays[key]; i >= 0 && i < len(elems) {
		return elems[i]
	}
	return 0
}
