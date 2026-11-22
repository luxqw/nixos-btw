package main

// MORNING BRIEF v3 (spec morning-brief-v3, layout A «План дня»): a gateway that answers with `"version": 3` is drawn by
// composeDigest (digest_v3.go: head with «главное», sections of items, expandable quotes, one «не смог прочитать» line, 🛰 VPN
// from vpn.go, a keyboard of at most three buttons per row, the 4096 limit counted on visible text). The v2 description below
// is what a v2 or older gateway answer is still drawn as (digestMessageV2), so the deploy order of the gateway and statusbot
// does not matter; drop it with the next cleanup once the dispatcher bump has landed.
//
// The digest with buttons (dispatcher T2.4a, v2). Once a day (statusbot-digest.timer, 10:00) and on /digest,
// statusbot sends ONE message in a fixed category order, each category with an emoji: the dispatcher gateway's
// 📋 SP · 🎓 учёба · 🙋 ждут твоего действия · 💬 Telegram без ответа · 🤝 обещания (built by the gateway from its
// cache of legion, so it works while the laptop sleeps), then statusbot's own 🔐 approvals, 🛰 VPN fleet and 🏠 homelab
// and backups, and the inline keyboard the gateway asked for. A category with nothing to say is not drawn: the message
// closes with «✅ Без новостей: …» naming them, and «⚠️ нет данных: …» naming the sources that could not be read, so
// the owner always sees the full coverage. /status and /backups keep the long forms.
//
// There is no one-screen cap. The hard cap is Telegram's 4096 characters: the message is trimmed from the lowest
// category up, one detail line at a time (counted in «…и ещё N»); a header, a line that belongs to a button, the own
// lines and the closing lines are never dropped. statusbot tells the gateway how much room it has left
// (`?max_chars=N`) and fits the whole message once more itself.
//
// The scheduled send (`statusbot digest`, the timer) goes out only inside the morning window (digestFrom..digestUntil,
// Europe/Belgrade), with the greeting «☀️ Доброе утро · пт 21 ноября»: a run outside it (a switch that restarts the
// timer at night) logs and exits 0 without sending, and so does a second scheduled run on the same Belgrade day (the
// date of the last send is kept in the unit's cache directory, so a switch that restarts the timer at 11:00 after the
// 10:00 send does not greet twice). /digest works at any time and starts «Сводка на HH:MM».
//
//	GET  {botUrl}/bot/digest?max_chars=N  {"text","blocks":[{"key","header","lines","more","essential","fixed","tail"}],"quiet":[],
//	                                       "nodata":[],"buttons":[{"label","action_id","row"}],"empty","stale","legion_data",...}
//	POST {botUrl}/bot/action/<id>         {} -> {"ok","status_text","state"}   (the owner tapped a button)
//	GET  {botUrl}/bot/action-outcomes     [{"id","state","text"}]  taps answered «Сделаю…» that have finished since
//	POST {botUrl}/bot/action-outcomes/<id>/sent  {}               the ack, after the line went out
//
// An older gateway answers only `text` (at most 15 lines, no `blocks`): its lines are shown as they are.
//
// A button is the gateway's action id: callback data "a:<id>". The gateway runs only ids it issued (a tap while
// legion sleeps is queued there and answers «Сделаю, когда ноутбук проснётся»), so statusbot never decides what a
// button does: it checks that the press comes from the owner, in the owner's chat, and forwards the id.
//
// A tap is answered at once (so the button stops spinning), and the POST to the gateway runs off the update loop in
// a goroutine: its result is written into the message by editing the tapped row. A tap the gateway answered «Сделаю…»
// or «Уже делаю» gets one more line later from the outcome poller, when the action finishes (done, or failed).
//
// The gateway part is plain text from the gateway (which cleans and redacts it); it is HTML-escaped here. A gateway
// that does not answer leaves statusbot's own part and one line «Шлюз не ответил». The digest is always sent: the
// owner expects it every morning. «Показать всё» (the long per-category lists) is not offered: it needs a gateway
// route that sends a second message, which is more than the digest is worth.

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the morning window and the greeting are in Belgrade time, whatever zone data the host has
	"unicode/utf16"
)

const (
	// digestTimeout covers the gateway's Telegram reader call (it waits up to 20 s for the reader).
	digestTimeout = 40 * time.Second
	// tapTimeout is above the gateway's own bound on a tap (8 s: then it answers «Уже делаю» and goes on).
	tapTimeout     = 15 * time.Second
	maxDigestRows  = 12
	maxDigestCols  = 2
	maxButtonLabel = 40
	// maxMessageChars is Telegram's limit for one message (counted in UTF-16 units, of the HTML text sent).
	maxMessageChars = 4096
	// closingReserve is what the gateway's part leaves for the closing lines and the as-of note.
	closingReserve  = 450
	minGatewayChars = 300
	maxOwnLineRunes = 110
	// callback data is at most 64 bytes: "a:" + 12 hex.
	actionPrefix = "a:"
	noopPrefix   = "x:"
	// answerMax is Telegram's limit for an answerCallbackQuery text.
	answerMax = 200
	// outcomePollSeconds is how often /bot/action-outcomes is read.
	outcomePollSeconds = 30
	// keyboardMemory bounds the message keyboards remembered between taps.
	keyboardMemory = 64
	// The scheduled digest goes out only from digestFrom (inclusive) to digestUntil (exclusive) o'clock in digestZone.
	digestZone  = "Europe/Belgrade"
	digestFrom  = 9
	digestUntil = 13
)

var actionIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

type digestButton struct {
	Label    string `json:"label"`
	ActionID string `json:"action_id"`
	Row      int    `json:"row"`
	Section  string `json:"section"` // v3: the section the button belongs to ("" from a v2 gateway)
}

// gatewayBlock is one drawn category of the gateway's part (digest.py `Block`): the header with its emoji, the detail
// lines (the gateway shows at most five), how many more there are, and which lines may be trimmed: none when Essential,
// else all but the first Fixed (the context of the category's buttons; an older gateway sends no `fixed`).
type gatewayBlock struct {
	Key       string   `json:"key"`
	Header    string   `json:"header"`
	Lines     []string `json:"lines"`
	More      int      `json:"more"`
	Essential bool     `json:"essential"`
	Fixed     int      `json:"fixed"`
	Tail      []string `json:"tail"`
}

type gatewayDigest struct {
	Text       string         `json:"text"`
	Blocks     []gatewayBlock `json:"blocks"`
	Quiet      []string       `json:"quiet"`  // the gateway's categories with nothing to say
	Nodata     []string       `json:"nodata"` // the sources it could not read
	Buttons    []digestButton `json:"buttons"`
	Empty      bool           `json:"empty"`
	Stale      bool           `json:"stale"`
	LegionData string         `json:"legion_data"` // ok | stale | missing ("" from an older gateway)
	AsOfLabel  string         `json:"as_of_label"`
	// v3 (digest_v3.go): `version` 3, the head candidate, the sources the gateway could not read, and `sections` as objects
	// (in v2 `sections` is a list of strings, so it is decoded by hand into V3 for a v3 answer only).
	Version     int             `json:"version"`
	Top         *v3Top          `json:"top"`
	Failed      []string        `json:"failed"`
	SectionsRaw json.RawMessage `json:"sections"`
	V3          []v3Section     `json:"-"`
}

// fetchDigest reads /bot/digest, leaving maxChars characters for the gateway's part. The gateway part is optional for
// the digest, so an error is a value, not fatal.
func (a *approver) fetchDigest(maxChars int) (*gatewayDigest, error) {
	if maxChars < minGatewayChars {
		maxChars = minGatewayChars
	}
	code, raw, err := a.gatewayVia(a.slow, "GET", "/bot/digest?max_chars="+strconv.Itoa(maxChars), nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("/bot/digest: HTTP %d", code)
	}
	return parseDigest(raw)
}

// parseDigest decodes a /bot/digest answer (v3 sections included).
func parseDigest(raw []byte) (*gatewayDigest, error) {
	var d gatewayDigest
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("/bot/digest: %w", err)
	}
	if d.Version >= 3 {
		secs, err := decodeV3Sections(d.SectionsRaw)
		if err != nil {
			return nil, err
		}
		d.V3 = secs
	}
	return &d, nil
}

// digestKeyboard turns the gateway's buttons into an inline keyboard: buttons with the same row share a keyboard
// row, in the gateway's order. A button with a malformed id is dropped (it could not be sent as callback data).
func digestKeyboard(buttons []digestButton) string { return buttonsKeyboard(buttons, maxDigestRows) }

// buttonsKeyboard is digestKeyboard with the row cap as a parameter (a batch of questions has more rows than the digest).
func buttonsKeyboard(buttons []digestButton, maxRows int) string {
	return buttonsKeyboardN(buttons, maxRows, maxDigestCols, maxButtonLabel)
}

