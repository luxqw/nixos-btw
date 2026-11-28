package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// go test -run TestGolden -update rewrites testdata/digest/*.html and *.keyboard from the current renderer; read the diff.
var updateGolden = flag.Bool("update", false, "rewrite the golden files of the v3 digest")

const goldenDir = "testdata/digest"

// goldenCase is one input file: the clock, the gateway's v3 answer as JSON and statusbot's own blocks.
type goldenCase struct {
	Now       string          `json:"now"`
	Scheduled bool            `json:"scheduled"`
	Gateway   json.RawMessage `json:"gateway"`
	Own       struct {
		Approvals        int      `json:"approvals"`
		QueueWarn        bool     `json:"queueWarn"`
		ApprovalsUnknown bool     `json:"approvalsUnknown"`
		GWDown           bool     `json:"gwDown"`
		VPNFailed        bool     `json:"vpnFailed"`
		Homelab          []string `json:"homelab"`
		VPN              *struct {
			At    string `json:"at"`
			Items []struct {
				Primary   string `json:"primary"`
				Secondary string `json:"secondary"`
			} `json:"items"`
		} `json:"vpn"`
	} `json:"own"`
}

func (c goldenCase) input(t *testing.T) digestInput {
	t.Helper()
	now, err := time.Parse(time.RFC3339, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	in := digestInput{Now: now, Scheduled: c.Scheduled, Approvals: c.Own.Approvals, QueueWarn: c.Own.QueueWarn,
		ApprovalsUnknown: c.Own.ApprovalsUnknown, GWDown: c.Own.GWDown, VPNFailed: c.Own.VPNFailed, Homelab: c.Own.Homelab}
	if len(c.Gateway) > 0 {
		if in.GW, err = parseDigest(c.Gateway); err != nil { // the same decoder the live path uses
			t.Fatal(err)
		}
	}
	if v := c.Own.VPN; v != nil {
		in.VPN = &vpnBlock{At: v.At}
		for _, it := range v.Items {
			in.VPN.Items = append(in.VPN.Items, v3Item{Primary: it.Primary, Secondary: it.Secondary})
		}
	}
	return in
}

// pretty indents the keyboard JSON so a golden diff is readable ("" stays "").
func pretty(t *testing.T, markup string) string {
	t.Helper()
	if markup == "" {
		return ""
	}
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(markup), "", "  "); err != nil {
		t.Fatalf("keyboard is not JSON: %v", err)
	}
	return b.String() + "\n"
}

