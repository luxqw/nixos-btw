package main

// The morning brief v3 renderer (spec morning-brief-v3, layout A «План дня»; contract: the dispatcher repo's
// docs/brief-v3-contract.md). The gateway answers `/bot/digest` with `"version": 3`: a head candidate (`top`), sections
// of items (primary line + dim secondary line, `more` and `note` as expandable quotes), the sources it could not read
// (`failed`) and every button. statusbot adds its own blocks (🔐 approvals inside 🙋, 🛰 VPN owner items, a 🏠 line only
// when homelab is not fine), joins everything by the contract's order scale and fits it to Telegram's 4096 limit, which is
// counted on the visible text after entity parsing (UTF-16 units), not on the HTML source.
//
// composeDigest is the seam the golden tests (testdata/digest) go through: gateway JSON + own blocks -> HTML + keyboard.
// A v2 gateway answer (no `version`) is still rendered by the v2 code in digest.go until the dispatcher bump lands.

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// maxVisibleItems is the gateway's cap of items drawn per section; statusbot keeps it when it adds an own item.
	maxVisibleItems = 5
	// maxBriefRows and maxBriefCols bound the v3 keyboard: a promise row is «N · В задачу | Уже есть | ✖» (the gateway
	// sends at most 60 buttons, Telegram allows 100).
	maxBriefRows = 20
	maxBriefCols = 3
	// maxBriefLabel is the contract's label limit.
	maxBriefLabel = 44
	// inlineMaxRunes: a short secondary stays on the primary's line in the sections that draw it inline.
	inlineMaxRunes = 80
	// Statusbot's own sections on the contract's order scale (gateway: sp_today 10, study 20, questions 30, close_ready 35,
	// owner 40, promises 60).
	orderOwner    = 40
	orderVPN      = 50
	orderHomelab  = 70
	keyOwner      = "owner"
	keyPromises   = "promises"
	keyVPN        = "vpn"
	keyHomelab    = "homelab"
	failedGateway = "шлюз"
)

// weekdayRuCap is the head's weekday («Вс 22.11»).
var weekdayRuCap = [7]string{"Вс", "Пн", "Вт", "Ср", "Чт", "Пт", "Сб"}

// inlineSections draw the secondary on the primary's line after « · » (mock A: 📌 and 🤝); the others use a second line.
var inlineSections = map[string]bool{"sp_today": true, keyPromises: true}

type v3Link struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

type v3Item struct {
	N         int     `json:"n"`
	Primary   string  `json:"primary"`
	Secondary string  `json:"secondary"`
	Warn      string  `json:"warn"`
	Link      *v3Link `json:"link"`
	// bullet replaces the «N. » / «• » prefix of an item statusbot adds itself (🔐).
	bullet string
}

type v3Expand struct {
	Label string   `json:"label"`
	Items []v3Item `json:"items"`
}

type v3Section struct {
	Key   string    `json:"key"`
	Emoji string    `json:"emoji"`
	Title string    `json:"title"`
	Order int       `json:"order"`
	Items []v3Item  `json:"items"`
	More  *v3Expand `json:"more"`
	Note  *v3Expand `json:"note"`
	// suffix is plain text after the bold title (🛰 «(дайджест 06:48)»).
	suffix string
}

type v3Top struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// digestInput is everything composeDigest needs: the clock, the gateway's v3 answer and statusbot's own blocks.
type digestInput struct {
	Now       time.Time
	Scheduled bool // the 10:00 send (the date in the head) as against /digest («Сводка на HH:MM»)
	// GW is the gateway's v3 answer; nil when the gateway is not configured or did not answer.
	GW *gatewayDigest
	// GWDown: the gateway was asked and gave no usable answer (it is named in the «не смог прочитать» line).
	GWDown bool
	// Approvals pending (🔐 inside 🙋), the capture queue warning, and whether the approvals could be read at all.
	Approvals        int
	QueueWarn        bool
	ApprovalsUnknown bool
	// VPN is the 🛰 block from the day's owner-items.json; VPNFailed names VPN as a source that could not be read.
	VPN       *vpnBlock
	VPNFailed bool
	// Homelab holds what is wrong with homelab and the backups (raw text); empty when all is fine: nothing is drawn.
	Homelab []string
}

// vpnBlock is the 🛰 section's content: the digest time and the owner's items.
type vpnBlock struct {
	At    string // «06:48», "" when unknown
	Items []v3Item
}

// ── text helpers ──────────────────────────────────────────────────────────

var tagStripRe = regexp.MustCompile(`<[^<>]*>`)

// visibleLen is how Telegram counts a message with parse_mode HTML: the text after the tags are removed and the entities
// (&lt; &amp; …) are decoded, in UTF-16 units. The 4096 limit applies to it.
func visibleLen(s string) int {
	return utf16Len(html.UnescapeString(tagStripRe.ReplaceAllString(s, "")))
}