// buttonsKeyboardN is buttonsKeyboard with the row, column and label limits as parameters (the v3 brief has three buttons in a row).
func buttonsKeyboardN(buttons []digestButton, maxRows, maxCols, maxLabel int) string {
	var rows [][]button
	var lastRow = -1
	for _, b := range buttons {
		if !actionIDRe.MatchString(b.ActionID) || strings.TrimSpace(b.Label) == "" {
			continue
		}
		btn := button{Text: cutRunes(strings.TrimSpace(b.Label), maxLabel), CallbackData: actionPrefix + b.ActionID}
		if n := len(rows); n > 0 && b.Row == lastRow && len(rows[n-1]) < maxCols {
			rows[n-1] = append(rows[n-1], btn)
		} else if n < maxRows {
			rows = append(rows, []button{btn})
		} else {
			continue
		}
		lastRow = b.Row
	}
	if len(rows) == 0 {
		return ""
	}
	return keyboard(rows...)
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// ── statusbot's own part ──────────────────────────────────────────────────

// ownLine cuts one raw line to maxOwnLineRunes and escapes it for HTML (in that order: no cut entity).
func ownLine(raw string) string { return html.EscapeString(cutRunes(raw, maxOwnLineRunes)) }

// homelabLines is statusbot's own part of the digest: one line when homelab and the backups are fine, otherwise
// one or two lines saying what is wrong. The long forms stay in /status and /backups.
func (b *Bot) homelabLines() []string {
	wrong, stale := b.homelabProblems()
	return composeOwnLines(wrong, stale)
}

// homelabProblems is what is wrong with homelab and with the backups, as raw text; both empty when all is fine.
func (b *Bot) homelabProblems() (wrong, stale []string) {
	if u := failedUnits(); len(u) > 0 {
		wrong = append(wrong, "сбой юнитов: "+strings.Join(u, ", "))
	}
	if down, err := b.gatusDown(); err != nil {
		wrong = append(wrong, "Gatus не отвечает")
	} else if len(down) > 0 {
		wrong = append(wrong, "не отвечает: "+strings.Join(down, ", "))
	}
	for _, d := range b.cfg.Disks {
		var st syscall.Statfs_t
		if syscall.Statfs(d, &st) != nil || st.Blocks == 0 {
			continue
		}
		if used := 100 * (1 - float64(st.Bavail)/float64(st.Blocks)); used > 90 {
			wrong = append(wrong, fmt.Sprintf("диск %s %.0f%%", d, used))
		}
	}
	if _, failing, err := b.smartSummary(); err != nil {
		wrong = append(wrong, "SMART недоступен")
	} else if len(failing) > 0 {
		wrong = append(wrong, "SMART: "+strings.Join(failing, ", "))
	}
	for _, c := range b.backupClasses() {
		if c.ok {
			continue
		}
		why := "мало копий или носителей"
		if len(c.bad) > 0 {
			why = c.bad[0]
		}
		stale = append(stale, c.name+": "+why)
	}
	return wrong, stale
}

// composeOwnLines is the wording: both fine is one line, otherwise a line per part that has a problem.
func composeOwnLines(homelabWrong, backupsWrong []string) []string {
	if len(homelabWrong) == 0 && len(backupsWrong) == 0 {
		return []string{ownLine("🏠 Хоумлаб и бэкапы: всё в порядке")}
	}
	var out []string
	if len(homelabWrong) == 0 {
		out = append(out, ownLine("🏠 Хоумлаб: всё в порядке"))
	} else {
		out = append(out, ownLine("🏠 Хоумлаб: ⚠️ "+strings.Join(homelabWrong, "; ")))
	}
	if len(backupsWrong) == 0 {
		out = append(out, ownLine("💾 Бэкапы: свежие"))
	} else {
		out = append(out, ownLine("💾 Бэкапы: ⚠️ "+strings.Join(backupsWrong, "; ")))
	}
	return out
}

// approvalsParts is what waits on the owner in the approvals: how many notices are pending, whether the capture queue is in
// trouble, and whether the answer is known (false: the gateway could not be asked and nothing is remembered).
func (a *approver) approvalsParts() (pending int, queueWarn, known bool) {
	first, err := a.pendingFirstSeen()
	pending = len(first)
	queueWarn = strings.Contains(a.queueSummary(), "⚠️")
	return pending, queueWarn, pending > 0 || queueWarn || err == nil
}

// approvalsLine is the v2 digest's approvals line («🔐 ждут решения: 2»), "" when nothing waits.
func approvalsLine(pending int, queueWarn bool) string {
	var parts []string
	if pending > 0 {
		parts = append(parts, "ждут решения: "+strconv.Itoa(pending))
	}
	if queueWarn {
		parts = append(parts, "⚠️ очередь заметок")
	}
	if len(parts) == 0 {
		return ""
	}
	return ownLine("🔐 " + strings.Join(parts, " · "))
}

// approvalsState is the digest's approvals line («🔐 ждут решения: 2», "" when nothing waits and the capture queue is
// fine) and whether the answer is known: "" with false means the gateway could not be asked and nothing is remembered.
func (a *approver) approvalsState() (string, bool) {
	pending, queueWarn, known := a.approvalsParts()
	return approvalsLine(pending, queueWarn), known
}

// approvalsShort is the digest's approvals line, "" when nothing waits (or nothing is known). The long form
// (digestLine) stays for other callers.
func (a *approver) approvalsShort() string {
	line, _ := a.approvalsState()
	return line
}

// emptyDigestLine is what an empty answer of an older gateway (no `blocks`) says: nothing urgent only when the
// laptop's data is fresh.
func emptyDigestLine(d *gatewayDigest) string {
	switch d.LegionData {
	case "missing":
		return "Нет данных с ноутбука"
	case "stale":
		if d.AsOfLabel != "" {
			return "Нет свежих данных с ноутбука (" + html.EscapeString(d.AsOfLabel) + ")"
		}
		return "Нет свежих данных с ноутбука"
	}
	return "Ничего срочного."
}

// ── the message ───────────────────────────────────────────────────────────

var (
	weekdayRu = [7]string{"вс", "пн", "вт", "ср", "чт", "пт", "сб"}
	monthRu   = [12]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
)

// digestLocation is the owner's zone (the zone data is compiled in: `time/tzdata`).
func digestLocation() *time.Location {
	loc, err := time.LoadLocation(digestZone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// inDigestWindow is true from 09:00 up to (not including) 13:00 Belgrade time: the hours in which the scheduled
// digest may go out.
func inDigestWindow(now time.Time) bool {
	h := now.In(digestLocation()).Hour()
	return h >= digestFrom && h < digestUntil
}

// digestHead is the first line: the greeting of the scheduled morning send, «Сводка на HH:MM» for /digest.
func digestHead(now time.Time, scheduled bool) string {
	t := now.In(digestLocation())
	if scheduled {
		return fmt.Sprintf("☀️ <b>Доброе утро</b> · %s %d %s", weekdayRu[t.Weekday()], t.Day(), monthRu[t.Month()-1])
	}
	return "<b>Сводка на " + t.Format("15:04") + "</b>"
}

// msgBlock is one category of the message as it is drawn. Every string is already HTML-escaped.
type msgBlock struct {
	header    string   // "" for lines that belong to no category (a gateway that did not answer, an older gateway)
	lines     []string // details: trimmed from the end when the message does not fit
	more      int      // details that were left out, said as «…и ещё N» under the lines
	essential bool     // its lines are never trimmed (the context of a button, an own line)
	fixed     int      // the first `fixed` lines are never trimmed (the buttons of a merged category)
	tail      []string // never trimmed
}

func (m msgBlock) rendered() []string {
	var out []string
	if m.header != "" {
		out = append(out, m.header)
	}
	out = append(out, m.lines...)
	if m.more > 0 && len(m.lines) > 0 {
		out = append(out, fmt.Sprintf("…и ещё %d", m.more))
	}
	return append(out, m.tail...)
}

func escapeAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = html.EscapeString(s)
	}
	return out
}

func gatewayBlocks(bs []gatewayBlock) []msgBlock {
	out := make([]msgBlock, 0, len(bs))
	for _, b := range bs {
		out = append(out, msgBlock{header: html.EscapeString(b.Header), lines: escapeAll(b.Lines), more: b.More,
			essential: b.Essential, fixed: b.Fixed, tail: escapeAll(b.Tail)})
	}
	return out
}

// utf16Len is how Telegram counts the characters of a message.
func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// coverageLines are the closing lines: what has no news, then what could not be read.
func coverageLines(quiet, nodata []string) []string {
	var out []string
	if len(quiet) > 0 {
		out = append(out, "✅ Без новостей: "+html.EscapeString(strings.Join(quiet, ", ")))
	}
	if len(nodata) > 0 {
		out = append(out, "⚠️ нет данных: "+html.EscapeString(strings.Join(nodata, ", ")))
	}
	return out
}

// composeDigestV2 (a v2 gateway answer; v3 is composeDigest in digest_v3.go) joins the head, the categories and the closing
// lines, and trims it to Telegram's limit: the last category that still has a detail line loses its last one first (counted
// in «…и ещё N»). Headers, essential lines, tails and the closing lines are never dropped.
func composeDigestV2(head string, blocks []msgBlock, closing []string) string {
	join := func() string {
		lines := []string{head}
		for _, b := range blocks {
			lines = append(lines, b.rendered()...)
		}
		return strings.Join(append(lines, closing...), "\n")
	}
	for utf16Len(join()) > maxMessageChars {
		trimmed := false
		for i := len(blocks) - 1; i >= 0; i-- {
			if !blocks[i].essential && len(blocks[i].lines) > blocks[i].fixed {
				blocks[i].lines = blocks[i].lines[:len(blocks[i].lines)-1]
				blocks[i].more++
				trimmed = true
				break
			}
		}
		if !trimmed {
			break
		}
	}
	return join()
}

// vpnFleetNodata is the 🛰 VPN-fleet category until the VPN digest runs on homelab (migration step 5.3b): there is no
// source yet, so the closing line says «нет данных: VPN». The day a source exists it becomes a block here.
const vpnFleetNodata = "VPN"

// digestMessage is the manual digest (/digest, `statusbot print`): HTML text (at most 4096 characters) and the inline
// keyboard JSON ("" when there is no button).
func (b *Bot) digestMessage() (string, string) { return b.digestMessageAt(b.clockNow(), false) }

// digestMessageAt builds the digest as of `now`; `scheduled` is the morning send (the date in the head) as against a manual one.
// A v3 gateway answer is drawn by composeDigest (digest_v3.go); a v2 or older one by digestMessageV2, until the dispatcher bump
// lands (the deploy order of the gateway and statusbot does not matter).
func (b *Bot) digestMessageAt(now time.Time, scheduled bool) (string, string) {
	var a *approver
	if b.cfg.Approvals.BotURL != "" {
		var err error
		if a, err = newApprover(b); err != nil {
			log.Print(err)
			a = nil
		}
	}
	wrong, stale := b.homelabProblems()
	in := digestInput{Now: now, Scheduled: scheduled, Homelab: ownProblemLines(wrong, stale)}
	vpn, vpnFailed := b.vpnOwnerItems(now)
	in.VPN, in.VPNFailed = vpn, vpnFailed
	if a == nil {
		return composeDigest(in)
	}
	pending, queueWarn, known := a.approvalsParts()
	in.Approvals, in.QueueWarn, in.ApprovalsUnknown = pending, queueWarn, !known
	own := composeOwnLines(wrong, stale)
	approvals := approvalsLine(pending, queueWarn)
	room := maxMessageChars - utf16Len(digestHead(now, scheduled)) - utf16Len(strings.Join(own, "\n")) - utf16Len(approvals) - closingReserve
	d, err := a.fetchDigest(room)
	switch {
	case err != nil:
		log.Printf("digest: gateway: %v", err)
		in.GWDown = true
	case d.Version >= 3:
		in.GW = d
	default:
		return digestMessageV2(now, scheduled, d, approvals, known, own)
	}
	return composeDigest(in)
}

// ownProblemLines is the 🏠 section of the v3 brief: only what is wrong, one line per part ("" lines are not drawn).
func ownProblemLines(wrong, stale []string) []string {
	var out []string
	if len(wrong) > 0 {
		out = append(out, strings.Join(wrong, "; "))
	}
	if len(stale) > 0 {
		out = append(out, "Бэкапы: "+strings.Join(stale, "; "))
	}
	return out
}

// digestMessageV2 draws a v2 (or older) gateway answer as before: the greeting head, the categories, the own lines, and the
// closing lines for the quiet and the unreadable sources.
func digestMessageV2(now time.Time, scheduled bool, d *gatewayDigest, approvals string, known bool, own []string) (string, string) {
	head := digestHead(now, scheduled)
	var (
		blocks, tailBlocks []msgBlock
		quiet, nodata      []string
		markup, label      string
	)
	if approvals != "" {
		tailBlocks = append(tailBlocks, msgBlock{header: approvals, essential: true})
	}
	if d.Blocks == nil { // an older gateway: its text (at most 15 lines) as it is
		text := []string{emptyDigestLine(d)}
		if !d.Empty && strings.TrimSpace(d.Text) != "" {
			text = strings.Split(strings.TrimSpace(d.Text), "\n")
			markup = digestKeyboard(d.Buttons)
		}
		blocks = append(blocks, msgBlock{lines: escapeAll(text), essential: true})
	} else {
		blocks = gatewayBlocks(d.Blocks)
		quiet, nodata = d.Quiet, d.Nodata
		markup = digestKeyboard(d.Buttons)
		if d.Stale {
			label = d.AsOfLabel
		}
	}
	if approvals == "" && known {
		quiet = append(quiet, "решения")
	} else if approvals == "" {
		nodata = append(nodata, "решения")
	}
	nodata = append(nodata, vpnFleetNodata)
	blocks = append(blocks, tailBlocks...)
	if len(own) > 0 {
		blocks = append(blocks, msgBlock{header: own[0], lines: own[1:], essential: true})
	}
	closing := coverageLines(quiet, nodata)
	if label != "" {
		closing = append(closing, html.EscapeString(label))
	}
	return composeDigestV2(head, blocks, closing), markup
}

// sendScheduledDigest is `statusbot digest` (the 10:00 timer): the morning digest, only inside the morning window. A
// run outside it (a switch that restarted the timer at night, a late catch-up) logs and sends nothing.
func (b *Bot) sendScheduledDigest() (bool, error) {
	now := b.clockNow()
	if !inDigestWindow(now) {
		log.Printf("digest: %s is outside the morning window %02d:00-%02d:00 (%s); nothing sent",
			now.In(digestLocation()).Format("15:04"), digestFrom, digestUntil, digestZone)
		return false, nil
	}
	today := now.In(digestLocation()).Format("2006-01-02")
	if last := b.digestStampRead(); last == today {
		log.Printf("digest: already sent today (%s); nothing sent", today)
		return false, nil
	}
	text, markup := b.digestMessageAt(now, true)
	if err := b.sendMarkup(text, markup); err != nil {
		return true, err // no stamp: a later run in the window tries again
	}
	if err := b.digestStampWrite(today); err != nil {
		log.Printf("digest: sent, but the once-a-day stamp could not be written: %v", err)
	}
	return true, nil
}

// digestStampFile is where the date of the last scheduled send is kept: the unit's CacheDirectory (CACHE_DIRECTORY,
// systemd's /var/cache/statusbot), which survives between runs.
func (b *Bot) digestStampFile() string {
	dir := b.stampDir
	if dir == "" {
		dir = strings.SplitN(os.Getenv("CACHE_DIRECTORY"), ":", 2)[0]
	}
	if dir == "" {
		dir = "/var/cache/statusbot"
	}
	return filepath.Join(dir, "digest-sent")
}

// digestStampRead is the Belgrade date (YYYY-MM-DD) of the last scheduled send, "" when unknown.
func (b *Bot) digestStampRead() string {
	raw, err := os.ReadFile(b.digestStampFile())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func (b *Bot) digestStampWrite(day string) error {
	f := b.digestStampFile()
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	tmp := f + ".tmp"
	if err := os.WriteFile(tmp, []byte(day+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, f)
}

// ── taps ──────────────────────────────────────────────────────────────────

// actionCallback handles a press on a digest button ("a:<id>"). It answers the query at once and runs the POST to
// the gateway in a goroutine, so the update loop is free; the result is written into the message by runTap.
func (a *approver) actionCallback(cq callbackQuery) {
	if cq.From.ID != a.owner || cq.Message == nil || cq.Message.Chat.ID != a.b.chatID {
		a.answer(cq.ID, "") // not the owner: say nothing
		return
	}
	id := strings.TrimPrefix(cq.Data, actionPrefix)
	if !actionIDRe.MatchString(id) {
		a.answer(cq.ID, "Ignored")
		return
	}
	a.answer(cq.ID, "Принято…")
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("digest: tap %s: %v", id, r)
			}
		}()
		a.runTap(cq, id)
	}()
}

