package main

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

// fakeRemGW mirrors the gateway's reminder routes (reminders.py, bot_api.py): it
// offers every unsent reminder on each GET (the real one holds an offer back for 5
// minutes; the tests call tick again to play "offered again"), and an ack marks it sent.
type fakeRemGW struct {
	srv      *httptest.Server
	mu       sync.Mutex
	rows     []map[string]any
	sent     map[string]bool
	acks     []string
	down     bool
	ackCode  int // 0: 200
	getCode  int // 0: 200
	origin   []string
	ctypes   []string
	getCalls int
}

func newFakeRemGW(t *testing.T) *fakeRemGW {
	g := &fakeRemGW{sent: map[string]bool{}}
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
		case r.Method == "GET" && r.URL.Path == "/bot/reminders":
			g.getCalls++
			if g.getCode != 0 {
				w.WriteHeader(g.getCode)
				return
			}
			out := []map[string]any{}
			for _, row := range g.rows {
				if !g.sent[row["id"].(string)] {
					out = append(out, row)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"reminders": out})
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/bot/reminders/") && strings.HasSuffix(r.URL.Path, "/sent"):
			g.origin = append(g.origin, r.Header.Get("Origin"))
			g.ctypes = append(g.ctypes, r.Header.Get("Content-Type"))
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/bot/reminders/"), "/sent")
			g.acks = append(g.acks, id)
			if g.ackCode != 0 {
				w.WriteHeader(g.ackCode)
				return
			}
			g.sent[id] = true
			fmt.Fprint(w, `{"ok":true}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeRemGW) add(id, text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rows = append(g.rows, map[string]any{"id": id, "text": text, "due_at": "2026-11-19T17:00:00Z", "offers": 1})
}

func (g *fakeRemGW) set(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f()
}

func (g *fakeRemGW) ackedIDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.acks...)
}

type remEnv struct {
	tg    *fakeTG
	gw    *fakeRemGW
	p     *reminderPoller
	clock time.Time
}

func newRemEnv(t *testing.T) *remEnv {
	e := &remEnv{tg: newFakeTG(t), gw: newFakeRemGW(t), clock: noon}
	bot := &Bot{cfg: Config{Approvals: ApprovalsConfig{BotURL: e.gw.srv.URL, StateFile: t.TempDir() + "/approvals.json"}},
		token: "T0K", chatID: testOwner, http: &http.Client{Timeout: 5 * time.Second}, apiBase: e.tg.srv.URL}
	a, err := newApprover(bot)
	if err != nil {
		t.Fatal(err)
	}
	a.now = func() time.Time { return e.clock }
	e.p = newReminderPoller(a)
	return e
}

const remID = "0123456789ab"

func TestReminderPollSendAck(t *testing.T) {
	e := newRemEnv(t)
	e.gw.add(remID, "позвонить маме")
	e.p.tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 {
		t.Fatalf("want one message, got %d", len(sends))
	}
	f := sends[0].Form
	if f.Get("chat_id") != "4242" || f.Get("parse_mode") != "HTML" || !strings.Contains(f.Get("text"), "позвонить маме") ||
		!strings.Contains(f.Get("text"), "Напоминание") {
		t.Fatalf("unexpected message %v", f)
	}
	if got := e.gw.ackedIDs(); len(got) != 1 || got[0] != remID {
		t.Fatalf("want one ack for %s, got %v", remID, got)
	}
	if e.gw.ctypes[0] != "application/json" || e.gw.origin[0] != "" {
		t.Fatalf("ack must be JSON without Origin: %v %v", e.gw.ctypes, e.gw.origin)
	}
	e.p.tick() // acked: not offered again, nothing more is sent
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("sent again after the ack: %d messages", n)
	}
}

func TestReminderSendFailureIsNotAcked(t *testing.T) {
	e := newRemEnv(t)
	e.gw.add(remID, "позвонить маме")
	e.tg.mu.Lock()
	e.tg.failSend = true
	e.tg.mu.Unlock()
	e.p.tick()
	if got := e.gw.ackedIDs(); len(got) != 0 {
		t.Fatalf("a failed send was acked: %v", got)
	}
	if len(e.p.sent) != 0 {
		t.Fatalf("a failed send was remembered as sent")
	}
	// Telegram is back: the gateway offers it again and this time it goes out and is acked.
	e.tg.mu.Lock()
	e.tg.failSend = false
	e.tg.mu.Unlock()
	e.p.tick()
	if got := e.gw.ackedIDs(); len(got) != 1 {
		t.Fatalf("want an ack after the retry, got %v", got)
	}
	if n := len(e.tg.of("sendMessage")); n != 2 { // one failed attempt + one delivery
		t.Fatalf("want 2 sendMessage calls, got %d", n)
	}
}

func TestReminderAckFailureOnlyRetriesTheAck(t *testing.T) {
	e := newRemEnv(t)
	e.gw.add(remID, "позвонить маме")
	e.gw.set(func() { e.gw.ackCode = 503 })
	e.p.tick()
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("want 1 message, got %d", n)
	}
	e.p.tick() // the gateway offers it again: no second message, only the ack
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("a failed ack caused a second message (%d)", n)
	}
	e.gw.set(func() { e.gw.ackCode = 0 })
	e.p.tick()
	if len(e.gw.sent) != 1 || len(e.p.sent) != 0 {
		t.Fatalf("ack did not go through after recovery: gw=%v memory=%v", e.gw.sent, e.p.sent)
	}
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("want exactly 1 message in total, got %d", n)
	}
}

func TestReminderMemoryIsPrunedAfterAnHour(t *testing.T) {
	e := newRemEnv(t)
	e.gw.add(remID, "x")
	e.gw.set(func() { e.gw.ackCode = 503 })
	e.p.tick()
	e.clock = e.clock.Add(sentMemory + time.Minute)
	e.gw.set(func() { e.gw.rows = nil }) // the gateway has long forgotten it
	e.p.tick()
	if len(e.p.sent) != 0 {
		t.Fatalf("memory not pruned: %v", e.p.sent)
	}
}

func TestReminderUnknownIDOnAckCountsAsDone(t *testing.T) {
	e := newRemEnv(t)
	e.gw.add(remID, "x")
	e.gw.set(func() { e.gw.ackCode = 404 })
	e.p.tick()
	if len(e.p.sent) != 0 {
		t.Fatalf("a 404 ack must clear the memory: %v", e.p.sent)
	}
}

func TestReminderTextIsHTMLEscaped(t *testing.T) {
	e := newRemEnv(t)
	e.gw.add(remID, "купить <b>хлеб</b> & молоко")
	e.p.tick()
	text := e.tg.of("sendMessage")[0].Form.Get("text")
	if strings.Contains(text, "<b>хлеб</b>") || !strings.Contains(text, "&lt;b&gt;хлеб&lt;/b&gt; &amp; молоко") {
		t.Fatalf("text not escaped: %q", text)
	}
}

func TestReminderNoQuietHours(t *testing.T) {
	e := newRemEnv(t)
	e.clock = time.Date(2026, 11, 19, 3, 0, 0, 0, time.UTC) // inside the default 23:00-09:00 quiet window
	e.gw.add(remID, "ночное")
	e.p.tick()
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("a reminder was held back at night (%d messages)", n)
	}
}

func TestReminderBadRowsAreSkipped(t *testing.T) {
	e := newRemEnv(t)
	e.gw.add("bad id!", "x")
	e.gw.add("0123456789ac", "   ")
	e.gw.add(remID, "good")
	e.p.tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 || !strings.Contains(sends[0].Form.Get("text"), "good") {
		t.Fatalf("want only the valid row sent, got %d", len(sends))
	}
}

func TestReminderGatewayDownAndBackNeverCrashes(t *testing.T) {
	e := newRemEnv(t)
	e.gw.add(remID, "x")
	e.gw.set(func() { e.gw.down = true })
	e.p.tick()
	e.p.tick()
	if !e.p.down || e.tg.count() != 0 {
		t.Fatalf("down=%v tg calls=%d", e.p.down, e.tg.count())
	}
	e.gw.set(func() { e.gw.down = false })
	e.p.tick()
	if e.p.down || len(e.tg.of("sendMessage")) != 1 {
		t.Fatalf("did not recover: down=%v", e.p.down)
	}
	e.gw.set(func() { e.gw.getCode = 500 })
	e.p.tick() // HTTP 500 is an error, not a crash
	if !e.p.down {
		t.Fatalf("a 500 should count as unreachable")
	}
}

func TestReminderGarbageBodyDoesNotCrash(t *testing.T) {
	e := newRemEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `not json`) }))
	defer srv.Close()
	e.p.a.base = srv.URL
	e.p.tick()
	if e.tg.count() != 0 || !e.p.down {
		t.Fatalf("garbage must be an error: tg=%d down=%v", e.tg.count(), e.p.down)
	}
}

func TestReminderTextSaysWhenALateReminderWasDue(t *testing.T) {
	onTime := reminderText(reminder{ID: "0123456789ab", Text: "позвонить <маме>"})
	if onTime != "⏰ <b>Напоминание</b>\nпозвонить &lt;маме&gt;" {
		t.Fatalf("on time: %q", onTime)
	}
	late := reminderText(reminder{ID: "0123456789ab", Text: "позвонить", Late: "было на 19.11 в 18:00"})
	if late != "⏰ <b>Напоминание</b>\nпозвонить\n<i>(было на 19.11 в 18:00)</i>" {
		t.Fatalf("late: %q", late)
	}
}