func esc(s string) string { return html.EscapeString(s) }

func runeLen(s string) int { return len([]rune(s)) }

// safeHTTPS returns the link's URL when it is an https URL with a host (Telegram opens only http(s) and tg links in HTML;
// the contract allows https only).
func safeHTTPS(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.ContainsAny(raw, "\"<> \n\r\t") {
		return "", false
	}
	return u.String(), true
}

// linkText escapes text and wraps the first occurrence of the link's text in <a href>. A link that is not https, or whose text
// is not in `text`, leaves the text plain.
func linkText(text string, l *v3Link) (string, bool) {
	if l == nil || l.Text == "" {
		return esc(text), false
	}
	href, ok := safeHTTPS(l.URL)
	i := strings.Index(text, l.Text)
	if !ok || i < 0 {
		return esc(text), false
	}
	return esc(text[:i]) + `<a href="` + esc(href) + `">` + esc(l.Text) + `</a>` + esc(text[i+len(l.Text):]), true
}

// ── items and sections ────────────────────────────────────────────────────

// renderItem draws one item: «N. primary» (or the bullet), then the dim secondary and the warning as italic text, on the same
// line after « · » when inline and short, else on a second line. prefix=false draws a plain line (the lines of a note).
func renderItem(it v3Item, inline, prefix bool) string {
	first, linked := linkText(it.Primary, it.Link)
	if prefix {
		p := it.bullet
		if p == "" {
			p = "• "
			if it.N > 0 {
				p = strconv.Itoa(it.N) + ". "
			}
		}
		first = esc(p) + first
	}
	var sec string
	if it.Secondary != "" {
		if linked {
			sec = esc(it.Secondary)
		} else {
			sec, _ = linkText(it.Secondary, it.Link)
		}
	}
	if it.Warn != "" {
		w := "⚠️ " + esc(it.Warn)
		if sec == "" {
			sec = w
		} else {
			sec += " · " + w
		}
	}
	if sec == "" {
		return first
	}
	sec = "<i>" + sec + "</i>"
	if inline && runeLen(it.Primary)+runeLen(it.Secondary)+runeLen(it.Warn) <= inlineMaxRunes {
		return first + " · " + sec
	}
	return first + "\n" + sec
}

// renderExpand draws a `more` or `note` block: the label first, then its items, as an expandable quote. A block with no
// items (the gateway left things out without listing them) is one dim line.
func renderExpand(x *v3Expand, inline, prefix bool) string {
	if len(x.Items) == 0 {
		return "<i>" + esc(x.Label) + "</i>"
	}
	lines := []string{esc(x.Label)}
	for _, it := range x.Items {
		lines = append(lines, renderItem(it, inline, prefix))
	}
	return "<blockquote expandable>" + strings.Join(lines, "\n") + "</blockquote>"
}

// renderSection is the section's block: the bold title with its emoji, the items, the `more` quote, the `note` quote. "" when
// there is nothing to draw.
func renderSection(s v3Section) string {
	if len(s.Items) == 0 && (s.More == nil || (s.More.Label == "" && len(s.More.Items) == 0)) && (s.Note == nil || len(s.Note.Items) == 0) {
		return ""
	}
	title := "<b>" + esc(s.Title) + "</b>"
	if s.Emoji != "" {
		title = esc(s.Emoji) + " " + title
	}
	if s.suffix != "" {
		title += " " + esc(s.suffix)
	}
	inline := inlineSections[s.Key]
	lines := []string{title}
	for _, it := range s.Items {
		lines = append(lines, renderItem(it, inline, true))
	}
	if s.More != nil && (s.More.Label != "" || len(s.More.Items) > 0) {
		lines = append(lines, renderExpand(s.More, inline, true))
	}
	if s.Note != nil && len(s.Note.Items) > 0 {
		lines = append(lines, renderExpand(s.Note, false, false))
	}
	return strings.Join(lines, "\n")
}

// ── the head and the whole message ────────────────────────────────────────

// briefHead is the bold first line: the date (the 10:00 send) or «Сводка на HH:MM» (/digest), then « · главное: …».
func briefHead(now time.Time, scheduled bool, top, extra string) string {
	t := now.In(digestLocation())
	head := "Сводка на " + t.Format("15:04")
	if scheduled {
		head = fmt.Sprintf("☀️ %s %02d.%02d", weekdayRuCap[t.Weekday()], t.Day(), int(t.Month()))
	}
	if top != "" {
		head += " · главное: " + top
	}
	if extra != "" {
		head += " · " + extra
	}
	return "<b>" + esc(head) + "</b>"
}

var trailingNumberRe = regexp.MustCompile(`(\d+)(\D*)$`)

