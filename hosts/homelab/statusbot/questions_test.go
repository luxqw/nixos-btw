package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeQGW mirrors the gateway's question routes (gateway/questions.py, bot_api.py): the batch, the urgent offers (every
// unacked one on each GET; the real gateway holds an offer back for 5 minutes, the tests call tick again to play
// "offered again") and the ack.
type fakeQGW struct {
	srv     *httptest.Server
	mu      sync.Mutex
	batch   string   // JSON body of GET /bot/questions
	pages   []string // when set: the JSON body per page (GET /bot/questions?page=N); pageErr[N] makes that page an HTTP code
	pageErr map[int]int
	asked   []string // the raw queries of the batch GETs
	urgent  []map[string]any
	sent    map[string]bool
	acks    []string
	ackCode int // 0: 200
	getCode int // 0: 200
	down    bool
	ctypes  []string
	origin  []string
	gets    int
}

func newFakeQGW(t *testing.T) *fakeQGW {
	g := &fakeQGW{sent: map[string]bool{}}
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
		case r.Method == "GET" && r.URL.Path == "/bot/questions":
			g.gets++
			g.asked = append(g.asked, r.URL.RawQuery)
			if g.getCode != 0 {
				w.WriteHeader(g.getCode)
				return
			}
			if len(g.pages) > 0 {
				page := 0
				fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
				if code := g.pageErr[page]; code != 0 {
					w.WriteHeader(code)
					return
				}
				if page < len(g.pages) {
					fmt.Fprint(w, g.pages[page])
				} else {
					fmt.Fprint(w, `{"text":"","buttons":[],"empty":true,"count":0,"page":99,"pages":0}`)
				}
				return
			}
			fmt.Fprint(w, g.batch)
		case r.Method == "GET" && r.URL.Path == "/bot/questions/urgent":
			g.gets++
			if g.getCode != 0 {
				w.WriteHeader(g.getCode)
				return
			}
			out := []map[string]any{}
			for _, q := range g.urgent {
				if !g.sent[q["id"].(string)] {
					out = append(out, q)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"questions": out})
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/bot/questions/") && strings.HasSuffix(r.URL.Path, "/sent"):
			g.origin = append(g.origin, r.Header.Get("Origin"))
			g.ctypes = append(g.ctypes, r.Header.Get("Content-Type"))
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/bot/questions/"), "/sent")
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

func (g *fakeQGW) set(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f()
}

func (g *fakeQGW) ackedIDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.acks...)
}

type qEnv struct {
	tg    *fakeTG
	gw    *fakeQGW
	bot   *Bot
	ap    *approver
	clock time.Time
}

func newQEnv(t *testing.T) *qEnv {
	e := &qEnv{tg: newFakeTG(t), gw: newFakeQGW(t), clock: noon}
	e.bot = &Bot{cfg: Config{Approvals: ApprovalsConfig{BotURL: e.gw.srv.URL, StateFile: t.TempDir() + "/approvals.json"}},
		token: "T0K", chatID: testOwner, http: &http.Client{Timeout: 5 * time.Second}, apiBase: e.tg.srv.URL}
	var err error
	if e.ap, err = newApprover(e.bot); err != nil {
		t.Fatal(err)
	}
	e.ap.now = func() time.Time { return e.clock }
	return e
}

const (
	q1 = "q-0000000a"
	q2 = "q-0000000b"
)

const twoQuestions = `{"text":"Вопросы к тебе: 2\n1) Ship <it>: Merge now?\n2) ‼️ Deploy & co: Which?","count":2,"shown":2,"empty":false,
"buttons":[{"label":"1. Да","action_id":"aaaaaaaaaaa1","row":1},{"label":"1. Нет","action_id":"aaaaaaaaaaa2","row":1},
{"label":"2. A","action_id":"aaaaaaaaaaa3","row":2},{"label":"2. B","action_id":"aaaaaaaaaaa4","row":2},{"label":"2. C","action_id":"aaaaaaaaaaa5","row":2}]}`

