package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// checkEnv is a homelab whose parts the test can break: units, Scrutiny, Gatus, one backup class, one home directory.
type checkEnv struct {
	*Bot
	tg        *scriptedTG
	units     []string
	unitsErr  error
	smart     string
	endpoints string
	home      string
	beat      string
	now       time.Time
}

func newCheckEnv(t *testing.T) *checkEnv {
	b, tg, _ := newScriptedBot(t)
	e := &checkEnv{Bot: b, tg: tg, now: time.Now(), home: t.TempDir(), beat: filepath.Join(t.TempDir(), "beat"),
		smart: `{"data":{"summary":{"a":{"device":{"device_name":"sda"}}}}}`, endpoints: `[]`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := e.smart
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			body = e.endpoints
		}
		if body == "" {
			w.WriteHeader(503)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	b.stampDir = t.TempDir()
	b.clock = func() time.Time { return e.now }
	b.listFailed = func() ([]failedUnit, error) {
		var out []failedUnit
		for _, u := range e.units {
			out = append(out, failedUnit{u, "Job " + u})
		}
		return out, e.unitsErr
	}
	b.cfg = Config{Gatus: srv.URL, Scrutiny: srv.URL, MaxAgeHours: 36, NotifyStampDir: t.TempDir(), UnitNames: map[string]string{"a": "password backup"}, UserHomes: []string{e.home, "/nonexistent"},
		Repos:   map[string]Repo{"laptop": {Medium: "offsite", Heartbeat: e.beat}},
		Classes: []Class{{Name: "laptop", Live: "laptop", Repos: []string{"laptop"}, Copies: 2}}}
	e.backupAge(t, time.Hour)
	return e
}

func (e *checkEnv) backupAge(t *testing.T, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(e.beat, []byte(strconv.FormatInt(time.Now().Add(-age).Unix(), 10)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// run runs one check and returns the texts it sent.
func (e *checkEnv) run(t *testing.T) []string {
	t.Helper()
	before := len(e.tg.forms)
	if err := e.check(); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range e.tg.forms[before:] {
		out = append(out, f.Get("text"))
	}
	return out
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n--\n") != strings.Join(want, "\n--\n") {
		t.Fatalf("sent %q\nwant %q", got, want)
	}
}

func TestCheckTellsEachProblemAndItsRecoveryOnce(t *testing.T) {
	for _, tc := range []struct {
		name            string
		smash, fix      func(*testing.T, *checkEnv)
		alert, recovery string
	}{
		{"failed unit", func(_ *testing.T, e *checkEnv) { e.units = []string{"a.service"} }, func(_ *testing.T, e *checkEnv) { e.units = nil },
			"🔴 Failure · password backup\n▸ homelab — still not working\nNext: forward this to an agent (<code>a</code>)",
			"✅ Back to normal · password backup"},
		{"stale backup", func(t *testing.T, e *checkEnv) { e.backupAge(t, 72*time.Hour) }, func(t *testing.T, e *checkEnv) { e.backupAge(t, time.Hour) },
			"🟡 Warning · a backup is not in order\n▸ homelab — laptop: laptop: 3 d\nNext: <code>systemctl list-timers &#39;restic*&#39;</code>",
			"✅ Back to normal · backup: laptop"},
		{"failing drive", func(_ *testing.T, e *checkEnv) {
			e.smart = `{"data":{"summary":{"a":{"device":{"device_name":"sda","device_status":1}}}}}`
		}, func(_ *testing.T, e *checkEnv) { e.smart = `{"data":{"summary":{}}}` },
			"🔴 Failure · a disk is failing\n▸ homelab — SMART of disk sda\nNext: check the backups and open Scrutiny",
			"✅ Back to normal · SMART of disk sda"},
		{"Gatus down", func(_ *testing.T, e *checkEnv) { e.endpoints = "" }, func(_ *testing.T, e *checkEnv) { e.endpoints = "[]" },
			"🔴 Failure · no answer from Gatus\n▸ homelab — the site checks are not running\nNext: <code>systemctl status gatus</code>",
			"✅ Back to normal · Gatus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newCheckEnv(t)
			expect(t, e.run(t)) // healthy: nothing
			tc.smash(t, e)
			expect(t, e.run(t), tc.alert)
			expect(t, e.run(t)) // it lasts: nothing
			tc.fix(t, e)
			expect(t, e.run(t), tc.recovery)
			if f := e.tg.forms[len(e.tg.forms)-1]; f.Get("disable_notification") != "true" {
				t.Error("the recovery makes a sound")
			}
			expect(t, e.run(t))
		})
	}
}

func TestCheckLeavesDownEndpointsToGatus(t *testing.T) {
	e := newCheckEnv(t)
	e.endpoints = `[{"name":"site","results":[{"success":false}]}]`
	expect(t, e.run(t))
	if !slices.Contains(e.homelabProblems(), problem{Kind: kindEndpoint, Name: "site"}) {
		t.Error("homelabProblems does not list the endpoint")
	}
}

func TestCheckSkipsUnitsAlreadyTold(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		told bool
	}{{"an hour ago", time.Hour, true}, {"two days ago", 48 * time.Hour, false}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newCheckEnv(t)
			stamp := filepath.Join(e.cfg.NotifyStampDir, "a")
			if err := os.WriteFile(stamp, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			at := time.Now().Add(-tc.age)
			if err := os.Chtimes(stamp, at, at); err != nil {
				t.Fatal(err)
			}
			e.units = []string{"a.service"}
			if got := e.run(t); (len(got) == 0) != tc.told {
				t.Fatalf("sent %q", got)
			}
			e.units = nil // its recovery is told either way
			expect(t, e.run(t), "✅ Back to normal · password backup")
		})
	}
}

