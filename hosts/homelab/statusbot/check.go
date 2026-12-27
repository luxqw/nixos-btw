package main

// statusbot check: what is wrong with homelab that nobody has told the owner yet. Run once a day, after the backup window.
// It keeps the set of problems it has reported and sends one message for the new ones and one silent message for those that
// are gone; a problem that lasts is not repeated, and a day without a change sends nothing.
//
// A failed service is normally reported within seconds by notify-telegram@ (telegram-notify.nix), which leaves a stamp per
// unit. Such a unit is taken into the set without a second message, so its recovery is still told. A down endpoint is not
// in the set at all: Gatus reports it and its recovery.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

type problemKind string

const (
	kindUnitList  problemKind = "unit-list" // systemctl does not answer: the units are unknown
	kindUnit      problemKind = "unit"
	kindGatusDown problemKind = "gatus-down"
	kindEndpoint  problemKind = "endpoint"
	kindDisk      problemKind = "disk"
	kindSmartDown problemKind = "smart-down" // Scrutiny does not answer: the drives are unknown
	kindSmart     problemKind = "smart"
	kindBackup    problemKind = "backup"
	kindHandUnit  problemKind = "hand-unit" // a file placed by hand in a user's systemd directory
)

// problem is one thing that is wrong. Kind and Name identify it from run to run; Detail (a percentage, an age) may change.
// Detail of a unit is its name for the owner.
type problem struct {
	Kind         problemKind
	Name, Detail string
}

func (p problem) key() string { return string(p.Kind) + ":" + p.Name }

// homelabProblems is everything the check knows how to find, empty when all is fine.
func (b *Bot) homelabProblems() []problem {
	var out []problem
	list := failedUnits
	if b.listFailed != nil {
		list = b.listFailed
	}
	units, err := list()
	if err != nil {
		out = append(out, problem{Kind: kindUnitList})
	}
	for _, u := range units {
		out = append(out, problem{kindUnit, u.Name, b.unitName(u)})
	}
	if down, err := b.gatusDown(); err != nil {
		out = append(out, problem{Kind: kindGatusDown})
	} else {
		for _, n := range down {
			out = append(out, problem{Kind: kindEndpoint, Name: n})
		}
	}
	for _, d := range b.cfg.Disks {
		if used, err := diskUsed(d); err != nil {
			out = append(out, problem{Kind: kindDisk, Name: d})
		} else if used > 90 {
			out = append(out, problem{kindDisk, d, fmt.Sprintf("%.0f%%", used)})
		}
	}
	if failing, err := b.smartFailing(); err != nil {
		out = append(out, problem{Kind: kindSmartDown})
	} else {
		slices.Sort(failing)
		for _, n := range failing {
			out = append(out, problem{Kind: kindSmart, Name: n})
		}
	}
	for _, c := range b.backupClasses() {
		if c.ok {
			continue
		}
		why := "too few copies or media"
		if len(c.bad) > 0 {
			why = c.bad[0]
		}
		out = append(out, problem{kindBackup, c.name, why})
	}
	return out
}