func TestQuestionsOneshotSendsOneMessageWithTheOptionKeyboard(t *testing.T) {
	e := newQEnv(t)
	e.gw.batch = twoQuestions
	if err := e.bot.sendQuestions(); err != nil {
		t.Fatal(err)
	}
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 {
		t.Fatalf("want one message, got %d", len(sends))
	}
	f := sends[0].Form
	want := "❓ <b>Вопросы к тебе: 2</b>\n1) Ship &lt;it&gt;: Merge now?\n2) ‼️ Deploy &amp; co: Which?"
	if f.Get("text") != want || f.Get("chat_id") != "4242" {
		t.Fatalf("unexpected message: %q", f.Get("text"))
	}
	rows := markupOf(t, f)
	if len(rows) != 3 || len(rows[0]) != 2 || len(rows[1]) != 2 || len(rows[2]) != 1 {
		t.Fatalf("rows: %+v", rows) // question 2's third option wraps to its own row (two columns)
	}
	if rows[0][0].Text != "1. Да" || rows[0][0].CallbackData != "a:aaaaaaaaaaa1" || rows[1][1].CallbackData != "a:aaaaaaaaaaa4" || rows[2][0].Text != "2. C" {
		t.Fatalf("buttons: %+v", rows)
	}
}

func TestQuestionsOneshotSendsNothingWhenNoQuestionIsOpen(t *testing.T) {
	for _, body := range []string{
		`{"text":"","buttons":[],"empty":true,"count":0}`,
		`{"text":"Вопросы к тебе: 1\n1) x","buttons":[],"empty":false}`, // a text nobody can answer
		`{"text":"   ","buttons":[{"label":"Да","action_id":"aaaaaaaaaaa1","row":1}],"empty":false}`,
	} {
		e := newQEnv(t)
		e.gw.batch = body
		if err := e.bot.sendQuestions(); err != nil {
			t.Fatal(err)
		}
		if n := e.tg.count(); n != 0 {
			t.Fatalf("sent something for %s: %d calls", body, n)
		}
	}
}

func TestQuestionsOneshotFailsLoudWhenTheGatewayDoesNot(t *testing.T) {
	e := newQEnv(t)
	e.gw.getCode = 500
	if err := e.bot.sendQuestions(); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("want an HTTP 500 error, got %v", err)
	}
	e.gw.set(func() { e.gw.getCode, e.gw.batch = 0, "not json" })
	if err := e.bot.sendQuestions(); err == nil {
		t.Fatal("garbage must be an error, not silence")
	}
	e.gw.set(func() { e.gw.down = true })
	if err := e.bot.sendQuestions(); err == nil {
		t.Fatal("an unreachable gateway must be an error")
	}
	bot := &Bot{cfg: Config{}, token: "T0K", chatID: testOwner, http: &http.Client{}, apiBase: e.tg.srv.URL}
	if err := bot.sendQuestions(); err == nil {
		t.Fatal("no botUrl must be an error")
	}
	if e.tg.count() != 0 {
		t.Fatal("nothing may be sent on a failure")
	}
}

func TestQuestionsKeyboardKeepsAFullBatch(t *testing.T) {
	var buttons []digestButton
	for q := 1; q <= 8; q++ {
		for o := 1; o <= 4; o++ {
			buttons = append(buttons, digestButton{Label: fmt.Sprintf("%d. opt%d", q, o), ActionID: fmt.Sprintf("%012x", q*10+o), Row: q})
		}
	}
	rows := markupRows(t, buttonsKeyboard(buttons, maxQuestionRows))
	if len(rows) != 16 {
		t.Fatalf("want 16 rows (8 questions of two rows), got %d", len(rows))
	}
	if got := len(markupRows(t, digestKeyboard(buttons))); got != maxDigestRows {
		t.Fatalf("the digest keyboard is still capped at %d rows, got %d", maxDigestRows, got)
	}
}

