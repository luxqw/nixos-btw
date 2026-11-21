package main

import (
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// fitTelegram is the last guard of every message sendMarkup sends: Telegram refuses a text over 4096 UTF-16 units, and
// answers 400 to a broken UTF-8 sequence or a cut HTML tag or entity. A text that fits is returned untouched (the digest
// is fitted by composeDigest, so for it this is a no-op); a longer one is cut at a line boundary (a single longer line, at a
// character boundary that is not inside a tag or an entity), the tags left open are closed, and «…» says it was cut.
func fitTelegram(text string) string {
	if visibleLen(text) <= maxMessageChars { // Telegram counts the text after the tags and entities are parsed
		return text
	}
	const mark = "\n…"
	lines := strings.Split(text, "\n")
	kept := ""
	n := 0
	for _, l := range lines {
		cand := l
		if n > 0 {
			cand = kept + "\n" + l
		}
		if utf16Len(cand+closingTags(cand)+mark) > maxMessageChars {
			break
		}
		kept, n = cand, n+1
	}
	if n == 0 { // the first line alone is too long
		kept = cutAtBoundary(lines[0], maxMessageChars-utf16Len(mark)-closingBudget)
		for utf16Len(kept+closingTags(kept)+mark) > maxMessageChars && kept != "" {
			kept = cutAtBoundary(kept, utf16Len(kept)-8)
		}
	}
	return kept + closingTags(kept) + mark
}

// closingBudget is what the closers of the tags Telegram's HTML subset allows may take (several nested ones).
const closingBudget = 40

var htmlTagRe = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9-]*)(?:\s[^<>]*)?>`)

// closingTags closes the tags the text leaves open, innermost first.
func closingTags(s string) string {
	var stack []string
	for _, m := range htmlTagRe.FindAllStringSubmatch(s, -1) {
		name := strings.ToLower(m[2])
		if m[1] == "" {
			stack = append(stack, name)
		} else if n := len(stack); n > 0 && stack[n-1] == name {
			stack = stack[:n-1]
		}
	}
	var b strings.Builder
	for i := len(stack) - 1; i >= 0; i-- {
		b.WriteString("</" + stack[i] + ">")
	}
	return b.String()
}

var entityTailRe = regexp.MustCompile(`&[#a-zA-Z0-9]{0,10}$`)

// cutAtBoundary keeps the longest prefix of s that is at most `units` UTF-16 units, ends on a whole character (never
// inside a surrogate pair or a UTF-8 sequence) and does not end inside an HTML tag or an entity.
func cutAtBoundary(s string, units int) string {
	if units <= 0 {
		return ""
	}
	n, end := 0, 0
	for end < len(s) {
		r, size := utf8.DecodeRuneInString(s[end:])
		w := utf16.RuneLen(r)
		if r == utf8.RuneError && size == 1 {
			w = 1 // a stray byte is sent as U+FFFD, one unit
		}
		if n+w > units {
			break
		}
		n, end = n+w, end+size
	}
	out := strings.ToValidUTF8(s[:end], "�")
	if i := strings.LastIndex(out, "<"); i >= 0 && !strings.Contains(out[i:], ">") {
		out = out[:i]
	}
	if loc := entityTailRe.FindStringIndex(out); loc != nil {
		out = out[:loc[0]]
	}
	return out
}