// bumpLabel adds one to the last number of an expandable label («…ещё 3» -> «…ещё 4»).
func bumpLabel(label string) string {
	m := trailingNumberRe.FindStringSubmatchIndex(label)
	if m == nil {
		return label
	}
	n, _ := strconv.Atoi(label[m[2]:m[3]])
	return label[:m[2]] + strconv.Itoa(n+1) + label[m[3]:]
}

// cloneSections copies the sections deeply enough for trimming to leave the gateway's answer alone.
func cloneSections(in []v3Section) []v3Section {
	out := make([]v3Section, len(in))
	for i, s := range in {
		out[i] = s
		out[i].Items = append([]v3Item(nil), s.Items...)
		if s.More != nil {
			m := *s.More
			m.Items = append([]v3Item(nil), s.More.Items...)
			out[i].More = &m
		}
		if s.Note != nil {
			n := *s.Note
			n.Items = append([]v3Item(nil), s.Note.Items...)
			out[i].Note = &n
		}
	}
	return out
}

// insertByOrder puts s among sections that are sorted by Order (after the ones with the same order).
func insertByOrder(secs []v3Section, s v3Section) []v3Section {
	i := sort.Search(len(secs), func(i int) bool { return secs[i].Order > s.Order })
	secs = append(secs, v3Section{})
	copy(secs[i+1:], secs[i:])
	secs[i] = s
	return secs
}

// withApprovals draws the pending approvals as the first item of 🙋 (the section is made when the gateway has none). An
// item over the section's five goes into `more`.
func withApprovals(secs []v3Section, pending int, queueWarn bool) []v3Section {
	var parts []string
	if pending > 0 {
		parts = append(parts, "ждут решения: "+strconv.Itoa(pending))
	}
	if queueWarn {
		parts = append(parts, "⚠️ очередь заметок")
	}
	if len(parts) == 0 {
		return secs
	}
	it := v3Item{Primary: strings.Join(parts, " · "), bullet: "🔐 "}
	for i := range secs {
		if secs[i].Key != keyOwner {
			continue
		}
		s := &secs[i]
		s.Items = append([]v3Item{it}, s.Items...)
		if len(s.Items) > maxVisibleItems {
			last := s.Items[len(s.Items)-1]
			s.Items = s.Items[:len(s.Items)-1]
			if s.More == nil {
				s.More = &v3Expand{Label: "…ещё 1"}
			} else {
				s.More.Label = bumpLabel(s.More.Label)
			}
			s.More.Items = append([]v3Item{last}, s.More.Items...)
		}
		return secs
	}
	return insertByOrder(secs, v3Section{Key: keyOwner, Emoji: "🙋", Title: "Ждут тебя", Order: orderOwner, Items: []v3Item{it}})
}

// vpnSection is the 🛰 block: at most five items, the rest in `more`.
func vpnSection(v *vpnBlock) (v3Section, bool) {
	if v == nil || len(v.Items) == 0 {
		return v3Section{}, false
	}
	s := v3Section{Key: keyVPN, Emoji: "🛰", Title: "VPN: ждёт решения", Order: orderVPN}
	if v.At != "" {
		s.suffix = "(дайджест " + v.At + ")"
	}
	items := v.Items
	if len(items) > maxVisibleItems {
		s.More = &v3Expand{Label: fmt.Sprintf("…ещё %d", len(items)-maxVisibleItems), Items: items[maxVisibleItems:]}
		items = items[:maxVisibleItems]
	}
	s.Items = items
	return s, true
}

// homelabSection is drawn only when homelab or the backups are not fine.
func homelabSection(wrong []string) (v3Section, bool) {
	if len(wrong) == 0 {
		return v3Section{}, false
	}
	s := v3Section{Key: keyHomelab, Emoji: "🏠", Title: "Хоумлаб", Order: orderHomelab}
	for _, w := range wrong {
		s.Items = append(s.Items, v3Item{Primary: cutRunes(w, maxOwnLineRunes)})
	}
	return s, true
}

// trimOnce takes one item out of the lowest section that has one: the last item of its `more` first (the label already counts
// it), then of its `note`, then the last visible item, which turns into a count in `more`. Headers, labels and the keyboard are
// never touched. With `protected`, sections whose items belong to buttons are skipped unless `all` is set (the last resort).
// Reports whether anything was removed.
func trimOnce(secs []v3Section, protected map[string]bool, all bool) bool {
	for i := len(secs) - 1; i >= 0; i-- {
		s := &secs[i]
		if protected[s.Key] && !all {
			continue
		}
		switch {
		case s.More != nil && len(s.More.Items) > 0:
			s.More.Items = s.More.Items[:len(s.More.Items)-1]
		case s.Note != nil && len(s.Note.Items) > 0:
			s.Note.Items = s.Note.Items[:len(s.Note.Items)-1]
		case len(s.Items) > 0:
			s.Items = s.Items[:len(s.Items)-1]
			if s.More == nil {
				s.More = &v3Expand{Label: "…ещё 1"}
			} else {
				s.More.Label = bumpLabel(s.More.Label)
			}
		default:
			continue
		}
		return true
	}
	return false
}

