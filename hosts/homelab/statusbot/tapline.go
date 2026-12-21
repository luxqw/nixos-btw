package main

// What a tap on a promise button does to the message text (brief v3, fix round 2): the line of that promise is struck through
// and an outcome follows it («1. Починить велосипед Анне · Anna, 04.11 → задача в SP»), and «↩ N · вернуть» takes both off again.
//
// The edit works on the message as Telegram holds it, text plus entities (no HTML round trip): the text is counted in UTF-16
// units, the way entities are, an insertion shifts the entities behind it and widens the ones it falls inside, and the struck
// line gets one `strikethrough` entity over the original line. The promises section is found by its «🤝 » title line and ends
// at the next blank line, so the «1.» of 🙋 is never touched.

import (
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

// tgEntity is a Telegram MessageEntity; only the fields the digest uses (bold, italic, strikethrough, text links, quotes).
type tgEntity struct {
	Type          string `json:"type"`
	Offset        int    `json:"offset"`
	Length        int    `json:"length"`
	URL           string `json:"url,omitempty"`
	Language      string `json:"language,omitempty"`
	CustomEmojiID string `json:"custom_emoji_id,omitempty"`
}

// tgText is a message's text with its entities.
type tgText struct {
	Text     string
	Entities []tgEntity
}

// tapLine says which line a tap changes: promise N, and the outcome that follows the struck-through line.
type tapLine struct {
	N       int
	Outcome string
}

const outcomeArrow = " → "

func toU16(s string) []uint16 { return utf16.Encode([]rune(s)) }

func fromU16(u []uint16) string { return string(utf16.Decode(u)) }

func hasPrefixU16(u, p []uint16) bool {
	if len(u) < len(p) {
		return false
	}
	for i := range p {
		if u[i] != p[i] {
			return false
		}
	}
	return true
}

// promiseLine finds the line of promise n in the promises section: the half-open range [start, end) in UTF-16 units, without
// the newline. ok is false when the message has no such line.
func promiseLine(u []uint16, n int) (start, end int, ok bool) {
	title, want := toU16("🤝 "), toU16(strconv.Itoa(n)+". ")
	in := false
	pos := 0
	for pos <= len(u) {
		e := pos
		for e < len(u) && u[e] != '\n' {
			e++
		}
		line := u[pos:e]
		switch {
		case !in:
			in = hasPrefixU16(line, title)
		case len(line) == 0: // a blank line ends the section
			return 0, 0, false
		case hasPrefixU16(line, want):
			return pos, e, true
		}
		pos = e + 1
	}
	return 0, 0, false
}

func sortEntities(es []tgEntity) {
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].Offset != es[j].Offset {
			return es[i].Offset < es[j].Offset
		}
		return es[i].Length > es[j].Length // the outer entity first
	})
}

// strikeLine strikes promise n's line through and adds « → outcome» after it. ok is false when the line is not there or already
// carries a strike-through (a repeated tap changes nothing).
func strikeLine(t tgText, n int, outcome string) (tgText, bool) {
	u := toU16(t.Text)
	start, end, ok := promiseLine(u, n)
	if !ok || strings.TrimSpace(outcome) == "" {
		return t, false
	}
	for _, e := range t.Entities {
		if e.Type == "strikethrough" && e.Offset == start {
			return t, false
		}
	}
	ins := toU16(outcomeArrow + outcome)
	d := len(ins)
	nu := make([]uint16, 0, len(u)+d)
	nu = append(nu, u[:end]...)
	nu = append(nu, ins...)
	nu = append(nu, u[end:]...)
	es := make([]tgEntity, 0, len(t.Entities)+1)
	for _, e := range t.Entities {
		switch {
		case e.Offset >= end:
			e.Offset += d
		case e.Offset < end && e.Offset+e.Length > end: // the insertion falls inside it (a quote around the line)
			e.Length += d
		}
		es = append(es, e)
	}
	es = append(es, tgEntity{Type: "strikethrough", Offset: start, Length: end - start})
	sortEntities(es)
	return tgText{Text: fromU16(nu), Entities: es}, true
}

// unstrikeLine undoes strikeLine: the strike-through of promise n's line and the « → outcome» after it go. ok is false when the
// line is not struck through (nothing to take back).
func unstrikeLine(t tgText, n int) (tgText, bool) {
	u := toU16(t.Text)
	start, end, ok := promiseLine(u, n)
	if !ok {
		return t, false
	}
	strike := -1
	for i, e := range t.Entities {
		if e.Type == "strikethrough" && e.Offset == start {
			strike = i
			break
		}
	}
	if strike < 0 {
		return t, false
	}
	cut := t.Entities[strike].Offset + t.Entities[strike].Length
	arrow := toU16(outcomeArrow)
	if cut > end || !hasPrefixU16(u[cut:], arrow) {
		return t, false
	}
	d := end - cut
	nu := make([]uint16, 0, len(u)-d)
	nu = append(nu, u[:cut]...)
	nu = append(nu, u[end:]...)
	es := make([]tgEntity, 0, len(t.Entities))
	for i, e := range t.Entities {
		if i == strike {
			continue
		}
		switch {
		case e.Offset >= end:
			e.Offset -= d
		case e.Offset <= cut && e.Offset+e.Length >= end: // it held the outcome (a quote around the line)
			e.Length -= d
		}
		es = append(es, e)
	}
	sortEntities(es)
	return tgText{Text: fromU16(nu), Entities: es}, true
}
