// statusbot tells one Telegram chat what is wrong with homelab. No daemon and no commands: each run does one thing.
// Everything specific to the host comes from the JSON config that NixOS generates.
//
//	statusbot check  CONFIG   tell the chat about new homelab problems and their recovery, once each (06:30 timer; nothing
//	                          when nothing changed; check.go)
//	statusbot send --level L --what W [--where P]... [--next N] [--loud]
//	                          send one message in the common shape, for scripts and units (send.go; no CONFIG)
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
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
	Disks        []string        `json:"disks"`
	Gatus        string          `json:"gatus"`
	Scrutiny     string          `json:"scrutiny"`
	MaxAgeHours  float64         `json:"maxAgeHours"`
	// NotifyStampDir is where notify-telegram@ leaves one file per unit it has reported (check.go).
	NotifyStampDir string `json:"notifyStampDir"`
	// UnitNames says in Russian what a unit does, by its name without .service; `x@` stands for every instance of x.
	UnitNames map[string]string `json:"unitNames"`
	// UserHomes are the home directories whose ~/.config/systemd/user must hold no hand-placed files (check.go).
	UserHomes []string `json:"userHomes"`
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
	// stampDir holds the state of check (tests set it); empty means $STATE_DIRECTORY, then /var/lib/statusbot-check.
	stampDir string
	// pause replaces time.Sleep between send and probe retries (tests set it).
	pause func(time.Duration)
	// listFailed replaces the systemctl query for failed units (tests set it).
	listFailed func() ([]failedUnit, error)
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
	return &Bot{cfg: cfg, token: os.Getenv("TELEGRAM_TOKEN"), chatID: chatID, http: &http.Client{Timeout: 15 * time.Second},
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
		if err := b.deliver(m); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) != 3 || os.Args[1] != "check" {
		log.Fatal("usage: statusbot check CONFIG, or statusbot send --help")
	}
	raw, err := os.ReadFile(os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Fatal(err)
	}
	b, err := newBot(cfg)
	if err != nil {
		log.Fatal(err)
	}
	if err := b.check(); err != nil {
		log.Fatal(err)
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

func (b *Bot) api(method string, form url.Values) error {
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
		OK          bool   `json:"ok"`
		ErrorCode   int    `json:"error_code"`
		Description string `json:"description"`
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
	return nil
}

// run kills a command that hangs, so one stuck SFTP read can't
// hold the whole check. WaitDelay covers children (ssh under restic) that keep
// the output pipe open after the kill.
func run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
