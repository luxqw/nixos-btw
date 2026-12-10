package main

// «Пока тебя не было» and legion notices (dispatcher T2.4d). statusbot does three small things, all through the
// approvals client (same botUrl, same loopback rules, no new config key):
//
//	activity   every owner message and every owner button tap is reported with POST {botUrl}/bot/activity
//	           {"kind":"message"|"tap"}, fire and forget: it runs in its own goroutine, at most one at a time (a report
//	           that finds one in flight is dropped: the gateway only needs "the owner is here", not every message), so
//	           the update loop never waits for the gateway. When the gateway says {"away":true} (this activity closed a
//	           gap and a message was made) the away poller is kicked at once.
//	away       serve: GET {botUrl}/bot/away {"away":[{"id","text","buttons":[{"label","action_id","row"}]}]} every
//	           awayPollSeconds (or at once after a kick); each message is sent with its buttons and acked with
//	           POST {botUrl}/bot/away/<id>/sent. The buttons are the digest's action ids ("a:<id>"), so a tap goes
//	           through the existing callback handler (digest.go).
//	notices    serve: GET {botUrl}/bot/legion-notices {"notices":[{"id","text","urgent"}]} every noticePollSeconds;
//	           each one is sent as its own short message and acked with POST {botUrl}/bot/legion-notices/<id>/sent.
//
// Both pollers are at-least-once like the reminder poller: a send that failed is not acked (the gateway offers it
// again after a few minutes); one that was sent but whose ack failed is remembered in memory and only re-acked, so a
// gateway hiccup does not send it twice. No quiet hours (owner decision R3).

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
	// awayPollSeconds is how often /bot/away is read when nothing kicks it.
	awayPollSeconds = 15
	// noticePollSeconds is how often /bot/legion-notices is read: a provider or disk notice is out within about half
	// a minute of the gateway having it (its own snapshot pull adds up to five).
	noticePollSeconds = 20
	// maxOfferRunes bounds one message (Telegram's limit is 4096 characters).
	maxOfferRunes = 3500
)

var (
	awayIDRe   = regexp.MustCompile(`^[0-9a-f]{12}$`)
	noticeIDRe = regexp.MustCompile(`^n-[0-9a-f]{8}$`)
)

// ── activity ──────────────────────────────────────────────────────────────

// noteActivity reports "the owner did something" to the gateway without blocking the caller. kind is "message" or
// "tap".
func (a *approver) noteActivity(kind string) {
	if !a.activityBusy.CompareAndSwap(false, true) {
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer a.activityBusy.Store(false)
		defer func() {
			if r := recover(); r != nil {
				log.Printf("away: activity: %v", r)
			}
		}()
		code, raw, err := a.gateway("POST", "/bot/activity", map[string]string{"kind": kind})
		if err != nil || code != http.StatusOK {
			log.Printf("away: activity not reported: %v (HTTP %d)", err, code)
			return
		}
		var res struct {
			Away bool `json:"away"`
		}
		if json.Unmarshal(raw, &res) == nil && res.Away {
			select {
			case a.awayKick <- struct{}{}:
			default:
			}
		}
	}()
}

// noteMessageActivity reports a message in the owner's chat, but only the owner's own (the same From check as a tap):
// in a group chat anyone else's message is not the owner showing up.
func (a *approver) noteMessageActivity(from int64) {
	if from == a.owner {
		a.noteActivity("message")
	}
}

// noteTapActivity reports a button press, but only the owner's own in the owner's chat (the same rule as a digest tap).
func (a *approver) noteTapActivity(cq callbackQuery) {
	if cq.From.ID == a.owner && cq.Message != nil && cq.Message.Chat.ID == a.b.chatID {
		a.noteActivity("tap")
	}
}

// ── offers: the away message and the legion notices ───────────────────────

// offer is one row of /bot/away or /bot/legion-notices.
type offer struct {
	ID      string         `json:"id"`
	Text    string         `json:"text"`
	Buttons []digestButton `json:"buttons"`
	Urgent  bool           `json:"urgent"`
	richMessage
}

// offerPoller polls one of the gateway's offer routes through the approvals client. Only the one goroutine that runs
// loop (or a test) touches its fields.
type offerPoller struct {
	a    *approver
	name string // for the log
	path string // GET path; the ack is path + "/<id>/sent"
	key  string // the list's key in the answer
	idRe *regexp.Regexp
	// render is the HTML text and the keyboard JSON ("" for none) of one offer.
	render func(offer) (text, markup string)
	kick   chan struct{} // nil: no kicks
	down   bool
	// sent holds offers whose Telegram message went out but whose ack failed.
	sent map[string]time.Time
}

