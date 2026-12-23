package main

// statusbot send: the one way a homelab script writes to the owner's chat. No CONFIG and no daemon: it takes the token from
// the environment, renders one shape and exits non-zero when the message did not go out, so the caller can fall back
// (notify-telegram@ does, with plain curl).
//
//	<emoji> <level> · <what>
//	▸ <where — fact>            (one line per --where)
//	Дальше: <next>              (text in `backticks` becomes <code>)
//
// `ok` and `info` are sent without a sound; `crit` and `warn` too between 23:00 and 09:00 in Belgrade, unless --loud says
// that it cannot wait for the morning (homelab is down, a disk is failing or full).

import (
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the night must not depend on the host's zone files
	"unicode/utf16"
)

type message struct {
	Level string
	What  string
	Where []string
	Next  string
	// Loud keeps the sound of crit and warn at night.
	Loud bool
}

var levels = map[string]struct {
	head   string
	silent bool
}{
	"crit": {"🔴 Сбой", false},
	"warn": {"🟡 Внимание", false},
	"ok":   {"✅ Снова в порядке", true},
	"info": {"ℹ️ К сведению", true},
}

const nightFrom, nightTo = 23, 9 // hours in ownerZone

var ownerZone = func() *time.Location {
	l, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		panic(err) // embedded, so only a typo gets here
	}
	return l
}()

func isNight(t time.Time) bool {
	h := t.In(ownerZone).Hour()
	return h >= nightFrom || h < nightTo
}

// maxMessageChars is Telegram's limit for one message, in UTF-16 units of the text after its tags are parsed.
const maxMessageChars = 4096

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// Caps in UTF-16 units of the visible text, per part: together with the head and the markers they stay under maxMessageChars,
// so the message never has to be cut after it became HTML.
const (
	maxWhatUnits  = 300
	maxWhereUnits = 2800
	maxNextUnits  = 700
)

// cutUnits keeps at most n UTF-16 units of s, on a whole character, with «…» when it cut.
func cutUnits(s string, n int) string {
	if utf16Len(s) <= n {
		return s
	}
	units := 1 // the «…»
	for i, r := range s {
		if units += utf16.RuneLen(r); units > n {
			return s[:i] + "…"
		}
	}
	return s
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ToValidUTF8(s, "�")), " ")
}

var backtickRe = regexp.MustCompile("`([^`]+)`")

func (m message) render() (text string, silent bool, err error) {
	l, ok := levels[m.Level]
	if !ok {
		return "", false, fmt.Errorf("unknown level %q (crit, warn, ok, info)", m.Level)
	}
	what := oneLine(m.What)
	if what == "" {
		return "", false, errors.New("--what is empty")
	}
	lines := []string{l.head + " · " + html.EscapeString(cutUnits(what, maxWhatUnits))}
	left := maxWhereUnits
	for i, w := range m.Where {
		if w = oneLine(w); w == "" {
			continue
		}
		// Room for this line's marker and for the line that says how many were left out.
		if n := utf16Len(w) + 3; n > left && left < maxWhereUnits {
			lines = append(lines, fmt.Sprintf("▸ …и ещё %d", len(m.Where)-i))
			break
		} else {
			left -= n
		}
		lines = append(lines, "▸ "+html.EscapeString(cutUnits(w, maxWhereUnits)))
	}
	if next := oneLine(m.Next); next != "" {
		lines = append(lines, "Дальше: "+backtickRe.ReplaceAllString(html.EscapeString(cutUnits(next, maxNextUnits)), "<code>$1</code>"))
	}
	return strings.Join(lines, "\n"), l.silent, nil
}

// deliverBackoff is the wait before each retry: five attempts, under a minute in all, unless Telegram asks for longer.
var deliverBackoff = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second}

// maxRetryAfter bounds how long a 429 may hold the caller: four of them must fit the 5 minutes of notify-telegram@, so that
// its curl fallback still runs.
const maxRetryAfter = 45 * time.Second

// deliver sends m, retrying what may pass (no network, 5xx, 429). A refusal of the message itself is final.
func (b *Bot) deliver(m message) error {
	text, silent, err := m.render()
	if err != nil {
		return err
	}
	silent = silent || (!m.Loud && isNight(b.clockNow()))
	form := url.Values{
		"chat_id":              {strconv.FormatInt(b.chatID, 10)},
		"text":                 {text},
		"parse_mode":           {"HTML"},
		"link_preview_options": {`{"is_disabled":true}`},
		"disable_notification": {strconv.FormatBool(silent)},
	}
	for i := 0; ; i++ {
		err = b.api("sendMessage", form)
		if err == nil || i >= len(deliverBackoff) {
			return err
		}
		wait := deliverBackoff[i]
		var te *tgError
		if errors.As(err, &te) {
			if te.Code != 429 && te.Code < 500 {
				return err
			}
			if ra := time.Duration(te.RetryAfter) * time.Second; ra > wait {
				wait = min(ra, maxRetryAfter)
			}
		}
		b.sleep(wait)
	}
}

func (b *Bot) sleep(d time.Duration) {
	if b.pause != nil {
		b.pause(d)
		return
	}
	time.Sleep(d)
}

func parseSend(args []string, errOut io.Writer) (message, error) {
	var m message
	fs := flag.NewFlagSet("statusbot send", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&m.Level, "level", "crit", "crit, warn, ok or info")
	fs.StringVar(&m.What, "what", "", "what happened, at most six words")
	fs.Func("where", "where and one fact; may be repeated", func(s string) error {
		m.Where = append(m.Where, s)
		return nil
	})
	fs.StringVar(&m.Next, "next", "", "one next step; `code` in backticks")
	fs.BoolVar(&m.Loud, "loud", false, "keep the sound of crit and warn at night")
	if err := fs.Parse(args); err != nil {
		return m, err
	}
	if fs.NArg() > 0 {
		return m, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	_, _, err := m.render()
	return m, err
}