func markupRows(t *testing.T, raw string) [][]button {
	t.Helper()
	var m struct {
		Rows [][]button `json:"inline_keyboard"`
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m.Rows
}

// ── urgent ────────────────────────────────────────────────────────────────

func (e *qEnv) addUrgent(id, text string) {
	e.gw.set(func() {
		e.gw.urgent = append(e.gw.urgent, map[string]any{"id": id, "text": text,
			"buttons": []map[string]any{{"label": "Откатить", "action_id": "bbbbbbbbbbb1", "row": 1}, {"label": "Оставить", "action_id": "bbbbbbbbbbb2", "row": 1}}})
	})
}

func TestUrgentQuestionIsSentWithItsButtonsAndAcked(t *testing.T) {
	e := newQEnv(t)
	p := newUrgentPoller(e.ap)
	e.addUrgent(q1, "‼️ Срочный вопрос (Поток <x>)\nОткатить & проверить?")
	p.tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 {
		t.Fatalf("want one message, got %d", len(sends))
	}
	f := sends[0].Form
	if f.Get("chat_id") != "4242" || f.Get("parse_mode") != "HTML" ||
		f.Get("text") != "<b>‼️ Срочный вопрос (Поток &lt;x&gt;)</b>\nОткатить &amp; проверить?" {
		t.Fatalf("unexpected message %v", f)
	}
	rows := markupOf(t, f)
	if len(rows) != 1 || len(rows[0]) != 2 || rows[0][0].CallbackData != "a:bbbbbbbbbbb1" || rows[0][1].Text != "Оставить" {
		t.Fatalf("keyboard: %+v", rows)
	}
	if got := e.gw.ackedIDs(); len(got) != 1 || got[0] != q1 {
		t.Fatalf("want one ack for %s, got %v", q1, got)
	}
	if e.gw.ctypes[0] != "application/json" || e.gw.origin[0] != "" {
		t.Fatalf("ack must be JSON without Origin: %v %v", e.gw.ctypes, e.gw.origin)
	}
	p.tick() // acked: the gateway does not offer it again
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("sent again after the ack: %d messages", n)
	}
}

func TestUrgentSendFailureIsNotAckedAndTriesAgain(t *testing.T) {
	e := newQEnv(t)
	p := newUrgentPoller(e.ap)
	e.addUrgent(q1, "‼️ Срочный вопрос\nГоворим?")
	e.tg.mu.Lock()
	e.tg.failSend = true
	e.tg.mu.Unlock()
	p.tick()
	if len(e.gw.ackedIDs()) != 0 {
		t.Fatal("acked a message that never went out")
	}
	e.tg.mu.Lock()
	e.tg.failSend = false
	e.tg.mu.Unlock()
	p.tick()
	if got := e.gw.ackedIDs(); len(got) != 1 {
		t.Fatalf("want an ack after the retry, got %v", got)
	}
	if n := len(e.tg.of("sendMessage")); n != 2 { // the failed attempt and the good one
		t.Fatalf("want 2 sendMessage calls, got %d", n)
	}
}

func TestUrgentAckFailureDoesNotSendTheQuestionTwice(t *testing.T) {
	e := newQEnv(t)
	p := newUrgentPoller(e.ap)
	e.addUrgent(q1, "‼️ Срочный вопрос\nГоворим?")
	e.gw.set(func() { e.gw.ackCode = 500 })
	p.tick()
	p.tick()
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("the question went out %d times", n)
	}
	e.gw.set(func() { e.gw.ackCode = 0 })
	p.tick()
	if len(e.tg.of("sendMessage")) != 1 || len(p.sent) != 0 {
		t.Fatalf("after the ack worked: sends=%d pending=%v", len(e.tg.of("sendMessage")), p.sent)
	}
}

