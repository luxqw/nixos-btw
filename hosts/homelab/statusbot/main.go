// statusbot answers one Telegram chat about homelab: health, backups (3-2-1),
// logs, restarts from an allowlist, and a morning digest. Everything specific to
// the host comes from the JSON config that NixOS generates.
//
//	statusbot serve  CONFIG   long-poll Telegram, answer commands, announce approvals
//	statusbot digest CONFIG   send the morning digest once (run by a timer; only 09:00-13:00 Belgrade and at most once a
//	                          Belgrade day, else nothing is sent)
//	statusbot questions CONFIG  send the open owner questions once (18:00 timer; nothing when none are open)
//	statusbot print  CONFIG   print the manual digest to stdout, for testing
//	statusbot check  CONFIG   tell the chat about new homelab problems and their recovery, once each (06:30 timer; nothing
//	                          when nothing changed; check.go)
//	statusbot send --level L --what W [--where P]... [--next N]
//	                          send one message in the common shape, for scripts and units (send.go; no CONFIG)
//
// serve also runs the pollers that need no timer: reminders (reminders.go), how queued taps ended (digest.go), urgent
// owner questions (questions.go), «пока тебя не было» and legion notices (away.go), and reports the owner's activity.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Repo struct {
	Medium    string `json:"medium"`
	Repo      string `json:"repo,omitempty"`
	Heartbeat string `json:"heartbeat,omitempty"`
}

type Class struct {
	Name  string   `json:"name"`
	Live  string   `json:"live"`
	Repos []string `json:"repos"`
	// Copies is how many copies count as enough; 0 means the usual 3.
	Copies int `json:"copies,omitempty"`
}

type Config struct {
	PasswordFile string          `json:"passwordFile"`
	Repos        map[string]Repo `json:"repos"`
	Classes      []Class         `json:"classes"`
	BackupUnits  []string        `json:"backupUnits"`
	Services     []string        `json:"services"`
	Disks        []string        `json:"disks"`
	Gatus        string          `json:"gatus"`
	Scrutiny     string          `json:"scrutiny"`
	FlakeLock    string          `json:"flakeLock"`
	MaxAgeHours  float64         `json:"maxAgeHours"`
	// NotifyStampDir is where notify-telegram@ leaves one file per unit it has reported (check.go).
	NotifyStampDir string `json:"notifyStampDir"`
	// UserHomes are the home directories whose ~/.config/systemd/user must hold no hand-placed files (check.go).
	UserHomes []string `json:"userHomes"`
	// Approvals turns on the approval notices (approvals.go); an empty botUrl keeps them off.
	Approvals ApprovalsConfig `json:"approvals"`
}

type Bot struct {
	cfg    Config
	token  string
	chatID int64
	http   *http.Client
	// apiBase is the Telegram Bot API root; empty means the real one (tests point it at a fake).
	apiBase string
	// clock is the time source (tests set it); nil means time.Now.
	clock func() time.Time
	// stampDir holds the once-a-day digest stamp (tests set it); empty means $CACHE_DIRECTORY, then /var/cache/statusbot.
	stampDir string
	// pause replaces time.Sleep between send and probe retries (tests set it).
	pause func(time.Duration)
	// listFailed replaces the systemctl query for failed units (tests set it).
	listFailed func() ([]string, error)
}

func (b *Bot) clockNow() time.Time {
	if b.clock != nil {
		return b.clock()
	}
	return time.Now()
}