func (a *approver) answer(id, text string) {
	if err := a.b.answerCallback(id, cutRunes(text, answerMax)); err != nil {
		log.Print(err)
	}
}

// runTap POSTs the tap and edits the tapped row with what came back: «✅» done, «🕓» queued (the laptop sleeps),
// «⏳» still running, «⚠️ why» for a refusal. A gateway that does not answer leaves a pressable «⚠️ …» button. A promise
// button's answer carries more: the mark with the line's number and the outcome («✅ 1 · в SP», «✖ 2 · убрано»), the line to
// strike through (`line`), a «↩ N · вернуть» button (`undo`) and, after an undo, the buttons to put back (`restore`).
func (a *approver) runTap(cq callbackQuery, id string) {
	code, raw, err := a.gatewayVia(a.tapc, "POST", "/bot/action/"+id, struct{}{})
	if err != nil || code >= 500 {
		log.Printf("digest: action %s: %v (HTTP %d)", id, err, code)
		if strings.HasPrefix(tappedLabel(cq), "↩") {
			return // the row keeps its mark and the undo button: pressing it again is the retry
		}
		a.markTapped(cq, "⚠️ Шлюз не ответил, нажми ещё раз", true)
		return
	}
	var res struct {
		OK         bool   `json:"ok"`
		StatusText string `json:"status_text"`
		State      string `json:"state"`
		// Mark replaces the pressed button's own label (a question: «Ответ: Да»); Siblings are the other buttons of the
		// same decision (the other options of a question), which go away with it.
		Mark     string   `json:"mark"`
		Siblings []string `json:"siblings"`
		// DoneGlyph replaces the «✅» of a done mark («✖» for «Не надо»).
		DoneGlyph string `json:"done_glyph"`
		Line      *struct {
			N       int    `json:"n"`
			Outcome string `json:"outcome"`
		} `json:"line"`
		Undo *struct {
			ActionID string `json:"action_id"`
			Label    string `json:"label"`
		} `json:"undo"`
		Restore *struct {
			N       int `json:"n"`
			Buttons []struct {
				Label    string `json:"label"`
				ActionID string `json:"action_id"`
			} `json:"buttons"`
		} `json:"restore"`
	}
	_ = json.Unmarshal(raw, &res)
	text := strings.TrimSpace(res.StatusText)
	if text == "" {
		text = "Не получилось"
	}
	label := strings.TrimSpace(res.Mark)
	if label == "" {
		label = tappedLabel(cq)
	}
	// A press on «↩ N · вернуть» that does not end done (refused, queued, still running) takes only the undo button off the row:
	// the mark of the decision stays, whatever the answer says. (A gateway that did not answer is handled above.)
	if res.State != "done" && strings.HasPrefix(tappedLabel(cq), "↩") {
		a.editTapped(cq, "", tapEdit{dropPressed: true})
		return
	}
	switch res.State {
	case "done":
		if r := res.Restore; r != nil && r.N > 0 {
			var back []button
			for _, b := range r.Buttons {
				if actionIDRe.MatchString(b.ActionID) && strings.TrimSpace(b.Label) != "" {
					back = append(back, button{Text: cutRunes(strings.TrimSpace(b.Label), maxButtonLabel), CallbackData: actionPrefix + b.ActionID})
				}
			}
			if len(back) > 0 {
				a.editTapped(cq, "", tapEdit{restore: back, unstrike: r.N})
				return
			}
		}
		glyph := "✅"
		if g := strings.TrimSpace(res.DoneGlyph); g != "" && runeLen(g) <= 2 {
			glyph = g
		}
		ed := tapEdit{siblings: res.Siblings}
		if l := res.Line; l != nil && l.N > 0 && strings.TrimSpace(l.Outcome) != "" {
			ed.strike = &tapLine{N: l.N, Outcome: strings.TrimSpace(l.Outcome)}
		}
		if u := res.Undo; u != nil && actionIDRe.MatchString(u.ActionID) {
			ul := strings.TrimSpace(u.Label)
			if ul == "" {
				ul = "↩ вернуть"
			}
			ed.undo = &button{Text: cutRunes(ul, maxButtonLabel), CallbackData: actionPrefix + u.ActionID}
		}
		a.editTapped(cq, glyph+" "+label, ed)
	case "queued":
		a.markTapped(cq, "🕓 "+label, false, res.Siblings...)
	case "running":
		a.markTapped(cq, "⏳ "+label, false, res.Siblings...)
	default: // failed, blocked, unknown, expired: the row says why
		a.markTapped(cq, "⚠️ "+text, false)
	}
}

