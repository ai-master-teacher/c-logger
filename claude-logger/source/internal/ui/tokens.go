package ui

import (
	"encoding/json"
	"strconv"
)

// tokenUsage mirrors the "usage" object of a response in formatted.json.
// The two breakdowns are pointers so the page can tell a missing breakdown
// (no sub-rows) from one whose counts are zero (sub-rows showing 0).
type tokenUsage struct {
	Input      int `json:"input_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
	Output     int `json:"output_tokens"`

	CacheWriteSplit *struct {
		FiveMin int `json:"ephemeral_5m_input_tokens"`
		OneHour int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`

	OutputDetails *struct {
		Thinking int `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

// OutputKept is the output that stays in the context for later turns: the
// thinking counts toward this turn only and is then dropped, as Claude Code's
// /context shows.
func (u tokenUsage) OutputKept() int {
	if u.OutputDetails == nil {
		return u.Output
	}
	return u.Output - u.OutputDetails.Thinking
}

// TotalContext is what the request leaves in the context window: the three
// input counts (cache reads still occupy the window) plus the kept output.
func (u tokenUsage) TotalContext() int {
	return u.Input + u.CacheRead + u.CacheWrite + u.OutputKept()
}

// parseUsage decodes a response's usage, or returns nil when the response
// carried none (errors, unparseable bodies, endpoints without usage). A
// literal null decodes to a nil pointer, so it counts as none too.
func parseUsage(raw json.RawMessage) *tokenUsage {
	if len(raw) == 0 {
		return nil
	}
	var u *tokenUsage
	if err := json.Unmarshal(raw, &u); err != nil {
		return nil
	}
	return u
}

// Tokens is the capture's response usage, or nil when there is none.
func (d formattedCapture) Tokens() *tokenUsage {
	return d.Response.tokens()
}

// tokens is the response's usage, or nil for a missing response or usage.
func (r *response) tokens() *tokenUsage {
	if r == nil {
		return nil
	}
	return parseUsage(r.Usage)
}

// compactTokens renders a count for the narrow list pane: 504, 26.7k, 1.3M.
func compactTokens(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	if tenths := (n + 50) / 100; tenths < 10000 {
		return tenthsString(tenths) + "k"
	}
	return tenthsString((n+50_000)/100_000) + "M"
}

// tenthsString renders a count of tenths with one decimal, dropping a ".0".
func tenthsString(tenths int) string {
	s := strconv.Itoa(tenths / 10)
	if frac := tenths % 10; frac != 0 {
		s += "." + strconv.Itoa(frac)
	}
	return s
}

// groupThousands renders an exact count with comma separators: 26,743.
func groupThousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