var promiseButtonRe = regexp.MustCompile(`^(\d+) · `)

// visiblePromiseButtons drops the whole row of every promise button «N · …» whose item N is not in the visible part of 🙋
// «Новые обещания»: a button belongs to a promise the owner can see. Rows without a number (««…» — это другое») stay.
func visiblePromiseButtons(bs []digestButton, secs []v3Section) []digestButton {
	visible := map[int]bool{}
	for _, s := range secs {
		if s.Key == keyPromises {
			for _, it := range s.Items {
				visible[it.N] = true
			}
		}
	}
	hidden := map[int]bool{}
	for _, b := range bs {
		if b.Section != keyPromises {
			continue
		}
		if m := promiseButtonRe.FindStringSubmatch(b.Label); m != nil {
			if n, _ := strconv.Atoi(m[1]); !visible[n] {
				hidden[b.Row] = true
			}
		}
	}
	var out []digestButton
	for _, b := range bs {
		if b.Section == keyPromises && hidden[b.Row] {
			continue
		}
		out = append(out, b)
	}
	return out
}

// composeDigest builds the v3 message: the head, the sections in the contract's order with a blank line between them, the one
// «⚠️ не смог прочитать: …» line, and the keyboard. When the text is over Telegram's limit (counted on the visible text) items
// are taken out from the lowest section up.
func composeDigest(in digestInput) (string, string) {
	var secs []v3Section
	var failed []string
	var buttons []digestButton
	var top, label string
	if in.GW != nil {
		secs = cloneSections(in.GW.V3)
		failed = append(failed, in.GW.Failed...)
		buttons = in.GW.Buttons
		if in.GW.Top != nil {
			top = strings.TrimSpace(in.GW.Top.Text)
		}
		if in.GW.Stale {
			label = in.GW.AsOfLabel
		}
	}
	sort.SliceStable(secs, func(i, j int) bool { return secs[i].Order < secs[j].Order })
	secs = withApprovals(secs, in.Approvals, in.QueueWarn)
	if s, ok := vpnSection(in.VPN); ok {
		secs = insertByOrder(secs, s)
	}
	if s, ok := homelabSection(in.Homelab); ok {
		secs = insertByOrder(secs, s)
	}
	if in.GWDown {
		failed = append(failed, failedGateway)
	}
	if in.ApprovalsUnknown {
		failed = append(failed, "решения")
	}
	if in.VPNFailed {
		failed = append(failed, "VPN")
	}
	failed = dedupe(failed)

	drawn := 0
	for _, s := range secs {
		if renderSection(s) != "" {
			drawn++
		}
	}
	extra := ""
	if drawn == 0 && top == "" && len(failed) == 0 {
		extra = "На сегодня ничего не запланировано"
	}
	head := briefHead(in.Now, in.Scheduled, top, extra)

	// Sections that carry buttons keep their items until nothing else is left to cut.
	protected := map[string]bool{}
	for _, b := range buttons {
		protected[b.Section] = true
	}
	build := func() string {
		parts := []string{head}
		for _, s := range secs {
			if r := renderSection(s); r != "" {
				parts = append(parts, r)
			}
		}
		if len(failed) > 0 {
			parts = append(parts, "⚠️ не смог прочитать: "+esc(strings.Join(failed, ", ")))
		}
		if label != "" {
			parts = append(parts, "<i>"+esc(label)+"</i>")
		}
		return strings.Join(parts, "\n\n")
	}
	text := build()
	for visibleLen(text) > maxMessageChars {
		if !trimOnce(secs, protected, false) && !trimOnce(secs, protected, true) {
			break
		}
		text = build()
	}
	return text, briefKeyboard(visiblePromiseButtons(buttons, secs))
}

func dedupe(ss []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// briefKeyboard turns the buttons into the v3 inline keyboard: buttons with the same row share a keyboard row (up to three).
func briefKeyboard(buttons []digestButton) string {
	return buttonsKeyboardN(buttons, maxBriefRows, maxBriefCols, maxBriefLabel)
}

// ── reading the gateway's answer ──────────────────────────────────────────

// decodeV3Sections reads the `sections` of a v3 answer (in v2 the key is a list of strings).
func decodeV3Sections(raw json.RawMessage) ([]v3Section, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var secs []v3Section
	if err := json.Unmarshal(raw, &secs); err != nil {
		return nil, fmt.Errorf("/bot/digest: sections: %w", err)
	}
	return secs, nil
}