// tappedLabel is the text of the pressed button in the keyboard Telegram sent with the press.
func tappedLabel(cq callbackQuery) string {
	if cq.Message == nil || cq.Message.ReplyMarkup == nil {
		return "Готово"
	}
	for _, row := range cq.Message.ReplyMarkup.InlineKeyboard {
		for _, btn := range row {
			if btn.CallbackData == cq.Data {
				return btn.Text
			}
		}
	}
	return "Готово"
}

// tapEdit is what a tap changes in the message besides the tapped row's mark.
type tapEdit struct {
	retry    bool     // the button keeps its action id so it can be pressed again
	siblings []string // the other buttons of the same decision, which go away with it
	undo     *button  // «↩ N · вернуть»: stays in the row beside the mark
	strike   *tapLine // the promise line to strike through, with the outcome after it
	restore  []button // after an undo: the buttons that replace the row
	unstrike int      // after an undo: the promise whose line is struck through no more
	// dropPressed takes the pressed button out of its row and leaves the rest (the mark) as it is.
	dropPressed bool
}

// markTapped replaces the tapped button's keyboard row with one button «mark» (inert, so nobody presses twice; with
// retry the button keeps its action id so it can be pressed again).
func (a *approver) markTapped(cq callbackQuery, mark string, retry bool, siblings ...string) {
	a.editTapped(cq, mark, tapEdit{retry: retry, siblings: siblings})
}

