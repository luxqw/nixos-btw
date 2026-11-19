package main

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ── /status ───────────────────────────────────────────────────────────────

func (b *Bot) status() string {
	var s strings.Builder
	s.WriteString("<b>Status</b>\n")

	units := failedUnits()
	if len(units) == 0 {
		s.WriteString("✅ no failed units\n")
	} else {
		fmt.Fprintf(&s, "❌ failed: %s\n", html.EscapeString(strings.Join(units, ", ")))
	}

	if down, err := b.gatusDown(); err != nil {
		fmt.Fprintf(&s, "⚠️ gatus: %s\n", html.EscapeString(err.Error()))
	} else if len(down) == 0 {
		s.WriteString("✅ all checks green\n")
	} else {
		fmt.Fprintf(&s, "❌ down: %s\n", html.EscapeString(strings.Join(down, ", ")))
	}

	for _, d := range b.cfg.Disks {
		var st syscall.Statfs_t
		if syscall.Statfs(d, &st) != nil {
			continue
		}
		total := float64(st.Blocks) * float64(st.Bsize)
		free := float64(st.Bavail) * float64(st.Bsize)
		used := 100 * (1 - free/total)
		mark := "💾"
		if used > 90 {
			mark = "⚠️"
		}
		fmt.Fprintf(&s, "%s %s %.0f%% used, %.0f GB free\n", mark, d, used, free/1e9)
	}

	s.WriteString(b.smart())
	s.WriteString(machine())
	s.WriteString(b.drift())
	return s.String()
}

// failedUnits lists the systemd units in the failed state.
func failedUnits() []string {
	failed, _ := run("systemctl", "list-units", "--state=failed", "--plain", "--no-legend", "--no-pager")
	var units []string
	for _, line := range strings.Split(failed, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			units = append(units, f[0])
		}
	}
	return units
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

// smartSummary reads Scrutiny: one "name temp" part per drive and the names of the failing drives.
func (b *Bot) smartSummary() (parts, failing []string, err error) {
	var body struct {
		Data struct {
			Summary map[string]struct {
				Device struct {
					Name   string `json:"device_name"`
					Status int    `json:"device_status"`
				} `json:"device"`
				Smart struct {
					Temp int `json:"temp"`
				} `json:"smart"`
			} `json:"summary"`
		} `json:"data"`
	}
	if err := getJSON(b.cfg.Scrutiny+"/api/summary", &body); err != nil {
		return nil, nil, err
	}
	for _, d := range body.Data.Summary {
		mark := ""
		if d.Device.Status != 0 {
			failing = append(failing, d.Device.Name)
			mark = " FAILING"
		}
		parts = append(parts, fmt.Sprintf("%s %d°C%s", d.Device.Name, d.Smart.Temp, mark))
	}
	return parts, failing, nil
}

func (b *Bot) smart() string {
	parts, failing, err := b.smartSummary()
	if err != nil {
		return "⚠️ scrutiny: " + html.EscapeString(err.Error()) + "\n"
	}
	icon := "✅"
	if len(failing) > 0 {
		icon = "❌"
	}
	return fmt.Sprintf("%s SMART: %s\n", icon, strings.Join(parts, " · "))
}

func readFloat(path string) float64 {
	raw, _ := os.ReadFile(path)
	f, _ := strconv.ParseFloat(strings.Fields(string(raw) + " 0")[0], 64)
	return f
}

func machine() string {
	cpu := 0.0
	names, _ := filepath.Glob("/sys/class/hwmon/hwmon*/name")
	for _, n := range names {
		raw, _ := os.ReadFile(n)
		if strings.TrimSpace(string(raw)) == "coretemp" {
			cpu = readFloat(filepath.Join(filepath.Dir(n), "temp1_input")) / 1000
		}
	}
	load := readFloat("/proc/loadavg")
	up := time.Duration(readFloat("/proc/uptime")) * time.Second

	mem := map[string]float64{}
	raw, _ := os.ReadFile("/proc/meminfo")
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) >= 2 {
			mem[strings.TrimSuffix(f[0], ":")], _ = strconv.ParseFloat(f[1], 64)
		}
	}
	used := 0.0
	if mem["MemTotal"] > 0 {
		used = 100 * (1 - mem["MemAvailable"]/mem["MemTotal"])
	}
	return fmt.Sprintf("🌡 CPU %.0f°C · load %.2f · RAM %.0f%% · up %s\n", cpu, load, used, ago(up))
}

type lockedRev struct {
	Rev          string `json:"rev"`
	LastModified int64  `json:"lastModified"`
}

