package main

// The one-screen digest with buttons (dispatcher T2.4a). Once a day (statusbot-digest.timer, 10:00) and on
// /digest, statusbot sends ONE message that fits a phone screen (at most maxMessageLines lines in all): a greeting,
// the dispatcher gateway's part (what needs the owner today, Russian, built by the gateway from its cache of legion,
// so it works while the laptop sleeps), then statusbot's own part as one or two short Russian lines (homelab, backups;
// a third line only when approvals wait) and the inline keyboard the gateway asked for. /status and /backups keep the
// long forms. statusbot counts its own lines first and asks the gateway for the rest (`?max_lines=N`).
//
//	GET  {botUrl}/bot/digest?max_lines=N  {"text","buttons":[{"label","action_id","row"}],"empty","stale","legion_data",...}
//	POST {botUrl}/bot/action/<id>         {} -> {"ok","status_text","state"}   (the owner tapped a button)
//	GET  {botUrl}/bot/action-outcomes     [{"id","state","text"}]  taps answered «Сделаю…» that have finished since
//	POST {botUrl}/bot/action-outcomes/<id>/sent  {}               the ack, after the line went out
//
// A button is the gateway's action id: callback data "a:<id>". The gateway runs only ids it issued (a tap while
// legion sleeps is queued there and answers «Сделаю, когда ноутбук проснётся»), so statusbot never decides what a
// button does: it checks that the press comes from the owner, in the owner's chat, and forwards the id.
//
// A tap is answered at once (so the button stops spinning), and the POST to the gateway runs off the update loop in
// a goroutine: its result is written into the message by editing the tapped row. A tap the gateway answered «Сделаю…»
// or «Уже делаю» gets one more line later from the outcome poller, when the action finishes (done, or failed).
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
	"syscall"
	"time"
)

const (
	// digestTimeout covers the gateway's Telegram reader call (it waits up to 20 s for the reader).
	digestTimeout = 40 * time.Second
	// tapTimeout is above the gateway's own bound on a tap (8 s: then it answers «Уже делаю» and goes on).
	tapTimeout     = 15 * time.Second
	maxDigestRows  = 12
	maxDigestCols  = 2
	maxButtonLabel = 40
	// maxMessageLines is one phone screen: every line of the whole message, greeting and own lines included.
	maxMessageLines = 15
	maxOwnLineRunes = 110
	// callback data is at most 64 bytes: "a:" + 12 hex.
	actionPrefix = "a:"
	noopPrefix   = "x:"
	// answerMax is Telegram's limit for an answerCallbackQuery text.
	answerMax = 200
	// outcomePollSeconds is how often /bot/action-outcomes is read.
	outcomePollSeconds = 30
	// keyboardMemory bounds the message keyboards remembered between taps.
	keyboardMemory = 64
)

var actionIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

type digestButton struct {
	Label    string `json:"label"`
	ActionID string `json:"action_id"`
	Row      int    `json:"row"`
}

type gatewayDigest struct {
	Text       string         `json:"text"`
	Buttons    []digestButton `json:"buttons"`
	Empty      bool           `json:"empty"`
	LegionData string         `json:"legion_data"` // ok | stale | missing ("" from an older gateway)
	AsOfLabel  string         `json:"as_of_label"`
}