// editTapped is markTapped with the rest of a tap's edit: an undo button beside the mark, the promise line struck through
// (or the strike taken off after an undo) and the row put back. Edits go through one remembered keyboard and text per message,
// under a lock, so two taps in flight on the same message do not undo each other's changes. A message whose keyboard is not
// there is left alone; one whose text is not there (older than 48 h) gets the keyboard edit only.
func (a *approver) editTapped(cq callbackQuery, mark string, ed tapEdit) {
	if cq.Message == nil {
		return
	}
	id := strings.TrimPrefix(cq.Data, actionPrefix)
	a.kbMu.Lock()
	defer a.kbMu.Unlock()
	rows, ok := a.kb[cq.Message.MessageID]
	if !ok {
		if cq.Message.ReplyMarkup == nil {
			return
		}
		rows = cq.Message.ReplyMarkup.InlineKeyboard
	}
	out := make([][]button, 0, len(rows))
	found := false
	sib := map[string]bool{}
	for _, s := range ed.siblings {
		if actionIDRe.MatchString(s) {
			sib[actionPrefix+s], sib[noopPrefix+s] = true, true
		}
	}
	for _, row := range rows {
		hit, sibling := false, false
		for _, btn := range row {
			if btn.CallbackData == cq.Data || btn.CallbackData == noopPrefix+id {
				hit = true
			} else if sib[btn.CallbackData] {
				sibling = true
			}
		}
		if !hit {
			if !sibling { // a row of the same decision goes away with the pressed button
				out = append(out, row)
			}
			continue
		}
		found = true
		if ed.dropPressed {
			var keep []button
			for _, btn := range row {
				if btn.CallbackData != cq.Data {
					keep = append(keep, btn)
				}
			}
			if len(keep) > 0 {
				out = append(out, keep)
			}
			continue
		}
		if len(ed.restore) > 0 {
			out = append(out, ed.restore)
			continue
		}
		data := noopPrefix + id
		if ed.retry {
			data = actionPrefix + id
		}
		newRow := []button{{Text: cutRunes(mark, maxButtonLabel), CallbackData: data}}
		if ed.undo != nil {
			newRow = append(newRow, *ed.undo)
		}
		out = append(out, newRow)
	}
	if !found {
		return
	}
	mid := cq.Message.MessageID
	base, haveText := a.txt[mid]
	if !haveText && cq.Message.Text != "" {
		base, haveText = tgText{Text: cq.Message.Text, Entities: cq.Message.Entities}, true
	}
	var next tgText
	changed := false
	if haveText {
		switch {
		case ed.strike != nil:
			next, changed = strikeLine(base, ed.strike.N, ed.strike.Outcome)
		case ed.unstrike > 0:
			next, changed = unstrikeLine(base, ed.unstrike)
		}
		if changed && utf16Len(next.Text) > maxMessageChars {
			changed = false
		}
	}
	if changed {
		raw, _ := json.Marshal(next.Entities)
		err := a.b.api("editMessageText", url.Values{
			"chat_id":                  {strconv.FormatInt(a.b.chatID, 10)},
			"message_id":               {strconv.FormatInt(mid, 10)},
			"text":                     {next.Text},
			"entities":                 {string(raw)},
			"disable_web_page_preview": {"true"},
			"reply_markup":             {keyboard(out...)},
		}, nil)
		if err != nil && !editIsFinal(err) {
			log.Print(err)
			changed = false // the text could not be changed: the keyboard still is
		}
	}
	if !changed {
		err := a.b.api("editMessageReplyMarkup", url.Values{
			"chat_id":      {strconv.FormatInt(a.b.chatID, 10)},
			"message_id":   {strconv.FormatInt(mid, 10)},
			"reply_markup": {keyboard(out...)},
		}, nil)
		if err != nil && !editIsFinal(err) {
			log.Print(err)
			return
		}
	}
	if len(a.kb) >= keyboardMemory {
		a.kb = map[int64][][]button{}
	}
	a.kb[mid] = out
	if changed {
		if len(a.txt) >= keyboardMemory {
			a.txt = map[int64]tgText{}
		}
		a.txt[mid] = next
	}
}

