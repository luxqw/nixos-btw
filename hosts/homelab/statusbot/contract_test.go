package main

// The contract test of the dispatcher gateway's /bot/* answers (the Go half of docs/brief-v3-contract.md, «Golden answers»).
//
// DISPATCHER_GOLDEN_DIR names the directory tests/golden/bot of the dispatcher repo (the pinned flake input; see the
// statusbot-contract check in hosts/homelab/configuration.nix). Unset: skipped (a plain `go test` without the dispatcher
// tree). Set: a missing directory or file, or a file with a prefix this test does not know, FAILS.
//
// Every file is served by a local server to the REAL fetch path of its route (the same poller or approver method the bot
// runs), so the decoder, the .valid() filter and the structs are the live ones. Those decoders are lenient (a renamed key
// becomes a zero value, a bad row is dropped), so the assertions compare what statusbot draws from against the raw JSON.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// contractDigestVersion is the `version` of /bot/digest this statusbot reads (parseDigest decodes sections at >= 3).
const contractDigestVersion = 3

// contractFiles are the golden files the dispatcher's tests/test_bot_golden.py writes (one per scenario).
var contractFiles = []string{
	"action-outcomes.json", "approval-notices.json", "away.json", "digest-empty-day.json", "digest-failed-source-no-top.json",
	"digest-full-day.json", "digest-grant-only.json", "digest-mock-a-failed.json", "digest-mock-a.json", "digest-more-items.json",
	"digest-nothing-read.json", "legion-notices.json", "offers-launch.json", "offers-life-evening.json", "questions-batch-stale.json",
	"questions-batch.json", "questions-empty.json", "questions-no-data.json", "questions-page-first.json", "questions-page-last.json",
	"questions-page-past-end.json", "questions-urgent-empty.json", "questions-urgent.json", "reminders.json",
}

type rawObj = map[string]any

func contractRoute(name string) string {
	base := strings.TrimSuffix(name, ".json")
	switch {
	case strings.HasPrefix(base, "digest-"):
		return "digest"
	case strings.HasPrefix(base, "questions-urgent"):
		return "urgent"
	case strings.HasPrefix(base, "questions-"):
		return "questions"
	}
	switch base {
	case "reminders", "approval-notices", "away", "legion-notices", "action-outcomes":
		return base
	case "offers-launch", "offers-life-evening":
		return "offers"
	}
	if strings.HasPrefix(base, "offers-") {
		return "offers"
	}
	return ""
}

