package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSendRender(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		want   string
		silent bool
	}{
		{"full shape", []string{"--level", "crit", "--what", "backup-x failed", "--where", "homelab — exit code 1", "--next", "`journalctl -u backup-x -n 50`"},
			"🔴 Failure · backup-x failed\n▸ homelab — exit code 1\nNext: <code>journalctl -u backup-x -n 50</code>", false},
		{"crit is the default, the rest is optional", []string{"--what", "no connection"}, "🔴 Failure · no connection", false},
		{"several places", []string{"--level=warn", "--what=two places", "--where=a — 1", "--where=b — 2"}, "🟡 Warning · two places\n▸ a — 1\n▸ b — 2", false},
		{"recovery is silent", []string{"--level", "ok", "--what", "site"}, "✅ Back to normal · site", true},
		{"info is silent", []string{"--level", "info", "--what", "disc is ready"}, "ℹ️ Info · disc is ready", true},
		{"html is escaped, also in code", []string{"--what", "<b> & co", "--next", "`a <b>`"}, "🔴 Failure · &lt;b&gt; &amp; co\nNext: <code>a &lt;b&gt;</code>", false},
		{"newlines and empty places go", []string{"--what", "a\n b", "--where", " \n", "--where", "c\nd"}, "🔴 Failure · a b\n▸ c d", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := parseSend(tc.args, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			text, silent, err := m.render()
			if err != nil || text != tc.want || silent != tc.silent {
				t.Fatalf("got %q silent=%v err=%v\nwant %q silent=%v", text, silent, err, tc.want, tc.silent)
			}
		})
	}
}

func TestSendRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"--what", " "}, {"--level", "loud", "--what", "x"}, {"--what", "x", "stray"}, {"--nope"}} {
		if _, err := parseSend(args, io.Discard); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func TestSendFitsTelegram(t *testing.T) {
	long := strings.Repeat("я😀&", 3000)
	many := message{Level: "warn", What: long, Next: "`" + long + "`"}
	for range 400 {
		many.Where = append(many.Where, "place — fact with the number 12")
	}
	for name, m := range map[string]message{"one long line": {Level: "crit", What: long, Where: []string{long}, Next: long}, "many lines": many} {
		text, _, err := m.render()
		if err != nil {
			t.Fatal(err)
		}
		visible := strings.NewReplacer("<code>", "", "</code>", "", "&amp;", "&").Replace(text)
		if n := utf16Len(visible); n > maxMessageChars || n < 3000 {
			t.Errorf("%s: %d visible units", name, n)
		}
		if !utf8.ValidString(text) || strings.Count(text, "<code>") != strings.Count(text, "</code>") {
			t.Errorf("%s: broken text", name)
		}
	}
	if text, _, _ := many.render(); !strings.Contains(text, "▸ …and ") {
		t.Error("the places left out are not counted")
	}
}

// scriptedTG answers sendMessage from a list of raw answers ("" drops the connection), then with ok, and records the forms.
type scriptedTG struct {
	answers []string
	forms   []url.Values
}

func newScriptedBot(t *testing.T, answers ...string) (*Bot, *scriptedTG, *[]time.Duration) {
	tg := &scriptedTG{answers: answers}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		tg.forms = append(tg.forms, r.PostForm)
		answer := `{"ok":true,"result":{}}`
		if n := len(tg.forms); n <= len(tg.answers) {
			answer = tg.answers[n-1]
		}
		if answer == "" {
			panic(http.ErrAbortHandler)
		}
		fmt.Fprint(w, answer)
	}))
	t.Cleanup(srv.Close)
	var waits []time.Duration
	return &Bot{token: "T", chatID: 7, http: srv.Client(), apiBase: srv.URL, pause: func(d time.Duration) { waits = append(waits, d) }}, tg, &waits
}

func TestDeliverRetries(t *testing.T) {
	const (
		bad  = `{"ok":false,"error_code":400,"description":"Bad Request"}`
		gone = `{"ok":false,"error_code":502,"description":"Bad Gateway"}`
	)
	busy := func(s int) string {
		return fmt.Sprintf(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":%d}}`, s)
	}
	s := time.Second
	for _, tc := range []struct {
		name    string
		answers []string
		sends   int
		waits   []time.Duration
		ok      bool
	}{
		{"first try", nil, 1, nil, true},
		{"no connection, then fine", []string{""}, 2, []time.Duration{2 * s}, true},
		{"502 twice", []string{gone, gone}, 3, []time.Duration{2 * s, 5 * s}, true},
		{"429 waits as asked", []string{busy(11)}, 2, []time.Duration{11 * s}, true},
		{"429 asks for too long", []string{busy(4000)}, 2, []time.Duration{maxRetryAfter}, true},
		{"a refused message is final", []string{bad}, 1, nil, false},
		{"gives up after five", []string{gone, gone, gone, gone, gone, gone}, 5, deliverBackoff, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, tg, waits := newScriptedBot(t, tc.answers...)
			err := b.deliver(message{Level: "ok", What: "x"})
			if (err == nil) != tc.ok || len(tg.forms) != tc.sends || fmt.Sprint(*waits) != fmt.Sprint(tc.waits) {
				t.Fatalf("err=%v sends=%d waits=%v", err, len(tg.forms), *waits)
			}
			f := tg.forms[0]
			if f.Get("chat_id") != "7" || f.Get("parse_mode") != "HTML" || f.Get("disable_notification") != "true" {
				t.Fatalf("form: %v", f)
			}
		})
	}
}

func TestNightIsQuiet(t *testing.T) {
	winter := func(h, m int) time.Time { return time.Date(2026, 12, 23, h, m, 0, 0, ownerZone) }
	for _, tc := range []struct {
		name   string
		args   []string
		at     time.Time
		silent bool
	}{
		{"crit by day", []string{"--level=crit"}, winter(22, 59), false},
		{"crit from 23:00", []string{"--level=crit"}, winter(23, 0), true},
		{"warn before 09:00", []string{"--level=warn"}, winter(8, 59), true},
		{"warn from 09:00", []string{"--level=warn"}, winter(9, 0), false},
		{"a loud crit at night", []string{"--level=crit", "--loud"}, winter(3, 0), false},
		{"a loud ok is still silent", []string{"--level=ok", "--loud"}, winter(12, 0), true},
		{"Belgrade time, not UTC: winter", []string{"--level=crit"}, time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC), true},
		{"Belgrade time, not UTC: summer", []string{"--level=crit"}, time.Date(2026, 7, 1, 7, 0, 0, 0, time.UTC), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, tg, _ := newScriptedBot(t)
			b.clock = func() time.Time { return tc.at }
			m, err := parseSend(append(tc.args, "--what=x"), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.deliver(m); err != nil {
				t.Fatal(err)
			}
			if got := tg.forms[0].Get("disable_notification"); got != fmt.Sprint(tc.silent) {
				t.Fatalf("disable_notification=%s", got)
			}
		})
	}
}
