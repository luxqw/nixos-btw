package main

// Time reminders (dispatcher T2.3). "Напомни в 18:00 …" said to ChatGPT or Claude is
// stored by the dispatcher gateway on this host; statusbot is the clock. It reuses
// the approvals client (same botUrl, same loopback rules, no new config key):
//
//	GET  {botUrl}/bot/reminders           what is due now: [{"id","text","due_at","offers"}]
//	POST {botUrl}/bot/reminders/<id>/sent the ack, after the Telegram message went out
//
// Delivery is at-least-once. The gateway offers a due reminder again when it is not
// acked within a few minutes, so a failed send is simply not acked and tries again
// later. A reminder that was sent but whose ack failed is remembered in memory and
// only re-acked, so a gateway hiccup does not buzz the owner's phone twice. No quiet
// hours apply: a reminder fires at once (owner decision R3).

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// remindPollSeconds is how often /bot/reminders is read.
	remindPollSeconds = 30
	// sentMemory is how long a sent-but-unacked id is remembered; well past the
	// gateway's redelivery window.
	sentMemory = time.Hour
)

// reminder is one row of GET /bot/reminders.
type reminder struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	DueAt  string `json:"due_at"`
	Offers int    `json:"offers"`
	Late   string `json:"late,omitempty"` // e.g. "было на 19.11 в 18:00" when it goes out late (an outage)
}

func (r reminder) valid() bool {
	return idRe.MatchString(r.ID) && strings.TrimSpace(r.Text) != ""
}

// reminderText is the Telegram message (HTML parse mode): the owner's words, escaped.
func reminderText(r reminder) string {
	msg := "⏰ <b>Напоминание</b>\n" + html.EscapeString(strings.TrimSpace(r.Text))
	if late := strings.TrimSpace(r.Late); late != "" {
		msg += "\n<i>(" + html.EscapeString(late) + ")</i>"
	}
	return msg
}

// reminderPoller polls the gateway through the approvals client. Only the one
// goroutine that runs remindLoop (or a test) touches its fields.
type reminderPoller struct {
	a    *approver
	down bool
	// sent holds reminders whose Telegram message went out but whose ack failed.
	sent map[string]time.Time
}

func newReminderPoller(a *approver) *reminderPoller {
	return &reminderPoller{a: a, sent: map[string]time.Time{}}
}

// fetch reads /bot/reminders. A row that does not parse or validate is skipped,
// not fatal: one bad row must not hide the others.
func (p *reminderPoller) fetch() ([]reminder, error) {
	code, raw, err := p.a.gateway("GET", "/bot/reminders", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("/bot/reminders: HTTP %d", code)
	}
	var body struct {
		Reminders []json.RawMessage `json:"reminders"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("/bot/reminders: %w", err)
	}
	var out []reminder
	for _, row := range body.Reminders {
		var r reminder
		if json.Unmarshal(row, &r) == nil && r.valid() {
			out = append(out, r)
		}
	}
	return out, nil
}

// ack tells the gateway the reminder was sent. 404 means the gateway no longer
// knows it: nothing left to retry, so it counts as done.
func (p *reminderPoller) ack(id string) error {
	code, _, err := p.a.gateway("POST", "/bot/reminders/"+url.PathEscape(id)+"/sent", struct{}{})
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("/bot/reminders/%s/sent: HTTP %d", id, code)
	}
	return nil
}

// send puts one reminder into the owner's chat.
func (p *reminderPoller) send(r reminder) error {
	return p.a.b.api("sendMessage", url.Values{
		"chat_id":                  {strconv.FormatInt(p.a.b.chatID, 10)},
		"text":                     {reminderText(r)},
		"parse_mode":               {"HTML"},
		"disable_web_page_preview": {"true"},
	}, nil)
}

// loop polls for due reminders until the process ends.
func (p *reminderPoller) loop(interval time.Duration) {
	for {
		p.tick()
		time.Sleep(interval)
	}
}

// tick is one poll: it must never crash the bot, whatever the gateway says. A send
// failure is logged and not acked (the gateway offers the reminder again); an ack
// failure is logged and the reminder is remembered as sent, so only the ack is retried.
func (p *reminderPoller) tick() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("reminders: %v", r)
		}
	}()
	rs, err := p.fetch()
	if err != nil {
		if !p.down {
			log.Printf("reminders: gateway unreachable, retrying every %ds: %v", remindPollSeconds, err)
			p.down = true
		}
		return
	}
	if p.down {
		log.Print("reminders: gateway is back")
		p.down = false
	}
	now := p.a.now()
	for id, at := range p.sent {
		if now.Sub(at) > sentMemory {
			delete(p.sent, id)
		}
	}
	for _, r := range rs {
		if _, done := p.sent[r.ID]; !done {
			if err := p.send(r); err != nil {
				log.Printf("reminders: send %s: %v (not acked, the gateway offers it again)", r.ID, err)
				continue
			}
			p.sent[r.ID] = now
		}
		if err := p.ack(r.ID); err != nil {
			log.Printf("reminders: ack %s: %v (sent; only the ack is retried)", r.ID, err)
			continue
		}
		delete(p.sent, r.ID)
	}
}
