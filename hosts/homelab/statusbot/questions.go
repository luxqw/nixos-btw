package main

// Owner questions (dispatcher T2.4c). An agent asks the owner a question with 2-4 option buttons (`work ask`); the
// dispatcher gateway keeps the open ones from its cache of legion and statusbot only shows them:
//
//	statusbot questions CONFIG   (statusbot-questions.timer, 18:00): one message with every open question and its
//	                             option buttons; nothing is sent when no question is open
//	serve: the urgent poller     every urgentPollSeconds it reads /bot/questions/urgent, sends each urgent question as
//	                             its own message with buttons at once, and acks it
//
//	GET  {botUrl}/bot/questions          {"text","buttons":[{"label","action_id","row"}],"empty","count",...}
//	GET  {botUrl}/bot/questions/urgent   {"questions":[{"id","text","buttons":[...]}]}
//	POST {botUrl}/bot/questions/<id>/sent {}   the ack, after the message went out
//
// The buttons are the digest's action ids ("a:<id>"), so a tap goes through the existing callback handler
// (digest.go): the gateway records the answer, sends it to the asking thread (queued while the laptop sleeps) and the
// pressed row becomes «✅ Ответ: <option>» («🕓 …» when queued) with the other options of that question taken down.
//
// The urgent poller is at-least-once like the reminder poller: a send that failed is not acked (the gateway offers the
// question again after a few minutes); a question that was sent but whose ack failed is remembered in memory and only
// re-acked, so a gateway hiccup does not send it twice. No quiet hours (owner decision R3).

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
	// urgentPollSeconds is how often /bot/questions/urgent is read: an urgent question is out within about half a
	// minute of the gateway having it (the gateway's own snapshot pull adds up to five).
	urgentPollSeconds = 30
	// maxQuestionRows bounds the keyboard of a batch (Telegram allows 100 buttons; the gateway sends at most 8
	// questions of 4 options).
	maxQuestionRows = 40
)

var questionIDRe = regexp.MustCompile(`^q-[0-9a-f]{8}$`)

type gatewayQuestions struct {
	Text    string         `json:"text"`
	Buttons []digestButton `json:"buttons"`
	Empty   bool           `json:"empty"`
	Count   int            `json:"count"`
}

type urgentQuestion struct {
	ID      string         `json:"id"`
	Text    string         `json:"text"`
	Buttons []digestButton `json:"buttons"`
}

func (u urgentQuestion) valid() bool {
	return questionIDRe.MatchString(u.ID) && strings.TrimSpace(u.Text) != ""
}

// fetchQuestions reads the 18:00 batch.
func (a *approver) fetchQuestions() (*gatewayQuestions, error) {
	code, raw, err := a.gatewayVia(a.slow, "GET", "/bot/questions", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("/bot/questions: HTTP %d", code)
	}
	var q gatewayQuestions
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, fmt.Errorf("/bot/questions: %w", err)
	}
	return &q, nil
}

// questionsText is the HTML message: the gateway's first line («Вопросы к тебе: N») in bold under a ❓, the rest as
// plain escaped lines (the gateway cleans and redacts them).
func questionsText(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	var out []string
	for i, l := range lines {
		if i == 0 {
			out = append(out, "❓ <b>"+html.EscapeString(l)+"</b>")
			continue
		}
		out = append(out, html.EscapeString(l))
	}
	return strings.Join(out, "\n")
}

// questionsMessage is the 18:00 message: the HTML text and the keyboard JSON. ok is false when there is nothing to
// send (no open question, or no button the gateway could issue: a message without a way to answer is no use).
func (a *approver) questionsMessage() (text, markup string, ok bool, err error) {
	q, err := a.fetchQuestions()
	if err != nil {
		return "", "", false, err
	}
	if q.Empty || strings.TrimSpace(q.Text) == "" {
		return "", "", false, nil
	}
	markup = buttonsKeyboard(q.Buttons, maxQuestionRows)
	if markup == "" {
		return "", "", false, nil
	}
	return questionsText(q.Text), markup, true, nil
}

