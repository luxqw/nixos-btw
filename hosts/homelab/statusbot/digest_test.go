package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDigestGW mirrors the gateway's digest routes (digest.py, bot_api.py).
type fakeDigestGW struct {
	srv        *httptest.Server
	mu         sync.Mutex
	digest     string // JSON body of GET /bot/digest
	digestCode int    // 0: 200
	down       bool
	taps       []string
	tapCode    int // 0: 200
	tapBody    string
	origin     []string
	ctypes     []string
	digestGets int
}

const goodID = "0123456789ab"

func newFakeDigestGW(t *testing.T) *fakeDigestGW {
	g := &fakeDigestGW{}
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
		case r.Method == "GET" && r.URL.Path == "/bot/digest":
			g.digestGets++
			if g.digestCode != 0 {
				w.WriteHeader(g.digestCode)
				return
			}
			fmt.Fprint(w, g.digest)
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/bot/action/"):
			g.origin = append(g.origin, r.Header.Get("Origin"))
			g.ctypes = append(g.ctypes, r.Header.Get("Content-Type"))
			g.taps = append(g.taps, strings.TrimPrefix(r.URL.Path, "/bot/action/"))
			code := g.tapCode
			if code == 0 {
				code = 200
			}
			w.WriteHeader(code)
			if g.tapBody != "" {
				fmt.Fprint(w, g.tapBody)
			} else {
				fmt.Fprint(w, `{"ok":true,"status_text":"Готово","state":"done"}`)
			}
		case r.URL.Path == "/healthz/queue":
			w.WriteHeader(404)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

type digestEnv struct {
	tg  *fakeTG
	gw  *fakeDigestGW
	bot *Bot
	ap  *approver
}

func newDigestEnv(t *testing.T, botURL bool) *digestEnv {
	e := &digestEnv{tg: newFakeTG(t), gw: newFakeDigestGW(t)}
	cfg := ApprovalsConfig{StateFile: filepath.Join(t.TempDir(), "approvals.json")}
	if botURL {
		cfg.BotURL = e.gw.srv.URL
	}
	e.bot = &Bot{cfg: Config{Approvals: cfg}, token: "T0K", chatID: testOwner, http: &http.Client{Timeout: 5 * time.Second}, apiBase: e.tg.srv.URL}
	if botURL {
		var err error
		if e.ap, err = newApprover(e.bot); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

const proposalsDigest = `{"text":"Сегодня в SP: 2\n! Pay <rent> & tax\n• Call\nНайдены дедлайны: 2\n1) Algorithms · Project 1 · 11.12\n2) Algorithms · Project 2 · 12.12",
"buttons":[{"label":"1. Создать задачу","action_id":"aaaaaaaaaaa1","row":0},{"label":"1. Отклонить","action_id":"aaaaaaaaaaa2","row":0},
{"label":"2. Создать задачу","action_id":"aaaaaaaaaaa3","row":1},{"label":"2. Отклонить","action_id":"aaaaaaaaaaa4","row":1}],
"sections":["sp_today","study_proposals"],"empty":false,"stale":false}`

func sentDigest(t *testing.T, e *digestEnv) tgCall {
	t.Helper()
	text, markup := e.bot.digestMessage()
	if err := e.bot.sendMarkup(text, markup); err != nil {
		t.Fatal(err)
	}
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 {
		t.Fatalf("want one sendMessage, got %d", len(sends))
	}
	return sends[0]
}

func TestDigestIsOneMessageWithTheGatewayTextOwnLinesAndTheKeyboard(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.digest = proposalsDigest
	send := sentDigest(t, e)
	text := send.Form.Get("text")
	if send.Form.Get("parse_mode") != "HTML" {
		t.Fatal("not HTML")
	}
	for _, want := range []string{"Доброе утро", "Сегодня в SP: 2", "! Pay &lt;rent&gt; &amp; tax", "1) Algorithms", "<b>Status</b>", "Approvals:"} {
		if !strings.Contains(text, want) {
			t.Errorf("digest lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "<rent>") {
		t.Error("gateway text was not escaped")
	}
	if strings.Index(text, "Сегодня в SP") > strings.Index(text, "<b>Status</b>") {
		t.Error("the gateway part must come before statusbot's own lines")
	}
	rows := markupOf(t, send.Form)
	if len(rows) != 2 || len(rows[0]) != 2 || len(rows[1]) != 2 {
		t.Fatalf("want two rows of two buttons, got %+v", rows)
	}
	if rows[0][0].Text != "1. Создать задачу" || rows[0][0].CallbackData != "a:aaaaaaaaaaa1" || rows[1][1].CallbackData != "a:aaaaaaaaaaa4" {
		t.Errorf("wrong buttons: %+v", rows)
	}
	for _, r := range rows {
		for _, b := range r {
			if len(b.CallbackData) > 64 {
				t.Errorf("callback data over 64 bytes: %q", b.CallbackData)
			}
		}
	}
}

func TestDigestWhenTheGatewayDoesNotAnswerKeepsOwnPartAndSaysSo(t *testing.T) {
	for name, set := range map[string]func(*fakeDigestGW){
		"down":      func(g *fakeDigestGW) { g.down = true },
		"500":       func(g *fakeDigestGW) { g.digestCode = 500 },
		"not json":  func(g *fakeDigestGW) { g.digest = "<html>" },
		"404 route": func(g *fakeDigestGW) { g.digestCode = 404 },
	} {
		t.Run(name, func(t *testing.T) {
			e := newDigestEnv(t, true)
			set(e.gw)
			send := sentDigest(t, e)
			text := send.Form.Get("text")
			if !strings.Contains(text, "⚠️ Шлюз не ответил") || !strings.Contains(text, "<b>Status</b>") {
				t.Fatalf("unexpected digest:\n%s", text)
			}
			if send.Form.Get("reply_markup") != "" {
				t.Fatal("a keyboard without the gateway")
			}
		})
	}
}

func TestEmptyDigestStillSendsAShortMessage(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.digest = `{"text":"","buttons":[],"sections":[],"empty":true,"stale":false}`
	send := sentDigest(t, e)
	text := send.Form.Get("text")
	if !strings.Contains(text, "Ничего срочного.") || !strings.Contains(text, "<b>Status</b>") || send.Form.Get("reply_markup") != "" {
		t.Fatalf("unexpected empty digest:\n%s", text)
	}
}

func TestDigestWithApprovalsOffHasNoGatewayPart(t *testing.T) {
	e := newDigestEnv(t, false)
	send := sentDigest(t, e)
	text := send.Form.Get("text")
	if strings.Contains(text, "Шлюз") || strings.Contains(text, "Ничего срочного") || !strings.Contains(text, "Доброе утро") {
		t.Fatalf("unexpected digest:\n%s", text)
	}
	if e.gw.digestGets != 0 {
		t.Fatal("asked a gateway that is not configured")
	}
}

func TestDigestKeyboardDropsBadIdsAndCapsRows(t *testing.T) {
	var bs []digestButton
	bs = append(bs, digestButton{Label: "bad id", ActionID: "../../x", Row: 0}, digestButton{Label: "  ", ActionID: goodID, Row: 0})
	for i := 0; i < 12; i++ {
		bs = append(bs, digestButton{Label: strings.Repeat("я", 90), ActionID: fmt.Sprintf("%012x", i), Row: i})
	}
	var m struct {
		Rows [][]button `json:"inline_keyboard"`
	}
	if err := json.Unmarshal([]byte(digestKeyboard(bs)), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Rows) != maxDigestRows {
		t.Fatalf("rows: %d", len(m.Rows))
	}
	for _, r := range m.Rows {
		if len([]rune(r[0].Text)) > maxButtonLabel || !strings.HasPrefix(r[0].CallbackData, "a:") {
			t.Errorf("bad button %+v", r[0])
		}
	}
	if digestKeyboard([]digestButton{{Label: "x", ActionID: "nope"}}) != "" {
		t.Error("a keyboard of only bad buttons must be empty")
	}
}

func TestChatDigestCommandCarriesTheKeyboard(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.digest = proposalsDigest
	text, markup := e.bot.reply("/digest@homelab_bot")
	if !strings.Contains(text, "Сегодня в SP") || markup == "" {
		t.Fatalf("/digest lost its part: %q %q", text, markup)
	}
	if text, markup := e.bot.reply("/help"); markup != "" || strings.Contains(text, "Доброе утро") {
		t.Fatalf("a command other than /digest: %q", text)
	}
}

// ── taps ──────────────────────────────────────────────────────────────────

func digestCb(from, chat, mid int64, data string, rows ...[]button) callbackQuery {
	var c callbackQuery
	raw, _ := json.Marshal(map[string]any{"id": "cb1", "from": map[string]any{"id": from}, "data": data,
		"message": map[string]any{"message_id": mid, "chat": map[string]any{"id": chat},
			"reply_markup": map[string]any{"inline_keyboard": rows}}})
	if err := json.Unmarshal(raw, &c); err != nil {
		panic(err)
	}
	return c
}

func twoRows() [][]button {
	return [][]button{
		{{Text: "1. Создать задачу", CallbackData: "a:aaaaaaaaaaa1"}, {Text: "1. Отклонить", CallbackData: "a:aaaaaaaaaaa2"}},
		{{Text: "2. Создать задачу", CallbackData: "a:aaaaaaaaaaa3"}, {Text: "2. Отклонить", CallbackData: "a:aaaaaaaaaaa4"}},
	}
}

func answerOf(t *testing.T, e *digestEnv) string {
	t.Helper()
	as := e.tg.of("answerCallbackQuery")
	if len(as) != 1 {
		t.Fatalf("want one answerCallbackQuery, got %d", len(as))
	}
	return as[0].Form.Get("text")
}

func TestTapPostsTheIdAnswersWithTheGatewayTextAndMarksTheRowDone(t *testing.T) {
	e := newDigestEnv(t, true)
	e.ap.callback(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
	if got := answerOf(t, e); got != "Готово" {
		t.Fatalf("answer: %q", got)
	}
	if len(e.gw.taps) != 1 || e.gw.taps[0] != "aaaaaaaaaaa1" || e.gw.origin[0] != "" || e.gw.ctypes[0] != "application/json" {
		t.Fatalf("bad POST: taps=%v origin=%v ctypes=%v", e.gw.taps, e.gw.origin, e.gw.ctypes)
	}
	edits := e.tg.of("editMessageReplyMarkup")
	if len(edits) != 1 || edits[0].Form.Get("message_id") != "55" {
		t.Fatalf("want one keyboard edit of message 55, got %v", edits)
	}
	rows := markupOf(t, edits[0].Form)
	if len(rows) != 2 || len(rows[0]) != 1 || rows[0][0].Text != "✅ 1. Создать задачу" || !strings.HasPrefix(rows[0][0].CallbackData, "x:") {
		t.Fatalf("tapped row not marked: %+v", rows)
	}
	if len(rows[1]) != 2 || rows[1][0].CallbackData != "a:aaaaaaaaaaa3" {
		t.Fatalf("the other row changed: %+v", rows[1])
	}
}

func TestTapWhileLegionSleepsShowsTheQueuedAnswerAndMark(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = `{"ok":true,"status_text":"Сделаю, когда ноутбук проснётся","state":"queued"}`
	e.ap.callback(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa4", twoRows()...))
	if got := answerOf(t, e); got != "Сделаю, когда ноутбук проснётся" {
		t.Fatalf("answer: %q", got)
	}
	rows := markupOf(t, e.tg.of("editMessageReplyMarkup")[0].Form)
	if rows[1][0].Text != "🕓 2. Отклонить" {
		t.Fatalf("queued mark: %+v", rows)
	}
}

func TestTapFailureOrUnknownIdLeavesTheButtonAndSaysWhy(t *testing.T) {
	for name, c := range map[string]struct {
		code       int
		body, want string
	}{
		"unknown":  {404, `{"ok":false,"status_text":"Эта кнопка недействительна","state":"unknown"}`, "Эта кнопка недействительна"},
		"expired":  {410, `{"ok":false,"status_text":"Кнопка устарела","state":"expired"}`, "Кнопка устарела"},
		"refused":  {200, `{"ok":true,"status_text":"Не получилось: not found","state":"failed"}`, "Не получилось: not found"},
		"no text":  {200, `{"ok":true,"state":"failed"}`, "Не получилось"},
		"bad body": {200, `nope`, "Не получилось"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDigestEnv(t, true)
			e.gw.tapCode, e.gw.tapBody = c.code, c.body
			e.ap.callback(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
			if got := answerOf(t, e); got != c.want {
				t.Fatalf("answer %q, want %q", got, c.want)
			}
			if len(e.tg.of("editMessageReplyMarkup")) != 0 {
				t.Fatal("the keyboard was edited although nothing was done")
			}
		})
	}
}

func TestTapWithTheGatewayDownAsksToTryAgain(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.down = true
	e.ap.callback(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
	if got := answerOf(t, e); !strings.HasPrefix(got, "Не получилось") || len(e.tg.of("editMessageReplyMarkup")) != 0 {
		t.Fatalf("answer %q", got)
	}
}

func TestTapFromAnyoneButTheOwnerIsAnsweredSilentlyAndForwardsNothing(t *testing.T) {
	e := newDigestEnv(t, true)
	e.ap.callback(digestCb(999, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...)) // someone else
	if got := answerOf(t, e); got != "" {
		t.Fatalf("answered a stranger: %q", got)
	}
	e = newDigestEnv(t, true)
	e.ap.callback(digestCb(testOwner, 777, 55, "a:aaaaaaaaaaa1", twoRows()...)) // another chat
	if got := answerOf(t, e); got != "" {
		t.Fatalf("answered another chat: %q", got)
	}
	var noMsg callbackQuery
	_ = json.Unmarshal([]byte(fmt.Sprintf(`{"id":"cb1","from":{"id":%d},"data":"a:aaaaaaaaaaa1"}`, testOwner)), &noMsg)
	e.tg.mu.Lock()
	e.tg.calls = nil
	e.tg.mu.Unlock()
	e.ap.callback(noMsg) // no message (inline mode): never forwarded
	if len(e.gw.taps) != 0 || answerOf(t, e) != "" {
		t.Fatal("forwarded a tap that is not from the owner's chat message")
	}
}

func TestMalformedActionDataIsIgnoredWithoutAPost(t *testing.T) {
	for _, data := range []string{"a:", "a:zzz", "a:0123456789abc", "a:../bot/decision", "a:0123456789AB", "a:" + strings.Repeat("a", 60)} {
		e := newDigestEnv(t, true)
		e.ap.callback(digestCb(testOwner, testOwner, 55, data, twoRows()...))
		if got := answerOf(t, e); got != "Ignored" || len(e.gw.taps) != 0 {
			t.Errorf("%q: answer %q, taps %v", data, got, e.gw.taps)
		}
	}
}

func TestInertMarkIsAnsweredWithoutAPost(t *testing.T) {
	e := newDigestEnv(t, true)
	e.ap.callback(digestCb(testOwner, testOwner, 55, "x:aaaaaaaaaaa1"))
	if answerOf(t, e) != "" || len(e.gw.taps) != 0 {
		t.Fatal("the inert mark did something")
	}
}

func TestTapOnAMessageWithoutAKeyboardStillAnswers(t *testing.T) {
	e := newDigestEnv(t, true)
	e.ap.callback(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1")) // Telegram sent no markup
	if answerOf(t, e) != "Готово" || len(e.tg.of("editMessageReplyMarkup")) != 0 {
		t.Fatal("a missing keyboard broke the tap")
	}
}

func TestDispatchRoutesADigestCallbackToTheApprover(t *testing.T) {
	e := newDigestEnv(t, true)
	var u update
	raw := fmt.Sprintf(`{"update_id":1,"callback_query":{"id":"cb1","from":{"id":%d},"data":"a:aaaaaaaaaaa1","message":{"message_id":9,"chat":{"id":%d}}}}`, testOwner, testOwner)
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	e.bot.dispatch(e.ap, u)
	if len(e.gw.taps) != 1 || answerOf(t, e) != "Готово" {
		t.Fatal("dispatch did not run the tap")
	}
	// approvals off: the callback is still answered, nothing is forwarded
	e2 := newDigestEnv(t, false)
	e2.bot.dispatch(nil, u)
	if len(e2.gw.taps) != 0 || len(e2.tg.of("answerCallbackQuery")) != 1 {
		t.Fatal("a callback without approvals must be answered and ignored")
	}
}