func TestCheckFindsHandPlacedUserUnits(t *testing.T) {
	e := newCheckEnv(t)
	dir := filepath.Join(e.home, ".config/systemd/user")
	if err := os.MkdirAll(filepath.Join(dir, "x.service.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(dir, "linked.service")); err != nil {
		t.Fatal(err)
	}
	expect(t, e.run(t)) // symlinks are declared units
	dropIn := filepath.Join(dir, "x.service.d/override.conf")
	if err := os.WriteFile(dropIn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, e.run(t), "🟡 Warning · a unit was added by hand\n▸ homelab — "+dropIn+"\nNext: move it into nix or delete it")
}

func TestCheckPutsSeveralProblemsInOneMessage(t *testing.T) {
	e := newCheckEnv(t)
	e.units = []string{"a.service", "b.service"}
	e.backupAge(t, 72*time.Hour)
	expect(t, e.run(t), "🔴 Failure · problems on homelab: 3\n▸ password backup — still not working\n▸ Job b.service — still not working\n"+
		"▸ a backup is not in order — laptop: laptop: 3 d\nNext: forward this to an agent (<code>a</code>, <code>b</code>)")
	e.units = []string{"b.service"}
	e.backupAge(t, time.Hour)
	expect(t, e.run(t), "✅ Back to normal · homelab, fixed: 2\n▸ backup: laptop\n▸ password backup")
}

func TestCheckDoesNotCallAnUnreadablePartRecovered(t *testing.T) {
	e := newCheckEnv(t)
	e.units = []string{"a.service"}
	e.run(t)
	e.units, e.unitsErr = nil, errors.New("no bus")
	expect(t, e.run(t), "🟡 Warning · the unit list cannot be read\n▸ homelab — systemctl does not answer\nNext: <code>systemctl --failed</code>")
	e.units, e.unitsErr = []string{"a.service"}, nil
	expect(t, e.run(t), "✅ Back to normal · unit list")
}

func TestCheckDoesNotCallAVanishedDiskRecovered(t *testing.T) {
	real := diskUsed
	t.Cleanup(func() { diskUsed = real })
	if _, err := real(t.TempDir()); err == nil {
		t.Error("a directory that is no mount point passes for a disk")
	}
	if _, err := real("/nonexistent"); err == nil {
		t.Error("a missing path passes for a disk")
	}
	e := newCheckEnv(t)
	e.cfg.Disks = []string{"/srv"}
	used, gone := 95.0, error(nil)
	diskUsed = func(string) (float64, error) { return used, gone }
	expect(t, e.run(t), "🟡 Warning · a disk is almost full\n▸ homelab — /srv is 95% full\nNext: <code>sudo du -xhd1 /srv | sort -h</code>")
	gone = errors.New("gone")
	expect(t, e.run(t)) // still the same problem: no recovery
	used, gone = 40, nil
	if got := e.run(t); len(got) != 1 || !strings.HasPrefix(got[0], "✅ Back to normal") {
		t.Fatalf("no recovery: %q", got)
	}
	gone = errors.New("gone")
	expect(t, e.run(t), "🟡 Warning · a disk cannot be read\n▸ homelab — /srv is not mounted or does not answer\nNext: <code>findmnt /srv</code>")
}

func TestCheckRepeatsAFailedSend(t *testing.T) {
	e := newCheckEnv(t)
	e.units = []string{"a.service"}
	e.tg.answers = []string{`{"ok":false,"error_code":400,"description":"no"}`}
	if err := e.check(); err == nil {
		t.Fatal("a failed send must fail the run")
	}
	if got := e.run(t); len(got) != 1 {
		t.Fatalf("the problem was lost: %q", got)
	}
}

func TestBackupClasses(t *testing.T) {
	beat := func(age time.Duration) string {
		p := filepath.Join(t.TempDir(), "beat")
		if err := os.WriteFile(p, []byte(strconv.FormatInt(time.Now().Add(-age).Unix(), 10)), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b := &Bot{cfg: Config{MaxAgeHours: 36, Repos: map[string]Repo{
		"disk":  {Medium: "hdd", Heartbeat: beat(time.Hour)},
		"away":  {Medium: "offsite", Heartbeat: beat(time.Hour)},
		"old":   {Medium: "offsite", Heartbeat: beat(72 * time.Hour)},
		"never": {Medium: "offsite", Heartbeat: "/nonexistent/beat"},
	}}}
	for _, tc := range []struct {
		name  string
		class Class
		ok    bool
		bad   string
	}{
		{"three copies, one offsite", Class{Live: "nvme", Repos: []string{"disk", "away"}}, true, ""},
		{"two copies are too few", Class{Live: "nvme", Repos: []string{"away"}}, false, ""},
		{"unless two are enough", Class{Live: "nvme", Repos: []string{"away"}, Copies: 2}, true, ""},
		{"nothing offsite", Class{Live: "nvme", Repos: []string{"disk"}, Copies: 2}, false, ""},
		{"too old", Class{Live: "nvme", Repos: []string{"disk", "old"}}, false, "old: 3 d"},
		{"never reported", Class{Live: "nvme", Repos: []string{"disk", "never"}}, false, "never: never reported"},
		{"not configured", Class{Live: "nvme", Repos: []string{"disk", "gone"}}, false, "gone: not configured"},
	} {
		b.cfg.Classes = []Class{tc.class}
		if got := b.backupClasses()[0]; got.ok != tc.ok || strings.Join(got.bad, ";") != tc.bad {
			t.Errorf("%s: ok=%v bad=%v", tc.name, got.ok, got.bad)
		}
	}
}

func TestUnitNames(t *testing.T) {
	b := &Bot{cfg: Config{UnitNames: map[string]string{"a": "first", "job@": "any job", "job@x": "job x"}}}
	units := parseUnits("a.service loaded failed failed Some text\njob@x.service loaded failed failed Job x\njob@y.service loaded failed failed Job y\n" +
		"b.service loaded failed failed Two  words\nc.service not-found failed failed c.service\nsrv.mount loaded failed failed /srv\nd.service\n")
	var got []string
	for _, u := range units {
		got = append(got, b.unitName(u))
	}
	if want := []string{"first", "job x", "any job", "Two words", "c", "/srv", "d"}; !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestCheckAtNightOnlyDisksMakeASound(t *testing.T) {
	const failing = `{"data":{"summary":{"a":{"device":{"device_name":"sda","device_status":1}}}}}`
	real := diskUsed
	t.Cleanup(func() { diskUsed = real })
	diskUsed = func(string) (float64, error) { return 95, nil }
	for name, tc := range map[string]struct {
		smash func(*checkEnv)
		loud  bool
	}{
		"unit":              {func(e *checkEnv) { e.units = []string{"a.service"} }, false},
		"Gatus":             {func(e *checkEnv) { e.endpoints = "" }, false},
		"Scrutiny is down":  {func(e *checkEnv) { e.smart = "" }, false},
		"SMART":             {func(e *checkEnv) { e.smart = failing }, true},
		"full disk":         {func(e *checkEnv) { e.cfg.Disks = []string{"/srv"} }, true},
		"unit and bad disk": {func(e *checkEnv) { e.units, e.smart = []string{"a.service"}, failing }, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newCheckEnv(t)
			e.now = time.Date(2026, 12, 23, 6, 30, 0, 0, ownerZone)
			tc.smash(e)
			if got := e.run(t); len(got) != 1 {
				t.Fatalf("sent %q", got)
			}
			if loud := e.tg.forms[0].Get("disable_notification") == "false"; loud != tc.loud {
				t.Fatalf("loud=%v", loud)
			}
		})
	}
}
