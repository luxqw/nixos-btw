package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// busyDigest is a morning with a lot to say: Cyrillic (2 bytes a character) and emoji (4 bytes, 2 UTF-16 units) in every
// line, so the message is over 4000 BYTES and still well under 4096 UTF-16 units.
func busyDigest(t *testing.T) string {
	t.Helper()
	var blocks []map[string]any
	for i, key := range []string{"sp_today", "study_deadlines", "owner_actions", "telegram_waiting"} {
		var lines []string
		for j := 0; j < 5; j++ {
			lines = append(lines, fmt.Sprintf("• %d.%d %s 🎓 <&>", i, j, strings.Repeat("щёж", 36)))
		}
		blocks = append(blocks, map[string]any{"key": key, "header": fmt.Sprintf("🙋 Категория %d: 9", i), "lines": lines,
			"more": 0, "essential": false, "tail": []string{}})
	}
	raw, err := json.Marshal(map[string]any{"text": "", "blocks": blocks, "quiet": []string{"обещания"}, "nodata": []string{"Telegram"},
		"buttons": []any{}, "empty": false, "stale": false, "legion_data": "ok"})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The old guard cut the message at 4000 BYTES: in the middle of a Cyrillic letter or an entity, and the closing lines went.
func TestTheSendPathNeverCutsABusyDigestThatFitsTelegramsLimit(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.digest = busyDigest(t)
	e.at(10, 0)
	composed, _ := e.bot.digestMessageAt(e.bot.clockNow(), true)
	if b, u := len(composed), utf16Len(composed); b <= 4000 || u >= maxMessageChars {
		t.Fatalf("the fixture must be over 4000 bytes and under 4096 units: %d bytes, %d units", b, u)
	}
	sent, err := e.bot.sendScheduledDigest() // the real send path, into the fake Telegram
	if err != nil || !sent {
		t.Fatalf("sent=%v err=%v", sent, err)
	}
	sends := e.tg.of("sendMessage")
	if len(sends) != 1 {
		t.Fatalf("want one sendMessage, got %d", len(sends))
	}
	got := sends[0].Form.Get("text")
	if got != composed {
		t.Fatalf("the digest that already fits was changed on its way out:\nwant %d bytes, got %d bytes", len(composed), len(got))
	}
	if !utf8.ValidString(got) || utf16Len(got) > maxMessageChars {
		t.Fatalf("the sent text is invalid UTF-8 or too long (%d units)", utf16Len(got))
	}
	for _, want := range []string{"✅ Без новостей: обещания", "⚠️ нет данных: Telegram", "&amp;", "&lt;"} {
		if !strings.Contains(got, want) {
			t.Errorf("the sent text lacks %q", want)
		}
	}
}

// Every sender goes through sendMarkup: a manual /digest reply and any other long message are guarded too.
func TestAnyLongMessageIsCutAtALineByUTF16UnitsAndStaysValidHTML(t *testing.T) {
	e := newDigestEnv(t, false)
	var lines []string
	for i := 0; i < 400; i++ {
		lines = append(lines, fmt.Sprintf("<b>%d</b> 🎓 щёж &amp; <i>x</i>", i))
	}
	long := strings.Join(lines, "\n")
	if err := e.bot.sendMarkup(long, ""); err != nil {
		t.Fatal(err)
	}
	got := e.tg.of("sendMessage")[0].Form.Get("text")
	if !utf8.ValidString(got) || utf16Len(got) > maxMessageChars {
		t.Fatalf("invalid or too long: %d units", utf16Len(got))
	}
	if !strings.HasSuffix(got, "\n…") {
		t.Fatal("a cut message says so")
	}
	body := strings.TrimSuffix(got, "\n…")
	for _, l := range strings.Split(body, "\n") { // a line boundary: only whole lines of the original
		if !strings.HasPrefix(l, "<b>") || !strings.HasSuffix(l, "</i>") {
			t.Fatalf("a line was cut in the middle: %q", l)
		}
	}
	if utf16Len(body) < 3900 {
		t.Fatalf("cut far below the limit: %d units", utf16Len(body))
	}
}

func TestFitTelegramKeepsATextThatFitsAndNeverSplitsATagAnEntityOrAnEmoji(t *testing.T) {
	short := "<b>привет</b> 🎓 &amp; <code>x</code>"
	if fitTelegram(short) != short {
		t.Fatal("a text that fits must come back untouched")
	}
	exact := strings.Repeat("щ", maxMessageChars)
	if fitTelegram(exact) != exact {
		t.Fatal("exactly 4096 units fits")
	}
	// one huge line, no line boundary: a tag / entity / surrogate pair sits at every possible cut point
	for _, filler := range []string{"🎓", "&amp;", "<i>щ</i>", "щ", `<a href="https://example.com/x">щ</a>`} {
		for pad := 0; pad < 12; pad++ {
			text := "<b>" + strings.Repeat("щ", pad) + strings.Repeat(filler, 5000) + "</b>"
			got := fitTelegram(text)
			if !utf8.ValidString(got) || utf16Len(got) > maxMessageChars {
				t.Fatalf("%q pad %d: invalid or too long (%d)", filler, pad, utf16Len(got))
			}
			body := strings.TrimSuffix(got, "\n…")
			if strings.Count(body, "<") != strings.Count(body, ">") {
				t.Fatalf("%q pad %d: a tag was cut: …%q", filler, pad, body[len(body)-30:])
			}
			if strings.Count(body, "&") != strings.Count(body, ";") {
				t.Fatalf("%q pad %d: an entity was cut: …%q", filler, pad, body[len(body)-30:])
			}
			if !strings.HasSuffix(body, "</b>") || strings.Count(body, "<b>") != strings.Count(body, "</b>") {
				t.Fatalf("%q pad %d: the open <b> was not closed: …%q", filler, pad, body[len(body)-30:])
			}
		}
	}
}

// emojiFixture is over 4096 units while len([]rune) is under it: a count by runes lets it through, UTF-16 units do not.
func TestTheLimitIsCountedInUTF16UnitsNotRunesOrBytes(t *testing.T) {
	text := strings.Repeat("🎓", 2500) // 2500 runes, 5000 units, 10000 bytes
	if utf16Len(text) != 5000 || len([]rune(text)) != 2500 {
		t.Fatal("fixture")
	}
	got := fitTelegram(text)
	if utf16Len(got) > maxMessageChars || !utf8.ValidString(got) {
		t.Fatalf("%d units", utf16Len(got))
	}
	// and the composed digest: lines of emoji are trimmed by units, so a rune count would leave it far too long
	blocks := []msgBlock{{header: "🎓 Учёба", lines: []string{strings.Repeat("🎓", 700), strings.Repeat("🎓", 700), strings.Repeat("🎓", 700), strings.Repeat("🎓", 700)}}}
	out := composeDigestV2("head", blocks, []string{"✅ Без новостей: x"})
	if utf16Len(out) > maxMessageChars {
		t.Fatalf("composeDigest left %d units", utf16Len(out))
	}
	if len([]rune(out)) > maxMessageChars {
		t.Fatal("fixture is not an emoji-heavy one")
	}
	if !strings.Contains(out, "…и ещё") || !strings.HasSuffix(out, "✅ Без новостей: x") {
		t.Fatalf("lines were not trimmed or the closing line is gone:\n%s", out)
	}
}

// ── once a day ────────────────────────────────────────────────────────────

func TestAScheduledDigestIsSentOncePerBelgradeDayAndTheNextDayAgain(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.digest = blocksDigest
	e.at(10, 0)
	if sent, err := e.bot.sendScheduledDigest(); err != nil || !sent {
		t.Fatalf("first: sent=%v err=%v", sent, err)
	}
	if got := e.bot.digestStampRead(); got != "2026-11-20" {
		t.Fatalf("stamp %q", got)
	}
	// a switch restarts the timer at 11:15: logged, exit 0, nothing sent, the gateway is not asked
	gets := e.gw.digestGets
	e.at(11, 15)
	if sent, err := e.bot.sendScheduledDigest(); err != nil || sent {
		t.Fatalf("second run the same day: sent=%v err=%v", sent, err)
	}
	if n := len(e.tg.of("sendMessage")); n != 1 || e.gw.digestGets != gets {
		t.Fatalf("%d messages, %d gateway reads: the second run must do nothing", n, e.gw.digestGets-gets)
	}
	// a manual /digest is not affected, and does not move the stamp
	if text, _ := e.bot.reply("/digest"); !strings.HasPrefix(text, "<b>Сводка на 11:15</b>") {
		t.Fatalf("manual digest: %q", text)
	}
	if got := e.bot.digestStampRead(); got != "2026-11-20" {
		t.Fatalf("a manual digest changed the stamp: %q", got)
	}
	// next day
	next := e.bot.clockNow().AddDate(0, 0, 1).Add(-75 * time.Minute) // 10:00 on the 21st
	e.bot.clock = func() time.Time { return next }
	if sent, err := e.bot.sendScheduledDigest(); err != nil || !sent {
		t.Fatalf("next day: sent=%v err=%v", sent, err)
	}
	if got := e.bot.digestStampRead(); got != "2026-11-21" {
		t.Fatalf("stamp %q", got)
	}
}

func TestAFailedSendLeavesNoStampSoALaterRunInTheWindowTriesAgain(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.digest = blocksDigest
	e.at(9, 30)
	e.tg.failSend = true
	if _, err := e.bot.sendScheduledDigest(); err == nil {
		t.Fatal("a failed send is an error (the unit fails and says so)")
	}
	if e.bot.digestStampRead() != "" {
		t.Fatal("no stamp after a failed send")
	}
	e.tg.failSend = false
	e.at(10, 0)
	if sent, err := e.bot.sendScheduledDigest(); err != nil || !sent {
		t.Fatalf("retry: sent=%v err=%v", sent, err)
	}
}

func TestTheStampDirectoryIsTheUnitsCacheDirectoryAndAnUnwritableOneDoesNotFailTheSend(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CACHE_DIRECTORY", dir+":/other")
	b := &Bot{}
	if got := b.digestStampFile(); got != dir+"/digest-sent" {
		t.Fatalf("stamp file %q", got)
	}
	e := newDigestEnv(t, true)
	e.gw.digest = blocksDigest
	file := dir + "/blocker"
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.bot.stampDir = file + "/sub" // cannot be created
	e.at(10, 0)
	if sent, err := e.bot.sendScheduledDigest(); err != nil || !sent {
		t.Fatalf("the digest went out, a stamp that cannot be written is only logged: sent=%v err=%v", sent, err)
	}
}

// A merged category (🙋: questions with buttons, then the owner's items) sends `fixed`: the first lines are the context
// of the buttons and survive the fit, the lines after them give way.
func TestAMergedCategoryKeepsItsFixedLinesAndTrimsTheRest(t *testing.T) {
	fixed := []string{"1) вопрос <один>", "2) вопрос два"}
	var rest []string
	for i := 0; i < 5; i++ {
		rest = append(rest, fmt.Sprintf("%d) %s", i+3, strings.Repeat("щёж🎓", 200)))
	}
	blocks := gatewayBlocks([]gatewayBlock{{Key: "owner", Header: "🙋 Ждут твоего действия: 9", Lines: append(append([]string{}, fixed...), rest...),
		More: 2, Essential: false, Fixed: 2, Tail: []string{"🤖 У агентов: 3"}}})
	text := composeDigestV2("head", blocks, []string{"✅ Без новостей: x"})
	if utf16Len(text) > maxMessageChars {
		t.Fatalf("%d units", utf16Len(text))
	}
	for _, want := range []string{"1) вопрос &lt;один&gt;", "2) вопрос два", "🤖 У агентов: 3", "✅ Без новостей: x", "…и ещё"} {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "\n3) ") || strings.Contains(text, "\n7) ") {
		t.Errorf("the trailing lines were not trimmed first:\n%s", text)
	}
	// an older gateway sends no `fixed` and essential=true for lines it never wants trimmed: still honoured
	old := gatewayBlocks([]gatewayBlock{{Header: "🎓 Найдены дедлайны: 2", Lines: []string{strings.Repeat("щ", 3000), strings.Repeat("ж", 3000)}, Essential: true}})
	if got := composeDigestV2("head", old, nil); strings.Count(got, "щ") != 3000 || strings.Count(got, "ж") != 3000 {
		t.Error("essential lines must never be trimmed")
	}
}