func TestUrgentPollerSkipsBadRowsAndSurvivesGarbageAndAnOldGateway(t *testing.T) {
	e := newQEnv(t)
	p := newUrgentPoller(e.ap)
	e.gw.set(func() {
		e.gw.urgent = []map[string]any{{"id": "bad id", "text": "x"}, {"id": q2, "text": "  "}, {"id": q1, "text": "ok\nok"}}
	})
	p.tick()
	if got := e.gw.ackedIDs(); len(got) != 1 || got[0] != q1 {
		t.Fatalf("only the valid row is sent and acked, got %v", got)
	}
	e.gw.set(func() { e.gw.getCode = 404 }) // a gateway without the route
	p.tick()
	if !p.down {
		t.Fatal("a failing poll must mark the poller down (logged once)")
	}
	e.gw.set(func() { e.gw.getCode, e.gw.down = 0, true })
	p.tick()
	e.gw.set(func() { e.gw.down = false })
	p.tick()
	if p.down {
		t.Fatal("the poller should notice the gateway is back")
	}
}

func TestUrgentPollerStartsWithServe(t *testing.T) {
	src := mustRead(t, "main.go")
	if !strings.Contains(src, "newUrgentPoller(ap).loop(urgentPollSeconds") {
		t.Fatal("serve does not start the urgent question poller")
	}
	if !strings.Contains(src, `case "questions":`) {
		t.Fatal("main has no questions mode")
	}
}

// ── the tap: «Ответ: <option>» and the other options go away ──────────────

func questionRows() [][]button {
	return [][]button{
		{{Text: "1. Да", CallbackData: "a:aaaaaaaaaaa1"}, {Text: "1. Нет", CallbackData: "a:aaaaaaaaaaa2"}},
		{{Text: "2. A", CallbackData: "a:aaaaaaaaaaa3"}, {Text: "2. B", CallbackData: "a:aaaaaaaaaaa4"}},
		{{Text: "2. C", CallbackData: "a:aaaaaaaaaaa5"}},
	}
}

func TestTapOnAnOptionShowsTheAnswerAndTakesTheOtherOptionsDown(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = `{"ok":true,"status_text":"Ответ отправлен","state":"done","mark":"Ответ: B","siblings":["aaaaaaaaaaa3","aaaaaaaaaaa5"]}`
	e.tap(digestCb(testOwner, testOwner, 77, "a:aaaaaaaaaaa4", questionRows()...))
	rows := lastEdit(t, e)
	if len(rows) != 2 {
		t.Fatalf("question 2's other option rows should be gone, got %+v", rows)
	}
	if rows[0][0].CallbackData != "a:aaaaaaaaaaa1" || len(rows[0]) != 2 { // question 1 is untouched
		t.Fatalf("question 1 changed: %+v", rows[0])
	}
	if len(rows[1]) != 1 || rows[1][0].Text != "✅ Ответ: B" || !strings.HasPrefix(rows[1][0].CallbackData, "x:") {
		t.Fatalf("the answer is not shown: %+v", rows[1])
	}
}

func TestTapOnAnOptionWhileLegionSleepsShowsTheQueuedMark(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = `{"ok":true,"status_text":"Отправлю, когда ноутбук проснётся","state":"queued","mark":"Ответ: Нет","siblings":["aaaaaaaaaaa1"]}`
	e.tap(digestCb(testOwner, testOwner, 77, "a:aaaaaaaaaaa2", questionRows()...))
	rows := lastEdit(t, e)
	if len(rows) != 3 || len(rows[0]) != 1 || rows[0][0].Text != "🕓 Ответ: Нет" {
		t.Fatalf("the queued mark is missing: %+v", rows)
	}
}

func TestABlockedOptionTapKeepsTheOtherRowsAndSaysWhy(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = `{"ok":false,"status_text":"Это уже решено","state":"blocked"}`
	e.tap(digestCb(testOwner, testOwner, 77, "a:aaaaaaaaaaa2", questionRows()...))
	rows := lastEdit(t, e)
	if len(rows) != 3 || rows[0][0].Text != "⚠️ Это уже решено" {
		t.Fatalf("blocked tap: %+v", rows)
	}
}

