package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testdata/sections/*.json are copies of the dispatcher's tests/golden/bot answers (statusbot-vpn 01). Each message is drawn
// twice: <name>.html from its sections, <name>.plain.html from `text` alone (the fallback for a gateway without sections).
// go test -run TestSectionsGolden -update rewrites the .html files; read the diff.
const sectionsDir = "testdata/sections"

func checkText(t *testing.T, path, got string) {
	t.Helper()
	got += "\n"
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

func readSections(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sectionsDir, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// renders is every message of one golden file as (sections, plain) HTML.
func renders(t *testing.T, name string) (rich, plain []string) {
	t.Helper()
	switch {
	case strings.HasPrefix(name, "questions-urgent"):
		var body struct {
			Questions []urgentQuestion `json:"questions"`
		}
		readSections(t, name, &body)
		for _, u := range body.Questions {
			rich = append(rich, urgentMessage(u))
			plain = append(plain, urgentText(u.Text))
		}
	case strings.HasPrefix(name, "questions-"):
		var q gatewayQuestions
		readSections(t, name, &q)
		r, ok := renderRich(q.richMessage)
		if !ok {
			t.Fatalf("%s: no sections", name)
		}
		rich, plain = []string{r}, []string{questionsText(q.Text)}
	default:
		key, render := "offers", renderOffer
		if name == "away" {
			key, render = "away", renderAway
		}
		var body map[string][]offer
		readSections(t, name, &body)
		for _, o := range body[key] {
			r, _ := render(o)
			o.richMessage = richMessage{}
			p, _ := render(o)
			rich, plain = append(rich, r), append(plain, p)
		}
	}
	return rich, plain
}

func TestSectionsGolden(t *testing.T) {
	for _, name := range []string{"questions-batch", "questions-batch-stale", "questions-page-first", "questions-urgent", "away",
		"offers-launch", "offers-life-evening"} {
		t.Run(name, func(t *testing.T) {
			rich, plain := renders(t, name)
			if len(rich) == 0 {
				t.Fatal("no message")
			}
			checkText(t, filepath.Join(sectionsDir, name+".html"), strings.Join(rich, "\n\n────────\n\n"))
			checkText(t, filepath.Join(sectionsDir, name+".plain.html"), strings.Join(plain, "\n\n────────\n\n"))
			for _, r := range rich {
				if visibleLen(r) > maxMessageChars || closingTags(r) != "" {
					t.Errorf("not a sendable message: %q", r)
				}
			}
		})
	}
}

func TestTheBatchDrawsItemTitlesBoldAndContextInAnExpandableQuote(t *testing.T) {
	var q gatewayQuestions
	readSections(t, "questions-batch", &q)
	got, _ := renderRich(q.richMessage)
	for _, want := range []string{
		"❓ <b>Вопросы к тебе: 3</b>\n\n<b>Ship the thing</b>\n1. Merge &lt;it&gt; &amp; ship?\n<blockquote expandable>CI зелёный",
		"\n\n<b>Релиз</b>\n3. ‼️ Что деплоить первым?",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	// the numbers in the text are the buttons' prefixes, unchanged
	for _, b := range q.Buttons {
		if n := strings.SplitN(b.Label, ".", 2)[0]; !strings.Contains(got, "\n"+n+". ") {
			t.Errorf("button %q has no line «%s. »", b.Label, n)
		}
	}
}

func TestALaunchOfferShowsTheWholeBriefInAQuoteNeverCut(t *testing.T) {
	brief := strings.Repeat("слово ", 250) // 1500 characters: the gateway's MAX_BRIEF
	o := offer{ID: "0f0000000001", Text: "x", richMessage: richMessage{
		Head: &richHead{Emoji: "🚀", Title: "Запустить тред в «A»?"},
		Sections: []v3Section{{Key: "launch", Plain: true, Items: []v3Item{
			{Secondary: "из claude-voice · модель · полный доступ", Quote: brief}}}},
	}}
	got, _ := renderOffer(o)
	want := "🚀 <b>Запустить тред в «A»?</b>\n<i>из claude-voice · модель · полный доступ</i>\n<blockquote expandable>" +
		esc(strings.TrimSpace(brief)) + "</blockquote>"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestARichMessageOverTheLimitIsCutVisiblyWithItsTagsClosed(t *testing.T) {
	var items []v3Item
	for i := 1; i <= 20; i++ {
		items = append(items, v3Item{N: i, Primary: "Вопрос?", Quote: strings.Repeat("контекст ", 33)})
	}
	got, ok := renderRich(richMessage{Head: &richHead{Title: "Вопросы"}, Sections: []v3Section{{Key: "questions", Title: "T", Items: items}}})
	if !ok || visibleLen(got) > maxMessageChars || !strings.HasSuffix(got, "\n…") || closingTags(strings.TrimSuffix(got, "\n…")) != "" {
		t.Errorf("not fitted (%d units): …%s", visibleLen(got), got[len(got)-200:])
	}
}

func TestWithoutSectionsEachMessageKeepsItsPlainRendering(t *testing.T) {
	if _, ok := renderRich(richMessage{}); ok {
		t.Error("an answer without sections drew sections")
	}
	if _, ok := renderRich(richMessage{Head: &richHead{Title: "x"}, Sections: []v3Section{{Key: "k", Title: "t"}}}); ok {
		t.Error("sections that draw nothing must fall back to the text")
	}
	if got := urgentMessage(urgentQuestion{ID: "q-00000001", Text: "‼️ Срочный вопрос\nДа?"}); got != "<b>‼️ Срочный вопрос</b>\nДа?" {
		t.Errorf("urgent fallback %q", got)
	}
	if got, _ := renderAway(offer{ID: "b00000000001", Text: "Пока тебя не было\n• a"}); got != "<b>Пока тебя не было</b>\n• a" {
		t.Errorf("away fallback %q", got)
	}
	if got, _ := renderOffer(offer{ID: "0f0000000001", Text: "🚀 <x>"}); got != "🚀 &lt;x&gt;" {
		t.Errorf("offer fallback %q", got)
	}
}

func TestTheBatchMessageUsesTheSectionsTheGatewaySent(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(sectionsDir, "questions-batch.json"))
	if err != nil {
		t.Fatal(err)
	}
	text, markup, pages, ok, err := contractApprover(t, raw).questionsMessage(0)
	if err != nil || !ok || pages != 1 || markup == "" {
		t.Fatalf("questionsMessage: ok=%v pages=%d err=%v", ok, pages, err)
	}
	if !strings.HasPrefix(text, "❓ <b>Вопросы к тебе: 3</b>\n\n<b>Ship the thing</b>") {
		t.Errorf("not the sections rendering:\n%s", text)
	}
	// an old gateway (no sections): the plain lines
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"head", "sections", "foot"} {
		delete(m, k)
	}
	old, _ := json.Marshal(m)
	text, _, _, _, _ = contractApprover(t, old).questionsMessage(0)
	if !strings.HasPrefix(text, "❓ <b>Вопросы к тебе: 3</b>\n\n📌 Ship the thing") {
		t.Errorf("not the plain rendering:\n%s", text)
	}
}

func TestTheUrgentSendCarriesTheSections(t *testing.T) {
	var body struct {
		Questions []urgentQuestion `json:"questions"`
	}
	readSections(t, "questions-urgent", &body)
	got := urgentMessage(body.Questions[0])
	want := "‼️ <b>Срочный вопрос · Релиз</b>\nДеплоить &lt;сейчас&gt; &amp; без ревью?\n" +
		"<blockquote expandable>Ревьюер в отпуске до 14.12.\nОткат — одна команда.</blockquote>"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