// checkGolden compares the message and its keyboard with testdata/digest/<name>.html and <name>.keyboard.
func checkGolden(t *testing.T, name, text, markup string) {
	t.Helper()
	files := map[string]string{
		filepath.Join(goldenDir, name+".html"):     text + "\n",
		filepath.Join(goldenDir, name+".keyboard"): pretty(t, markup),
	}
	for path, got := range files {
		if *updateGolden {
			if got == "" {
				_ = os.Remove(path)
				continue
			}
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil && got != "" {
			t.Fatalf("%v (run with -update to create it)", err)
		}
		if string(want) != got {
			t.Errorf("%s differs\n--- want\n%s\n--- got\n%s", path, want, got)
		}
	}
}

func goldenInputs(t *testing.T) map[string]goldenCase {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(goldenDir, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no golden inputs: %v", err)
	}
	out := map[string]goldenCase{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var c goldenCase
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out[strings.TrimSuffix(filepath.Base(p), ".json")] = c
	}
	return out
}

// The seam: composeDigest(gateway JSON + own blocks) -> exact Telegram HTML + keyboard, for the real 22.11 day (mock A), an
// empty day (10:00 and /digest), a failed source without a top item, and more than five items.
func TestGoldenDigests(t *testing.T) {
	cases := goldenInputs(t)
	for _, name := range []string{"mock-a", "empty-day", "empty-day-manual", "failed-source-no-top", "more-and-approvals", "mock-a-failed"} {
		c, ok := cases[name]
		if !ok {
			t.Fatalf("golden input %s.json is missing", name)
		}
		t.Run(name, func(t *testing.T) {
			text, markup := composeDigest(c.input(t))
			checkGolden(t, name, text, markup)
			if n := visibleLen(text); n > maxMessageChars {
				t.Errorf("%d visible units", n)
			}
			if !utf8.ValidString(text) {
				t.Error("invalid UTF-8")
			}
			// the callback data of every button is a valid action id (≤ 64 bytes)
			var rows [][]button
			if markup != "" {
				rows = markupRows(t, markup)
			}
			for _, row := range rows {
				if len(row) > maxBriefCols {
					t.Errorf("a keyboard row of %d buttons", len(row))
				}
				for _, b := range row {
					if len(b.CallbackData) > 64 || !strings.HasPrefix(b.CallbackData, actionPrefix) {
						t.Errorf("bad callback data %q", b.CallbackData)
					}
				}
			}
		})
	}
}

// Mock A, checked line by line against the approved mock (not only against the golden file).
func TestMockAShape(t *testing.T) {
	text, markup := composeDigest(goldenInputs(t)["mock-a"].input(t))
	lines := strings.Split(text, "\n")
	want := []string{
		"<b>☀️ Вс 22.11 · главное: страховка (висит с 17.11)</b>",
		"",
		"📌 <b>Сегодня</b>",
		"• Страховка · <i>просрочено с 17.11</i>",
		"",
		"🎓 <b>Учёба</b>",
		`• <a href="https://app.t3.codes/threads/env-1/th-stream-a-study">План сдачи предметов ещё не составлен</a>`,
		"• Чт 26.11 18:00 — 2-й коллоквиум, NoSQL Databases",
		"<i>ауд. E02, практика в Neo4j</i>",
		"",
		"🙋 <b>Ждут тебя</b>",
		"1. Ответь на 9 вопросов да/нет",
		`<i><a href="https://app.t3.codes/threads/env-1/th-review-v2">Обзор настройки v2</a> · с 21.11</i>`,
	}
	for i, w := range want {
		if i >= len(lines) || lines[i] != w {
			t.Fatalf("line %d: want %q, got %q\n%s", i, w, lines[min(i, len(lines)-1)], text)
		}
	}
	for _, w := range []string{
		`<i><a href="https://app.t3.codes/threads/env-1/th-mia">AI-модель Mia</a> · ⚠️ срок был 18.11, ещё актуально?</i>`,
		"🛰 <b>VPN: ждёт решения</b> (дайджест 06:48)\n• Смени IP фронтов: Германия 4 (lapa), ВТОРАЯ · ЗАПАС\n",
		"🤝 <b>Новые обещания</b>\n1. Починить VPN Нику · <i>Nik, 04.11</i>\n",
		"3. Проверить проблему с флудом · <i>Eg, 18.11</i>\n<blockquote expandable>…ещё 1\n4. Проверить фото/вопрос от Mr Bb · <i>Jenkins, 20.11</i></blockquote>\n",
		"<blockquote expandable>уже в работе: 1\n5. «Добавить локацию Россия в лапу» → тред «VPN: единый план»</blockquote>",
	} {
		if !strings.Contains(text, w) {
			t.Errorf("the message lacks %q:\n%s", w, text)
		}
	}
	// the approved order of the sections
	prev := -1
	for _, h := range []string{"📌", "🎓", "🙋", "🛰", "🤝"} {
		i := strings.Index(text, h+" <b>")
		if i <= prev {
			t.Fatalf("%s is out of order:\n%s", h, text)
		}
		prev = i
	}
	for _, gone := range []string{"всё в порядке", "Без новостей", "нет данных", "не смог прочитать", "Хоумлаб", "Telegram"} {
		if strings.Contains(text, gone) {
			t.Errorf("mock A has no %q:\n%s", gone, text)
		}
	}
	rows := markupRows(t, markup)
	// two buttons per row, the number on every button, buttons only for the three visible promises and the note's line
	if len(rows) != 4 || len(rows[0]) != 2 || len(rows[3]) != 1 || rows[0][0].Text != "1 · В задачу" || rows[0][1].Text != "1 · Не надо" ||
		rows[2][1].Text != "3 · Не надо" || rows[3][0].Text != "5 · это другое" {
		t.Fatalf("the keyboard is not mock A's: %+v", rows)
	}
}

func TestEmptyDayAndTheHead(t *testing.T) {
	cases := goldenInputs(t)
	text, markup := composeDigest(cases["empty-day"].input(t))
	if text != "<b>☀️ Вс 22.11 · На сегодня ничего не запланировано</b>" || markup != "" {
		t.Fatalf("%q %q", text, markup)
	}
	text, _ = composeDigest(cases["empty-day-manual"].input(t))
	if text != "<b>Сводка на 15:30 · На сегодня ничего не запланировано</b>" {
		t.Fatalf("%q", text)
	}
	// a source that failed is not «nothing planned»
	in := cases["empty-day"].input(t)
	in.VPNFailed = true
	if text, _ = composeDigest(in); strings.Contains(text, "ничего не запланировано") || !strings.HasSuffix(text, "\n\n⚠️ не смог прочитать: VPN") { // alone: the line is the last block of the message too
		t.Fatalf("%q", text)
	}
	// the head: a top item, escaped; none leaves no «главное»
	in = cases["empty-day"].input(t)
	in.GW.Top = &v3Top{Kind: "deadline", Text: "экзамен <28.11> & ко"}
	if text, _ = composeDigest(in); text != "<b>☀️ Вс 22.11 · главное: экзамен &lt;28.11&gt; &amp; ко</b>" {
		t.Fatalf("%q", text)
	}
	if h := briefHead(time.Date(2026, 12, 3, 9, 5, 0, 0, digestLocation()), true, "", ""); h != "<b>☀️ Чт 03.12</b>" {
		t.Fatalf("%q", h)
	}
}

func TestFailedSourcesAreOneLineMergedWithStatusbotsOwn(t *testing.T) {
	text, _ := composeDigest(goldenInputs(t)["failed-source-no-top"].input(t))
	// the line sits right under the head, before the sections (never next to the keyboard), the as-of note stays last
	if !strings.HasPrefix(text, "<b>☀️ Вс 22.11</b>\n\n⚠️ не смог прочитать: SP, учёба, VPN\n\n🙋 <b>Ждут тебя</b>") || !strings.HasSuffix(text, "\n\n<i>по состоянию на 08:55</i>") ||
		strings.Contains(text, "главное") || strings.Contains(text, "ничего не запланировано") {
		t.Fatalf("unexpected message:\n%s", text)
	}
	in := goldenInputs(t)["failed-source-no-top"].input(t)
	in.GW.Failed = []string{"SP", "VPN"} // a name the gateway and statusbot both give is said once
	in.GWDown, in.ApprovalsUnknown = true, true
	if text, _ = composeDigest(in); !strings.HasPrefix(text, "<b>☀️ Вс 22.11</b>\n\n⚠️ не смог прочитать: SP, VPN, шлюз, решения\n\n") {
		t.Fatalf("unexpected message:\n%s", text)
	}
}

func TestMoreItemsApprovalsLinksAndPromiseButtons(t *testing.T) {
	text, markup := composeDigest(goldenInputs(t)["more-and-approvals"].input(t))
	for _, w := range []string{
		"<b>☀️ Вс 22.11 · главное: записаться на экзамен 28.11 &lt;до 23:59&gt;</b>",
		// the gateway's own `more` with items is an expandable quote, one without items a dim line
		"<blockquote expandable>…ещё 2\n• Задача 6\n• Задача 7 &amp; &lt;b&gt;</blockquote>",
		"<i>…ещё 8</i>",
		// the approval is the first item of 🙋; the fifth owner item moved into `more`, which now counts three
		"🙋 <b>Ждут тебя</b>\n🔐 ждут решения: 1\n1. Шаг 1",
		"<blockquote expandable>…ещё 3\n5. Шаг 5\n<i>Поток 5 · с 19.11</i>\n6. Шаг 6",
		// a link that is not https, or whose text is not in the line, stays plain text; the url is escaped
		"1. Шаг 1\n<i>Поток 1 · с 21.11</i>",
		"2. Шаг 2\n<i>Поток 2 · с 21.11</i>",
		`<a href="https://app.t3.codes/threads/e/t3?a=1&amp;b=2">Поток 3</a>`,
		"2. Обещание 2 · <i>похоже на: «Задача 3» · 17.11</i>",
	} {
		if !strings.Contains(text, w) {
			t.Errorf("the message lacks %q:\n%s", w, text)
		}
	}
	// buttons: the question's options, the promises 1 and 5 (visible); 6 is in `more`, so its row is not drawn
	var got []string
	for _, row := range markupRows(t, markup) {
		var labels []string
		for _, b := range row {
			labels = append(labels, b.Text)
		}
		got = append(got, strings.Join(labels, "|"))
	}
	if want := "Да|Нет;1 · В задачу|1 · Не надо;5 · В задачу|5 · Не надо"; strings.Join(got, ";") != want {
		t.Fatalf("keyboard %q, want %q", strings.Join(got, ";"), want)
	}
}

func TestApprovalsMakeTheOwnerSectionWhenTheGatewayHasNone(t *testing.T) {
	in := goldenInputs(t)["mock-a"].input(t)
	for i := range in.GW.V3 {
		if in.GW.V3[i].Key == keyOwner {
			in.GW.V3 = append(in.GW.V3[:i], in.GW.V3[i+1:]...)
			break
		}
	}
	in.Approvals, in.QueueWarn = 2, true
	text, _ := composeDigest(in)
	if !strings.Contains(text, "🙋 <b>Ждут тебя</b>\n🔐 ждут решения: 2 · ⚠️ очередь заметок\n\n🛰") || !strings.Contains(text, "🎓 <b>Учёба</b>") {
		t.Fatalf("🙋 belongs between 🎓 and 🛰:\n%s", text)
	}
	if strings.Index(text, "🙋") < strings.Index(text, "🎓") {
		t.Fatalf("order:\n%s", text)
	}
	// nothing pending: no approvals line anywhere
	in = goldenInputs(t)["mock-a"].input(t)
	if text, _ = composeDigest(in); strings.Contains(text, "🔐") || strings.Contains(text, "ждут решения") {
		t.Fatalf("approvals must stay invisible when none waits:\n%s", text)
	}
}

func TestHomelabIsDrawnOnlyWhenSomethingIsWrongAndTheGatewayDoesNotChange(t *testing.T) {
	in := goldenInputs(t)["mock-a"].input(t)
	before, _ := composeDigest(in)
	in.Homelab = []string{"сбой юнитов: a, b", "Бэкапы: Фото: r1: 3d"}
	after, _ := composeDigest(in)
	if !strings.Contains(after, "🏠 <b>Хоумлаб</b>\n• сбой юнитов: a, b\n• Бэкапы: Фото: r1: 3d") {
		t.Fatalf("unexpected message:\n%s", after)
	}
	if strings.Contains(before, "Хоумлаб") {
		t.Fatal("a healthy homelab is not drawn")
	}
	if strings.Index(after, "🤝") > strings.Index(after, "🏠") {
		t.Fatalf("🏠 comes last:\n%s", after)
	}
}

// busyBrief is a message of many long items; each `&` is &amp; in the HTML source and one unit in what Telegram counts.
func busyBrief(width int) (digestInput, *gatewayDigest) {
	long := func(prefix string) string { return prefix + " " + strings.Repeat("щ&", width) }
	section := func(key, emoji, title string, order, items, more int) v3Section {
		s := v3Section{Key: key, Emoji: emoji, Title: title, Order: order}
		for i := 1; i <= items; i++ {
			s.Items = append(s.Items, v3Item{N: i, Primary: long(fmt.Sprintf("%s-%d", key, i)), Secondary: "вторая строка " + key})
		}
		if more > 0 {
			s.More = &v3Expand{Label: fmt.Sprintf("…ещё %d", more)}
			for i := 1; i <= more; i++ {
				s.More.Items = append(s.More.Items, v3Item{N: items + i, Primary: long(fmt.Sprintf("%s-%d", key, items+i))})
			}
		}
		return s
	}
	gw := &gatewayDigest{Version: 3, Top: &v3Top{Text: "главное"}, V3: []v3Section{
		section("sp_today", "📌", "Сегодня", 10, 5, 3),
		section("study", "🎓", "Учёба", 20, 5, 0),
		section("owner", "🙋", "Ждут тебя", 40, 5, 4),
		section(keyPromises, "🤝", "Новые обещания", 60, 5, 0),
	}}
	for n := 1; n <= 5; n++ {
		gw.Buttons = append(gw.Buttons, digestButton{Label: fmt.Sprintf("%d · В задачу", n), ActionID: fmt.Sprintf("c%011x", n), Row: n, Section: keyPromises},
			digestButton{Label: "✖", ActionID: fmt.Sprintf("d%011x", n), Row: n, Section: keyPromises})
	}
	vpn := &vpnBlock{At: "06:48"}
	for i := 1; i <= 6; i++ {
		vpn.Items = append(vpn.Items, v3Item{Primary: long(fmt.Sprintf("vpn-%d", i))})
	}
	return digestInput{Now: time.Date(2026, 11, 22, 10, 0, 0, 0, digestLocation()), Scheduled: true, GW: gw, VPN: vpn}, gw
}

// The 4096 limit is Telegram's: the visible text after the tags are removed and the entities decoded. This message is over 4096
// units as HTML source and under as visible text, so nothing is trimmed and the send guard leaves it alone.
func TestTheLimitIsCountedOnVisibleTextNotOnTheHTMLSource(t *testing.T) {
	in, _ := busyBrief(45)
	text, _ := composeDigest(in)
	if utf16Len(text) <= maxMessageChars || visibleLen(text) > maxMessageChars || visibleLen(text) < 3500 {
		t.Fatalf("the fixture must be over the limit as source (%d) and under it as visible text (%d)", utf16Len(text), visibleLen(text))
	}
	for _, p := range []string{"sp_today-8 ", "study-5 ", "owner-9 ", "vpn-6 ", "promises-5 "} {
		if !strings.Contains(text, p) {
			t.Errorf("%q was trimmed from a message that fits", p)
		}
	}
	if got := fitTelegram(text); got != text { // the old guard counted the HTML source and cut here
		t.Errorf("fitTelegram cut a message that fits: %d -> %d units", utf16Len(text), utf16Len(got))
	}
	// and a message that does not fit visibly is over the limit for Telegram, whatever its source length
	if visibleLen(strings.Repeat("щ", maxMessageChars+1)) <= maxMessageChars {
		t.Fatal("visibleLen")
	}
}

// A message over the limit loses items from the lowest section up (one at a time; the gateway's `more` items first, then the
// visible ones, which become a count). Headers and the keyboard are never cut; the promises (buttons) go last.
func TestOverflowTrimsTheLowestSectionsFirstAndNeverTheHeadersOrTheKeyboard(t *testing.T) {
	in, gw := busyBrief(70)
	text, markup := composeDigest(in)
	checkGolden(t, "overflow", text, markup)
	if n := visibleLen(text); n > maxMessageChars || n < maxMessageChars-400 {
		t.Fatalf("%d visible units: the message must be trimmed to the limit and no further", n)
	}
	for _, h := range []string{"📌 <b>Сегодня</b>", "🎓 <b>Учёба</b>", "🙋 <b>Ждут тебя</b>", "🛰 <b>VPN: ждёт решения</b> (дайджест 06:48)", "🤝 <b>Новые обещания</b>"} {
		if !strings.Contains(text, h) {
			t.Errorf("header %q was dropped", h)
		}
	}
	count := func(p string) int { return strings.Count(text, p) }
	if count("promises-") != 5 || count("vpn-") >= count("owner-") || count("owner-") > count("study-") || count("study-") > count("sp_today-") {
		t.Errorf("items left: sp %d study %d owner %d vpn %d promises %d", count("sp_today-"), count("study-"), count("owner-"), count("vpn-"), count("promises-"))
	}
	if count("vpn-") == 6 || !strings.Contains(text, "…ещё ") {
		t.Errorf("the lowest unprotected section did not give way first, or what was cut is not counted:\n%s", text)
	}
	if len(markupRows(t, markup)) != 5 {
		t.Errorf("the promise buttons must stay: %s", markup)
	}
	// the gateway's answer is left alone: composing twice gives the same message
	if again, _ := composeDigest(in); again != text {
		t.Error("composeDigest changed its input")
	}
	// the last resort: the promises are trimmed too, only when nothing else is left, and the limit still holds
	for i := range gw.V3 {
		rep := 200
		if gw.V3[i].Key == keyPromises {
			rep = 1000 // five promises that alone are over the limit
		}
		for j := range gw.V3[i].Items {
			gw.V3[i].Items[j].Primary = strings.Repeat("я", rep) + gw.V3[i].Items[j].Primary
		}
	}
	last, markup := composeDigest(digestInput{Now: in.Now, Scheduled: true, GW: gw})
	if visibleLen(last) > maxMessageChars {
		t.Errorf("%d visible units after the last resort", visibleLen(last))
	}
	if n := strings.Count(last, "promises-"); n == 5 {
		t.Error("the last resort trims the promises too")
	} else if got := len(markupRows(t, markup)); got != n {
		t.Errorf("%d promises are left but %d button rows", n, got)
	}
}

func TestVisibleLen(t *testing.T) {
	for in, want := range map[string]int{
		"abc": 3, "<b>щ</b>": 1, "&lt;&amp;&gt;": 3, `<a href="https://x.y/?a=1&amp;b=2">ссылка</a>`: 6, "😀": 2, "<blockquote expandable>a\nb</blockquote>": 3,
	} {
		if got := visibleLen(in); got != want {
			t.Errorf("visibleLen(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestBumpLabelAndLinks(t *testing.T) {
	for in, want := range map[string]string{"…ещё 3": "…ещё 4", "…ещё 9": "…ещё 10", "ещё": "ещё", "уже в работе: 1": "уже в работе: 2"} {
		if got := bumpLabel(in); got != want {
			t.Errorf("bumpLabel(%q) = %q, want %q", in, got, want)
		}
	}
	for raw, ok := range map[string]bool{"https://app.t3.codes/threads/a/b": true, "http://x.y/z": false, "javascript:alert(1)": false, "tg://resolve?domain=x": false,
		"https://": false, "https://x.y/\"onclick=": false, "": false} {
		if _, got := safeHTTPS(raw); got != ok {
			t.Errorf("safeHTTPS(%q) = %v, want %v", raw, got, ok)
		}
	}
	// a link in the primary line (no secondary) and an item with only a warning
	got := renderItem(v3Item{N: 1, Primary: "Открыть <тред>", Link: &v3Link{Text: "<тред>", URL: "https://a.b/c"}, Warn: "срок был 18.11, ещё актуально?"}, false, true)
	if want := "1. Открыть <a href=\"https://a.b/c\">&lt;тред&gt;</a>\n<i>⚠️ срок был 18.11, ещё актуально?</i>"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	// an inline secondary that is long goes to its own line
	long := strings.Repeat("я", 90)
	if got := renderItem(v3Item{Primary: "Задача", Secondary: long}, true, true); got != "• Задача\n<i>"+long+"</i>" {
		t.Errorf("%q", got)
	}
}

// ── the gateway answer ────────────────────────────────────────────────────

func TestParseDigestReadsV3SectionsAndStillReadsV2(t *testing.T) {
	d, err := parseDigest([]byte(`{"version":3,"top":{"kind":"sp","text":"x"},"sections":[{"key":"owner","emoji":"🙋","title":"Ждут тебя","order":40,"items":[{"n":1,"primary":"p"}],"more":{"label":"…ещё 1","items":[]},"note":null}],"failed":["SP"],"buttons":[{"label":"1 · В задачу","action_id":"a00000000001","row":0,"section":"promises"}]}`))
	if err != nil || d.Version != 3 || len(d.V3) != 1 || d.V3[0].Items[0].N != 1 || d.V3[0].More == nil || d.Top.Text != "x" || d.Failed[0] != "SP" || d.Buttons[0].Section != "promises" {
		t.Fatalf("%+v %v", d, err)
	}
	// v2: `sections` is a list of strings and is not read as sections
	d, err = parseDigest([]byte(blocksDigest))
	if err != nil || d.Version != 0 || d.V3 != nil || len(d.Blocks) != 4 {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := parseDigest([]byte(`{"version":3,"sections":["not","objects"]}`)); err == nil {
		t.Fatal("a v3 answer with string sections must be an error (the digest then says the gateway did not answer)")
	}
}

// The whole path: the fake gateway answers v3, statusbot draws it, sends it with the keyboard.
func TestDigestWithAV3GatewayEndToEnd(t *testing.T) {
	e := newDigestEnv(t, true)
	e.at(10, 0)
	e.gw.notices = `{"notices":[{"id":"aaaaaaaaaaaa","state":"pending","first_seen_at":1700000000,"hash16":"0123456789abcdef"}]}`
	raw, err := os.ReadFile(filepath.Join(goldenDir, "mock-a.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c goldenCase
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	e.gw.digest = string(c.Gateway)
	send := sentDigest(t, e)
	text := send.Form.Get("text")
	if send.Form.Get("parse_mode") != "HTML" {
		t.Fatal("not HTML")
	}
	if !strings.HasPrefix(text, "<b>Сводка на 10:00 · главное: страховка (висит с 17.11)</b>\n\n📌 <b>Сегодня</b>") || !strings.Contains(text, "🙋 <b>Ждут тебя</b>\n🔐 ждут решения: 1\n1. Ответь на 9 вопросов да/нет") {
		t.Fatalf("unexpected message:\n%s", text)
	}
	if strings.Contains(text, "Без новостей") || strings.Contains(text, "нет данных") || strings.Contains(text, "🛰") {
		t.Fatalf("v3 has no coverage lines and no VPN block without a configured source:\n%s", text)
	}
	if rows := markupOf(t, send.Form); len(rows) != 4 || len(rows[0]) != 2 {
		t.Fatalf("keyboard: %+v", rows)
	}
	// a scheduled send says the date
	now := e.at(10, 0)
	sent, err := e.bot.sendScheduledDigest()
	if err != nil || !sent {
		t.Fatalf("sent=%v err=%v", sent, err)
	}
	if sends := e.tg.of("sendMessage"); len(sends) != 2 || !strings.HasPrefix(sends[1].Form.Get("text"), "<b>☀️ Пт 20.11 · главное: страховка (висит с 17.11)</b>\n\n") {
		t.Fatalf("the scheduled head is wrong at %v: %+v", now, sends)
	}
	// the tap path is unchanged: two buttons in a row, the pressed row is replaced by the mark
	cq := digestCb(testOwner, testOwner, 7, "a:a00000000001", []button{{Text: "1 · В задачу", CallbackData: "a:a00000000001"}, {Text: "1 · Не надо", CallbackData: "a:a00000000002"}})
	e.tap(cq)
	if got := lastEdit(t, e); len(got) != 1 || got[0][0].Text != "✅ 1 · В задачу" {
		t.Fatalf("the pressed row: %+v", got)
	}
}

// Deploy order does not matter: a v2 answer is rendered as before (the greeting head, the coverage lines).
func TestAV2GatewayAnswerIsStillRenderedAsBefore(t *testing.T) {
	e := newDigestEnv(t, true)
	e.at(10, 0)
	e.gw.digest = blocksDigest
	e.gw.notices = `{"notices":[]}`
	text, _ := e.bot.digestMessageAt(e.bot.clockNow(), true)
	for _, w := range []string{"☀️ <b>Доброе утро</b> · пт 20 ноября", "📋 Сегодня в SP: 2", "💬 Telegram без ответа: 8", "✅ Без новостей: обещания, решения", "⚠️ нет данных: VPN"} {
		if !strings.Contains(text, w) {
			t.Errorf("v2 rendering lacks %q:\n%s", w, text)
		}
	}
}

// ── the VPN source ────────────────────────────────────────────────────────

func vpnEnv(t *testing.T) (*Bot, string) {
	t.Helper()
	dir := t.TempDir()
	return &Bot{cfg: Config{VPNDigestDir: dir}}, dir
}

func writeVPN(t *testing.T, dir, day, body string) string {
	t.Helper()
	d := filepath.Join(dir, day)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, vpnOwnerFile)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func belgrade(h, m int) time.Time { return time.Date(2026, 11, 22, h, m, 0, 0, digestLocation()) }

func TestVPNOwnerItemsAreReadFromTodaysFile(t *testing.T) {
	b, dir := vpnEnv(t)
	p := writeVPN(t, dir, "2026-11-22", `{"version":1,"date":"2026-11-22","items":[
		{"text":"Смени IP фронтов: Германия 4 (lapa)","why":"упали","since":"2026-11-22"},
		{"text":"  Проверь   2 узла \n","why":"","since":"2026-11-20"},
		{"text":"","why":"empty text is skipped"},
		{"text":"Реши <это> & то","since":"not a date"}]}`)
	at := time.Date(2026, 11, 22, 5, 48, 0, 0, time.UTC) // 06:48 in Belgrade
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	blk, failed := b.vpnOwnerItems(belgrade(10, 0))
	if failed || blk == nil || blk.At != "06:48" || len(blk.Items) != 3 {
		t.Fatalf("%+v failed=%v", blk, failed)
	}
	if blk.Items[0].Primary != "Смени IP фронтов: Германия 4 (lapa)" || blk.Items[0].Secondary != "" {
		t.Errorf("an item proposed today has no age: %+v", blk.Items[0])
	}
	if blk.Items[1].Primary != "Проверь 2 узла" || blk.Items[1].Secondary != "с 20.11" {
		t.Errorf("an older item says since when: %+v", blk.Items[1])
	}
	if blk.Items[2].Primary != "Реши <это> & то" || blk.Items[2].Secondary != "" {
		t.Errorf("%+v", blk.Items[2])
	}
	// the send time of the digest wins over the file's
	sent := time.Date(2026, 11, 22, 5, 52, 0, 0, time.UTC)
	sp := filepath.Join(dir, "2026-11-22", vpnSentFile)
	if err := os.WriteFile(sp, []byte(`{"message_id":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sp, sent, sent); err != nil {
		t.Fatal(err)
	}
	if blk, _ = b.vpnOwnerItems(belgrade(10, 0)); blk == nil || blk.At != "06:52" {
		t.Fatalf("%+v", blk)
	}
	// and it is drawn escaped, under a title with the time
	text, _ := composeDigest(digestInput{Now: belgrade(10, 0), Scheduled: true, VPN: blk})
	if !strings.Contains(text, "🛰 <b>VPN: ждёт решения</b> (дайджест 06:52)\n• Смени IP фронтов: Германия 4 (lapa)\n• Проверь 2 узла\n<i>с 20.11</i>\n• Реши &lt;это&gt; &amp; то") {
		t.Fatalf("unexpected message:\n%s", text)
	}
}

// The deadline is one UTC minute (07:55: 25 min after the summer 09:30 Belgrade run), so daylight saving does not move it.
func TestVPNMissingFileIsSilentBeforeTheUTCDeadlineAndAFailedSourceAfter(t *testing.T) {
	b, dir := vpnEnv(t)
	for _, c := range []struct {
		h, m   int
		failed bool
	}{{0, 10, false}, {6, 45, false}, {7, 54, false}, {7, 55, true}, {10, 0, true}, {23, 59, true}} {
		at := time.Date(2026, 11, 22, c.h, c.m, 0, 0, time.UTC)
		blk, failed := b.vpnOwnerItems(at)
		if blk != nil || failed != c.failed {
			t.Errorf("%02d:%02d UTC no day directory: block=%v failed=%v, want failed=%v", c.h, c.m, blk, failed, c.failed)
		}
	}
	// summer: the run is 09:30 Belgrade (07:30 UTC), so 09:00 and 09:30 Belgrade (07:00 and 07:30 UTC) are before the deadline
	for _, loc := range []time.Time{time.Date(2026, 7, 22, 9, 0, 0, 0, digestLocation()), time.Date(2026, 7, 22, 9, 30, 0, 0, digestLocation())} {
		if blk, failed := b.vpnOwnerItems(loc); blk != nil || failed {
			t.Errorf("%v: a run that has not started yet is not a failure (block=%v failed=%v)", loc, blk, failed)
		}
	}
	// a configured deadline overrides the default
	b.cfg.VPNDueUTCMinutes = 8 * 60
	if _, failed := b.vpnOwnerItems(time.Date(2026, 11, 22, 7, 59, 0, 0, time.UTC)); failed {
		t.Error("the configured deadline is 08:00 UTC")
	}
	if _, failed := b.vpnOwnerItems(time.Date(2026, 11, 22, 8, 0, 0, 0, time.UTC)); !failed {
		t.Error("the configured deadline is 08:00 UTC")
	}
	b.cfg.VPNDueUTCMinutes = 0
	// the day directory exists (the run started) but the writer has not written the file yet
	if err := os.MkdirAll(filepath.Join(dir, "2026-11-22"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, failed := b.vpnOwnerItems(belgrade(7, 0)); failed { // 06:00 UTC
		t.Error("before the deadline a missing file is not a failure")
	}
	if _, failed := b.vpnOwnerItems(belgrade(9, 0)); !failed { // 08:00 UTC
		t.Error("after the deadline a missing file is a failed source")
	}
	// yesterday's file is not today's
	writeVPN(t, dir, "2026-11-21", `{"version":1,"items":[{"text":"вчера"}]}`)
	if blk, failed := b.vpnOwnerItems(belgrade(10, 0)); blk != nil || !failed {
		t.Errorf("yesterday's file was read: %+v failed=%v", blk, failed)
	}
	// no source configured: nothing, and not a failure
	if blk, failed := (&Bot{}).vpnOwnerItems(belgrade(10, 0)); blk != nil || failed {
		t.Errorf("%+v %v", blk, failed)
	}
}

func TestVPNNothingWaitingIsNoBlockAndABrokenFileIsAFailedSource(t *testing.T) {
	b, dir := vpnEnv(t)
	writeVPN(t, dir, "2026-11-22", `{"version":1,"date":"2026-11-22","items":[]}`)
	if blk, failed := b.vpnOwnerItems(belgrade(10, 0)); blk != nil || failed {
		t.Fatalf("an empty list draws nothing and is no failure: %+v %v", blk, failed)
	}
	for name, body := range map[string]string{
		"not json": "<html>", "wrong version": `{"version":2,"items":[]}`, "no version": `{"items":[]}`, "wrong type": `{"version":1,"items":"x"}`,
		"too big": `{"version":1,"items":[{"text":"` + strings.Repeat("я", vpnFileMax) + `"}]}`,
	} {
		writeVPN(t, dir, "2026-11-22", body)
		if blk, failed := b.vpnOwnerItems(belgrade(10, 0)); blk != nil || !failed {
			t.Errorf("%s: %+v failed=%v", name, blk, failed)
		}
		// the same file before 07:30 is already broken: that is not «not written yet»
	}
	// many items, long texts: capped
	var items []string
	for i := 0; i < 30; i++ {
		items = append(items, fmt.Sprintf(`{"text":"%s"}`, strings.Repeat("щ", 400)))
	}
	writeVPN(t, dir, "2026-11-22", `{"version":1,"items":[`+strings.Join(items, ",")+`]}`)
	blk, failed := b.vpnOwnerItems(belgrade(10, 0))
	if failed || blk == nil || len(blk.Items) != vpnItemMax || runeLen(blk.Items[0].Primary) > vpnItemRunes {
		t.Fatalf("%v %d", failed, len(blk.Items))
	}
}

// The model wrote the directory: a link to a file of the owner's (a secret) must never be read and drawn.
func TestVPNRefusesSymlinks(t *testing.T) {
	b, dir := vpnEnv(t)
	secret := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(secret, []byte(`{"version":1,"items":[{"text":"TOP-SECRET"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "2026-11-22"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "2026-11-22", vpnOwnerFile)); err != nil {
		t.Fatal(err)
	}
	if blk, failed := b.vpnOwnerItems(belgrade(10, 0)); blk != nil || !failed {
		t.Fatalf("a symlinked file was read: %+v failed=%v", blk, failed)
	}
	// a symlinked day directory
	b2, dir2 := vpnEnv(t)
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, vpnOwnerFile), []byte(`{"version":1,"items":[{"text":"TOP-SECRET"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir2, "2026-11-22")); err != nil {
		t.Fatal(err)
	}
	if blk, failed := b2.vpnOwnerItems(belgrade(10, 0)); blk != nil || !failed {
		t.Fatalf("a symlinked directory was read: %+v failed=%v", blk, failed)
	}
}

// The whole path with a source: the digest says «VPN: ждёт решения» and a missing file after 07:30 is a failed source.
func TestDigestEndToEndWithTheVPNSource(t *testing.T) {
	e := newDigestEnv(t, true)
	dir := t.TempDir()
	e.bot.cfg.VPNDigestDir = dir
	e.gw.digest = `{"version":3,"top":null,"sections":[],"failed":[],"buttons":[],"text":"","empty":true,"stale":false,"legion_data":"ok"}`
	e.gw.notices = `{"notices":[]}`
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, digestLocation())
	e.bot.clock = func() time.Time { return now }
	text, _ := e.bot.digestMessageAt(now, true)
	if !strings.Contains(text, "⚠️ не смог прочитать: VPN") || strings.Contains(text, "ничего не запланировано") {
		t.Fatalf("a missing file after 07:30:\n%s", text)
	}
	writeVPN(t, dir, "2026-11-22", `{"version":1,"items":[{"text":"Проверь 2 узла"}]}`)
	text, _ = e.bot.digestMessageAt(now, true)
	if !strings.Contains(text, "🛰 <b>VPN: ждёт решения</b> (дайджест ") || !strings.Contains(text, "\n• Проверь 2 узла") || strings.Contains(text, "не смог прочитать") {
		t.Fatalf("with the file:\n%s", text)
	}
}

// ── review 2: trim scope, keyboard plan, homelab, FIFO ────────────────────

func btn(label string, id int, row int, section string) digestButton {
	return digestButton{Label: label, ActionID: fmt.Sprintf("e%011x", id), Row: row, Section: section}
}

// promiseRows is the gateway's buttons for promises 1..n (two per row, from row `row0`) and `others` «N · это другое» rows after
// them (the note's lines are numbered on after the promises).
func promiseRows(n, others, row0 int) []digestButton {
	var bs []digestButton
	id := row0 * 10
	for i := 1; i <= n; i++ {
		bs = append(bs, btn(fmt.Sprintf("%d · В задачу", i), id+1, row0+i-1, keyPromises), btn(fmt.Sprintf("%d · Не надо", i), id+2, row0+i-1, keyPromises))
		id += 10
	}
	for i := 0; i < others; i++ {
		bs = append(bs, btn(fmt.Sprintf("%d · это другое", n+i+1), id+1, row0+n+i, keyPromises))
		id += 10
	}
	return bs
}

func promiseSection(visible, hidden, note int, width int) v3Section {
	text := func(i int) string { return fmt.Sprintf("Обещание %d %s", i, strings.Repeat("я", width)) }
	s := v3Section{Key: keyPromises, Emoji: "🤝", Title: "Новые обещания", Order: 60}
	for i := 1; i <= visible; i++ {
		s.Items = append(s.Items, v3Item{N: i, Primary: text(i)})
	}
	if hidden > 0 {
		s.More = &v3Expand{Label: fmt.Sprintf("…ещё %d", hidden)}
		for i := 1; i <= hidden; i++ {
			s.More.Items = append(s.More.Items, v3Item{N: visible + i, Primary: text(visible + i)})
		}
	}
	if note > 0 {
		s.Note = &v3Expand{Label: fmt.Sprintf("уже в работе: %d", note)}
		for i := 1; i <= note; i++ {
			s.Note.Items = append(s.Note.Items, v3Item{N: visible + hidden + i, Primary: fmt.Sprintf("«Обещание %d» → тред", i)})
		}
	}
	return s
}

// Review 2 #1: a collapsed backlog of promises (no buttons) is trimmed like any other `more` before 🙋, 🛰 and 📌 lose a line.
func TestACollapsedPromiseBacklogIsTrimmedBeforeTheSectionsAboveIt(t *testing.T) {
	owner := v3Section{Key: keyOwner, Emoji: "🙋", Title: "Ждут тебя", Order: 40}
	for i := 1; i <= 5; i++ {
		owner.Items = append(owner.Items, v3Item{N: i, Primary: fmt.Sprintf("owner-%d шаг", i), Secondary: "Поток · с 21.11"})
	}
	gw := &gatewayDigest{Version: 3, V3: []v3Section{owner, promiseSection(5, 45, 0, 60)}, Buttons: promiseRows(5, 0, 0)}
	in := digestInput{Now: belgrade(10, 0), Scheduled: true, GW: gw, VPN: &vpnBlock{At: "06:48", Items: []v3Item{{Primary: "vpn-1 проверь узел"}}}}
	text, markup := composeDigest(in)
	if visibleLen(text) > maxMessageChars {
		t.Fatalf("%d units", visibleLen(text))
	}
	if n := strings.Count(text, "owner-"); n != 5 || !strings.Contains(text, "vpn-1 проверь узел") {
		t.Errorf("🙋 (%d of 5 items) or 🛰 lost lines while 40 promises without buttons were still there:\n%s", n, text)
	}
	if n := strings.Count(text, "Обещание "); n < 5 || n >= 50 {
		t.Errorf("%d promise lines: the five visible ones stay, the collapsed ones give way", n)
	}
	for i := 1; i <= 5; i++ {
		if !strings.Contains(text, fmt.Sprintf("\n%d. Обещание %d ", i, i)) {
			t.Errorf("visible promise %d is gone", i)
		}
	}
	if len(markupRows(t, markup)) != 5 {
		t.Errorf("the five visible promises keep their rows: %s", markup)
	}
}

// Review 2 #2: the keyboard is planned against Telegram's 100 buttons, not an arbitrary 20 rows.
func TestEveryRowOfAnAveragePlanReachesTheKeyboard(t *testing.T) {
	var bs []digestButton
	row := 0
	for i := 0; i < 5; i++ { // question options
		bs = append(bs, btn("Да", row*10+1, row, "questions"), btn("Нет", row*10+2, row, "questions"))
		row++
	}
	for i := 0; i < 6; i++ { // study proposals
		bs = append(bs, btn("Создать", row*10+1, row, "study"), btn("Отклонить", row*10+2, row, "study"))
		row++
	}
	bs = append(bs, promiseRows(5, 8, row)...)
	gw := &gatewayDigest{Version: 3, V3: []v3Section{promiseSection(5, 0, 8, 10)}, Buttons: bs}
	_, markup := composeDigest(digestInput{Now: belgrade(10, 0), Scheduled: true, GW: gw})
	if rows := markupRows(t, markup); len(rows) != 5+6+5+8 {
		t.Fatalf("%d rows reached the keyboard, want 24", len(rows))
	}
}

// When the buttons are over Telegram's limit, promises become invisible (text lines and buttons together); no row is dropped alone.
func TestWhenTheButtonsDoNotFitFewerPromisesAreVisible(t *testing.T) {
	var bs []digestButton
	for i := 0; i < 42; i++ { // 84 question buttons
		bs = append(bs, btn("Да", i*10+1, i, "questions"), btn("Нет", i*10+2, i, "questions"))
	}
	bs = append(bs, promiseRows(5, 8, 42)...) // 10 + 8 buttons: 102 in all
	q := v3Section{Key: "questions", Emoji: "❓", Title: "Вопросы к тебе: 40", Order: 30, Items: []v3Item{{N: 1, Primary: "Вопрос"}}}
	gw := &gatewayDigest{Version: 3, V3: []v3Section{q, promiseSection(5, 0, 8, 10)}, Buttons: bs}
	text, markup := composeDigest(digestInput{Now: belgrade(10, 0), Scheduled: true, GW: gw})
	rows := markupRows(t, markup)
	total := 0
	for _, r := range rows {
		total += len(r)
	}
	if total > maxBriefButtons || len(rows) != 42+4+8 {
		t.Fatalf("%d buttons in %d rows, want at most 100 in 54 (promise 5 demoted, every other row kept)", total, len(rows))
	}
	if strings.Contains(markup, "5 · В задачу") || !strings.Contains(markup, "4 · В задачу") {
		t.Error("the last visible promise is the one that gives way")
	}
	// its text line is in the collapsed quote now, not among the visible items
	if !strings.Contains(text, "\n4. Обещание 4 ") || !strings.Contains(text, "<blockquote expandable>…ещё 1\n5. Обещание 5 ") {
		t.Errorf("promise 5 must move to `more` with its text line:\n%s", text)
	}
}

func TestPlanButtonsFollowsTheVisiblePromisesAndTheNoteLines(t *testing.T) {
	bs := promiseRows(3, 3, 0)
	bs = append(bs, btn("Уже есть", 900, 20, keyPromises), btn("✖", 901, 20, keyPromises)) // a row that lost its number: dropped
	sec := promiseSection(2, 1, 2, 5)                                                      // promises 1,2 visible, 3 collapsed, two note lines
	got := planButtons(bs, []v3Section{sec})
	var labels []string
	for _, b := range got {
		labels = append(labels, b.Label)
	}
	want := "1 · В задачу|1 · Не надо|2 · В задачу|2 · Не надо|4 · это другое|5 · это другое" // note lines are 4 and 5
	if strings.Join(labels, "|") != want {
		t.Fatalf("%s\nwant %s", strings.Join(labels, "|"), want)
	}
}

// Review 2 #5: the 🏠 alarm is the last of the sections without buttons to give way.
func TestHomelabAlarmsAreTrimmedAfterTheOtherSectionsWithoutButtons(t *testing.T) {
	in, _ := busyBrief(70)
	in.Homelab = []string{"сбой юнитов: a, b", "Бэкапы: Фото: r1: 3d"}
	text, _ := composeDigest(in)
	if visibleLen(text) > maxMessageChars {
		t.Fatalf("%d units", visibleLen(text))
	}
	if !strings.Contains(text, "• сбой юнитов: a, b") || !strings.Contains(text, "• Бэкапы: Фото: r1: 3d") {
		t.Errorf("the 🏠 lines were trimmed while other sections still had items:\n%s", text)
	}
	if strings.Contains(text, "sp_today-1 ") && strings.Count(text, "vpn-") > 0 {
		t.Errorf("🛰 items must be gone before 🏠 loses a line:\n%s", text)
	}
}

// Review 2 #4: a FIFO where the file belongs must not hang the read, and the opened descriptor is checked again.
func TestVPNFifoIsRefusedWithoutBlocking(t *testing.T) {
	b, dir := vpnEnv(t)
	if err := os.MkdirAll(filepath.Join(dir, "2026-11-22"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "2026-11-22", vpnOwnerFile), 0o644); err != nil {
		t.Skip("no mkfifo here:", err)
	}
	done := make(chan bool, 1)
	go func() {
		blk, failed := b.vpnOwnerItems(belgrade(10, 0))
		done <- blk == nil && failed
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("a FIFO must be a failed source")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reading a FIFO blocks")
	}
}
