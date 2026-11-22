package main

import (
	"encoding/json"
	"html"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// entitiesOfHTML turns the message HTML statusbot sends into what Telegram holds after parsing it: the plain text and the
// entities, offsets in UTF-16 units (the supported subset: b, i, s, a, blockquote expandable). It is what a tapped message
// carries back in `callback_query.message`.
func entitiesOfHTML(t *testing.T, src string) tgText {
	t.Helper()
	tagRe := regexp.MustCompile(`<(/?)([a-z]+)((?:\s[^<>]*)?)>`)
	type open struct {
		typ, url string
		start    int
	}
	var stack []open
	var out tgText
	var u16len int
	pos := 0
	emit := func(raw string) {
		s := html.UnescapeString(raw)
		out.Text += s
		u16len += utf16Len(s)
	}
	for _, m := range tagRe.FindAllStringSubmatchIndex(src, -1) {
		emit(src[pos:m[0]])
		pos = m[1]
		closing, name, attrs := src[m[2]:m[3]] == "/", src[m[4]:m[5]], src[m[6]:m[7]]
		if !closing {
			o := open{start: u16len}
			switch name {
			case "b":
				o.typ = "bold"
			case "i":
				o.typ = "italic"
			case "s":
				o.typ = "strikethrough"
			case "a":
				o.typ = "text_link"
				if hm := regexp.MustCompile(`href="([^"]*)"`).FindStringSubmatch(attrs); hm != nil {
					o.url = html.UnescapeString(hm[1])
				}
			case "blockquote":
				o.typ = "blockquote"
				if strings.Contains(attrs, "expandable") {
					o.typ = "expandable_blockquote"
				}
			default:
				t.Fatalf("tag %s is not in the test subset", name)
			}
			stack = append(stack, o)
			continue
		}
		o := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		out.Entities = append(out.Entities, tgEntity{Type: o.typ, Offset: o.start, Length: u16len - o.start, URL: o.url})
	}
	emit(src[pos:])
	sortEntities(out.Entities)
	return out
}

func mockAText(t *testing.T) tgText {
	t.Helper()
	text, _ := composeDigest(goldenInputs(t)["mock-a"].input(t))
	return entitiesOfHTML(t, text)
}

func lineOf(text string, prefix string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

func TestStrikeLineStrikesTheWholeLineAddsTheOutcomeAndShiftsWhatFollows(t *testing.T) {
	orig := mockAText(t)
	got, ok := strikeLine(orig, 2, "убрано")
	if !ok {
		t.Fatal("promise 2 was not found")
	}
	if l := lineOf(got.Text, "2. Отдать"); l != "2. Отдать Val наличными за кино · 17.11 → убрано" {
		t.Fatalf("the line: %q", l)
	}
	// the lines of 🙋 with the same numbers are untouched
	if lineOf(got.Text, "2. Войди") != lineOf(orig.Text, "2. Войди") {
		t.Fatal("the 🙋 line 2 changed")
	}
	u := toU16(got.Text)
	var strike *tgEntity
	for i := range got.Entities {
		if got.Entities[i].Type == "strikethrough" {
			strike = &got.Entities[i]
		}
	}
	if strike == nil {
		t.Fatal("no strikethrough entity")
	}
	if s := fromU16(u[strike.Offset : strike.Offset+strike.Length]); s != "2. Отдать Val наличными за кино · 17.11" {
		t.Fatalf("the strike covers %q (the original line, not the outcome)", s)
	}
	d := utf16Len(" → убрано")
	byType := func(es []tgEntity, typ string) []tgEntity {
		var o []tgEntity
		for _, e := range es {
			if e.Type == typ {
				o = append(o, e)
			}
		}
		return o
	}
	// the expandable quote of «уже в работе» comes after the line: it moved by the length of the insertion, its length is the same
	oq, nq := byType(orig.Entities, "expandable_blockquote"), byType(got.Entities, "expandable_blockquote")
	if len(oq) != len(nq) || len(nq) == 0 {
		t.Fatalf("quotes: %v %v", oq, nq)
	}
	for i := range nq {
		if nq[i].Offset != oq[i].Offset+d || nq[i].Length != oq[i].Length {
			t.Errorf("quote %d: was %+v, now %+v (want a shift of %d)", i, oq[i], nq[i], d)
		}
	}
	// every entity still covers the same words (checked by slicing the text with its offsets)
	for _, e := range got.Entities {
		if e.Offset < 0 || e.Offset+e.Length > len(u) {
			t.Fatalf("entity out of range: %+v", e)
		}
	}
	for i, e := range orig.Entities {
		if e.Type != "text_link" {
			continue
		}
		var moved *tgEntity
		for j := range got.Entities {
			if got.Entities[j].Type == "text_link" && got.Entities[j].URL == e.URL {
				moved = &got.Entities[j]
			}
		}
		if moved == nil || fromU16(u[moved.Offset:moved.Offset+moved.Length]) != fromU16(toU16(orig.Text)[e.Offset:e.Offset+e.Length]) {
			t.Errorf("link %d lost its words", i)
		}
	}
	// the same promise tapped again changes nothing
	if again, ok := strikeLine(got, 2, "убрано"); ok || !reflect.DeepEqual(again, got) {
		t.Error("a second strike changed the message")
	}
	// a promise that is not there (hidden in `more`, or not drawn) is not struck
	if _, ok := strikeLine(orig, 9, "убрано"); ok {
		t.Error("struck a line that does not exist")
	}
}

func TestUnstrikeLineRestoresTheMessageExactly(t *testing.T) {
	orig := mockAText(t)
	struck, _ := strikeLine(orig, 1, "задача в SP")
	struck, _ = strikeLine(struck, 3, "убрано")
	back, ok := unstrikeLine(struck, 1)
	if !ok {
		t.Fatal("not unstruck")
	}
	if lineOf(back.Text, "1. Починить") != lineOf(orig.Text, "1. Починить") || lineOf(back.Text, "3. Проверить") == lineOf(orig.Text, "3. Проверить") {
		t.Fatalf("only promise 1 comes back:\n%s", back.Text)
	}
	back, ok = unstrikeLine(back, 3)
	if !ok || back.Text != orig.Text || !reflect.DeepEqual(back.Entities, orig.Entities) {
		t.Fatalf("not the original message:\n%s\n%+v\nwant\n%+v", back.Text, back.Entities, orig.Entities)
	}
	if _, ok := unstrikeLine(back, 1); ok {
		t.Error("a line that is not struck was changed")
	}
}

func TestStrikeLineCountsInUTF16UnitsAfterEmojiAndInsideALongLine(t *testing.T) {
	// 🤝 and ⚠️ before the line and a non-BMP character inside it: byte or rune offsets would put the strike in the wrong place
	src := "<b>☀️ Вс 22.11</b>\n\n⚠️ не смог прочитать: SP\n\n🤝 <b>Новые обещания</b>\n1. Починить 𝕍𝕡𝕟 Нику · <i>Nik, 04.11</i>\n2. Другое\n"
	got, ok := strikeLine(entitiesOfHTML(t, src), 1, "в SP")
	if !ok {
		t.Fatal("not found")
	}
	var strike tgEntity
	for _, e := range got.Entities {
		if e.Type == "strikethrough" {
			strike = e
		}
	}
	u := toU16(got.Text)
	if s := fromU16(u[strike.Offset : strike.Offset+strike.Length]); s != "1. Починить 𝕍𝕡𝕟 Нику · Nik, 04.11" {
		t.Fatalf("the strike covers %q", s)
	}
	for _, e := range got.Entities {
		if e.Type == "italic" && fromU16(u[e.Offset:e.Offset+e.Length]) != "Nik, 04.11" {
			t.Fatalf("the italic moved: %q", fromU16(u[e.Offset:e.Offset+e.Length]))
		}
	}
}

// ── the tap path ──────────────────────────────────────────────────────────

func digestCbText(mid int64, data string, m tgText, rows ...[]button) callbackQuery {
	var c callbackQuery
	raw, _ := json.Marshal(map[string]any{"id": "cb1", "from": map[string]any{"id": testOwner}, "data": data,
		"message": map[string]any{"message_id": mid, "chat": map[string]any{"id": testOwner}, "text": m.Text, "entities": m.Entities,
			"reply_markup": map[string]any{"inline_keyboard": rows}}})
	if err := json.Unmarshal(raw, &c); err != nil {
		panic(err)
	}
	return c
}

func mockAKeyboard(t *testing.T) [][]button {
	t.Helper()
	_, markup := composeDigest(goldenInputs(t)["mock-a"].input(t))
	return markupRows(t, markup)
}

func lastTextEdit(t *testing.T, e *digestEnv) (tgText, [][]button) {
	t.Helper()
	edits := e.tg.of("editMessageText")
	if len(edits) == 0 {
		t.Fatal("the message text was not edited")
	}
	f := edits[len(edits)-1].Form
	var es []tgEntity
	if err := json.Unmarshal([]byte(f.Get("entities")), &es); err != nil {
		t.Fatalf("entities: %v", err)
	}
	if f.Get("parse_mode") != "" {
		t.Error("an edit with entities must not set parse_mode")
	}
	return tgText{Text: f.Get("text"), Entities: es}, markupOf(t, f)
}

func labels(rows [][]button) string {
	var rs []string
	for _, r := range rows {
		var ls []string
		for _, b := range r {
			ls = append(ls, b.Text)
		}
		rs = append(rs, strings.Join(ls, "|"))
	}
	return strings.Join(rs, ";")
}

const (
	tapAccept = `{"ok":true,"status_text":"Готово","state":"done","mark":"1 · в SP","line":{"n":1,"outcome":"задача в SP"}}`
	tapDrop   = `{"ok":true,"status_text":"Готово","state":"done","mark":"2 · убрано","done_glyph":"✖","line":{"n":2,"outcome":"убрано"},"undo":{"action_id":"c00000000002","label":"↩ 2 · вернуть"}}`
)

func TestATapOnAddToTasksStrikesTheLineAndLeavesTheMarkAloneWithNoUndo(t *testing.T) {
	e := newDigestEnv(t, true)
	orig := mockAText(t)
	rows := mockAKeyboard(t)
	e.gw.tapBody = tapAccept
	e.tap(digestCbText(55, "a:a00000000001", orig, rows...))
	text, kb := lastTextEdit(t, e)
	if l := lineOf(text.Text, "1. Починить"); l != "1. Починить VPN Нику · Nik, 04.11 → задача в SP" {
		t.Fatalf("the line: %q", l)
	}
	if got := labels(kb); got != "✅ 1 · в SP;2 · В задачу|2 · Не надо;3 · В задачу|3 · Не надо;5 · это другое" {
		t.Fatalf("keyboard %q", got)
	}
	if kb[0][0].CallbackData != "x:a00000000001" {
		t.Fatalf("the mark is inert: %+v", kb[0])
	}
	if n := len(e.tg.of("editMessageReplyMarkup")); n != 0 {
		t.Fatalf("one edit carries the text and the keyboard, got %d separate keyboard edits", n)
	}
	if e.tg.of("editMessageText")[0].Form.Get("message_id") != "55" {
		t.Fatal("wrong message")
	}
}

func TestADismissLeavesAStruckLineAndACrossMark(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = tapDrop
	e.tap(digestCbText(55, "a:a00000000004", mockAText(t), mockAKeyboard(t)...))
	text, kb := lastTextEdit(t, e)
	if lineOf(text.Text, "2. Отдать") != "2. Отдать Val наличными за кино · 17.11 → убрано" {
		t.Fatalf("the line: %q", lineOf(text.Text, "2. Отдать"))
	}
	if kb[1][0].Text != "✖ 2 · убрано" || kb[1][1].Text != "↩ 2 · вернуть" {
		t.Fatalf("row: %+v", kb[1])
	}
}

func TestUndoPutsTheLineAndTheTwoButtonsBack(t *testing.T) {
	e := newDigestEnv(t, true)
	orig := mockAText(t)
	rows := mockAKeyboard(t)
	e.gw.tapBody = tapDrop
	e.tap(digestCbText(55, "a:a00000000004", orig, rows...))
	// the owner presses «↩ 2 · вернуть»: Telegram sends the message as it was last edited
	struck, kb := lastTextEdit(t, e)
	e.tg.mu.Lock()
	e.tg.calls = nil
	e.tg.mu.Unlock()
	e.gw.tapBody = `{"ok":true,"status_text":"Вернул","state":"done","restore":{"n":2,"buttons":[{"label":"2 · В задачу","action_id":"a00000000003"},{"label":"2 · Не надо","action_id":"a00000000004"}]}}`
	e.tap(digestCbText(55, "a:c00000000002", struck, kb...))
	back, kb2 := lastTextEdit(t, e)
	if back.Text != orig.Text || !reflect.DeepEqual(back.Entities, orig.Entities) {
		t.Fatalf("the message is not as it was:\n%s", back.Text)
	}
	if got := labels(kb2); got != "1 · В задачу|1 · Не надо;2 · В задачу|2 · Не надо;3 · В задачу|3 · Не надо;5 · это другое" {
		t.Fatalf("keyboard %q", got)
	}
	if kb2[1][0].CallbackData != "a:a00000000003" || kb2[1][1].CallbackData != "a:a00000000004" {
		t.Fatalf("the restored buttons press again: %+v", kb2[1])
	}
}

// An undo that does not end done never replaces the mark: only the undo button goes.
func TestAnUndoThatFailsIsQueuedOrHasNoGatewayKeepsTheMark(t *testing.T) {
	for name, c := range map[string]struct {
		code int
		body string
		down bool
		row  string
	}{
		"refused": {200, `{"ok":false,"status_text":"Не получилось: обещание не найдено","state":"failed"}`, false, "✖ 2 · убрано"},
		"queued":  {200, `{"ok":true,"status_text":"Сделаю","state":"queued"}`, false, "✖ 2 · убрано"},
		"running": {200, `{"ok":true,"status_text":"Уже делаю","state":"running"}`, false, "✖ 2 · убрано"},
		"expired": {410, `{"ok":false,"status_text":"Кнопка устарела","state":"expired"}`, false, "✖ 2 · убрано"},
		"down":    {200, ``, true, "✖ 2 · убрано|↩ 2 · вернуть"}, // the undo button stays: pressing it again is the retry
	} {
		t.Run(name, func(t *testing.T) {
			e := newDigestEnv(t, true)
			e.gw.tapBody = tapDrop
			e.tap(digestCbText(55, "a:a00000000004", mockAText(t), mockAKeyboard(t)...))
			struck, kb := lastTextEdit(t, e)
			e.gw.tapCode, e.gw.tapBody, e.gw.down = c.code, c.body, c.down
			e.tap(digestCbText(55, "a:c00000000002", struck, kb...))
			if c.down { // nothing is edited at all: the first (text) edit is the only one
				if n := len(e.tg.of("editMessageReplyMarkup")) + len(e.tg.of("editMessageText")); n != 1 {
					t.Fatalf("the row was edited while the gateway was down: %d edits", n)
				}
				return
			}
			rows := lastEdit(t, e)
			if got := labels(rows[1:2]); got != c.row {
				t.Fatalf("row %q, want %q", got, c.row)
			}
			if strings.Contains(labels(rows), "⚠️") {
				t.Fatalf("a refusal replaced a mark: %s", labels(rows))
			}
		})
	}
}

func TestTwoTapsOnOneMessageKeepEachOthersStrikes(t *testing.T) {
	e := newDigestEnv(t, true)
	orig := mockAText(t)
	rows := mockAKeyboard(t)
	e.gw.tapBody = tapAccept
	e.ap.callback(digestCbText(55, "a:a00000000001", orig, rows...))
	e.ap.wg.Wait()
	e.gw.tapBody = tapDrop
	// the second press carries the message Telegram had BEFORE the first edit
	e.ap.callback(digestCbText(55, "a:a00000000004", orig, rows...))
	e.ap.wg.Wait()
	text, kb := lastTextEdit(t, e)
	if !strings.Contains(text.Text, "1. Починить VPN Нику · Nik, 04.11 → задача в SP") || !strings.Contains(text.Text, "2. Отдать Val наличными за кино · 17.11 → убрано") {
		t.Fatalf("a strike was lost:\n%s", text.Text)
	}
	if got := labels(kb); !strings.HasPrefix(got, "✅ 1 · в SP;✖ 2 · убрано|↩ 2 · вернуть;") {
		t.Fatalf("a mark was lost: %q", got)
	}
}

func TestAMessageWithoutItsTextGetsTheKeyboardEditOnly(t *testing.T) {
	e := newDigestEnv(t, true)
	e.gw.tapBody = tapAccept
	e.tap(digestCb(testOwner, testOwner, 55, "a:a00000000001", mockAKeyboard(t)...)) // no text in the callback: too old to edit
	if len(e.tg.of("editMessageText")) != 0 {
		t.Fatal("the text was edited without being known")
	}
	rows := lastEdit(t, e)
	if rows[0][0].Text != "✅ 1 · в SP" || len(rows[0]) != 1 {
		t.Fatalf("the mark goes in: %+v", rows[0])
	}
}

func TestATextEditTelegramRefusesFallsBackToTheKeyboardEdit(t *testing.T) {
	e := newDigestEnv(t, true)
	e.tg.editErr = "Bad Request: something else is wrong"
	e.gw.tapBody = tapAccept
	e.tap(digestCbText(55, "a:a00000000001", mockAText(t), mockAKeyboard(t)...))
	rows := lastEdit(t, e)
	if rows[0][0].Text != "✅ 1 · в SP" {
		t.Fatalf("the keyboard must still change: %+v", rows[0])
	}
}

func TestAStrikeThatWouldOverflowTheMessageIsLeftOut(t *testing.T) {
	e := newDigestEnv(t, true)
	orig := mockAText(t)
	orig.Text += strings.Repeat("я", maxMessageChars-utf16Len(orig.Text)-3) // 3 units of room: the outcome needs more
	e.gw.tapBody = tapAccept
	e.tap(digestCbText(55, "a:a00000000001", orig, mockAKeyboard(t)...))
	if len(e.tg.of("editMessageText")) != 0 {
		t.Fatal("an edit over 4096 units was sent")
	}
	if rows := lastEdit(t, e); rows[0][0].Text != "✅ 1 · в SP" {
		t.Fatalf("%+v", rows[0])
	}
}

func TestATapThatWaitsForTheLaptopOrFailsDoesNotStrikeTheLine(t *testing.T) {
	for name, body := range map[string]string{
		"queued": `{"ok":true,"status_text":"Сделаю","state":"queued","mark":"1 · в SP"}`,
		"failed": `{"ok":false,"status_text":"Не получилось: x","state":"failed"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newDigestEnv(t, true)
			e.gw.tapBody = body
			e.tap(digestCbText(55, "a:a00000000001", mockAText(t), mockAKeyboard(t)...))
			if len(e.tg.of("editMessageText")) != 0 {
				t.Fatal("the line was struck before the decision is done")
			}
			rows := lastEdit(t, e)
			want := map[string]string{"queued": "🕓 1 · в SP", "failed": "⚠️ Не получилось: x"}[name]
			if rows[0][0].Text != want {
				t.Fatalf("%q, want %q", rows[0][0].Text, want)
			}
		})
	}
}

func TestTheOldThreeButtonRowsAndMarksStillWork(t *testing.T) {
	// a gateway that has not been switched yet answers without line/undo; the tap still marks the row
	e := newDigestEnv(t, true)
	e.tap(digestCbText(55, "a:a00000000001", mockAText(t), mockAKeyboard(t)...))
	if rows := lastEdit(t, e); rows[0][0].Text != "✅ 1 · В задачу" || len(rows[0]) != 1 {
		t.Fatalf("%+v", rows[0])
	}
}
