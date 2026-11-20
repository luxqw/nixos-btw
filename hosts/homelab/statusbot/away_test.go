package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAwayGW mirrors the gateway's T2.4d routes (gateway/away.py, legion_notices.py, bot_api.py): the activity report,
// the away offers, the legion notices and their acks. Offers stay until acked (the real gateway holds an offer back for
// five minutes; the tests call tick again to play "offered again").
type fakeAwayGW struct {
	srv     *httptest.Server
	mu      sync.Mutex
	away    []map[string]any
	notices []map[string]any
	acked   map[string]bool
	acks    []string
	posts   []string // "kind" of every POST /bot/activity
	ctypes  []string
	origin  []string
	ackCode int // 0: 200
	getCode int // 0: 200
	down    bool
	actResp string        // body of the activity answer ("" = {"ok":true,"away":false})
	hold    chan struct{} // when set, POST /bot/activity waits for it to close
	gets    int
}

func newFakeAwayGW(t *testing.T) *fakeAwayGW {
	g := &fakeAwayGW{acked: map[string]bool{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		down, hold := g.down, g.hold
		g.mu.Unlock()
		if down {
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				c.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" && r.URL.Path == "/bot/activity" {
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				Kind string `json:"kind"`
			}
			_ = json.Unmarshal(raw, &body)
			if hold != nil {
				<-hold
			}
			g.mu.Lock()
			g.posts = append(g.posts, body.Kind)
			resp := g.actResp
			g.mu.Unlock()
			if resp == "" {
				resp = `{"ok":true,"away":false}`
			}
			fmt.Fprint(w, resp)
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		pending := func(list []map[string]any) []map[string]any {
			out := []map[string]any{}
			for _, o := range list {
				if !g.acked[o["id"].(string)] {
					out = append(out, o)
				}
			}
			return out
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/bot/away":
			g.gets++
			if g.getCode != 0 {
				w.WriteHeader(g.getCode)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"away": pending(g.away)})
		case r.Method == "GET" && r.URL.Path == "/bot/legion-notices":
			g.gets++
			if g.getCode != 0 {
				w.WriteHeader(g.getCode)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"notices": pending(g.notices)})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/sent") &&
			(strings.HasPrefix(r.URL.Path, "/bot/away/") || strings.HasPrefix(r.URL.Path, "/bot/legion-notices/")):
			g.origin = append(g.origin, r.Header.Get("Origin"))
			g.ctypes = append(g.ctypes, r.Header.Get("Content-Type"))
			parts := strings.Split(r.URL.Path, "/")
			id := parts[len(parts)-2]
			g.acks = append(g.acks, id)
			if g.ackCode != 0 {
				w.WriteHeader(g.ackCode)
				return
			}
			g.acked[id] = true
			fmt.Fprint(w, `{"ok":true}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeAwayGW) set(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f()
}

func (g *fakeAwayGW) activity() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.posts...)
}

func (g *fakeAwayGW) ackedIDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.acks...)
}

type aEnv struct {
	tg    *fakeTG
	gw    *fakeAwayGW
	bot   *Bot
	ap    *approver
	clock time.Time
}

func newAEnv(t *testing.T) *aEnv {
	e := &aEnv{tg: newFakeTG(t), gw: newFakeAwayGW(t), clock: noon}
	e.bot = &Bot{cfg: Config{Approvals: ApprovalsConfig{BotURL: e.gw.srv.URL, StateFile: t.TempDir() + "/approvals.json"}},
		token: "T0K", chatID: testOwner, http: &http.Client{Timeout: 5 * time.Second}, apiBase: e.tg.srv.URL}
	var err error
	if e.ap, err = newApprover(e.bot); err != nil {
		t.Fatal(err)
	}
	e.ap.now = func() time.Time { return e.clock }
	return e
}

func messageFrom(chat int64, text string) update { return messageBy(testOwner, chat, text) }

// messageBy is a message typed by `from` in `chat`.
func messageBy(from, chat int64, text string) update {
	var u update
	u.Message = &struct {
		From struct {
			ID int64 `json:"id"`
		} `json:"from"`
		Chat struct {
			ID int64 `json:"id"`
		} `json:"chat"`
		Text string `json:"text"`
	}{Text: text}
	u.Message.From.ID = from
	u.Message.Chat.ID = chat
	return u
}

func tapFrom(from, chat int64, data string) update {
	cq := &callbackQuery{ID: "cb1", Data: data}
	cq.From.ID = from
	cq.Message = &struct {
		MessageID int64 `json:"message_id"`
		Chat      struct {
			ID int64 `json:"id"`
		} `json:"chat"`
		ReplyMarkup *struct {
			InlineKeyboard [][]button `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}{MessageID: 7}
	cq.Message.Chat.ID = chat
	return update{CallbackQuery: cq}
}

// ── activity ──────────────────────────────────────────────────────────────

func TestOwnerMessageAndTapAreReported(t *testing.T) {
	e := newAEnv(t)
	e.bot.dispatch(e.ap, messageFrom(testOwner, "/help"))
	e.ap.wg.Wait()
	e.bot.dispatch(e.ap, tapFrom(testOwner, testOwner, "noop:x"))
	e.ap.wg.Wait()
	if got := strings.Join(e.gw.activity(), ","); got != "message,tap" {
		t.Fatalf("activity reports: %q", got)
	}
	if len(e.tg.of("sendMessage")) != 1 {
		t.Fatalf("the message must still be answered")
	}
}

func TestOnlyTheOwnersOwnActivityCounts(t *testing.T) {
	e := newAEnv(t)
	e.bot.dispatch(e.ap, messageFrom(testOwner+1, "/help")) // another chat: ignored altogether
	e.bot.dispatch(e.ap, messageBy(999, testOwner, "/help")) // another member of the owner's chat: answered, not activity
	e.bot.dispatch(e.ap, tapFrom(999, testOwner, "noop:x")) // not the owner
	e.bot.dispatch(e.ap, tapFrom(testOwner, 999, "noop:x")) // not the owner's chat
	e.ap.wg.Wait()
	if n := len(e.gw.activity()); n != 0 {
		t.Fatalf("activity reported for a stranger: %v", e.gw.activity())
	}
}

func TestTheActivityReportDoesNotBlockTheUpdateLoop(t *testing.T) {
	e := newAEnv(t)
	hold := make(chan struct{})
	e.gw.set(func() { e.gw.hold = hold })
	done := make(chan struct{})
	go func() {
		e.bot.dispatch(e.ap, messageFrom(testOwner, "/help"))
		e.bot.dispatch(e.ap, messageFrom(testOwner, "/help")) // a second one while the first report is in flight
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("dispatch waited for the gateway")
	}
	if len(e.tg.of("sendMessage")) != 2 {
		t.Fatalf("both messages must be answered while the report hangs")
	}
	close(hold)
	e.ap.wg.Wait()
	if n := len(e.gw.activity()); n != 1 {
		t.Fatalf("at most one report in flight: got %d", n)
	}
	// and the next one goes out again
	e.bot.dispatch(e.ap, messageFrom(testOwner, "/help"))
	e.ap.wg.Wait()
	if n := len(e.gw.activity()); n != 2 {
		t.Fatalf("a later report must go out: got %d", n)
	}
}

func TestAGatewayThatIsDownNeverBreaksTheBot(t *testing.T) {
	e := newAEnv(t)
	e.gw.set(func() { e.gw.down = true })
	e.bot.dispatch(e.ap, messageFrom(testOwner, "/help"))
	e.ap.wg.Wait()
	if len(e.tg.of("sendMessage")) != 1 {
		t.Fatal("the reply must go out whatever the gateway does")
	}
	if e.ap.activityBusy.Load() {
		t.Fatal("the in-flight flag must be released after a failed report")
	}
}

func TestAnActivityThatMadeAMessageKicksTheAwayPoller(t *testing.T) {
	e := newAEnv(t)
	e.gw.set(func() { e.gw.actResp = `{"ok":true,"away":true}` })
	e.bot.dispatch(e.ap, messageFrom(testOwner, "/help"))
	e.ap.wg.Wait()
	select {
	case <-e.ap.awayKick:
	default:
		t.Fatal("no kick")
	}
	e.gw.set(func() { e.gw.actResp = "" })
	e.bot.dispatch(e.ap, messageFrom(testOwner, "/help"))
	e.ap.wg.Wait()
	select {
	case <-e.ap.awayKick:
		t.Fatal("kicked without a message")
	default:
	}
}

func TestWithoutApprovalsNothingIsReportedAndNothingCrashes(t *testing.T) {
	e := newAEnv(t)
	e.bot.dispatch(nil, messageFrom(testOwner, "/help"))
	e.bot.dispatch(nil, tapFrom(testOwner, testOwner, "a:aaaaaaaaaaaa"))
	if n := len(e.gw.activity()); n != 0 {
		t.Fatalf("reported without approvals: %d", n)
	}
}

// ── the away poller ───────────────────────────────────────────────────────

const awayOffer = `{"id":"0123456789ab","text":"Пока тебя не было:\nВопросы к тебе: 1\n1) Ship <it>: Merge & go?\nСделано: 2",
"buttons":[{"label":"Да","action_id":"aaaaaaaaaaa1","row":0},{"label":"Нет","action_id":"aaaaaaaaaaa2","row":0}]}`

func setAway(t *testing.T, e *aEnv, raws ...string) {
	t.Helper()
	var list []map[string]any
	for _, r := range raws {
		var m map[string]any
		if err := json.Unmarshal([]byte(r), &m); err != nil {
			t.Fatal(err)
		}
		list = append(list, m)
	}
	e.gw.set(func() { e.gw.away = list })
}

func TestTheAwayMessageIsSentWithItsButtonsAndAcked(t *testing.T) {
	e := newAEnv(t)
	setAway(t, e, awayOffer)
	p := newAwayPoller(e.ap)
	p.tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 {
		t.Fatalf("want one message, got %d", len(sends))
	}
	f := sends[0].Form
	want := "<b>Пока тебя не было:</b>\nВопросы к тебе: 1\n1) Ship &lt;it&gt;: Merge &amp; go?\nСделано: 2"
	if f.Get("text") != want || f.Get("chat_id") != "4242" || f.Get("parse_mode") != "HTML" {
		t.Fatalf("unexpected message: %q", f.Get("text"))
	}
	rows := markupOf(t, f)
	if len(rows) != 1 || len(rows[0]) != 2 || rows[0][0].CallbackData != "a:aaaaaaaaaaa1" || rows[0][1].Text != "Нет" {
		t.Fatalf("buttons: %+v", rows)
	}
	if got := e.gw.ackedIDs(); len(got) != 1 || got[0] != "0123456789ab" {
		t.Fatalf("acks: %v", got)
	}
	if e.gw.ctypes[0] != "application/json" || e.gw.origin[0] != "" {
		t.Fatalf("ack headers: %v %v", e.gw.ctypes, e.gw.origin)
	}
	p.tick() // acked: the gateway offers nothing more
	if len(e.tg.of("sendMessage")) != 1 {
		t.Fatal("sent twice")
	}
}

func TestAnAwayMessageWithoutButtonsIsStillSent(t *testing.T) {
	e := newAEnv(t)
	setAway(t, e, `{"id":"0123456789ab","text":"Пока тебя не было:\nСделано: 1\n✓ Ship it","buttons":[]}`)
	newAwayPoller(e.ap).tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 || sends[0].Form.Get("reply_markup") != "" {
		t.Fatalf("sends: %+v", sends)
	}
}

func TestAFailedAwaySendIsNotAckedAndIsTriedAgain(t *testing.T) {
	e := newAEnv(t)
	setAway(t, e, awayOffer)
	p := newAwayPoller(e.ap)
	e.tg.mu.Lock()
	e.tg.failSend = true
	e.tg.mu.Unlock()
	p.tick()
	if len(e.gw.ackedIDs()) != 0 {
		t.Fatal("acked a message that was not sent")
	}
	e.tg.mu.Lock()
	e.tg.failSend = false
	e.tg.mu.Unlock()
	p.tick()
	if got := e.gw.ackedIDs(); len(got) != 1 {
		t.Fatalf("acks: %v", got)
	}
}

func TestAFailedAckOnlyRetriesTheAckNeverTheMessage(t *testing.T) {
	e := newAEnv(t)
	setAway(t, e, awayOffer)
	p := newAwayPoller(e.ap)
	e.gw.set(func() { e.gw.ackCode = 500 })
	p.tick()
	p.tick()
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("the message was sent %d times", n)
	}
	if len(e.gw.ackedIDs()) != 2 {
		t.Fatalf("ack must be retried: %v", e.gw.ackedIDs())
	}
	e.gw.set(func() { e.gw.ackCode = 0 })
	p.tick()
	if len(p.sent) != 0 {
		t.Fatalf("remembered after a good ack: %v", p.sent)
	}
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("sent again: %d", n)
	}
}