// contractApprover is an approver whose gateway serves body for every request.
func contractApprover(t *testing.T, body []byte) *approver {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	bot := &Bot{cfg: Config{Approvals: ApprovalsConfig{BotURL: srv.URL, StateFile: filepath.Join(t.TempDir(), "approvals.json")}},
		token: "T0K", chatID: 4242, http: &http.Client{Timeout: 5 * time.Second}}
	a, err := newApprover(bot)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func rawRows(t *testing.T, m rawObj, key string) []rawObj {
	t.Helper()
	l, ok := m[key].([]any)
	if !ok {
		t.Fatalf("key %q is missing or not a list", key)
	}
	out := make([]rawObj, len(l))
	for i, r := range l {
		o, ok := r.(rawObj)
		if !ok {
			t.Fatalf("%s[%d] is not an object", key, i)
		}
		out[i] = o
	}
	return out
}

func rawStr(m rawObj, k string) string { s, _ := m[k].(string); return s }
func rawNum(m rawObj, k string) int    { f, _ := m[k].(float64); return int(f) }
func rawBool(m rawObj, k string) bool  { b, _ := m[k].(bool); return b }

func checkButtons(t *testing.T, where string, got []digestButton, raw any, needSection bool) {
	t.Helper()
	rb, _ := raw.([]any)
	if len(got) != len(rb) {
		t.Fatalf("%s: %d buttons decoded of %d", where, len(got), len(rb))
	}
	for i, b := range got {
		r := rb[i].(rawObj)
		if !actionIDRe.MatchString(b.ActionID) || b.ActionID != rawStr(r, "action_id") {
			t.Errorf("%s: button %d action_id %q (raw %q)", where, i, b.ActionID, rawStr(r, "action_id"))
		}
		if b.Label == "" || b.Label != rawStr(r, "label") {
			t.Errorf("%s: button %d label %q (raw %q)", where, i, b.Label, rawStr(r, "label"))
		}
		if b.Row != rawNum(r, "row") {
			t.Errorf("%s: button %d row %d (raw %d)", where, i, b.Row, rawNum(r, "row"))
		}
		if needSection && (b.Section == "" || b.Section != rawStr(r, "section")) {
			t.Errorf("%s: button %d section %q (raw %q)", where, i, b.Section, rawStr(r, "section"))
		}
	}
}

func contractDigest(t *testing.T, body []byte, m rawObj) {
	a := contractApprover(t, body)
	d, err := a.fetchDigest(3000)
	if err != nil {
		t.Fatal(err)
	}
	if d.Version != contractDigestVersion || rawNum(m, "version") != contractDigestVersion {
		t.Fatalf("version %d (raw %d), this statusbot reads %d", d.Version, rawNum(m, "version"), contractDigestVersion)
	}
	if d.Empty != rawBool(m, "empty") || d.Stale != rawBool(m, "stale") {
		t.Errorf("empty/stale %v/%v (raw %v/%v)", d.Empty, d.Stale, rawBool(m, "empty"), rawBool(m, "stale"))
	}
	if d.LegionData == "" || d.LegionData != rawStr(m, "legion_data") {
		t.Errorf("legion_data %q (raw %q)", d.LegionData, rawStr(m, "legion_data"))
	}
	if d.Stale && (d.AsOfLabel == "" || d.AsOfLabel != rawStr(m, "as_of_label")) {
		t.Errorf("as_of_label %q (raw %q)", d.AsOfLabel, rawStr(m, "as_of_label"))
	}
	if rawFailed, ok := m["failed"].([]any); !ok {
		t.Errorf("key \"failed\" is missing or not a list")
	} else if len(d.Failed) != len(rawFailed) {
		t.Errorf("failed: %d decoded of %d", len(d.Failed), len(rawFailed))
	}
	if top, ok := m["top"].(rawObj); ok {
		if d.Top == nil || d.Top.Text == "" || d.Top.Text != rawStr(top, "text") || d.Top.Kind != rawStr(top, "kind") {
			t.Errorf("top %+v (raw %v)", d.Top, top)
		}
	} else if d.Top != nil {
		t.Errorf("top %+v where the answer has none", d.Top)
	}
	checkButtons(t, "digest", d.Buttons, m["buttons"], true)
	rs := rawRows(t, m, "sections")
	if len(d.V3) != len(rs) {
		t.Fatalf("%d sections decoded of %d", len(d.V3), len(rs))
	}
	for i, s := range d.V3 {
		r := rs[i]
		if s.Key == "" || s.Key != rawStr(r, "key") || s.Emoji == "" || s.Emoji != rawStr(r, "emoji") || s.Title == "" || s.Title != rawStr(r, "title") {
			t.Errorf("section %d: key/emoji/title %q/%q/%q (raw %q/%q/%q)", i, s.Key, s.Emoji, s.Title, rawStr(r, "key"), rawStr(r, "emoji"), rawStr(r, "title"))
		}
		if s.Order == 0 || s.Order != rawNum(r, "order") {
			t.Errorf("section %s: order %d (raw %d)", s.Key, s.Order, rawNum(r, "order"))
		}
		checkItems(t, s.Key, s.Items, rawRows(t, r, "items"))
		for _, x := range []struct {
			name string
			got  *v3Expand
		}{{"more", s.More}, {"note", s.Note}} {
			if rx, ok := r[x.name].(rawObj); ok {
				if x.got == nil || x.got.Label == "" || x.got.Label != rawStr(rx, "label") {
					t.Errorf("section %s: %s %+v (raw %v)", s.Key, x.name, x.got, rx)
					continue
				}
				if _, has := rx["items"]; has {
					checkItems(t, s.Key+"."+x.name, x.got.Items, rawRows(t, rx, "items"))
				}
			} else if x.got != nil {
				t.Errorf("section %s: %s %+v where the answer has none", s.Key, x.name, x.got)
			}
		}
		if len(s.Items) == 0 && s.More == nil && s.Note == nil {
			t.Errorf("section %s draws nothing", s.Key)
		}
	}
	if rawStr(m, "text") != d.Text {
		t.Errorf("text %q (raw %q)", d.Text, rawStr(m, "text"))
	}
	// the real v3 renderer, once
	in := digestInput{Now: time.Date(2026, 11, 22, 9, 0, 0, 0, digestLocation()), Scheduled: true, GW: d}
	text, _ := composeDigest(in)
	if strings.TrimSpace(text) == "" {
		t.Error("composeDigest drew nothing")
	}
	if !d.Empty && len(d.V3) > 0 {
		for _, s := range d.V3 {
			if !strings.Contains(text, esc(s.Title)) {
				t.Errorf("the message lacks the title of section %s (%q):\n%s", s.Key, s.Title, text)
			}
		}
	}
	if d.Top != nil && !strings.Contains(text, esc(d.Top.Text)) {
		t.Errorf("the head lacks the top %q:\n%s", d.Top.Text, text)
	}
}

func checkItems(t *testing.T, where string, got []v3Item, raw []rawObj) {
	t.Helper()
	if len(got) != len(raw) {
		t.Errorf("%s: %d items decoded of %d", where, len(got), len(raw))
		return
	}
	for i, it := range got {
		r := raw[i]
		if it.Primary == "" || it.Primary != rawStr(r, "primary") {
			t.Errorf("%s item %d: primary %q (raw %q)", where, i, it.Primary, rawStr(r, "primary"))
		}
		if it.Secondary != rawStr(r, "secondary") || it.Warn != rawStr(r, "warn") || it.N != rawNum(r, "n") {
			t.Errorf("%s item %d: secondary/warn/n %q/%q/%d (raw %q/%q/%d)", where, i, it.Secondary, it.Warn, it.N, rawStr(r, "secondary"), rawStr(r, "warn"), rawNum(r, "n"))
		}
		if rl, ok := r["link"].(rawObj); ok {
			if it.Link == nil || it.Link.URL == "" || it.Link.URL != rawStr(rl, "url") || it.Link.Text != rawStr(rl, "text") {
				t.Errorf("%s item %d: link %+v (raw %v)", where, i, it.Link, rl)
			} else if _, ok := safeHTTPS(it.Link.URL); !ok {
				t.Errorf("%s item %d: the link %q is not drawn (not https)", where, i, it.Link.URL)
			}
		} else if it.Link != nil {
			t.Errorf("%s item %d: link %+v where the answer has none", where, i, it.Link)
		}
	}
}

// checkRich compares the decoded head/sections/foot of a message (sections.go, statusbot-vpn 01) with the raw row and checks
// what renderRich draws from them. A row without `sections` must decode to none (statusbot then draws `text`).
func checkRich(t *testing.T, where string, got richMessage, raw rawObj) {
	t.Helper()
	rs, has := raw["sections"].([]any)
	if !has {
		if len(got.Sections) != 0 || got.Head != nil {
			t.Errorf("%s: sections decoded where the answer has none", where)
		}
		return
	}
	if len(got.Sections) != len(rs) || len(rs) == 0 {
		t.Fatalf("%s: %d sections decoded of %d", where, len(got.Sections), len(rs))
	}
	rh, _ := raw["head"].(rawObj)
	if got.Head == nil || got.Head.Title == "" || got.Head.Title != rawStr(rh, "title") || got.Head.Emoji != rawStr(rh, "emoji") {
		t.Errorf("%s: head %+v (raw %v)", where, got.Head, rh)
	}
	if got.Foot != rawStr(raw, "foot") {
		t.Errorf("%s: foot %q (raw %q)", where, got.Foot, rawStr(raw, "foot"))
	}
	html, ok := renderRich(got)
	if !ok || !strings.Contains(html, "<b>"+esc(got.Head.Title)+"</b>") {
		t.Errorf("%s: renderRich drew no head:\n%s", where, html)
	}
	for i, s := range got.Sections {
		r := rs[i].(rawObj)
		if s.Key == "" || s.Key != rawStr(r, "key") || s.Title != rawStr(r, "title") || s.Emoji != rawStr(r, "emoji") || s.Plain != rawBool(r, "plain") {
			t.Errorf("%s section %d: %+v (raw %v)", where, i, s, r)
		}
		if s.Title != "" && !strings.Contains(html, "<b>"+esc(s.Title)+"</b>") {
			t.Errorf("%s section %d: title %q not drawn", where, i, s.Title)
		}
		ri := rawRows(t, r, "items")
		if len(s.Items) != len(ri) || len(ri) == 0 {
			t.Errorf("%s section %d: %d items decoded of %d", where, i, len(s.Items), len(ri))
			continue
		}
		for j, it := range s.Items {
			x := ri[j]
			if it.Primary != rawStr(x, "primary") || it.Secondary != rawStr(x, "secondary") || it.Quote != rawStr(x, "quote") || it.N != rawNum(x, "n") {
				t.Errorf("%s section %d item %d: %+v (raw %v)", where, i, j, it, x)
			}
			if it.Primary == "" && it.Secondary == "" && it.Quote == "" {
				t.Errorf("%s section %d item %d draws nothing", where, i, j)
			}
			if it.Quote != "" && !strings.Contains(html, "<blockquote expandable>"+esc(it.Quote)+"</blockquote>") {
				t.Errorf("%s section %d item %d: the quote is not drawn whole", where, i, j)
			}
		}
	}
}

func contractQuestions(t *testing.T, body []byte, m rawObj) {
	a := contractApprover(t, body)
	q, err := a.fetchQuestions(rawNum(m, "page"))
	if err != nil {
		t.Fatal(err)
	}
	if q.Text != rawStr(m, "text") || q.Empty != rawBool(m, "empty") || q.Count != rawNum(m, "count") || q.Page != rawNum(m, "page") || q.Pages != rawNum(m, "pages") {
		t.Errorf("decoded %+v from %v", *q, m)
	}
	checkButtons(t, "questions", q.Buttons, m["buttons"], false)
	if !q.Empty {
		if strings.TrimSpace(q.Text) == "" || q.Count == 0 || q.Pages == 0 || len(q.Buttons) == 0 {
			t.Errorf("a non-empty batch with no text/count/pages/buttons: %+v", *q)
		}
		if !strings.Contains(questionsText(q.Text), "<b>") {
			t.Error("questionsText drew nothing")
		}
		if ids, _ := m["ids"].([]any); len(ids) == 0 {
			t.Error("a non-empty page has no ids")
		}
	}
	checkRich(t, "questions", q.richMessage, m)
}

func contractUrgent(t *testing.T, body []byte, m rawObj) {
	got, err := newUrgentPoller(contractApprover(t, body)).fetch()
	if err != nil {
		t.Fatal(err)
	}
	rs := rawRows(t, m, "questions")
	if len(got) != len(rs) {
		t.Fatalf("%d urgent questions kept of %d (the rest failed valid())", len(got), len(rs))
	}
	for i, u := range got {
		if u.ID != rawStr(rs[i], "id") || u.Text != rawStr(rs[i], "text") || urgentText(u.Text) == "" {
			t.Errorf("urgent %d: %+v (raw %v)", i, u, rs[i])
		}
		if len(u.Buttons) == 0 {
			t.Errorf("urgent %d has no buttons", i)
		}
		checkButtons(t, "urgent", u.Buttons, rs[i]["buttons"], false)
		checkRich(t, "urgent", u.richMessage, rs[i])
	}
}

func contractReminders(t *testing.T, body []byte, m rawObj) {
	got, err := newReminderPoller(contractApprover(t, body)).fetch()
	if err != nil {
		t.Fatal(err)
	}
	rs := rawRows(t, m, "reminders")
	if len(got) != len(rs) {
		t.Fatalf("%d reminders kept of %d", len(got), len(rs))
	}
	for i, r := range got {
		raw := rs[i]
		if r.ID != rawStr(raw, "id") || r.Text != rawStr(raw, "text") || r.DueAt == "" || r.DueAt != rawStr(raw, "due_at") || r.Offers != rawNum(raw, "offers") || r.Late != rawStr(raw, "late") {
			t.Errorf("reminder %d: %+v (raw %v)", i, r, raw)
		}
		if reminderText(r) == "" {
			t.Errorf("reminder %d draws nothing", i)
		}
	}
}

func contractNotices(t *testing.T, body []byte, m rawObj) {
	got, err := contractApprover(t, body).fetch()
	if err != nil {
		t.Fatal(err)
	}
	rs := rawRows(t, m, "notices")
	if len(got) != len(rs) {
		t.Fatalf("%d notices kept of %d (the rest failed valid())", len(got), len(rs))
	}
	for i, n := range got {
		r := rs[i]
		for _, f := range [][2]string{{"id", n.ID}, {"hash16", n.Hash16}, {"state", n.State}, {"title", n.Title}, {"item_id", n.ItemID}, {"class", n.Class},
			{"kind", n.Kind}, {"expires_at", n.ExpiresAt}, {"short_hash", n.ShortHash}} {
			if f[1] == "" || f[1] != rawStr(r, f[0]) {
				t.Errorf("notice %d: %s %q (raw %q)", i, f[0], f[1], rawStr(r, f[0]))
			}
		}
		if n.FirstSeenAt <= 0 {
			t.Errorf("notice %d: first_seen_at %v", i, n.FirstSeenAt)
		}
		if (n.MessageID != nil) != (r["message_id"] != nil) || (n.NotifiedState != nil) != (r["notified_state"] != nil) {
			t.Errorf("notice %d: message_id/notified_state not decoded: %+v (raw %v)", i, n, r)
		}
		if (n.Push != nil) != (r["push"] != nil) || (n.Push != nil && n.Push.Repo == "") {
			t.Errorf("notice %d: push %+v (raw %v)", i, n.Push, r["push"])
		}
		if n.DecidedVia != rawStr(r, "decided_via") || (rawStr(r, "url") != "") != (n.URL != "") {
			t.Errorf("notice %d: decided_via/url %q/%q (raw %v/%v)", i, n.DecidedVia, n.URL, r["decided_via"], r["url"])
		}
		if noticeText(n) == "" {
			t.Errorf("notice %d draws nothing", i)
		}
	}
}

func contractOffers(t *testing.T, name string, p *offerPoller, key string, m rawObj) {
	got, err := p.fetch()
	if err != nil {
		t.Fatal(err)
	}
	rs := rawRows(t, m, key)
	if len(rs) == 0 {
		t.Fatalf("%s: no rows to check", name)
	}
	if len(got) != len(rs) {
		t.Fatalf("%s: %d rows kept of %d (the rest failed valid())", name, len(got), len(rs))
	}
	for i, o := range got {
		r := rs[i]
		if o.ID != rawStr(r, "id") || o.Text != rawStr(r, "text") || o.Urgent != rawBool(r, "urgent") {
			t.Errorf("%s %d: %+v (raw %v)", name, i, o, r)
		}
		if _, has := r["buttons"]; has {
			checkButtons(t, name, o.Buttons, r["buttons"], false)
		}
		if text, _ := p.render(o); text == "" {
			t.Errorf("%s %d draws nothing", name, i)
		}
		checkRich(t, name, o.richMessage, r)
	}
}

func contractOutcomes(t *testing.T, body []byte, m rawObj) {
	got, err := newOutcomePoller(contractApprover(t, body)).fetch()
	if err != nil {
		t.Fatal(err)
	}
	rs := rawRows(t, m, "outcomes")
	if len(got) != len(rs) {
		t.Fatalf("%d outcomes kept of %d", len(got), len(rs))
	}
	for i, o := range got {
		if o.ID != rawStr(rs[i], "id") || o.State == "" || o.State != rawStr(rs[i], "state") || o.Text != rawStr(rs[i], "text") {
			t.Errorf("outcome %d: %+v (raw %v)", i, o, rs[i])
		}
	}
}

func TestGatewayGoldenAnswers(t *testing.T) {
	dir := os.Getenv("DISPATCHER_GOLDEN_DIR")
	if dir == "" {
		t.Skip("DISPATCHER_GOLDEN_DIR is not set (the dispatcher's tests/golden/bot)")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("DISPATCHER_GOLDEN_DIR %q: %v", dir, err)
	}
	have := map[string]bool{}
	for _, e := range entries {
		have[e.Name()] = true
	}
	var names []string
	for _, f := range contractFiles {
		if !have[f] {
			t.Errorf("the golden file %s is missing from %s", f, dir)
		}
	}
	for n := range have {
		if strings.HasSuffix(n, ".json") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	known := regexp.MustCompile(`^[a-z0-9-]+\.json$`)
	for _, name := range names {
		name := name
		t.Run(strings.TrimSuffix(name, ".json"), func(t *testing.T) {
			route := contractRoute(name)
			if route == "" || !known.MatchString(name) {
				t.Fatalf("%s: no route for this file prefix (see «Golden answers» in docs/brief-v3-contract.md)", name)
			}
			body, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			var m rawObj
			if err := json.Unmarshal(body, &m); err != nil {
				t.Fatalf("%s is not a JSON object: %v", name, err)
			}
			switch route {
			case "digest":
				contractDigest(t, body, m)
			case "questions":
				contractQuestions(t, body, m)
			case "urgent":
				contractUrgent(t, body, m)
			case "reminders":
				contractReminders(t, body, m)
			case "approval-notices":
				contractNotices(t, body, m)
			case "offers":
				contractOffers(t, name, newOfferPoller(contractApprover(t, body)), "offers", m)
			case "away":
				contractOffers(t, name, newAwayPoller(contractApprover(t, body)), "away", m)
			case "legion-notices":
				contractOffers(t, name, newNoticePoller(contractApprover(t, body)), "notices", m)
			case "action-outcomes":
				contractOutcomes(t, body, m)
			}
		})
	}
}
