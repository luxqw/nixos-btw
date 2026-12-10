package main

// The structured form of the gateway's other messages (dispatcher statusbot-vpn 01, docs/brief-v3-contract.md § "Sections
// of the other messages"): the 18:00 question batch, an urgent question, «Пока тебя не было» and a voice-launch offer
// carry, next to their plain `text`, a `head`, the brief v3 `sections` and an optional `foot`. They are drawn with the
// brief's own renderSection (one escaping path: the gateway sends plain text, statusbot escapes). A gateway that sends
// no `sections` gets the plain-lines rendering of `text`, as before.

import (
	"encoding/json"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

type richHead struct {
	Emoji string `json:"emoji"`
	Title string `json:"title"`
}

// richMessage is the decoded structured form of a message.
type richMessage struct {
	Head     *richHead   `json:"head,omitempty"`
	Sections []v3Section `json:"sections,omitempty"`
	Foot     string      `json:"foot,omitempty"`
}

// richRaw is embedded in every answer row that can carry sections: the keys stay raw while the row is decoded and are
// decoded in a second step (rich), so a shape this statusbot does not know degrades to the plain `text` instead of
// failing the row (an urgent question or an offer would be skipped, a batch page would fail as a whole).
type richRaw struct {
	RawHead     json.RawMessage `json:"head"`
	RawSections json.RawMessage `json:"sections"`
	RawFoot     json.RawMessage `json:"foot"`
}

var richBadOnce sync.Once

// rich is the decoded form, or the zero richMessage (draw `text`) when a key does not decode; the first such answer is
// logged, the rest are not (the poll loops would repeat it every few seconds).
func (r richRaw) rich() richMessage {
	var m richMessage
	for _, f := range []struct {
		raw json.RawMessage
		to  any
	}{{r.RawHead, &m.Head}, {r.RawSections, &m.Sections}, {r.RawFoot, &m.Foot}} {
		if len(f.raw) == 0 {
			continue
		}
		if err := json.Unmarshal(f.raw, f.to); err != nil {
			richBadOnce.Do(func() { log.Printf("gateway sections ignored, drawing the plain text: %v", err) })
			return richMessage{}
		}
	}
	return m
}

// renderRich is the HTML of the structured form: the bold head, each section after a blank line (an untitled first section
// follows the head directly: the urgent question, the launch offer), the foot in italics after a blank line, fitted
// to Telegram's limit (a cut is marked «…»). ok is false when the gateway sent no sections or nothing in them draws: the caller
// then draws the plain `text`.
func renderRich(m richMessage) (string, bool) {
	body, ok := renderRichBody(m)
	if !ok {
		return "", false
	}
	return fitTelegram(body), true
}

// renderRichBody is renderRich before the fit (questionsMessage fits the batch itself to see what a cut hid).
func renderRichBody(m richMessage) (string, bool) {
	var blocks []string
	untitled := false
	for _, s := range m.Sections {
		if b := renderSection(s); b != "" {
			if len(blocks) == 0 {
				untitled = s.Title == "" && s.Emoji == ""
			}
			blocks = append(blocks, b)
		}
	}
	if len(blocks) == 0 {
		return "", false
	}
	body := strings.Join(blocks, "\n\n")
	if m.Head != nil && strings.TrimSpace(m.Head.Title) != "" {
		head := "<b>" + esc(m.Head.Title) + "</b>"
		if m.Head.Emoji != "" {
			head = esc(m.Head.Emoji) + " " + head
		}
		sep := "\n\n"
		if untitled {
			sep = "\n"
		}
		body = head + sep + body
	}
	if f := strings.TrimSpace(m.Foot); f != "" {
		body += "\n\n<i>" + esc(f) + "</i>"
	}
	return body, true
}

var numberedLineRe = regexp.MustCompile(`^(\d+)\. `)

// shownNumbers is the numbers of the question lines («N. …», the prefix of their buttons) that text draws. A line inside
// a quote is context, not a question, even when it starts with a number.
func shownNumbers(text string) map[int]bool {
	out := map[int]bool{}
	depth := 0
	for _, l := range strings.Split(text, "\n") {
		if depth == 0 {
			if m := numberedLineRe.FindStringSubmatch(l); m != nil {
				n, _ := strconv.Atoi(m[1])
				out[n] = true
			}
		}
		depth += strings.Count(l, "<blockquote") - strings.Count(l, "</blockquote>")
		if depth < 0 {
			depth = 0
		}
	}
	return out
}

// shownButtons drops the buttons of the questions a cut hid (review L3): a button «N. …» stays only while text still has
// its line «N. ». A button without a number (a page of one question) always stays.
func shownButtons(buttons []digestButton, text string) []digestButton {
	shown := shownNumbers(text)
	var out []digestButton
	for _, b := range buttons {
		if m := numberedLineRe.FindStringSubmatch(b.Label); m != nil {
			if n, _ := strconv.Atoi(m[1]); !shown[n] {
				continue
			}
		}
		out = append(out, b)
	}
	return out
}
