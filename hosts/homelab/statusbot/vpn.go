package main

// The 🛰 «VPN: ждёт решения» block of the morning brief. The VPN digest writer (hosts/homelab/vpn-digest.nix, WRITER.md in the
// digest repo) writes the day's open proposals as <vpnDigestDir>/<date>/owner-items.json next to digest.tg.html:
//
//	{"version":1,"date":"2026-11-21","items":[{"text":"Смени IP фронтов: …","why":"…","since":"2026-11-20"}]}
//
// statusbot (root) reads today's file. «Today» is the UTC day, like the writer's (`date -u +%F`): the timer starts the run at
// 09:30 Belgrade (08:30 or 07:30 UTC depending on daylight saving); the deadline is one UTC minute from the config.
// The model wrote the directory, so nothing in it is trusted: a symlink or a non-regular file is refused (a link to a secret
// would end up in Telegram, a FIFO would block the read), the size is capped, every text is cut and escaped when drawn, and
// only https is ever linked (the items carry no links at all). A missing file is silent until the deadline (the run's start plus
// a grace for collect, write and send; vpnDueUTCMinutes, derived from the timer in vpn-digest.nix) and a failed source «VPN»
// after it; so is a file that does not parse.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// vpnDueUTCDefault is 07:55 UTC (25 min after the summer 09:30 Belgrade run): from then on the day's owner-items.json has to exist.
	// The config key vpnDueUtcMinutes (computed from the timer in vpn-digest.nix) overrides it.
	vpnDueUTCDefault = 7*60 + 55
	// vpnFileMax bounds what is read (a real file is under 2 KB).
	vpnFileMax = 64 << 10
	// vpnItemMax bounds the items taken from the file and the length of an item's text.
	vpnItemMax     = 12
	vpnItemRunes   = 120
	vpnOwnerFile   = "owner-items.json"
	vpnSentFile    = "sent.json"
	vpnDayLayout   = "2006-01-02"
	vpnShortLayout = "02.01"
)

type vpnOwnerFileData struct {
	Version int `json:"version"`
	Items   []struct {
		Text  string `json:"text"`
		Why   string `json:"why"`
		Since string `json:"since"`
	} `json:"items"`
}

// vpnOwnerItems reads the day's owner items. block is nil when there is nothing to draw (no source configured, nothing waits,
// the digest has not run yet); failed is true when the source should have been readable and was not.
func (b *Bot) vpnOwnerItems(now time.Time) (block *vpnBlock, failed bool) {
	dir := b.cfg.VPNDigestDir
	if dir == "" {
		return nil, false
	}
	loc := digestLocation()
	dueAt := b.cfg.VPNDueUTCMinutes
	if dueAt <= 0 {
		dueAt = vpnDueUTCDefault
	}
	utc := now.UTC()
	due := utc.Hour()*60+utc.Minute() >= dueAt
	day := utc.Format(vpnDayLayout)
	dayDir := filepath.Join(dir, day)
	file := filepath.Join(dayDir, vpnOwnerFile)

	if fi, err := os.Lstat(dayDir); err != nil {
		return nil, missingIsFailure(err, due, "day directory")
	} else if !fi.IsDir() { // a symlink or a file where the day directory belongs
		logVPN("%s is not a plain directory", dayDir)
		return nil, true
	}
	fi, err := os.Lstat(file)
	if err != nil {
		return nil, missingIsFailure(err, due, vpnOwnerFile)
	}
	if !fi.Mode().IsRegular() || fi.Size() > vpnFileMax {
		logVPN("%s is not a regular file of at most %d bytes", file, vpnFileMax)
		return nil, true
	}
	// O_NONBLOCK: a FIFO swapped in after the Lstat must not block the open; O_NOFOLLOW: nor a symlink. The opened descriptor is
	// checked again (the file may have been swapped between the Lstat and the open).
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		logVPN("%v", err)
		return nil, true
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil || !fst.Mode().IsRegular() || fst.Size() > vpnFileMax || !os.SameFile(fi, fst) {
		logVPN("%s changed or is not a regular file of at most %d bytes", file, vpnFileMax)
		return nil, true
	}
	raw, err := io.ReadAll(io.LimitReader(f, vpnFileMax+1))
	if err != nil || len(raw) > vpnFileMax {
		logVPN("%s: read failed or too long", file)
		return nil, true
	}
	var data vpnOwnerFileData
	if err := json.Unmarshal(raw, &data); err != nil || data.Version != 1 {
		logVPN("%s: not a version 1 owner-items file (%v)", file, err)
		return nil, true
	}

	var items []v3Item
	for _, it := range data.Items {
		text := strings.Join(strings.Fields(it.Text), " ")
		if text == "" {
			continue
		}
		if len(items) == vpnItemMax {
			break
		}
		item := v3Item{Primary: cutRunes(text, vpnItemRunes)}
		// An item that was already proposed on an earlier day says since when (the age stays honest).
		if since, err := time.ParseInLocation(vpnDayLayout, strings.TrimSpace(it.Since), loc); err == nil && since.Format(vpnDayLayout) < day {
			item.Secondary = "с " + since.Format(vpnShortLayout)
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil, false
	}
	at := fi.ModTime()
	if sent, err := os.Lstat(filepath.Join(dayDir, vpnSentFile)); err == nil && sent.Mode().IsRegular() {
		at = sent.ModTime() // when the digest actually went out
	}
	return &vpnBlock{At: at.In(loc).Format("15:04"), Items: items}, false
}

// missingIsFailure: an absent file is a failure only from the due minute on; any other error (permissions, I/O) is one at any time.
func missingIsFailure(err error, due bool, what string) bool {
	if errors.Is(err, fs.ErrNotExist) {
		if due {
			logVPN("%s is missing after the due time", what)
		}
		return due
	}
	logVPN("%s: %v", what, err)
	return true
}

func logVPN(format string, args ...any) { log.Print("digest: vpn: " + fmt.Sprintf(format, args...)) }