func TestAnAckThatTheGatewayDoesNotKnowIsDropped(t *testing.T) {
	e := newAEnv(t)
	setAway(t, e, awayOffer)
	p := newAwayPoller(e.ap)
	e.gw.set(func() { e.gw.ackCode = 404 })
	p.tick()
	if len(p.sent) != 0 {
		t.Fatalf("a 404 ack must end the retries: %v", p.sent)
	}
}

func TestMalformedAwayRowsAreSkippedNotFatal(t *testing.T) {
	e := newAEnv(t)
	setAway(t, e, `{"id":"nope","text":"x"}`, `{"id":"0123456789ab","text":"  "}`, awayOffer)
	newAwayPoller(e.ap).tick()
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("want only the valid row sent, got %d", n)
	}
}

func TestAnUnreachableOrBrokenGatewayIsRetriedQuietly(t *testing.T) {
	e := newAEnv(t)
	setAway(t, e, awayOffer)
	p := newAwayPoller(e.ap)
	e.gw.set(func() { e.gw.down = true })
	p.tick()
	p.tick()
	if !p.down || e.tg.count() != 0 {
		t.Fatal("down state or sends wrong")
	}
	e.gw.set(func() { e.gw.down, e.gw.getCode = false, 500 })
	p.tick()
	if e.tg.count() != 0 {
		t.Fatal("sent on an HTTP 500")
	}
	e.gw.set(func() { e.gw.getCode = 0 })
	p.tick()
	if p.down || len(e.tg.of("sendMessage")) != 1 {
		t.Fatal("must recover")
	}
}