// newBot takes the token and the chat from the environment.
func newBot(cfg Config) (*Bot, error) {
	chatID, err := strconv.ParseInt(os.Getenv("TELEGRAM_CHAT_ID"), 10, 64)
	if err != nil || os.Getenv("TELEGRAM_TOKEN") == "" {
		return nil, errors.New("TELEGRAM_TOKEN and TELEGRAM_CHAT_ID must be set")
	}
	return &Bot{cfg: cfg, token: os.Getenv("TELEGRAM_TOKEN"), chatID: chatID, http: &http.Client{Timeout: 70 * time.Second},
		apiBase: os.Getenv("TELEGRAM_API_BASE")}, nil
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "send" {
		m, err := parseSend(os.Args[2:], os.Stderr)
		if err != nil {
			log.Fatal(err)
		}
		b, err := newBot(Config{})
		if err != nil {
			log.Fatal(err)
		}
		b.http.Timeout = 15 * time.Second
		if err := b.deliver(m); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) != 3 {
		log.Fatal("usage: statusbot serve|digest|questions|print|check CONFIG, or statusbot send --help")
	}
	raw, err := os.ReadFile(os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Fatal(err)
	}
	if os.Args[1] == "print" {
		fmt.Println((&Bot{cfg: cfg}).digest())
		return
	}
	b, err := newBot(cfg)
	if err != nil {
		log.Fatal(err)
	}

	switch os.Args[1] {
	case "serve":
		b.serve()
	case "digest":
		if _, err := b.sendScheduledDigest(); err != nil {
			log.Fatal(err)
		}
	case "questions":
		if err := b.sendQuestions(); err != nil {
			log.Fatal(err)
		}
	case "check":
		b.http.Timeout = 15 * time.Second
		if err := b.check(); err != nil {
			log.Fatal(err)
		}
	default:
		log.Fatalf("unknown mode %q", os.Args[1])
	}
}

// ── Telegram ──────────────────────────────────────────────────────────────

// tgError is a refusal from the Telegram Bot API; Code is Telegram's error_code.
type tgError struct {
	Method, Description string
	Code                int
	// RetryAfter is how many seconds a 429 asks to wait (0: not said).
	RetryAfter int
}

func (e *tgError) Error() string { return e.Method + ": " + e.Description }