// fetchDigest reads /bot/digest, leaving maxLines lines for the gateway's part. The gateway part is optional for the
// digest, so an error is a value, not fatal.
func (a *approver) fetchDigest(maxLines int) (*gatewayDigest, error) {
	if maxLines < 1 {
		maxLines = 1
	}
	code, raw, err := a.gatewayVia(a.slow, "GET", "/bot/digest?max_lines="+strconv.Itoa(maxLines), nil)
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
func digestKeyboard(buttons []digestButton) string { return buttonsKeyboard(buttons, maxDigestRows) }

// buttonsKeyboard is digestKeyboard with the row cap as a parameter (a batch of questions has more rows than the digest).
func buttonsKeyboard(buttons []digestButton, maxRows int) string {
	var rows [][]button
	var lastRow = -1
	for _, b := range buttons {
		if !actionIDRe.MatchString(b.ActionID) || strings.TrimSpace(b.Label) == "" {
			continue
		}
		btn := button{Text: cutRunes(strings.TrimSpace(b.Label), maxButtonLabel), CallbackData: actionPrefix + b.ActionID}
		if n := len(rows); n > 0 && b.Row == lastRow && len(rows[n-1]) < maxDigestCols {
			rows[n-1] = append(rows[n-1], btn)
		} else if n < maxRows {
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

// ── statusbot's own part ──────────────────────────────────────────────────

// ownLine cuts one raw line to maxOwnLineRunes and escapes it for HTML (in that order: no cut entity).
func ownLine(raw string) string { return html.EscapeString(cutRunes(raw, maxOwnLineRunes)) }

// homelabLines is statusbot's own part of the digest: one line when homelab and the backups are fine, otherwise
// one or two lines saying what is wrong. The long forms stay in /status and /backups.
func (b *Bot) homelabLines() []string {
	var wrong []string
	if u := failedUnits(); len(u) > 0 {
		wrong = append(wrong, "сбой юнитов: "+strings.Join(u, ", "))
	}
	if down, err := b.gatusDown(); err != nil {
		wrong = append(wrong, "Gatus не отвечает")
	} else if len(down) > 0 {
		wrong = append(wrong, "не отвечает: "+strings.Join(down, ", "))
	}
	for _, d := range b.cfg.Disks {
		var st syscall.Statfs_t
		if syscall.Statfs(d, &st) != nil || st.Blocks == 0 {
			continue
		}
		if used := 100 * (1 - float64(st.Bavail)/float64(st.Blocks)); used > 90 {
			wrong = append(wrong, fmt.Sprintf("диск %s %.0f%%", d, used))
		}
	}
	if _, failing, err := b.smartSummary(); err != nil {
		wrong = append(wrong, "SMART недоступен")
	} else if len(failing) > 0 {
		wrong = append(wrong, "SMART: "+strings.Join(failing, ", "))
	}
	var stale []string
	for _, c := range b.backupClasses() {
		if c.ok {
			continue
		}
		why := "мало копий или носителей"
		if len(c.bad) > 0 {
			why = c.bad[0]
		}
		stale = append(stale, c.name+": "+why)
	}
	return composeOwnLines(wrong, stale)
}

// composeOwnLines is the wording: both fine is one line, otherwise a line per part that has a problem.
func composeOwnLines(homelabWrong, backupsWrong []string) []string {
	if len(homelabWrong) == 0 && len(backupsWrong) == 0 {
		return []string{ownLine("🏠 Хоумлаб и бэкапы: всё в порядке")}
	}
	var out []string
	if len(homelabWrong) == 0 {
		out = append(out, ownLine("🏠 Хоумлаб: всё в порядке"))
	} else {
		out = append(out, ownLine("🏠 Хоумлаб: ⚠️ "+strings.Join(homelabWrong, "; ")))
	}
	if len(backupsWrong) == 0 {
		out = append(out, ownLine("💾 Бэкапы: свежие"))
	} else {
		out = append(out, ownLine("💾 Бэкапы: ⚠️ "+strings.Join(backupsWrong, "; ")))
	}
	return out
}

// approvalsShort is the digest's approvals line («🔐 Ждут решения: 2»), "" when nothing waits and the capture
// queue is fine. The long form (digestLine) stays for other callers.
func (a *approver) approvalsShort() string {
	var parts []string
	if first, _ := a.pendingFirstSeen(); len(first) > 0 {
		parts = append(parts, "ждут решения: "+strconv.Itoa(len(first)))
	}
	if strings.Contains(a.queueSummary(), "⚠️") {
		parts = append(parts, "⚠️ очередь заметок")
	}
	if len(parts) == 0 {
		return ""
	}
	return ownLine("🔐 " + strings.Join(parts, " · "))
}

// emptyDigestLine is what an empty gateway digest says: nothing urgent only when the laptop's data is fresh.
func emptyDigestLine(d *gatewayDigest) string {
	switch d.LegionData {
	case "missing":
		return "Нет данных с ноутбука"
	case "stale":
		if d.AsOfLabel != "" {
			return "Нет свежих данных с ноутбука (" + html.EscapeString(d.AsOfLabel) + ")"
		}
		return "Нет свежих данных с ноутбука"
	}
	return "Ничего срочного."
}

// digestMessage is the digest: the HTML text (at most maxMessageLines lines) and the inline keyboard JSON ("" when
// there is no button).
func (b *Bot) digestMessage() (string, string) {
	var a *approver
	if b.cfg.Approvals.BotURL != "" {
		var err error
		if a, err = newApprover(b); err != nil {
			log.Print(err)
			a = nil
		}
	}
	own := b.homelabLines()
	if a != nil {
		if l := a.approvalsShort(); l != "" {
			own = append(own, l)
		}
	}
	lines := []string{"☀️ <b>Доброе утро</b>"}
	markup := ""
	if a != nil {
		room := maxMessageLines - len(lines) - len(own)
		d, err := a.fetchDigest(room)
		switch {
		case err != nil:
			log.Printf("digest: gateway: %v", err)
			lines = append(lines, "⚠️ Шлюз не ответил")
		case d.Empty || strings.TrimSpace(d.Text) == "":
			lines = append(lines, emptyDigestLine(d))
		default:
			text := strings.Split(strings.TrimSpace(d.Text), "\n")
			if len(text) > room { // the gateway has its own cap; a gateway that ignores ours is cut here
				text = text[:max(room, 1)]
			}
			for _, l := range text {
				lines = append(lines, html.EscapeString(l))
			}
			markup = digestKeyboard(d.Buttons)
		}
	}
	return strings.Join(append(lines, own...), "\n"), markup
}

// ── taps ──────────────────────────────────────────────────────────────────

// actionCallback handles a press on a digest button ("a:<id>"). It answers the query at once and runs the POST to
// the gateway in a goroutine, so the update loop is free; the result is written into the message by runTap.
func (a *approver) actionCallback(cq callbackQuery) {
	if cq.From.ID != a.owner || cq.Message == nil || cq.Message.Chat.ID != a.b.chatID {
		a.answer(cq.ID, "") // not the owner: say nothing
		return
	}
	id := strings.TrimPrefix(cq.Data, actionPrefix)
	if !actionIDRe.MatchString(id) {
		a.answer(cq.ID, "Ignored")
		return
	}
	a.answer(cq.ID, "Принято…")
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("digest: tap %s: %v", id, r)
			}
		}()
		a.runTap(cq, id)
	}()
}

func (a *approver) answer(id, text string) {
	if err := a.b.answerCallback(id, cutRunes(text, answerMax)); err != nil {
		log.Print(err)
	}
}

// runTap POSTs the tap and edits the tapped row with what came back: «✅» done, «🕓» queued (the laptop sleeps),
// «⏳» still running, «⚠️ why» for a refusal. A gateway that does not answer leaves a pressable «⚠️ …» button.
func (a *approver) runTap(cq callbackQuery, id string) {
	code, raw, err := a.gatewayVia(a.tapc, "POST", "/bot/action/"+id, struct{}{})
	if err != nil || code >= 500 {
		log.Printf("digest: action %s: %v (HTTP %d)", id, err, code)
		a.markTapped(cq, "⚠️ Шлюз не ответил, нажми ещё раз", true)
		return
	}
	var res struct {
		OK         bool   `json:"ok"`
		StatusText string `json:"status_text"`
		State      string `json:"state"`
		// Mark replaces the pressed button's own label (a question: «Ответ: Да»); Siblings are the other buttons of the
		// same decision (the other options of a question), which go away with it.
		Mark     string   `json:"mark"`
		Siblings []string `json:"siblings"`
	}
	_ = json.Unmarshal(raw, &res)
	text := strings.TrimSpace(res.StatusText)
	if text == "" {
		text = "Не получилось"
	}
	label := strings.TrimSpace(res.Mark)
	if label == "" {
		label = tappedLabel(cq)
	}
	switch res.State {
	case "done":
		a.markTapped(cq, "✅ "+label, false, res.Siblings...)
	case "queued":
		a.markTapped(cq, "🕓 "+label, false, res.Siblings...)
	case "running":
		a.markTapped(cq, "⏳ "+label, false, res.Siblings...)
	default: // failed, blocked, unknown, expired: the row says why
		a.markTapped(cq, "⚠️ "+text, false)
	}
}

// tappedLabel is the text of the pressed button in the keyboard Telegram sent with the press.
func tappedLabel(cq callbackQuery) string {
	if cq.Message == nil || cq.Message.ReplyMarkup == nil {
		return "Готово"
	}
	for _, row := range cq.Message.ReplyMarkup.InlineKeyboard {
		for _, btn := range row {
			if btn.CallbackData == cq.Data {
				return btn.Text
			}
		}
	}
	return "Готово"
}

// markTapped replaces the tapped button's keyboard row with one button «mark» (inert, so nobody presses twice; with
// retry the button keeps its action id so it can be pressed again). Edits go through one remembered keyboard per
// message, under a lock, so two taps in flight on the same message do not undo each other's mark. A message whose
// keyboard is not there is left alone.
func (a *approver) markTapped(cq callbackQuery, mark string, retry bool, siblings ...string) {
	if cq.Message == nil {
		return
	}
	id := strings.TrimPrefix(cq.Data, actionPrefix)
	a.kbMu.Lock()
	defer a.kbMu.Unlock()
	rows, ok := a.kb[cq.Message.MessageID]
	if !ok {
		if cq.Message.ReplyMarkup == nil {
			return
		}
		rows = cq.Message.ReplyMarkup.InlineKeyboard
	}
	out := make([][]button, 0, len(rows))
	found := false
	sib := map[string]bool{}
	for _, s := range siblings {
		if actionIDRe.MatchString(s) {
			sib[actionPrefix+s], sib[noopPrefix+s] = true, true
		}
	}
	for _, row := range rows {
		hit, sibling := false, false
		for _, btn := range row {
			if btn.CallbackData == cq.Data || btn.CallbackData == noopPrefix+id {
				hit = true
			} else if sib[btn.CallbackData] {
				sibling = true
			}
		}
		if !hit {
			if !sibling { // a row of the same decision goes away with the pressed button
				out = append(out, row)
			}
			continue
		}
		found = true
		data := noopPrefix + id
		if retry {
			data = actionPrefix + id
		}
		out = append(out, []button{{Text: cutRunes(mark, maxButtonLabel), CallbackData: data}})
	}
	if !found {
		return
	}
	err := a.b.api("editMessageReplyMarkup", url.Values{
		"chat_id":      {strconv.FormatInt(a.b.chatID, 10)},
		"message_id":   {strconv.FormatInt(cq.Message.MessageID, 10)},
		"reply_markup": {keyboard(out...)},
	}, nil)
	if err != nil && !editIsFinal(err) {
		log.Print(err)
		return
	}
	if len(a.kb) >= keyboardMemory {
		a.kb = map[int64][][]button{}
	}
	a.kb[cq.Message.MessageID] = out
}

// ── outcomes ──────────────────────────────────────────────────────────────

// outcomePoller tells the owner how a tap that was answered «Сделаю…» ended (done, or failed with the reason). Like
// the reminder poller: at-least-once, an ack that failed is retried without sending the line twice.
type outcomePoller struct {
	a    *approver
	down bool
	sent map[string]time.Time
}

func newOutcomePoller(a *approver) *outcomePoller {
	return &outcomePoller{a: a, sent: map[string]time.Time{}}
}

type outcome struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Text  string `json:"text"`
}

