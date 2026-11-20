package main

// Tests for the offers poller (dispatcher T2.5): a message with action buttons that the gateway wants sent at once (a
// voice launch request). A fake gateway serves GET /bot/offers and the acks; the fake Telegram is the one the other
// tests use.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeOffersGW struct {
	srv     *httptest.Server
	mu      sync.Mutex
	offers  []map[string]any
	acked   map[string]bool
	acks    []string
	ackCode int // 0: 200
	getCode int // 0: 200
	down    bool
	ctypes  []string
	origin  []string
}

func newFakeOffersGW(t *testing.T) *fakeOffersGW {
	g := &fakeOffersGW{acked: map[string]bool{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.down {
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				c.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/bot/offers":
			if g.getCode != 0 {
				w.WriteHeader(g.getCode)
				return
			}
			out := []map[string]any{}
			for _, o := range g.offers {
				if id, _ := o["id"].(string); !g.acked[id] {
					out = append(out, o)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"offers": out})
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/bot/offers/") && strings.HasSuffix(r.URL.Path, "/sent"):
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

func (g *fakeOffersGW) set(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f()
}

func (g *fakeOffersGW) ackedIDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.acks...)
}

type oEnv struct {
	tg *fakeTG
	gw *fakeOffersGW
	ap *approver
}

func newOEnv(t *testing.T) *oEnv {
	e := &oEnv{tg: newFakeTG(t), gw: newFakeOffersGW(t)}
	bot := &Bot{cfg: Config{Approvals: ApprovalsConfig{BotURL: e.gw.srv.URL, StateFile: t.TempDir() + "/approvals.json"}},
		token: "T0K", chatID: testOwner, http: &http.Client{Timeout: 5 * time.Second}, apiBase: e.tg.srv.URL}
	var err error
	if e.ap, err = newApprover(bot); err != nil {
		t.Fatal(err)
	}
	e.ap.now = func() time.Time { return noon }
	return e
}

func launchOffer(id, action string) map[string]any {
	return map[string]any{"id": id, "kind": "launch",
		"text":    "Запустить тред в «Alpha <Project>»: run the flaky test & report?",
		"buttons": []map[string]any{{"label": "Запустить", "action_id": action, "row": 0}}}
}

func TestALaunchOfferIsSentAtOnceWithOneButtonAndAcked(t *testing.T) {
	e := newOEnv(t)
	e.gw.set(func() { e.gw.offers = []map[string]any{launchOffer("0123456789ab", "aaaaaaaaaaa1")} })
	p := newOfferPoller(e.ap)
	p.tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 {
		t.Fatalf("want one message, got %d", len(sends))
	}
	f := sends[0].Form
	want := "Запустить тред в «Alpha &lt;Project&gt;»: run the flaky test &amp; report?"
	if f.Get("text") != want || f.Get("chat_id") != "4242" || f.Get("parse_mode") != "HTML" {
		t.Fatalf("unexpected message: %q", f.Get("text"))
	}
	rows := markupOf(t, f)
	if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0].Text != "Запустить" || rows[0][0].CallbackData != "a:aaaaaaaaaaa1" {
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

func TestAFailedOfferSendIsNotAckedAndIsTriedAgain(t *testing.T) {
	e := newOEnv(t)
	e.gw.set(func() { e.gw.offers = []map[string]any{launchOffer("0123456789ab", "aaaaaaaaaaa1")} })
	p := newOfferPoller(e.ap)
	e.tg.mu.Lock()
	e.tg.failSend = true
	e.tg.mu.Unlock()
	p.tick()
	if len(e.gw.ackedIDs()) != 0 {
		t.Fatal("acked an offer that was not sent")
	}
	e.tg.mu.Lock()
	e.tg.failSend = false
	e.tg.mu.Unlock()
	p.tick()
	if got := e.gw.ackedIDs(); len(got) != 1 {
		t.Fatalf("acks after the retry: %v", got)
	}
}

func TestAFailedOfferAckOnlyRetriesTheAckNeverTheMessage(t *testing.T) {
	e := newOEnv(t)
	e.gw.set(func() {
		e.gw.offers = []map[string]any{launchOffer("0123456789ab", "aaaaaaaaaaa1")}
		e.gw.ackCode = 500
	})
	p := newOfferPoller(e.ap)
	p.tick()
	p.tick()
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("the message was sent %d times", n)
	}
	e.gw.set(func() { e.gw.ackCode = 0 })
	p.tick()
	if n := len(e.tg.of("sendMessage")); n != 1 || !e.gw.acked["0123456789ab"] {
		t.Fatalf("sends=%d acked=%v", n, e.gw.acked)
	}
}

func TestAnOfferTheGatewayForgotIsDropped(t *testing.T) {
	e := newOEnv(t)
	e.gw.set(func() {
		e.gw.offers = []map[string]any{launchOffer("0123456789ab", "aaaaaaaaaaa1")}
		e.gw.ackCode = 404
	})
	p := newOfferPoller(e.ap)
	p.tick()
	if len(p.sent) != 0 {
		t.Fatalf("a 404 ack must clear the memory: %v", p.sent)
	}
}

func TestMalformedOffersAreSkippedNotFatal(t *testing.T) {
	e := newOEnv(t)
	e.gw.set(func() {
		e.gw.offers = []map[string]any{
			{"id": "bad", "text": "skipped", "buttons": []any{}},
			{"id": "0123456789ab", "text": "   ", "buttons": []any{}},
			launchOffer("0123456789ac", "not-an-id"), // sent, but a button with a bad id is dropped
		}
	})
	newOfferPoller(e.ap).tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 || sends[0].Form.Get("reply_markup") != "" {
		t.Fatalf("sends: %+v", sends)
	}
}

func TestAnUnreachableGatewayIsRetriedQuietly(t *testing.T) {
	e := newOEnv(t)
	e.gw.set(func() { e.gw.down = true })
	p := newOfferPoller(e.ap)
	p.tick()
	p.tick()
	if !p.down || len(e.tg.of("sendMessage")) != 0 {
		t.Fatalf("down=%v", p.down)
	}
	e.gw.set(func() { e.gw.down = false; e.gw.offers = []map[string]any{launchOffer("0123456789ab", "aaaaaaaaaaa1")} })
	p.tick()
	if p.down || len(e.tg.of("sendMessage")) != 1 {
		t.Fatalf("down=%v", p.down)
	}
}

func TestTheOfferPollerUsesItsOwnRouteAndKey(t *testing.T) {
	e := newOEnv(t)
	p := newOfferPoller(e.ap)
	if p.path != "/bot/offers" || p.key != "offers" || p.kick != nil {
		t.Fatalf("poller: %+v", p)
	}
	if offerPollSeconds > 15 {
		t.Fatal("a launch button must reach the phone within seconds")
	}
}

func TestTappingTheOfferButtonGoesThroughTheDigestCallback(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = `{"ok":true,"status_text":"Запустил: Flaky test","state":"done"}`
	rows := [][]button{{{Text: "Запустить", CallbackData: "a:aaaaaaaaaaa1"}}}
	e.tap(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", rows...))
	if taps := e.gw.tapsSeen(); len(taps) != 1 || taps[0] != "aaaaaaaaaaa1" {
		t.Fatalf("taps: %v", taps)
	}
	got := lastEdit(t, e)
	if len(got) != 1 || got[0][0].Text != "✅ Запустить" || !strings.HasPrefix(got[0][0].CallbackData, "x:") {
		t.Fatalf("the pressed button is not marked: %+v", got)
	}
}

func TestAQueuedLaunchTapIsMarkedWaiting(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = `{"ok":true,"status_text":"Запущу, когда ноутбук проснётся","state":"queued"}`
	rows := [][]button{{{Text: "Запустить", CallbackData: "a:aaaaaaaaaaa1"}}}
	e.tap(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", rows...))
	if got := lastEdit(t, e); got[0][0].Text != "🕓 Запустить" {
		t.Fatalf("not marked as waiting: %+v", got)
	}
}