func TestMarkWithoutSiblingsKeepsTheOldBehaviourForStudyButtons(t *testing.T) {
	e := newDigestEnv(t, true)
	e.tap(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
	rows := lastEdit(t, e)
	if len(rows) != 2 || rows[0][0].Text != "✅ 1. Создать задачу" {
		t.Fatalf("study tap changed: %+v", rows)
	}
}

func TestAnOptionMarkIsCutToTheButtonWidth(t *testing.T) {
	e := newDigestEnv(t, true)
	long := strings.Repeat("я", 60)
	raw, _ := json.Marshal(map[string]any{"ok": true, "status_text": "Ответ отправлен", "state": "done", "mark": "Ответ: " + long})
	e.gw.tapBody = string(raw)
	e.tap(digestCb(testOwner, testOwner, 77, "a:aaaaaaaaaaa1", questionRows()...))
	rows := lastEdit(t, e)
	if n := len([]rune(rows[0][0].Text)); n > maxButtonLabel {
		t.Fatalf("mark is %d runes, over the button limit", n)
	}
}

func mustRead(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func pageBody(n, page, pages int, ids ...string) string {
	var buttons []string
	for i, id := range ids {
		buttons = append(buttons, fmt.Sprintf(`{"label":"%d. Да","action_id":"%s","row":%d}`, i+1, id, i+1))
	}
	return fmt.Sprintf(`{"text":"Вопросы к тебе: %d (%d/%d)\n1) q","buttons":[%s],"empty":false,"count":%d,"page":%d,"pages":%d}`,
		n, page+1, pages, strings.Join(buttons, ","), n, page, pages)
}

func TestQuestionsOneshotSendsEveryPageTheGatewayHas(t *testing.T) {
	e := newQEnv(t)
	e.gw.pages = []string{pageBody(19, 0, 3, "aaaaaaaaaaa1"), pageBody(19, 1, 3, "aaaaaaaaaaa2"), pageBody(19, 2, 3, "aaaaaaaaaaa3")}
	if err := e.bot.sendQuestions(); err != nil {
		t.Fatal(err)
	}
	sends := e.tg.of("sendMessage")
	if len(sends) != 3 {
		t.Fatalf("want three messages, got %d", len(sends))
	}
	for i, s := range sends {
		if want := fmt.Sprintf("(%d/3)", i+1); !strings.Contains(s.Form.Get("text"), want) {
			t.Fatalf("message %d: %q", i, s.Form.Get("text"))
		}
	}
	if got := strings.Join(e.gw.asked, "|"); got != "|page=1|page=2" {
		t.Fatalf("queries: %q", got)
	}
}

func TestQuestionsOneshotSkipsAPageThatEmptiedMeanwhileAndStopsAtThePageLimit(t *testing.T) {
	e := newQEnv(t)
	empty := `{"text":"","buttons":[],"empty":true,"count":1,"page":1,"pages":3}`
	e.gw.pages = []string{pageBody(9, 0, 3, "aaaaaaaaaaa1"), empty, pageBody(9, 2, 3, "aaaaaaaaaaa3")}
	if err := e.bot.sendQuestions(); err != nil {
		t.Fatal(err)
	}
	if n := len(e.tg.of("sendMessage")); n != 2 {
		t.Fatalf("want the two non-empty pages, got %d", n)
	}
	e = newQEnv(t)
	endless := pageBody(99, 0, 1000, "aaaaaaaaaaa1")
	e.gw.pages = []string{endless, endless, endless, endless, endless, endless, endless, endless}
	if err := e.bot.sendQuestions(); err != nil {
		t.Fatal(err)
	}
	if n := len(e.tg.of("sendMessage")); n != maxQuestionPages {
		t.Fatalf("a gateway that claims 1000 pages is cut at %d, sent %d", maxQuestionPages, n)
	}
}

func TestQuestionsOneshotFailsLoudWhenALaterPageFailsAndDoesNotResendEarlierPages(t *testing.T) {
	e := newQEnv(t)
	e.gw.pages = []string{pageBody(10, 0, 2, "aaaaaaaaaaa1"), pageBody(10, 1, 2, "aaaaaaaaaaa2")}
	e.gw.pageErr = map[int]int{1: 500}
	err := e.bot.sendQuestions()
	if err == nil || !strings.Contains(err.Error(), "page 2") || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("want an error naming page 2, got %v", err)
	}
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("the first page went out once, got %d", n)
	}
}
