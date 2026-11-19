package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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
	fill       bool   // answer a digest whose text has exactly max_lines lines (the worst case for the screen)
	digestCode int    // 0: 200
	down       bool
	taps       []string
	tapCode    int // 0: 200
	tapBody    string
	tapDelay   time.Duration
	origin     []string
	ctypes     []string
	digestGets int
	maxLines   []string // the max_lines query of each digest read
	notices    string   // JSON body of GET /bot/notices ("" is 404)
	queueCode  int      // /healthz/queue: 0 is 404
	outcomes   string   // JSON body of GET /bot/action-outcomes ("" is 404)
	acks       []string
	ackCode    int // 0: 200
}

const goodID = "0123456789ab"

func newFakeDigestGW(t *testing.T) *fakeDigestGW {
	g := &fakeDigestGW{}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		delay := g.tapDelay
		g.mu.Unlock()
		if delay > 0 && r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/bot/action/") {
			time.Sleep(delay)
		}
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
			g.maxLines = append(g.maxLines, r.URL.Query().Get("max_lines"))
			if g.digestCode != 0 {
				w.WriteHeader(g.digestCode)
				return
			}
			if g.fill {
				n, _ := strconv.Atoi(r.URL.Query().Get("max_lines"))
				var ls []string
				for i := 1; i <= n; i++ {
					ls = append(ls, fmt.Sprintf("строка %d", i))
				}
				raw, _ := json.Marshal(map[string]any{"text": strings.Join(ls, "\n"), "buttons": []any{}, "empty": false})
				w.Write(raw)
				return
			}
			fmt.Fprint(w, g.digest)
		case r.Method == "GET" && r.URL.Path == "/bot/notices" && g.notices != "":
			fmt.Fprint(w, g.notices)
		case r.Method == "GET" && r.URL.Path == "/bot/action-outcomes" && g.outcomes != "":
			fmt.Fprint(w, g.outcomes)
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/bot/action-outcomes/"):
			g.acks = append(g.acks, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/bot/action-outcomes/"), "/sent"))
			if g.ackCode != 0 {
				w.WriteHeader(g.ackCode)
			}
			fmt.Fprint(w, `{"ok":true}`)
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
		case r.URL.Path == "/healthz/queue" && g.queueCode != 0:
			w.WriteHeader(g.queueCode)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeDigestGW) tapsSeen() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.taps...)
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
"sections":["sp_today","study_proposals"],"empty":false,"stale":false,"legion_data":"ok"}`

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

func lineCount(s string) int { return strings.Count(s, "\n") + 1 }

func TestDigestIsOneMessageWithTheGatewayTextOwnLinesAndTheKeyboard(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.digest = proposalsDigest
	send := sentDigest(t, e)
	text := send.Form.Get("text")
	if send.Form.Get("parse_mode") != "HTML" {
		t.Fatal("not HTML")
	}
	for _, want := range []string{"Доброе утро", "Сегодня в SP: 2", "! Pay &lt;rent&gt; &amp; tax", "1) Algorithms", "🏠 Хоумлаб", "💾 Бэкапы"} {
		if !strings.Contains(text, want) {
			t.Errorf("digest lacks %q:\n%s", want, text)
		}
	}
	for _, long := range []string{"<b>Status</b>", "<b>Backups</b>", "Approvals:", "CPU"} {
		if strings.Contains(text, long) {
			t.Errorf("the long form %q is in the digest:\n%s", long, text)
		}
	}
	if strings.Contains(text, "<rent>") {
		t.Error("gateway text was not escaped")
	}
	if strings.Index(text, "Сегодня в SP") > strings.Index(text, "🏠 Хоумлаб") {
		t.Error("the gateway part must come before statusbot's own lines")
	}
	if n := lineCount(text); n > maxMessageLines {
		t.Errorf("%d lines:\n%s", n, text)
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

// The whole message, not just the gateway's part, is one screen: statusbot leaves the gateway what is left of the
// 15 lines after the greeting and its own lines, and the gateway fills exactly that.
func TestTheWholeMessageFitsOneScreenInTheWorstCase(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.fill = true
	// every own part has something to say: a failing backup class, approvals waiting, a capture queue alert
	e.bot.cfg.Classes = []Class{{Name: "Фото", Live: "ssd", Repos: []string{"r1"}}}
	e.bot.cfg.Repos = map[string]Repo{"r1": {Medium: "usb", Heartbeat: filepath.Join(t.TempDir(), "never")}}
	e.gw.notices = `{"notices":[{"id":"aaaaaaaaaaaa","state":"pending","first_seen_at":1700000000,"hash16":"0123456789abcdef"}]}`
	e.gw.queueCode = 503
	text, _ := e.bot.digestMessage()
	if n := lineCount(text); n > maxMessageLines {
		t.Fatalf("%d lines, want at most %d:\n%s", n, maxMessageLines, text)
	}
	if !strings.Contains(text, "🔐 ждут решения: 1") || !strings.Contains(text, "очередь заметок") || !strings.Contains(text, "💾 Бэкапы: ⚠️ Фото") {
		t.Fatalf("an own line is missing:\n%s", text)
	}
	// the gateway was asked for exactly what is left: 15 - greeting - own lines
	own := lineCount(text) - 1 - strings.Count(text, "строка ")
	asked, _ := strconv.Atoi(e.gw.maxLines[0])
	if asked != maxMessageLines-1-own || strings.Count(text, "строка ") != asked {
		t.Fatalf("asked for %d lines with %d own lines:\n%s", asked, own, text)
	}
	// a gateway that ignores max_lines is cut to the room
	e.gw.fill = false
	e.gw.digest = `{"text":"` + strings.Repeat(`x\n`, 40) + `x","buttons":[],"empty":false}`
	text, _ = e.bot.digestMessage()
	if n := lineCount(text); n > maxMessageLines {
		t.Fatalf("an over-long gateway text was not cut: %d lines", n)
	}
}

func TestOwnPartIsOneShortRussianLineWhenAllIsWell(t *testing.T) {
	if got := composeOwnLines(nil, nil); len(got) != 1 || got[0] != "🏠 Хоумлаб и бэкапы: всё в порядке" {
		t.Fatalf("%q", got)
	}
	got := composeOwnLines([]string{"сбой юнитов: a, b"}, nil)
	if len(got) != 2 || got[0] != "🏠 Хоумлаб: ⚠️ сбой юнитов: a, b" || got[1] != "💾 Бэкапы: свежие" {
		t.Fatalf("%q", got)
	}
	got = composeOwnLines(nil, []string{"Фото: r1: 3d"})
	if len(got) != 2 || got[0] != "🏠 Хоумлаб: всё в порядке" || got[1] != "💾 Бэкапы: ⚠️ Фото: r1: 3d" {
		t.Fatalf("%q", got)
	}
	long := composeOwnLines([]string{strings.Repeat("я", 400) + "<&>"}, nil)
	if n := len([]rune(long[0])); n > maxOwnLineRunes+5 {
		t.Fatalf("an own line is %d runes", n)
	}
	if strings.Contains(composeOwnLines([]string{"<b>"}, nil)[0], "<b>") {
		t.Fatal("own text is not HTML-escaped")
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
			if !strings.Contains(text, "⚠️ Шлюз не ответил") || !strings.Contains(text, "🏠 Хоумлаб") {
				t.Fatalf("unexpected digest:\n%s", text)
			}
			if send.Form.Get("reply_markup") != "" {
				t.Fatal("a keyboard without the gateway")
			}
		})
	}
}

func TestEmptyDigestSaysNothingUrgentOnlyWhenTheLaptopDataIsFresh(t *testing.T) {
	for name, c := range map[string]struct{ body, want, not string }{
		"fresh":      {`{"text":"","buttons":[],"empty":true,"stale":false,"legion_data":"ok"}`, "Ничего срочного.", "Нет "},
		"old gw":     {`{"text":"","buttons":[],"empty":true,"stale":false}`, "Ничего срочного.", "Нет "},
		"missing":    {`{"text":"","buttons":[],"empty":true,"stale":false,"legion_data":"missing"}`, "Нет данных с ноутбука", "Ничего срочного"},
		"stale":      {`{"text":"","buttons":[],"empty":true,"stale":true,"legion_data":"stale","as_of_label":"по состоянию на 10:00"}`, "Нет свежих данных с ноутбука (по состоянию на 10:00)", "Ничего срочного"},
		"stale text": {`{"text":"","buttons":[],"empty":true,"legion_data":"stale"}`, "Нет свежих данных с ноутбука", "Ничего срочного"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDigestEnv(t, true)
			e.gw.digest = c.body
			send := sentDigest(t, e)
			text := send.Form.Get("text")
			if !strings.Contains(text, c.want) || strings.Contains(text, c.not) || !strings.Contains(text, "🏠 Хоумлаб") || send.Form.Get("reply_markup") != "" {
				t.Fatalf("unexpected empty digest:\n%s", text)
			}
		})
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
	if n := lineCount(text); n > maxMessageLines {
		t.Fatalf("/digest is %d lines", n)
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

// tap runs one callback and waits for the goroutine that POSTs it.
func (e *digestEnv) tap(cq callbackQuery) {
	e.ap.callback(cq)
	e.ap.wg.Wait()
}

func answerOf(t *testing.T, e *digestEnv) string {
	t.Helper()
	as := e.tg.of("answerCallbackQuery")
	if len(as) != 1 {
		t.Fatalf("want one answerCallbackQuery, got %d", len(as))
	}
	return as[0].Form.Get("text")
}

func lastEdit(t *testing.T, e *digestEnv) [][]button {
	t.Helper()
	edits := e.tg.of("editMessageReplyMarkup")
	if len(edits) == 0 {
		t.Fatal("the keyboard was not edited")
	}
	return markupOf(t, edits[len(edits)-1].Form)
}

func TestTapIsAnsweredAtOnceThenPostsOffTheLoopAndMarksTheRowDone(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapDelay = 300 * time.Millisecond // a slow gateway
	start := time.Now()
	e.ap.callback(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("callback() waited for the gateway: the update loop would be blocked")
	}
	if got := answerOf(t, e); got != "Принято…" { // answered before the POST finished
		t.Fatalf("answer: %q", got)
	}
	if len(e.tg.of("editMessageReplyMarkup")) != 0 {
		t.Fatal("edited before the gateway answered")
	}
	e.ap.wg.Wait()
	if taps := e.gw.tapsSeen(); len(taps) != 1 || taps[0] != "aaaaaaaaaaa1" || e.gw.origin[0] != "" || e.gw.ctypes[0] != "application/json" {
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

func TestTheTapTimeoutIsAboveTheGatewaysBoundOnATap(t *testing.T) {
	e := newDigestEnv(t, true)
	if e.ap.tapc.Timeout <= 8*time.Second {
		t.Fatalf("tap timeout %v is not above the gateway's 8 s bound", e.ap.tapc.Timeout)
	}
}

func TestTapWhileLegionSleepsMarksTheRowQueued(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = `{"ok":true,"status_text":"Сделаю, когда ноутбук проснётся","state":"queued"}`
	e.tap(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa4", twoRows()...))
	if rows := lastEdit(t, e); rows[1][0].Text != "🕓 2. Отклонить" || !strings.HasPrefix(rows[1][0].CallbackData, "x:") {
		t.Fatalf("queued mark: %+v", rows)
	}
}

func TestTapStillRunningAtTheGatewayMarksTheRow(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = `{"ok":true,"status_text":"Уже делаю","state":"running"}`
	e.tap(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
	if rows := lastEdit(t, e); rows[0][0].Text != "⏳ 1. Создать задачу" {
		t.Fatalf("running mark: %+v", rows)
	}
}

func TestTapRefusedOrBlockedWritesTheReasonIntoTheRow(t *testing.T) {
	for name, c := range map[string]struct {
		code       int
		body, want string
	}{
		"unknown":  {404, `{"ok":false,"status_text":"Эта кнопка недействительна","state":"unknown"}`, "⚠️ Эта кнопка недействительна"},
		"expired":  {410, `{"ok":false,"status_text":"Кнопка устарела","state":"expired"}`, "⚠️ Кнопка устарела"},
		"refused":  {200, `{"ok":false,"status_text":"Не получилось: not found","state":"failed"}`, "⚠️ Не получилось: not found"},
		"blocked":  {200, `{"ok":false,"status_text":"Это уже решено","state":"blocked"}`, "⚠️ Это уже решено"},
		"no text":  {200, `{"ok":false,"state":"failed"}`, "⚠️ Не получилось"},
		"bad body": {200, `nope`, "⚠️ Не получилось"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDigestEnv(t, true)
			e.gw.tapCode, e.gw.tapBody = c.code, c.body
			e.tap(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
			rows := lastEdit(t, e)
			if rows[0][0].Text != c.want || !strings.HasPrefix(rows[0][0].CallbackData, "x:") {
				t.Fatalf("row %+v, want %q", rows[0], c.want)
			}
		})
	}
}

func TestTapWithTheGatewayDownLeavesAPressableButtonThatSaysSo(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.down = true
	e.tap(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
	rows := lastEdit(t, e)
	if !strings.HasPrefix(rows[0][0].Text, "⚠️ Шлюз не ответил") || rows[0][0].CallbackData != "a:aaaaaaaaaaa1" {
		t.Fatalf("want a retryable button, got %+v", rows[0])
	}
}

func TestTwoTapsOnOneMessageKeepEachOthersMarks(t *testing.T) {
	e := newDigestEnv(t, true)
	// the second press carries the keyboard Telegram had BEFORE the first edit
	e.ap.callback(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...))
	e.ap.callback(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa3", twoRows()...))
	e.ap.wg.Wait()
	rows := lastEdit(t, e)
	if len(rows) != 2 || rows[0][0].Text != "✅ 1. Создать задачу" || rows[1][0].Text != "✅ 2. Создать задачу" {
		t.Fatalf("a mark was lost: %+v", rows)
	}
}

func TestTapFromAnyoneButTheOwnerIsAnsweredSilentlyAndForwardsNothing(t *testing.T) {
	e := newDigestEnv(t, true)
	e.tap(digestCb(999, testOwner, 55, "a:aaaaaaaaaaa1", twoRows()...)) // someone else
	if got := answerOf(t, e); got != "" {
		t.Fatalf("answered a stranger: %q", got)
	}
	e = newDigestEnv(t, true)
	e.tap(digestCb(testOwner, 777, 55, "a:aaaaaaaaaaa1", twoRows()...)) // another chat
	if got := answerOf(t, e); got != "" {
		t.Fatalf("answered another chat: %q", got)
	}
	var noMsg callbackQuery
	_ = json.Unmarshal([]byte(fmt.Sprintf(`{"id":"cb1","from":{"id":%d},"data":"a:aaaaaaaaaaa1"}`, testOwner)), &noMsg)
	e.tg.mu.Lock()
	e.tg.calls = nil
	e.tg.mu.Unlock()
	e.tap(noMsg) // no message (inline mode): never forwarded
	if len(e.gw.tapsSeen()) != 0 || answerOf(t, e) != "" {
		t.Fatal("forwarded a tap that is not from the owner's chat message")
	}
}

func TestMalformedActionDataIsIgnoredWithoutAPost(t *testing.T) {
	for _, data := range []string{"a:", "a:zzz", "a:0123456789abc", "a:../bot/decision", "a:0123456789AB", "a:" + strings.Repeat("a", 60)} {
		e := newDigestEnv(t, true)
		e.tap(digestCb(testOwner, testOwner, 55, data, twoRows()...))
		if got := answerOf(t, e); got != "Ignored" || len(e.gw.tapsSeen()) != 0 {
			t.Errorf("%q: answer %q, taps %v", data, got, e.gw.taps)
		}
	}
}

func TestInertMarkIsAnsweredWithoutAPost(t *testing.T) {
	e := newDigestEnv(t, true)
	e.tap(digestCb(testOwner, testOwner, 55, "x:aaaaaaaaaaa1"))
	if answerOf(t, e) != "" || len(e.gw.tapsSeen()) != 0 {
		t.Fatal("the inert mark did something")
	}
}

func TestTapOnAMessageWithoutAKeyboardStillRunsTheTap(t *testing.T) {
	e := newDigestEnv(t, true)
	e.tap(digestCb(testOwner, testOwner, 55, "a:aaaaaaaaaaa1")) // Telegram sent no markup
	if len(e.gw.tapsSeen()) != 1 || len(e.tg.of("editMessageReplyMarkup")) != 0 {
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
	e.ap.wg.Wait()
	if len(e.gw.tapsSeen()) != 1 || answerOf(t, e) != "Принято…" {
		t.Fatal("dispatch did not run the tap")
	}
	// approvals off: the callback is still answered, nothing is forwarded
	e2 := newDigestEnv(t, false)
	e2.bot.dispatch(nil, u)
	if len(e2.gw.tapsSeen()) != 0 || len(e2.tg.of("answerCallbackQuery")) != 1 {
		t.Fatal("a callback without approvals must be answered and ignored")
	}
}

// ── outcomes ──────────────────────────────────────────────────────────────

func TestOutcomeLineIsSentOnceAndAcked(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.outcomes = `{"outcomes":[{"id":"aaaaaaaaaaa1","state":"failed","text":"⚠️ Создать задачу: Project <1>: Не получилось: not found"},
{"id":"bad id","state":"done","text":"x"},{"id":"aaaaaaaaaaa2","state":"done","text":"   "},{"id":"aaaaaaaaaaa3","state":"done","text":"✅ Готово: Project 2"}]}`
	p := newOutcomePoller(e.ap)
	p.tick()
	sends := e.tg.of("sendMessage")
	if len(sends) != 2 {
		t.Fatalf("want two outcome lines (the invalid rows skipped), got %d", len(sends))
	}
	if got := sends[0].Form.Get("text"); got != "⚠️ Создать задачу: Project &lt;1&gt;: Не получилось: not found" {
		t.Fatalf("line: %q", got)
	}
	if got := e.gw.acks; len(got) != 2 || got[0] != "aaaaaaaaaaa1" || got[1] != "aaaaaaaaaaa3" {
		t.Fatalf("acks: %v", got)
	}
}

func TestOutcomeAckFailureDoesNotSendTheLineTwice(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.outcomes = `{"outcomes":[{"id":"aaaaaaaaaaa1","state":"done","text":"✅ Готово: Project 1"}]}`
	e.gw.ackCode = 500
	p := newOutcomePoller(e.ap)
	p.tick()
	p.tick()
	if n := len(e.tg.of("sendMessage")); n != 1 {
		t.Fatalf("the line went out %d times", n)
	}
	e.gw.mu.Lock()
	e.gw.ackCode = 0
	e.gw.mu.Unlock()
	p.tick()
	if n := len(e.tg.of("sendMessage")); n != 1 || len(p.sent) != 0 {
		t.Fatalf("after the ack: %d sends, %d remembered", n, len(p.sent))
	}
}

func TestOutcomeSendFailureIsNotAckedAndTriesAgain(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.outcomes = `{"outcomes":[{"id":"aaaaaaaaaaa1","state":"done","text":"✅ Готово"}]}`
	e.bot.apiBase = "http://127.0.0.1:1" // Telegram unreachable
	p := newOutcomePoller(e.ap)
	p.tick()
	if len(e.gw.acks) != 0 {
		t.Fatal("acked a line that was never sent")
	}
}

func TestOutcomePollerSurvivesAnOldGatewayAndGarbage(t *testing.T) {
	e := newDigestEnv(t, true)
	p := newOutcomePoller(e.ap)
	p.tick() // 404: an older gateway without the route
	e.gw.outcomes = "<html>"
	p.tick()
	if len(e.tg.of("sendMessage")) != 0 {
		t.Fatal("sent something")
	}
}

func TestBackupsLineSaysFreshOrWhichRepoIsStale(t *testing.T) {
	dir := t.TempDir()
	beat := func(name string, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(strconv.FormatInt(time.Now().Add(-age).Unix(), 10)), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b := &Bot{cfg: Config{MaxAgeHours: 48,
		Classes: []Class{{Name: "Фото", Live: "ssd", Repos: []string{"r1", "r2"}}},
		Repos: map[string]Repo{"r1": {Medium: "usb", Heartbeat: beat("a", time.Hour)},
			"r2": {Medium: "offsite", Heartbeat: beat("b", time.Hour)}}}}
	lines := b.homelabLines()
	if !strings.Contains(strings.Join(lines, "\n"), "💾 Бэкапы: свежие") && !strings.Contains(strings.Join(lines, "\n"), "Хоумлаб и бэкапы: всё в порядке") {
		t.Fatalf("fresh backups not reported as fresh: %q", lines)
	}
	b.cfg.Repos["r1"] = Repo{Medium: "usb", Heartbeat: beat("c", 5*24*time.Hour)}
	if got := strings.Join(b.homelabLines(), "\n"); !strings.Contains(got, "💾 Бэкапы: ⚠️ Фото: r1: 5d") {
		t.Fatalf("a stale repo is not named: %q", got)
	}
	// the long forms are unchanged
	if got := b.backups(); !strings.Contains(got, "<b>Backups</b>") || !strings.Contains(got, "r1 5d old") {
		t.Fatalf("/backups changed: %q", got)
	}
}