// diskUsed is how full a configured disk is, in percent. A path that is not a mount point is an error: its disk is gone, and
// statfs would answer for the root file system.
var diskUsed = func(path string) (float64, error) {
	if path != "/" {
		var dir, parent syscall.Stat_t
		if err := errors.Join(syscall.Stat(path, &dir), syscall.Stat(filepath.Dir(path), &parent)); err != nil {
			return 0, err
		}
		if dir.Dev == parent.Dev {
			return 0, fmt.Errorf("%s is not mounted", path)
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	if st.Blocks == 0 {
		return 0, fmt.Errorf("%s has no size", path)
	}
	return 100 * (1 - float64(st.Bavail)/float64(st.Blocks)), nil
}

// handUnits lists the regular files under <home>/.config/systemd/user, at any depth (a drop-in sits one level down). Units
// that Nix or `systemctl enable` put there are symlinks; a regular file was written by hand and is in no repo.
func handUnits(homes []string) []problem {
	var out []problem
	for _, h := range homes {
		root := filepath.Join(h, ".config/systemd/user")
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type().IsRegular() {
				out = append(out, problem{Kind: kindHandUnit, Name: path})
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("check: %v", err)
		}
	}
	return out
}

// probeWaits are the pauses before asking again when Gatus or Scrutiny does not answer: a run that catches up right after a
// boot may be faster than they are.
var probeWaits = []time.Duration{30 * time.Second, 60 * time.Second}

// checkProblems is the set the check compares, without the endpoints (Gatus reports those).
func (b *Bot) checkProblems() []problem {
	ps := b.homelabProblems()
	for _, w := range probeWaits {
		if !slices.ContainsFunc(ps, func(p problem) bool { return p.Kind == kindGatusDown || p.Kind == kindSmartDown }) {
			break
		}
		b.sleep(w)
		ps = b.homelabProblems()
	}
	ps = slices.DeleteFunc(ps, func(p problem) bool { return p.Kind == kindEndpoint })
	return append(ps, handUnits(b.cfg.UserHomes)...)
}

// forward is the next step for failed units: the agent reads the journal, the owner does not.
func forward(units ...problem) string {
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = "`" + strings.TrimSuffix(u.Name, ".service") + "`"
	}
	return "forward this to an agent (" + strings.Join(names, ", ") + ")"
}

// wording is the problem for the owner: what (without a number), the fact, the next step, and the label its recovery gets.
func (p problem) wording() (what, fact, next, label string) {
	switch p.Kind {
	case kindUnitList:
		return "the unit list cannot be read", "systemctl does not answer", "`systemctl --failed`", "unit list"
	case kindUnit:
		return p.Detail, "still not working", forward(p), p.Detail
	case kindGatusDown:
		return "no answer from Gatus", "the site checks are not running", "`systemctl status gatus`", "Gatus"
	case kindDisk:
		if p.Detail == "" {
			return "a disk cannot be read", p.Name + " is not mounted or does not answer", "`findmnt " + p.Name + "`", "disk " + p.Name
		}
		return "a disk is almost full", p.Name + " is " + p.Detail + " full", "`sudo du -xhd1 " + p.Name + " | sort -h`", "space on " + p.Name
	case kindSmartDown:
		return "no answer from Scrutiny", "disk health is unknown", "`systemctl status scrutiny`", "Scrutiny"
	case kindSmart:
		return "a disk is failing", "SMART of disk " + p.Name, "check the backups and open Scrutiny", "SMART of disk " + p.Name
	case kindBackup:
		return "a backup is not in order", p.Name + ": " + p.Detail, "`systemctl list-timers 'restic*'`", "backup: " + p.Name
	case kindHandUnit:
		return "a unit was added by hand", p.Name, "move it into nix or delete it", "extra file " + p.Name
	}
	return string(p.Kind), p.Name, "", p.key()
}

func (k problemKind) level() string {
	switch k {
	case kindUnit, kindSmart, kindGatusDown:
		return "crit"
	}
	return "warn"
}

// loud: a failing or full disk may not wait for the morning (message.Loud).
func (k problemKind) loud() bool { return k == kindDisk || k == kindSmart }

// problemMessage is one message for all new problems: a single one gets the full shape, several get a line each.
func problemMessage(ps []problem) message {
	what, fact, next, _ := ps[0].wording()
	m := message{Level: ps[0].Kind.level(), What: what, Where: []string{"homelab — " + fact}, Next: next, Loud: ps[0].Kind.loud()}
	if len(ps) == 1 {
		return m
	}
	m = message{Level: "warn", What: fmt.Sprintf("problems on homelab: %d", len(ps)), Next: "start with the first: " + next}
	var units []problem
	for _, p := range ps {
		what, fact, _, _ := p.wording()
		m.Where = append(m.Where, what+" — "+fact)
		if p.Kind.level() == "crit" {
			m.Level = "crit"
		}
		m.Loud = m.Loud || p.Kind.loud()
		if p.Kind == kindUnit {
			units = append(units, p)
		}
	}
	if len(units) > 0 { // the lines above name them for the owner only
		m.Next = forward(units...)
	}
	return m
}

func recoveryMessage(labels []string) message {
	if len(labels) == 1 {
		return message{Level: "ok", What: labels[0]}
	}
	return message{Level: "ok", What: fmt.Sprintf("homelab, fixed: %d", len(labels)), Where: labels}
}

// notifiedFor is how long a stamp of notify-telegram@ counts as "the owner knows".
const notifiedFor = 24 * time.Hour

func (b *Bot) notified(unit string) bool {
	if b.cfg.NotifyStampDir == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(b.cfg.NotifyStampDir, strings.TrimSuffix(unit, ".service")))
	return err == nil && b.clockNow().Sub(st.ModTime()) < notifiedFor
}

func (b *Bot) checkStateFile() string {
	dir := b.stampDir
	if dir == "" {
		dir = os.Getenv("STATE_DIRECTORY")
	}
	if dir == "" {
		dir = "/var/lib/statusbot-check"
	}
	return filepath.Join(dir, "known.json")
}

func writeKnown(path string, known map[string]string) error {
	raw, err := json.MarshalIndent(known, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// check compares the problems with the reported ones and tells the difference. The state is written after each message that
// went out, so a failed send is tried again on the next run and nothing is told twice.
func (b *Bot) check() error {
	path := b.checkStateFile()
	known := map[string]string{} // key -> the label its recovery gets
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &known); err != nil {
			log.Printf("check: %s is unreadable, starting afresh: %v", path, err)
			known = map[string]string{}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	cur := map[string]bool{}
	unknown := map[problemKind]bool{} // kinds that could not be read this time: neither new nor gone
	var fresh []problem
	next := map[string]string{}
	for _, p := range b.checkProblems() {
		cur[p.key()] = true
		switch p.Kind {
		case kindUnitList:
			unknown[kindUnit] = true
		case kindSmartDown:
			unknown[kindSmart] = true
		}
		if _, ok := known[p.key()]; ok {
			continue
		}
		_, _, _, label := p.wording()
		next[p.key()] = label
		if p.Kind == kindUnit && b.notified(p.Name) {
			log.Printf("check: %s: already told by notify-telegram@", p.Name)
			continue
		}
		fresh = append(fresh, p)
	}
	var gone, labels []string
	for k := range known {
		kind, _, _ := strings.Cut(k, ":")
		if !cur[k] && !unknown[problemKind(kind)] {
			gone = append(gone, k)
		}
	}
	slices.Sort(gone)
	log.Printf("check: %d problems, %d new, %d gone", len(cur), len(fresh), len(gone))

	if len(fresh) > 0 {
		if err := b.deliver(problemMessage(fresh)); err != nil {
			return err
		}
	}
	for k, label := range next {
		known[k] = label
	}
	if len(next) > 0 {
		if err := writeKnown(path, known); err != nil {
			return err
		}
	}
	if len(gone) == 0 {
		return nil
	}
	for _, k := range gone {
		labels = append(labels, known[k])
	}
	if err := b.deliver(recoveryMessage(labels)); err != nil {
		return err
	}
	for _, k := range gone {
		delete(known, k)
	}
	return writeKnown(path, known)
}
