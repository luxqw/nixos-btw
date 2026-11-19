package main

// The one-screen digest with buttons (dispatcher T2.4a). Once a day (statusbot-digest.timer, 10:00) and on
// /digest, statusbot sends ONE message: a greeting, the dispatcher gateway's part (what needs the owner today,
// Russian, built by the gateway from its cache of legion, so it works while the laptop sleeps), then statusbot's
// own homelab lines (status, backups, approvals) and the inline keyboard the gateway asked for.
//
//	GET  {botUrl}/bot/digest         {"text","buttons":[{"label","action_id","row"}],"empty","stale",...}
//	POST {botUrl}/bot/action/<id>    {} -> {"ok","status_text","state"}   (the owner tapped a button)
//
// A button is the gateway's action id: callback data "a:<id>". The gateway runs only ids it issued (a tap while
// legion sleeps is queued there and answers «Сделаю, когда ноутбук проснётся»), so statusbot never decides what a
// button does: it checks that the press comes from the owner, in the owner's chat, and forwards the id.
//
// The gateway part is plain text from the gateway (which cleans and redacts it); it is HTML-escaped here. A gateway
// that does not answer leaves statusbot's own part and one line «Шлюз не ответил». The digest is always sent: the
// owner expects it every morning.

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// digestTimeout covers the gateway's Telegram reader call (it waits up to 20 s for the reader) and a tap that
	// has to try legion first.
	digestTimeout  = 40 * time.Second
	maxDigestRows  = 8
	maxDigestCols  = 2
	maxButtonLabel = 40
	// callback data is at most 64 bytes: "a:" + 12 hex.
	actionPrefix = "a:"
	noopPrefix   = "x:"
	// answerMax is Telegram's limit for an answerCallbackQuery text.
	answerMax = 200
)

var actionIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

type digestButton struct {
	Label    string `json:"label"`
	ActionID string `json:"action_id"`
	Row      int    `json:"row"`
}

type gatewayDigest struct {
	Text    string         `json:"text"`
	Buttons []digestButton `json:"buttons"`
	Empty   bool           `json:"empty"`
}

// fetchDigest reads /bot/digest. The gateway part is optional for the digest, so an error is a value, not fatal.
func (a *approver) fetchDigest() (*gatewayDigest, error) {
	code, raw, err := a.gatewayVia(a.slow, "GET", "/bot/digest", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("/bot/digest: HTTP %d", code)
	}
	var d gatewayDigest
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("/bot/digest: %w", err)
	}
	return &d, nil
}