type flakeLock struct {
	Root  string `json:"root"`
	Nodes map[string]struct {
		Inputs map[string]any `json:"inputs"`
		Locked lockedRev      `json:"locked"`
	} `json:"nodes"`
}

// nixpkgs returns the pin of the root flake's own nixpkgs input. The node
// named "nixpkgs" is whichever one came first, often another input's copy.
func (l flakeLock) nixpkgs() (lockedRev, bool) {
	root := l.Root
	if root == "" {
		root = "root"
	}
	name, ok := l.Nodes[root].Inputs["nixpkgs"].(string)
	if !ok {
		return lockedRev{}, false
	}
	node, ok := l.Nodes[name]
	return node.Locked, ok
}

// drift compares the nixpkgs homelab runs with the one pinned on GitHub main,
// so "flake updated but never deployed" shows up before an app breaks.
func (b *Bot) drift() string {
	raw, err := os.ReadFile("/run/current-system/nixos-version")
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.TrimSpace(string(raw)), ".")
	if len(parts) < 4 {
		return ""
	}
	deployedRev := parts[3]
	deployed, err := time.Parse("20060102", parts[2])
	if err != nil {
		return ""
	}

	var lock flakeLock
	if err := getJSON(b.cfg.FlakeLock, &lock); err != nil {
		return "⚠️ can't read flake.lock from GitHub\n"
	}
	pinned, ok := lock.nixpkgs()
	if !ok {
		return "⚠️ no nixpkgs in flake.lock on GitHub\n"
	}
	if strings.HasPrefix(pinned.Rev, deployedRev) {
		return fmt.Sprintf("✅ deployed nixpkgs %s matches GitHub\n", deployed.Format("2006-01-02"))
	}
	days := int(time.Unix(pinned.LastModified, 0).Sub(deployed).Hours() / 24)
	if days <= 0 {
		return fmt.Sprintf("ℹ️ deployed nixpkgs %s differs from GitHub's (not older)\n", deployed.Format("2006-01-02"))
	}
	return fmt.Sprintf("⚠️ homelab is %d days behind flake.lock on GitHub: run deploy-homelab\n", days)
}

// ── /backups ──────────────────────────────────────────────────────────────

type snapshotAge struct {
	age time.Duration
	err string
}

func (b *Bot) repoAge(name string) snapshotAge {
	r, ok := b.cfg.Repos[name]
	if !ok {
		return snapshotAge{err: "not set up"}
	}
	if r.Heartbeat != "" {
		raw, err := os.ReadFile(r.Heartbeat)
		if err != nil {
			return snapshotAge{err: "never reported"}
		}
		ts, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil {
			return snapshotAge{err: "bad heartbeat"}
		}
		return snapshotAge{age: time.Since(time.Unix(ts, 0))}
	}
	out, err := run("restic", "-r", r.Repo, "--password-file", b.cfg.PasswordFile,
		"snapshots", "--latest", "1", "--json", "--no-lock", "-q")
	if err != nil {
		return snapshotAge{err: "unreadable"}
	}
	var snaps []struct {
		Time time.Time `json:"time"`
	}
	if json.Unmarshal([]byte(out), &snaps) != nil || len(snaps) == 0 {
		return snapshotAge{err: "no snapshots"}
	}
	latest := snaps[0].Time
	for _, s := range snaps {
		if s.Time.After(latest) {
			latest = s.Time
		}
	}
	return snapshotAge{age: time.Since(latest)}
}

func ago(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// backupClass is one kind of data in the 3-2-1 report. bad lists what is wrong with its repos (an error, or too old).
type backupClass struct {
	name          string
	copies, media int
	offsite, ok   bool
	detail, bad   []string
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
				bc.detail = append(bc.detail, r+" "+a.err)
				bc.bad = append(bc.bad, r+": "+a.err)
			case a.age > maxAge:
				bc.detail = append(bc.detail, r+" "+ago(a.age)+" old")
				bc.bad = append(bc.bad, r+": "+ago(a.age))
			default:
				bc.detail = append(bc.detail, r+" "+ago(a.age))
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

func (b *Bot) backups() string {
	var s strings.Builder
	s.WriteString("<b>Backups</b> (3 copies · 2 media · 1 offsite)\n")
	for _, c := range b.backupClasses() {
		icon := "✅"
		if !c.ok {
			icon = "⚠️"
		}
		off := "no offsite"
		if c.offsite {
			off = "offsite"
		}
		fmt.Fprintf(&s, "%s <b>%s</b>: %d copies · %d media · %s\n    %s\n",
			icon, html.EscapeString(c.name), c.copies, c.media, off,
			html.EscapeString(strings.Join(c.detail, " · ")))
	}
	return s.String()
}
