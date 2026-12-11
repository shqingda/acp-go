package main

import (
	"strings"
	"unicode"
)

// initialisms are words Go style writes in all caps (see "Initialisms" in
// the Go code review comments): sessionId becomes SessionID, not SessionId.
var initialisms = map[string]string{
	"id":   "ID",
	"ids":  "IDs",
	"url":  "URL",
	"uri":  "URI",
	"mcp":  "MCP",
	"http": "HTTP",
	"json": "JSON",
	"mime": "MIME",
	"api":  "API",
	"rfc":  "RFC",
}

// splitWords splits an identifier in any case style into lower-case words:
// "sessionId", "session_id", "SessionId" and "session/id" all give
// ["session" "id"].
func splitWords(s string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r):
			// Start a new word at a lower-to-upper boundary, and at the
			// last capital of a run followed by a lower-case letter
			// ("HTTPServer" -> "http", "server").
			if len(cur) > 0 {
				prev := rs[i-1]
				nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					flush()
				}
			}
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return words
}

// goName turns a schema name into an exported Go identifier.
func goName(s string) string {
	var b strings.Builder
	for _, w := range splitWords(s) {
		if up, ok := initialisms[w]; ok {
			b.WriteString(up)
			continue
		}
		rs := []rune(w)
		rs[0] = unicode.ToUpper(rs[0])
		b.WriteString(string(rs))
	}
	out := b.String()
	if out == "" {
		return "X"
	}
	if unicode.IsDigit([]rune(out)[0]) {
		out = "N" + out
	}
	return out
}