func (b *Bot) api(method string, form url.Values, out any) error {
	base := b.apiBase
	if base == "" {
		base = "https://api.telegram.org"
	}
	resp, err := b.http.PostForm(base+"/bot"+b.token+"/"+method, form)
	if err != nil {
		// *url.Error carries the request URL, which contains the bot token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s: %w", method, err)
	}
	defer resp.Body.Close()
	var body struct {
		OK          bool            `json:"ok"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return err
	}
	if !body.OK {
		return &tgError{Method: method, Description: body.Description, Code: body.ErrorCode, RetryAfter: body.Parameters.RetryAfter}
	}
	if out != nil {
		return json.Unmarshal(body.Result, out)
	}
	return nil
}

func (b *Bot) send(text string) error { return b.sendMarkup(text, "") }

// sendMarkup sends text with an inline keyboard (JSON, as keyboard() builds it); "" sends none.
func (b *Bot) sendMarkup(text, markup string) error {
	text = fitTelegram(text)
	form := url.Values{
		"chat_id":    {strconv.FormatInt(b.chatID, 10)},
		"text":       {text},
		"parse_mode": {"HTML"},
	}
	if markup != "" {
		form.Set("reply_markup", markup)
	}
	return b.api("sendMessage", form, nil)
}

var commands = [][2]string{
	{"status", "состояние: юниты, проверки, диски, температура, обновления"},
	{"backups", "бэкапы по правилу 3-2-1 для каждого вида данных"},
	{"backup", "запустить все бэкапы сейчас"},
	{"logs", "последние строки журнала сервиса: /logs immich-server"},
	{"restart", "перезапустить сервис из списка: /restart jellyfin"},
	{"digest", "утренняя сводка прямо сейчас"},
}

func (b *Bot) serve() {
	var list []map[string]string
	for _, c := range commands {
		list = append(list, map[string]string{"command": c[0], "description": c[1]})
	}
	cmds, _ := json.Marshal(list)
	if err := b.api("setMyCommands", url.Values{"commands": {string(cmds)}}, nil); err != nil {
		log.Print(err)
	}

	var ap *approver
	if b.cfg.Approvals.BotURL != "" {
		var err error
		if ap, err = newApprover(b); err != nil {
			log.Fatal(err)
		}
		go ap.loop()
		go newReminderPoller(ap).loop(remindPollSeconds * time.Second) // T2.3: time reminders, same botUrl
		go newOutcomePoller(ap).loop(outcomePollSeconds * time.Second) // T2.4a: how a queued tap ended, same botUrl
		go newUrgentPoller(ap).loop(urgentPollSeconds * time.Second)   // T2.4c: urgent owner questions, same botUrl
		go newAwayPoller(ap).loop(awayPollSeconds * time.Second)       // T2.4d: «пока тебя не было», same botUrl
		go newNoticePoller(ap).loop(noticePollSeconds * time.Second)   // T2.4d: provider / disk notices from legion, same botUrl
		go newOfferPoller(ap).loop(offerPollSeconds * time.Second)     // T2.5: messages with buttons the gateway wants sent at once (voice launch request), same botUrl
	}

	offset := 0
	for {
		updates, err := b.getUpdates(offset, 50)
		if err != nil {
			log.Print(err)
			time.Sleep(10 * time.Second)
			continue
		}
		for _, u := range updates {
			offset = u.UpdateID + 1
			b.dispatch(ap, u)
		}
	}
}

type callbackQuery struct {
	ID   string `json:"id"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *cbMessage `json:"message"`
	Data    string     `json:"data"`
}

// cbMessage is the message a pressed button sits on. Text and Entities are the message as Telegram shows it (a message too old
// to be edited has none): a tap that strikes a promise's line through edits the text through them (tapline.go).
type cbMessage struct {
	MessageID int64 `json:"message_id"`
	Chat      struct {
		ID int64 `json:"id"`
	} `json:"chat"`
	Text        string     `json:"text"`
	Entities    []tgEntity `json:"entities"`
	ReplyMarkup *struct {
		InlineKeyboard [][]button `json:"inline_keyboard"`
	} `json:"reply_markup"`
}

type update struct {
	UpdateID int `json:"update_id"`
	Message  *struct {
		From struct {
			ID int64 `json:"id"`
		} `json:"from"`
		Chat struct {
			ID int64 `json:"id"`
		} `json:"chat"`
		Text string `json:"text"`
	} `json:"message"`
	CallbackQuery *callbackQuery `json:"callback_query"`
}

func (b *Bot) getUpdates(offset, timeout int) ([]update, error) {
	var updates []update
	err := b.api("getUpdates", url.Values{
		"offset":          {strconv.Itoa(offset)},
		"timeout":         {strconv.Itoa(timeout)},
		"allowed_updates": {`["message","callback_query"]`},
	}, &updates)
	return updates, err
}

// dispatch handles one update. ap is nil when approvals are off; a callback is
// still answered, so a button never spins.
func (b *Bot) dispatch(ap *approver, u update) {
	if u.CallbackQuery != nil {
		if ap != nil {
			ap.noteTapActivity(*u.CallbackQuery) // T2.4d: the owner is here (fire and forget)
			ap.callback(*u.CallbackQuery)
		} else if err := b.answerCallback(u.CallbackQuery.ID, ""); err != nil {
			log.Print(err)
		}
		return
	}
	if u.Message == nil || u.Message.Chat.ID != b.chatID {
		return
	}
	if ap != nil {
		ap.noteMessageActivity(u.Message.From.ID) // T2.4d: the owner is here (fire and forget)
	}
	text, markup := b.reply(u.Message.Text)
	if err := b.sendMarkup(text, markup); err != nil {
		log.Print(err)
	}
}

// reply is the answer to a chat message: the text and an optional inline keyboard (only the digest has one).
func (b *Bot) reply(text string) (string, string) {
	if f := strings.Fields(text); len(f) > 0 && strings.TrimPrefix(strings.SplitN(f[0], "@", 2)[0], "/") == "digest" {
		return b.digestMessage()
	}
	return b.handle(text), ""
}

func (b *Bot) handle(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return b.help()
	}
	cmd := strings.TrimPrefix(strings.SplitN(fields[0], "@", 2)[0], "/")
	arg := ""
	if len(fields) > 1 {
		arg = fields[1]
	}
	switch cmd {
	case "status":
		return b.status()
	case "backups":
		return b.backups()
	case "backup":
		return b.backupNow()
	case "logs":
		return b.logs(arg)
	case "restart":
		return b.restart(arg)
	case "digest":
		return b.digest()
	default:
		return b.help()
	}
}