// sendQuestions is `statusbot questions`: it sends the batch, or nothing.
func (b *Bot) sendQuestions() error {
	if b.cfg.Approvals.BotURL == "" {
		return fmt.Errorf("questions: approvals.botUrl is not set")
	}
	a, err := newApprover(b)
	if err != nil {
		return err
	}
	text, markup, ok, err := a.questionsMessage()
	if err != nil {
		return fmt.Errorf("questions: gateway: %w", err)
	}
	if !ok {
		log.Print("questions: nothing to send")
		return nil
	}
	return b.sendMarkup(text, markup)
}

// ── urgent ────────────────────────────────────────────────────────────────

// urgentPoller polls the gateway through the approvals client. Only the one goroutine that runs loop (or a test)
// touches its fields.
type urgentPoller struct {
	a    *approver
	down bool
	// sent holds urgent questions whose Telegram message went out but whose ack failed.
	sent map[string]time.Time
}

func newUrgentPoller(a *approver) *urgentPoller {
	return &urgentPoller{a: a, sent: map[string]time.Time{}}
}

// fetch reads /bot/questions/urgent. A row that does not parse or validate is skipped, not fatal.
func (p *urgentPoller) fetch() ([]urgentQuestion, error) {
	code, raw, err := p.a.gateway("GET", "/bot/questions/urgent", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("/bot/questions/urgent: HTTP %d", code)
	}
	var body struct {
		Questions []json.RawMessage `json:"questions"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("/bot/questions/urgent: %w", err)
	}
	var out []urgentQuestion
	for _, r := range body.Questions {
		var u urgentQuestion
		if json.Unmarshal(r, &u) == nil && u.valid() {
			out = append(out, u)
		}
	}
	return out, nil
}

// ack tells the gateway the question was sent. 404 means the gateway no longer knows it: nothing left to retry.
func (p *urgentPoller) ack(id string) error {
	code, _, err := p.a.gateway("POST", "/bot/questions/"+url.PathEscape(id)+"/sent", struct{}{})
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("/bot/questions/%s/sent: HTTP %d", id, code)
	}
	return nil
}

// send puts one urgent question into the owner's chat, with its option buttons.
func (p *urgentPoller) send(u urgentQuestion) error {
	form := url.Values{
		"chat_id":                  {strconv.FormatInt(p.a.b.chatID, 10)},
		"text":                     {urgentText(u.Text)},
		"parse_mode":               {"HTML"},
		"disable_web_page_preview": {"true"},
	}
	if kb := buttonsKeyboard(u.Buttons, maxQuestionRows); kb != "" {
		form.Set("reply_markup", kb)
	}
	return p.a.b.api("sendMessage", form, nil)
}

// urgentText bolds the gateway's first line («‼️ Срочный вопрос (…)») and escapes the rest.
func urgentText(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i, l := range lines {
		if i == 0 {
			lines[i] = "<b>" + html.EscapeString(l) + "</b>"
		} else {
			lines[i] = html.EscapeString(l)
		}
	}
	return strings.Join(lines, "\n")
}

func (p *urgentPoller) loop(interval time.Duration) {
	for {
		p.tick()
		time.Sleep(interval)
	}
}

// tick is one poll: it must never crash the bot, whatever the gateway says. A send failure is logged and not acked
// (the gateway offers the question again); an ack failure is logged and the question is remembered as sent, so only
// the ack is retried.
func (p *urgentPoller) tick() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("questions: %v", r)
		}
	}()
	qs, err := p.fetch()
	if err != nil {
		if !p.down {
			log.Printf("questions: gateway unreachable, retrying every %ds: %v", urgentPollSeconds, err)
			p.down = true
		}
		return
	}
	if p.down {
		log.Print("questions: gateway is back")
		p.down = false
	}
	now := p.a.now()
	for id, at := range p.sent {
		if now.Sub(at) > sentMemory {
			delete(p.sent, id)
		}
	}
	for _, u := range qs {
		if _, done := p.sent[u.ID]; !done {
			if err := p.send(u); err != nil {
				log.Printf("questions: send %s: %v (not acked, the gateway offers it again)", u.ID, err)
				continue
			}
			p.sent[u.ID] = now
		}
		if err := p.ack(u.ID); err != nil {
			log.Printf("questions: ack %s: %v (sent; only the ack is retried)", u.ID, err)
			continue
		}
		delete(p.sent, u.ID)
	}
}
