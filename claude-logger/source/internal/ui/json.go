package ui

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

// displayJSON renders a JSON fragment for reading rather than for parsing:
// indented like ordinary JSON, but with string values decoded so escapes show
// as the characters they stand for, and strings containing line breaks shown
// as real multi-line text between """ fences. Key order is preserved. A
// fragment that doesn't parse falls back to prettyJSON.
func displayJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out strings.Builder
	if err := writeDisplayValue(dec, &out, 0); err != nil {
		return prettyJSON(raw)
	}
	if _, err := dec.Token(); err != io.EOF {
		return prettyJSON(raw)
	}
	return out.String()
}

// writeDisplayValue consumes one JSON value from dec and writes its display
// form. depth is the nesting level of the value's own line.
func writeDisplayValue(dec *json.Decoder, out *strings.Builder, depth int) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch v := tok.(type) {
	case json.Delim:
		return writeDisplayContainer(dec, out, depth, v)
	case string:
		writeDisplayString(out, v)
	case json.Number:
		out.WriteString(v.String())
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case nil:
		out.WriteString("null")
	}
	return nil
}

func writeDisplayContainer(dec *json.Decoder, out *strings.Builder, depth int, open json.Delim) error {
	closer := "}"
	if open == '[' {
		closer = "]"
	}
	out.WriteString(string(open))

	inner := strings.Repeat("  ", depth+1)
	first := true
	for dec.More() {
		if first {
			first = false
		} else {
			out.WriteString(",")
		}
		out.WriteString("\n")
		out.WriteString(inner)

		if open == '{' {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := keyTok.(string)
			out.WriteString(`"`)
			out.WriteString(key)
			out.WriteString(`": `)
		}
		if err := writeDisplayValue(dec, out, depth+1); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil { // the closing delimiter
		return err
	}
	if !first {
		out.WriteString("\n")
		out.WriteString(strings.Repeat("  ", depth))
	}
	out.WriteString(closer)
	return nil
}

// writeDisplayString writes a decoded string value: quoted on one line, or
// fenced with """ when it spans several lines. The content is written as is,
// so multi-line text keeps its own indentation.
func writeDisplayString(out *strings.Builder, s string) {
	if strings.ContainsAny(s, "\r\n") {
		out.WriteString("\"\"\"\n")
		out.WriteString(strings.ReplaceAll(s, "\r\n", "\n"))
		out.WriteString("\n\"\"\"")
		return
	}
	out.WriteString(`"`)
	out.WriteString(s)
	out.WriteString(`"`)
}

// toolView is one tool definition prepared for the tools section. Tools that
// don't have the usual name/description/input_schema shape (e.g. server
// tools) show their remaining fields as Extra.
type toolView struct {
	Name        string
	Description string
	Schema      string
	Extra       string
}

// toolViews parses each recorded tool definition for display. A definition
// that isn't a JSON object is shown whole as Extra.
func toolViews(tools []json.RawMessage) []toolView {
	views := make([]toolView, len(tools))
	for i, raw := range tools {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			views[i] = toolView{Name: "(unnamed tool)", Extra: displayJSON(raw)}
			continue
		}
		var v toolView
		v.Name = takeString(fields, "name")
		v.Description = takeString(fields, "description")
		if schema, ok := fields["input_schema"]; ok {
			v.Schema = displayJSON(schema)
			delete(fields, "input_schema")
		}
		if v.Name == "" {
			v.Name = takeString(fields, "type")
		}
		if v.Name == "" {
			v.Name = "(unnamed tool)"
		}
		if len(fields) > 0 {
			rest, _ := json.Marshal(fields)
			v.Extra = displayJSON(rest)
		}
		views[i] = v
	}
	return views
}

// takeString removes key from fields and returns its value if it is a JSON
// string; otherwise the field is left in place and "" is returned.
func takeString(fields map[string]json.RawMessage, key string) string {
	var s string
	if err := json.Unmarshal(fields[key], &s); err != nil {
		return ""
	}
	delete(fields, key)
	return s
}