// ── outcomes ──────────────────────────────────────────────────────────────

// outcomePoller tells the owner how a tap that was answered «Сделаю…» ended (done, or failed with the reason). Like
// the reminder poller: at-least-once, an ack that failed is retried without sending the line twice.
type outcomePoller struct {
	a    *approver
	down bool
	sent map[string]time.Time
}

func newOutcomePoller(a *approver) *outcomePoller {
	return &outcomePoller{a: a, sent: map[string]time.Time{}}
}

type outcome struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Text  string `json:"text"`
}

func (o outcome) valid() bool { return actionIDRe.MatchString(o.ID) && strings.TrimSpace(o.Text) != "" }

func (p *outcomePoller) fetch() ([]outcome, error) {
	code, raw, err := p.a.gateway("GET", "/bot/action-outcomes", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("/bot/action-outcomes: HTTP %d", code)
	}
	var body struct {
		Outcomes []json.RawMessage `json:"outcomes"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("/bot/action-outcomes: %w", err)
	}
	var out []outcome
	for _, r := range body.Outcomes {
		var o outcome
		if json.Unmarshal(r, &o) == nil && o.valid() {
			out = append(out, o)
		}
	}
	return out, nil
}

func (p *outcomePoller) ack(id string) error {
	code, _, err := p.a.gateway("POST", "/bot/action-outcomes/"+id+"/sent", struct{}{})
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("/bot/action-outcomes/%s/sent: HTTP %d", id, code)
	}
	return nil
}

func (p *outcomePoller) loop(interval time.Duration) {
	for {
		p.tick()
		time.Sleep(interval)
	}
}

// tick is one poll: it must never crash the bot, whatever the gateway says.
func (p *outcomePoller) tick() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("outcomes: %v", r)
		}
	}()
	os, err := p.fetch()
	if err != nil {
		if !p.down {
			log.Printf("outcomes: gateway unreachable, retrying every %ds: %v", outcomePollSeconds, err)
			p.down = true
		}
		return
	}
	p.down = false
	now := p.a.now()
	for id, at := range p.sent {
		if now.Sub(at) > sentMemory {
			delete(p.sent, id)
		}
	}
	for _, o := range os {
		if _, done := p.sent[o.ID]; !done {
			if err := p.a.b.send(html.EscapeString(cutRunes(strings.TrimSpace(o.Text), 300))); err != nil {
				log.Printf("outcomes: send %s: %v (not acked, offered again)", o.ID, err)
				continue
			}
			p.sent[o.ID] = now
		}
		if err := p.ack(o.ID); err != nil {
			log.Printf("outcomes: ack %s: %v (sent; only the ack is retried)", o.ID, err)
			continue
		}
		delete(p.sent, o.ID)
	}
}