func TestAKickWakesTheAwayLoop(t *testing.T) {
	e := newAEnv(t)
	p := newAwayPoller(e.ap)
	setAway(t, e) // nothing yet
	go p.loop(time.Hour)
	time.Sleep(100 * time.Millisecond)
	setAway(t, e, awayOffer)
	e.ap.awayKick <- struct{}{}
	deadline := time.Now().Add(3 * time.Second)
	for len(e.tg.of("sendMessage")) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(e.tg.of("sendMessage")) != 1 {
		t.Fatal("the kick did not wake the poller")
	}
}

// ── the legion notices poller ─────────────────────────────────────────────

func TestLegionNoticesAreSentOneLineEachAndAcked(t *testing.T) {
	e := newAEnv(t)
	e.gw.set(func() {
		e.gw.notices = []map[string]any{
			{"id": "n-00000001", "text": "OpenAI недоступен до 22.11 21:29", "urgent": false},
			{"id": "n-00000002", "text": "‼️ Оба провайдера <недоступны>", "urgent": true},
			{"id": "n-bad", "text": "skipped", "urgent": false},
			{"id": "n-00000003", "text": "   ", "urgent": false},
		}
	})
	p := newNoticePoller(e.ap)
	p.tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 2 {
		t.Fatalf("want two messages, got %d", len(sends))
	}
	if sends[0].Form.Get("text") != "OpenAI недоступен до 22.11 21:29" || sends[0].Form.Get("reply_markup") != "" {
		t.Fatalf("first: %q", sends[0].Form.Get("text"))
	}
	if sends[1].Form.Get("text") != "<b>‼️ Оба провайдера &lt;недоступны&gt;</b>" {
		t.Fatalf("urgent: %q", sends[1].Form.Get("text"))
	}
	if got := e.gw.ackedIDs(); len(got) != 2 || got[0] != "n-00000001" || got[1] != "n-00000002" {
		t.Fatalf("acks: %v", got)
	}
	p.tick()
	if len(e.tg.of("sendMessage")) != 2 {
		t.Fatal("sent again after the ack")
	}
}