func newAwayPoller(a *approver) *offerPoller {
	return &offerPoller{a: a, name: "away", path: "/bot/away", key: "away", idRe: awayIDRe, render: renderAway,
		kick: a.awayKick, sent: map[string]time.Time{}}
}

func newNoticePoller(a *approver) *offerPoller {
	return &offerPoller{a: a, name: "legion notices", path: "/bot/legion-notices", key: "notices", idRe: noticeIDRe,
		render: renderNotice, sent: map[string]time.Time{}}
}

func (o offer) valid(idRe *regexp.Regexp) bool {
	return idRe.MatchString(o.ID) && strings.TrimSpace(o.Text) != ""
}

// renderAway is the away message: its sections when the gateway sent them (sections.go), else its first line («Пока тебя не было:») in bold, the rest as plain escaped lines (the
// gateway cleans and redacts them), with the gateway's buttons.
func renderAway(o offer) (string, string) {
	if rich, ok := renderRich(o.richMessage); ok {
		return rich, buttonsKeyboard(o.Buttons, maxQuestionRows)
	}
	lines := strings.Split(strings.TrimSpace(cutRunes(o.Text, maxOfferRunes)), "\n")
	for i, l := range lines {
		if i == 0 {
			lines[i] = "<b>" + html.EscapeString(l) + "</b>"
		} else {
			lines[i] = html.EscapeString(l)
		}
	}
	return strings.Join(lines, "\n"), buttonsKeyboard(o.Buttons, maxQuestionRows)
}

// renderNotice is one short line of escaped text; an urgent one is bold. No buttons.
func renderNotice(o offer) (string, string) {
	text := html.EscapeString(strings.TrimSpace(cutRunes(o.Text, maxOfferRunes)))
	if o.Urgent {
		text = "<b>" + text + "</b>"
	}
	return text, ""
}

// fetch reads the offers. A row that does not parse or validate is skipped, not fatal.
func (p *offerPoller) fetch() ([]offer, error) {
	code, raw, err := p.a.gateway("GET", p.path, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", p.path, code)
	}
	var body map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("%s: %w", p.path, err)
	}
	var out []offer
	for _, r := range body[p.key] {
		var o offer
		if json.Unmarshal(r, &o) == nil && o.valid(p.idRe) {
			out = append(out, o)
		}
	}
	return out, nil
}

// ack tells the gateway the offer was sent. 404 means the gateway no longer knows it: nothing left to retry.
func (p *offerPoller) ack(id string) error {
	code, _, err := p.a.gateway("POST", p.path+"/"+url.PathEscape(id)+"/sent", struct{}{})
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("%s/%s/sent: HTTP %d", p.path, id, code)
	}
	return nil
}

func (p *offerPoller) send(o offer) error {
	text, markup := p.render(o)
	form := url.Values{
		"chat_id":                  {strconv.FormatInt(p.a.b.chatID, 10)},
		"text":                     {text},
		"parse_mode":               {"HTML"},
		"disable_web_page_preview": {"true"},
	}
	if markup != "" {
		form.Set("reply_markup", markup)
	}
	return p.a.b.api("sendMessage", form, nil)
}

// loop polls forever: every interval, or sooner when kicked.
func (p *offerPoller) loop(interval time.Duration) {
	for {
		p.tick()
		select {
		case <-time.After(interval):
		case <-p.kick: // a nil channel never fires
		}
	}
}

// tick is one poll: it must never crash the bot, whatever the gateway says. A send failure is logged and not acked
// (the gateway offers it again); an ack failure is logged and the offer is remembered as sent, so only the ack is
// retried.
func (p *offerPoller) tick() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("%s: %v", p.name, r)
		}
	}()
	offers, err := p.fetch()
	if err != nil {
		if !p.down {
			log.Printf("%s: gateway unreachable, retrying: %v", p.name, err)
			p.down = true
		}
		return
	}
	if p.down {
		log.Printf("%s: gateway is back", p.name)
		p.down = false
	}
	now := p.a.now()
	for id, at := range p.sent {
		if now.Sub(at) > sentMemory {
			delete(p.sent, id)
		}
	}
	for _, o := range offers {
		if _, done := p.sent[o.ID]; !done {
			if err := p.send(o); err != nil {
				log.Printf("%s: send %s: %v (not acked, the gateway offers it again)", p.name, o.ID, err)
				continue
			}
			p.sent[o.ID] = now
		}
		if err := p.ack(o.ID); err != nil {
			log.Printf("%s: ack %s: %v (sent; only the ack is retried)", p.name, o.ID, err)
			continue
		}
		delete(p.sent, o.ID)
	}
}
