package ui

import (
	"html"
	"regexp"
	"strings"
	"testing"
)

var jsonPreRe = regexp.MustCompile(`(?s)<pre class="json[^"]*">(.*?)</pre>`)

// pageJSONBlocks returns the display-JSON blocks on the page as a reader sees
// them (HTML entities decoded), in document order.
func pageJSONBlocks(page string) []string {
	var blocks []string
	for _, m := range jsonPreRe.FindAllStringSubmatch(page, -1) {
		blocks = append(blocks, html.UnescapeString(m[1]))
	}
	return blocks
}

// toolSections returns each tool's <details> element, in document order.
func toolSections(page string) []string {
	return regexp.MustCompile(`(?s)<details class="card tool-card"[^>]*>.*?</details>`).FindAllString(page, -1)
}

func TestJSON_EachToolIsAClosedCollapsibleSectionTitledWithItsName(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "tools": [
		{"name": "read_file", "description": "reads a file", "input_schema": {"type": "object"}},
		{"name": "bash", "description": "runs a command", "input_schema": {"type": "object"}}
	]}`)

	sections := toolSections(page)
	if len(sections) != 2 {
		t.Fatalf("tool sections = %d, want 2", len(sections))
	}
	for i, name := range []string{"read_file", "bash"} {
		if !strings.HasPrefix(sections[i], "<details class=\"card tool-card\">") {
			t.Errorf("tool %s should be closed by default", name)
		}
		if !strings.Contains(sections[i], "<summary>"+name+"</summary>") {
			t.Errorf("tool section %d should be titled %q, got:\n%s", i, name, sections[i])
		}
	}
	if strings.Contains(page, "<li><pre>") {
		t.Error("the bulleted tool list should be gone")
	}
}

func TestJSON_ToolDescriptionIsDecodedTextWithRealLineBreaks(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "tools": [
		{"name": "edit", "description": "Edits a file.\n\n# Usage\nPass \"path\" and \u003cpattern\u003e \u0026 more, C:\\dir", "input_schema": {"type": "object"}}
	]}`)

	assertLines(t, pageTextLines(page), []pageLine{
		{false, "Edits a file."},
		{false, ""},
		{true, "# Usage"},
		{false, `Pass "path" and <pattern> & more, C:\dir`},
	})
}

func TestJSON_ToolSchemaFollowsDescriptionAsIndentedJSON(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "tools": [
		{"name": "read_file", "description": "reads a file", "input_schema": {"type":"object","properties":{"path":{"type":"string","description":"the \"path\""}},"required":["path"]}}
	]}`)

	section := toolSections(page)[0]
	if strings.Index(section, "reads a file") > strings.Index(section, `<pre class="json`) {
		t.Errorf("description should come before the schema, got:\n%s", section)
	}
	blocks := pageJSONBlocks(page)
	if len(blocks) != 1 {
		t.Fatalf("json blocks = %d, want 1: %q", len(blocks), blocks)
	}
	want := `{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "the "path""
    }
  },
  "required": [
    "path"
  ]
}`
	if blocks[0] != want {
		t.Errorf("schema =\n%s\nwant\n%s", blocks[0], want)
	}
}

func TestJSON_StringEscapesShowAsRealCharacters(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "tools": [
		{"name": "t", "description": "d", "input_schema": {
			"quote": "say \"hi\"",
			"backslash": "a\\b",
			"lt": "\u003ctag\u003e",
			"amp": "x \u0026 y"
		}}
	]}`)

	got := pageJSONBlocks(page)[0]
	for _, want := range []string{
		`"quote": "say "hi""`,
		`"backslash": "a\b"`,
		`"lt": "<tag>"`,
		`"amp": "x & y"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("schema missing %q, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, `\u00`) {
		t.Errorf("schema still contains \\u escapes:\n%s", got)
	}
}

func TestJSON_MultiLineStringShowsAsRealLinesUnderItsKey(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "messages": [
		{"role": "assistant", "content": [
			{"type": "tool_use", "id": "toolu_1", "name": "write", "input": {"path": "a.txt", "content": "line one\n  indented \"two\"\nline three", "n": 3, "ok": true, "none": null}}
		]}
	]}`)

	got := pageJSONBlocks(page)
	if len(got) != 1 {
		t.Fatalf("json blocks = %d, want 1: %q", len(got), got)
	}
	want := `{
  "path": "a.txt",
  "content": """
line one
  indented "two"
line three
""",
  "n": 3,
  "ok": true,
  "none": null
}`
	if got[0] != want {
		t.Errorf("tool input =\n%s\nwant\n%s", got[0], want)
	}
}

func TestJSON_ParamsUseDisplayFormWithoutTouchingRawFile(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "params": {
		"stream": true,
		"metadata": {"user_id": "{\"device\":\"d1\"}"},
		"system_note": "a\nb"
	}}`)

	joined := strings.Join(pageJSONBlocks(page), "\n---\n")
	for _, want := range []string{`true`, `"{"device":"d1"}"`, "\"\"\"\na\nb\n\"\"\""} {
		if !strings.Contains(joined, want) {
			t.Errorf("params missing %q, got:\n%s", want, joined)
		}
	}
}

func TestJSON_EmptyContainersAndNestedArrays(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "tools": [
		{"name": "t", "description": "d", "input_schema": {"a": {}, "b": [], "c": [1, {"d": "x\ny"}]}}
	]}`)

	want := `{
  "a": {},
  "b": [],
  "c": [
    1,
    {
      "d": """
x
y
"""
    }
  ]
}`
	if got := pageJSONBlocks(page)[0]; got != want {
		t.Errorf("schema =\n%s\nwant\n%s", got, want)
	}
}

func TestJSON_ToolWithoutNameOrSchemaStillRenders(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "tools": [
		{"type": "web_search_20250305", "max_uses": 5}
	]}`)

	sections := toolSections(page)
	if len(sections) != 1 {
		t.Fatalf("tool sections = %d, want 1", len(sections))
	}
	for _, want := range []string{"web_search_20250305", `"max_uses": 5`} {
		if !strings.Contains(html.UnescapeString(sections[0]), want) {
			t.Errorf("tool section missing %q, got:\n%s", want, sections[0])
		}
	}
}
