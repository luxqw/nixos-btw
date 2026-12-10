package main

// The structured form of the gateway's other messages (dispatcher statusbot-vpn 01, docs/brief-v3-contract.md § "Sections
// of the other messages"): the 18:00 question batch, an urgent question, «Пока тебя не было» and a voice-launch offer
// carry, next to their plain `text`, a `head`, the brief v3 `sections` and an optional `foot`. They are drawn with the
// brief's own renderSection (one escaping path: the gateway sends plain text, statusbot escapes). A gateway that sends
// no `sections` gets the plain-lines rendering of `text`, as before.

import "strings"

type richHead struct {
	Emoji string `json:"emoji"`
	Title string `json:"title"`
}

// richMessage is embedded in every answer row that can carry sections.
type richMessage struct {
	Head     *richHead   `json:"head"`
	Sections []v3Section `json:"sections"`
	Foot     string      `json:"foot"`
}

// renderRich is the HTML of the structured form: the bold head, each section after a blank line (an untitled first section
// follows the head directly: the urgent question, the launch offer), the foot in italics after a blank line, fitted
// to Telegram's limit (a cut is marked «…»). ok is false when the gateway sent no sections or nothing in them draws: the caller
// then draws the plain `text`.
func renderRich(m richMessage) (string, bool) {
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
	return fitTelegram(body), true
}