// digestKeyboard turns the gateway's buttons into an inline keyboard: buttons with the same row share a keyboard
// row, in the gateway's order. A button with a malformed id is dropped (it could not be sent as callback data).
func digestKeyboard(buttons []digestButton) string {
	var rows [][]button
	var lastRow = -1
	for _, b := range buttons {
		if !actionIDRe.MatchString(b.ActionID) || strings.TrimSpace(b.Label) == "" {
			continue
		}
		btn := button{Text: cutRunes(strings.TrimSpace(b.Label), maxButtonLabel), CallbackData: actionPrefix + b.ActionID}
		if n := len(rows); n > 0 && b.Row == lastRow && len(rows[n-1]) < maxDigestCols {
			rows[n-1] = append(rows[n-1], btn)
		} else if n < maxDigestRows {
			rows = append(rows, []button{btn})
		} else {
			continue
		}
		lastRow = b.Row
	}
	if len(rows) == 0 {
		return ""
	}
	return keyboard(rows...)
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// digestMessage is the digest: the HTML text and the inline keyboard JSON ("" when there is no button).
func (b *Bot) digestMessage() (string, string) {
	var s strings.Builder
	s.WriteString("☀️ <b>Доброе утро</b>\n")
	markup := ""
	var a *approver
	if b.cfg.Approvals.BotURL != "" {
		var err error
		if a, err = newApprover(b); err != nil {
			log.Print(err)
			a = nil
		}
	}
	if a != nil {
		d, err := a.fetchDigest()
		switch {
		case err != nil:
			log.Printf("digest: gateway: %v", err)
			s.WriteString("\n⚠️ Шлюз не ответил\n")
		case d.Empty || strings.TrimSpace(d.Text) == "":
			s.WriteString("\nНичего срочного.\n")
		default:
			s.WriteString("\n" + html.EscapeString(strings.TrimSpace(d.Text)) + "\n")
			markup = digestKeyboard(d.Buttons)
		}
	}
	s.WriteString("\n" + b.status() + "\n\n" + b.backups())
	if a != nil {
		s.WriteString("\n" + a.digestLine())
	}
	return s.String(), markup
}

// ── taps ──────────────────────────────────────────────────────────────────

// actionCallback handles a press on a digest button ("a:<id>"). It answers the query (the text is the gateway's
// Russian status) and, when the gateway took the action, marks the tapped row as done in the message.
func (a *approver) actionCallback(cq callbackQuery) {
	text, mark := a.tap(cq)
	if err := a.b.answerCallback(cq.ID, cutRunes(text, answerMax)); err != nil {
		log.Print(err)
	}
	if mark != "" {
		a.markTapped(cq, mark)
	}
}

// tap returns the answer text and the mark for the tapped row ("✅", "🕓", or "" to leave the button).
func (a *approver) tap(cq callbackQuery) (string, string) {
	if cq.From.ID != a.owner || cq.Message == nil || cq.Message.Chat.ID != a.b.chatID {
		return "", "" // not the owner: say nothing
	}
	id := strings.TrimPrefix(cq.Data, actionPrefix)
	if !actionIDRe.MatchString(id) {
		return "Ignored", ""
	}
	code, raw, err := a.gatewayVia(a.slow, "POST", "/bot/action/"+id, struct{}{})
	if err != nil || code >= 500 {
		log.Printf("digest: action %s: %v (HTTP %d)", id, err, code)
		return "Не получилось: шлюз не отвечает, нажми ещё раз", ""
	}
	var res struct {
		OK         bool   `json:"ok"`
		StatusText string `json:"status_text"`
		State      string `json:"state"`
	}
	_ = json.Unmarshal(raw, &res)
	text := strings.TrimSpace(res.StatusText)
	if text == "" {
		text = "Не получилось"
	}
	switch res.State {
	case "done":
		return text, "✅"
	case "queued":
		return text, "🕓"
	case "running":
		return text, ""
	default: // failed, unknown, expired: the button stays, the text says why
		return text, ""
	}
}

// markTapped replaces the tapped button's keyboard row with one inert button «mark label», so nobody presses
// twice and the owner sees what was done. It uses the keyboard Telegram sent with the callback; a message whose
// keyboard is not there is left alone.
func (a *approver) markTapped(cq callbackQuery, mark string) {
	if cq.Message == nil || cq.Message.ReplyMarkup == nil {
		return
	}
	rows := cq.Message.ReplyMarkup.InlineKeyboard
	out := make([][]button, 0, len(rows))
	found := false
	for _, row := range rows {
		tapped := ""
		for _, btn := range row {
			if btn.CallbackData == cq.Data {
				tapped = btn.Text
			}
		}
		if tapped == "" {
			out = append(out, row)
			continue
		}
		found = true
		out = append(out, []button{{Text: mark + " " + tapped, CallbackData: noopPrefix + strings.TrimPrefix(cq.Data, actionPrefix)}})
	}
	if !found {
		return
	}
	if err := a.b.api("editMessageReplyMarkup", url.Values{
		"chat_id":      {strconv.FormatInt(a.b.chatID, 10)},
		"message_id":   {strconv.FormatInt(cq.Message.MessageID, 10)},
		"reply_markup": {keyboard(out...)},
	}, nil); err != nil && !editIsFinal(err) {
		log.Print(err)
	}
}