func (b *Bot) help() string {
	var s strings.Builder
	s.WriteString("<b>Хоумлаб</b>\n")
	for _, c := range commands {
		fmt.Fprintf(&s, "/%s — %s\n", c[0], html.EscapeString(c[1]))
	}
	return s.String()
}

// ── commands ──────────────────────────────────────────────────────────────

// run kills a command that hangs, so one stuck SFTP or journal read can't
// freeze the poll loop. WaitDelay covers children (ssh under restic) that keep
// the output pipe open after the kill.
func run(name string, args ...string) (string, error) {
	return runFor(90*time.Second, name, args...)
}

func runFor(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// pre keeps the newest lines of s, well under Telegram's 4096 limit: send's
// own cut would drop the closing tag and Telegram rejects the message. It
// escapes first and trims after, on a line boundary, so neither an entity nor
// a tag is ever cut in half. A newest line too long for that is cut by runes
// before escaping; no rune escapes to more than 5 bytes.
func pre(s string) string {
	const limit = 3000
	esc := html.EscapeString(s)
	if len(esc) > limit {
		tail := esc[len(esc)-limit-1:]
		if i := strings.IndexByte(tail, '\n'); i >= 0 && i+1 < len(tail) {
			esc = tail[i+1:]
		} else {
			r := []rune(s)
			esc = html.EscapeString(string(r[len(r)-limit/5:]))
		}
		esc = "…\n" + esc
	}
	return "<pre>" + esc + "</pre>"
}

// unit resolves svc against the allowlist, also by instance name ("pumpkin"
// for container@pumpkin), and returns the unit or else the reply to send.
func (b *Bot) unit(svc string) (string, string) {
	if svc == "" {
		return "", "Какой сервис? " + strings.Join(b.cfg.Services, ", ")
	}
	if slices.Contains(b.cfg.Services, svc) {
		return svc, ""
	}
	for _, s := range b.cfg.Services {
		if strings.HasSuffix(s, "@"+svc) {
			return s, ""
		}
	}
	return "", "Такого нет в списке. Можно: " + strings.Join(b.cfg.Services, ", ")
}

func (b *Bot) logs(svc string) string {
	svc, msg := b.unit(svc)
	if msg != "" {
		return html.EscapeString(msg)
	}
	out, _ := run("journalctl", "-u", svc, "-n", "25", "--no-pager", "-o", "short-iso")
	return "<b>" + html.EscapeString(svc) + "</b>\n" + pre(out)
}

func (b *Bot) restart(svc string) string {
	svc, msg := b.unit(svc)
	if msg != "" {
		return html.EscapeString(msg)
	}
	// Longer than a slow stop (90 s for several units) plus the start.
	if out, err := runFor(5*time.Minute, "systemctl", "restart", svc); err != nil {
		return "❌ Перезапуск не удался\n" + pre(out)
	}
	time.Sleep(3 * time.Second)
	state, _ := run("systemctl", "is-active", svc)
	return fmt.Sprintf("🔄 %s: %s", html.EscapeString(svc), html.EscapeString(state))
}

func (b *Bot) backupNow() string {
	args := append([]string{"start", "--no-block"}, b.cfg.BackupUnits...)
	if out, err := run("systemctl", args...); err != nil {
		return "❌ Не удалось запустить\n" + pre(out)
	}
	return "▶️ Запущено: " + html.EscapeString(strings.Join(b.cfg.BackupUnits, ", ")) +
		"\nЗагляни в /backups позже; о сбоях бот напишет сам."
}

// digest is the digest text alone (`statusbot print`); digestMessage (digest.go) also returns the keyboard.
func (b *Bot) digest() string {
	text, _ := b.digestMessage()
	return text
}