func TestANoticeSendFailureIsRetriedAndOneAckFailureDoesNotResend(t *testing.T) {
	e := newAEnv(t)
	e.gw.set(func() {
		e.gw.notices = []map[string]any{{"id": "n-00000001", "text": "На ноутбуке мало места: 9,1 ГБ", "urgent": false}}
	})
	p := newNoticePoller(e.ap)
	e.tg.mu.Lock()
	e.tg.failSend = true
	e.tg.mu.Unlock()
	p.tick()
	if len(e.gw.ackedIDs()) != 0 {
		t.Fatal("acked an unsent notice")
	}
	e.tg.mu.Lock()
	e.tg.failSend = false
	e.tg.mu.Unlock()
	e.gw.set(func() { e.gw.ackCode = 503 })
	p.tick()
	p.tick()
	if n := len(e.tg.of("sendMessage")); n != 2 { // the failed one + exactly one good send
		t.Fatalf("sends: %d", n)
	}
	e.gw.set(func() { e.gw.ackCode = 0 })
	p.tick()
	if len(e.tg.of("sendMessage")) != 2 || len(p.sent) != 0 {
		t.Fatal("must only re-ack")
	}
}

func TestNoticeAndAwayPollersUseTheirOwnRoutes(t *testing.T) {
	e := newAEnv(t)
	if newAwayPoller(e.ap).path != "/bot/away" || newNoticePoller(e.ap).path != "/bot/legion-notices" {
		t.Fatal("routes")
	}
	if newNoticePoller(e.ap).kick != nil {
		t.Fatal("notices are not kicked")
	}
}
