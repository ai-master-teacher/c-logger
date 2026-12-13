package ui

import "strings"

// textLine is one line of a text block, tagged so the page can style
// Markdown-style headings without interpreting any other Markdown.
type textLine struct {
	Text    string
	Heading bool
}

// textLines splits text into lines, keeping blank lines, and tags each line
// that starts with "#" as a heading. One trailing newline ends the last line
// rather than adding a blank one. The "#" stays in the text.
func textLines(text string) []textLine {
	raw := strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	lines := make([]textLine, len(raw))
	for i, line := range raw {
		lines[i] = textLine{Text: line, Heading: strings.HasPrefix(line, "#")}
	}
	return lines
}