func (o outcome) valid() bool { return actionIDRe.MatchString(o.ID) && strings.TrimSpace(o.Text) != "" }

func (p *outcomePoller) fetch() ([]outcome, error) {
	code, raw, err := p.a.gateway("GET", "/bot/action-outcomes", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("/bot/action-outcomes: HTTP %d", code)
	}
	var body struct {
		Outcomes []json.RawMessage `json:"outcomes"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("/bot/action-outcomes: %w", err)
	}
	var out []outcome
	for _, r := range body.Outcomes {
		var o outcome
		if json.Unmarshal(r, &o) == nil && o.valid() {
			out = append(out, o)
		}
	}
	return out, nil
}

func (p *outcomePoller) ack(id string) error {
	code, _, err := p.a.gateway("POST", "/bot/action-outcomes/"+id+"/sent", struct{}{})
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("/bot/action-outcomes/%s/sent: HTTP %d", id, code)
	}
	return nil
}

func (p *outcomePoller) loop(interval time.Duration) {
	for {
		p.tick()
		time.Sleep(interval)
	}
}

// tick is one poll: it must never crash the bot, whatever the gateway says.
func (p *outcomePoller) tick() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("outcomes: %v", r)
		}
	}()
	os, err := p.fetch()
	if err != nil {
		if !p.down {
			log.Printf("outcomes: gateway unreachable, retrying every %ds: %v", outcomePollSeconds, err)
			p.down = true
		}
		return
	}
	p.down = false
	now := p.a.now()
	for id, at := range p.sent {
		if now.Sub(at) > sentMemory {
			delete(p.sent, id)
		}
	}
	for _, o := range os {
		if _, done := p.sent[o.ID]; !done {
			if err := p.a.b.send(html.EscapeString(cutRunes(strings.TrimSpace(o.Text), 300))); err != nil {
				log.Printf("outcomes: send %s: %v (not acked, offered again)", o.ID, err)
				continue
			}
			p.sent[o.ID] = now
		}
		if err := p.ack(o.ID); err != nil {
			log.Printf("outcomes: ack %s: %v (sent; only the ack is retried)", o.ID, err)
			continue
		}
		delete(p.sent, o.ID)
	}
}
