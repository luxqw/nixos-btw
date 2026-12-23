package main

// What check.go asks: systemd, Gatus, Scrutiny and the backup repos.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type failedUnit struct{ Name, Description string }

// failedUnits lists the systemd units in the failed state.
func failedUnits() ([]failedUnit, error) {
	failed, err := run("systemctl", "list-units", "--state=failed", "--plain", "--no-legend", "--no-pager", "--full")
	if err != nil {
		return nil, fmt.Errorf("systemctl: %w", err)
	}
	return parseUnits(failed), nil
}

// parseUnits reads `systemctl list-units --plain --no-legend`: UNIT LOAD ACTIVE SUB DESCRIPTION.
func parseUnits(list string) []failedUnit {
	var units []failedUnit
	for _, line := range strings.Split(list, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			units = append(units, failedUnit{f[0], strings.Join(f[min(4, len(f)):], " ")})
		}
	}
	return units
}

// unitName is what the owner calls a unit: the configured name, else its description, else the unit itself.
func (b *Bot) unitName(u failedUnit) string {
	short := strings.TrimSuffix(u.Name, ".service")
	if n := b.cfg.UnitNames[short]; n != "" {
		return n
	}
	if template, _, ok := strings.Cut(short, "@"); ok {
		if n := b.cfg.UnitNames[template+"@"]; n != "" {
			return n
		}
	}
	if u.Description != "" && u.Description != u.Name {
		return u.Description
	}
	return short
}

func getJSON(u string, out any) error {
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (b *Bot) gatusDown() ([]string, error) {
	var eps []struct {
		Name    string `json:"name"`
		Results []struct {
			Success bool `json:"success"`
		} `json:"results"`
	}
	if err := getJSON(b.cfg.Gatus+"/api/v1/endpoints/statuses", &eps); err != nil {
		return nil, err
	}
	var down []string
	for _, e := range eps {
		if n := len(e.Results); n > 0 && !e.Results[n-1].Success {
			down = append(down, e.Name)
		}
	}
	return down, nil
}

// smartFailing reads Scrutiny: the names of the failing drives.
func (b *Bot) smartFailing() (failing []string, err error) {
	var body struct {
		Data struct {
			Summary map[string]struct {
				Device struct {
					Name   string `json:"device_name"`
					Status int    `json:"device_status"`
				} `json:"device"`
			} `json:"summary"`
		} `json:"data"`
	}
	if err := getJSON(b.cfg.Scrutiny+"/api/summary", &body); err != nil {
		return nil, err
	}
	for _, d := range body.Data.Summary {
		if d.Device.Status != 0 {
			failing = append(failing, d.Device.Name)
		}
	}
	return failing, nil
}

type snapshotAge struct {
	age time.Duration
	err string
}

func (b *Bot) repoAge(name string) snapshotAge {
	r, ok := b.cfg.Repos[name]
	if !ok {
		return snapshotAge{err: "не настроен"}
	}
	if r.Heartbeat != "" {
		raw, err := os.ReadFile(r.Heartbeat)
		if err != nil {
			return snapshotAge{err: "ни разу не отчитался"}
		}
		ts, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil {
			return snapshotAge{err: "битый heartbeat"}
		}
		return snapshotAge{age: time.Since(time.Unix(ts, 0))}
	}
	out, err := run("restic", "-r", r.Repo, "--password-file", b.cfg.PasswordFile,
		"snapshots", "--latest", "1", "--json", "--no-lock", "-q")
	if err != nil {
		return snapshotAge{err: "не читается"}
	}
	var snaps []struct {
		Time time.Time `json:"time"`
	}
	if json.Unmarshal([]byte(out), &snaps) != nil || len(snaps) == 0 {
		return snapshotAge{err: "нет снимков"}
	}
	latest := snaps[0].Time
	for _, s := range snaps {
		if s.Time.After(latest) {
			latest = s.Time
		}
	}
	return snapshotAge{age: time.Since(latest)}
}

// agoRU is an age in Russian words: "15 мин", "5 ч", "3 дн".
func agoRU(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d мин", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d ч", int(d.Hours()))
	default:
		return fmt.Sprintf("%d дн", int(d.Hours()/24))
	}
}

// backupClass is one kind of data in the 3-2-1 report. bad lists what is wrong with its repos (an error, or too old).
type backupClass struct {
	name          string
	copies, media int
	offsite, ok   bool
	bad           []string
}

func (b *Bot) backupClasses() []backupClass {
	maxAge := time.Duration(b.cfg.MaxAgeHours * float64(time.Hour))
	ages := map[string]snapshotAge{}
	for _, c := range b.cfg.Classes {
		for _, r := range c.Repos {
			if _, done := ages[r]; !done {
				ages[r] = b.repoAge(r)
			}
		}
	}

	var out []backupClass
	for _, c := range b.cfg.Classes {
		bc := backupClass{name: c.Name, copies: 1}
		media := map[string]bool{c.Live: true}
		for _, r := range c.Repos {
			a := ages[r]
			switch {
			case a.err != "":
				bc.bad = append(bc.bad, r+": "+a.err)
			case a.age > maxAge:
				bc.bad = append(bc.bad, r+": "+agoRU(a.age))
			default:
				bc.copies++
				medium := b.cfg.Repos[r].Medium
				media[medium] = true
				bc.offsite = bc.offsite || medium == "offsite"
			}
		}
		bc.media = len(media)
		want := c.Copies
		if want == 0 {
			want = 3
		}
		bc.ok = bc.copies >= want && bc.media >= 2 && bc.offsite
		out = append(out, bc)
	}
	return out
}
