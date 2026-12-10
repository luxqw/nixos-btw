package main

import (
	"encoding/json"
	"html"
	"strings"
	"testing"
)

func TestNixpkgsFollowsRootInput(t *testing.T) {
	raw := `{
		"root": "root",
		"nodes": {
			"nixpkgs":   {"locked": {"rev": "claude-code-pin", "lastModified": 1}},
			"nixpkgs_4": {"locked": {"rev": "root-pin", "lastModified": 2}},
			"root": {"inputs": {"nixpkgs": "nixpkgs_4"}}
		}
	}`
	var lock flakeLock
	if err := json.Unmarshal([]byte(raw), &lock); err != nil {
		t.Fatal(err)
	}
	pin, ok := lock.nixpkgs()
	if !ok || pin.Rev != "root-pin" || pin.LastModified != 2 {
		t.Fatalf("got %+v, %v; want the root input's pin", pin, ok)
	}
}

func TestNixpkgsMissing(t *testing.T) {
	var lock flakeLock
	if err := json.Unmarshal([]byte(`{"root":"root","nodes":{"root":{"inputs":{}}}}`), &lock); err != nil {
		t.Fatal(err)
	}
	if _, ok := lock.nixpkgs(); ok {
		t.Fatal("expected no nixpkgs")
	}
}

func TestPreFitsAndStaysBalanced(t *testing.T) {
	// Every line escapes to several times its length, as journal lines
	// full of quotes and angle brackets do.
	line := "<a href=\"x\"> & 'y' </a>\n"
	got := pre(strings.Repeat(line, 500))
	if len(got) > 3100 {
		t.Fatalf("pre is %d bytes, over the budget", len(got))
	}
	if !strings.HasPrefix(got, "<pre>…\n") || !strings.HasSuffix(got, "</pre>") {
		t.Fatalf("tags unbalanced: %q ... %q", got[:12], got[len(got)-12:])
	}
	body := strings.TrimSuffix(strings.TrimPrefix(got, "<pre>…\n"), "</pre>")
	want := html.EscapeString(line)
	for _, l := range strings.SplitAfter(body, "\n") {
		if l != "" && l != want {
			t.Fatalf("line cut mid-way: %q", l)
		}
	}
}

func TestPreShortInputIsUntouched(t *testing.T) {
	if got := pre("a < b"); got != "<pre>a &lt; b</pre>" {
		t.Fatalf("got %q", got)
	}
}

func TestPreSingleHugeLine(t *testing.T) {
	got := pre(strings.Repeat("<", 5000))
	if len(got) > 3100 || !strings.HasSuffix(got, "</pre>") {
		t.Fatalf("got %d bytes", len(got))
	}
	if !strings.Contains(got, "&lt;") {
		t.Fatalf("newest line was dropped: %q", got)
	}
}

func TestRuCount(t *testing.T) {
	for n, want := range map[int]string{0: "0 копий", 1: "1 копия", 2: "2 копии", 4: "4 копии", 5: "5 копий",
		11: "11 копий", 12: "12 копий", 21: "21 копия", 22: "22 копии", 111: "111 копий"} {
		if got := ruCount(n, "копия", "копии", "копий"); got != want {
			t.Errorf("ruCount(%d) = %q, want %q", n, got, want)
		}
	}
}

// The chat commands answer in Russian; unit names stay as they are.
func TestChatRepliesAreRussian(t *testing.T) {
	b := &Bot{cfg: Config{Services: []string{"jellyfin", "container@pumpkin"}}}
	if got := b.handle("/help"); !strings.Contains(got, "<b>Хоумлаб</b>") || !strings.Contains(got, "/restart — перезапустить сервис из списка: /restart jellyfin") {
		t.Errorf("help: %q", got)
	}
	if got := b.handle("/logs"); got != "Какой сервис? jellyfin, container@pumpkin" {
		t.Errorf("no service: %q", got)
	}
	if got := b.handle("/restart nginx"); got != "Такого нет в списке. Можно: jellyfin, container@pumpkin" {
		t.Errorf("unknown service: %q", got)
	}
}

func TestBackupsReportIsRussian(t *testing.T) {
	b := &Bot{cfg: Config{MaxAgeHours: 48, Classes: []Class{{Name: "Фото", Live: "ssd", Repos: []string{"r1", "r9"}}},
		Repos: map[string]Repo{"r1": {Medium: "offsite", Heartbeat: "/nonexistent/statusbot-heartbeat"}}}}
	got := b.backups()
	for _, want := range []string{"<b>Бэкапы</b> (3 копии · 2 носителя · 1 вне дома)", "<b>Фото</b>: 1 копия · 1 носитель · нет копии вне дома",
		"r1 ни разу не отчитался · r9 не настроен"} {
		if !strings.Contains(got, want) {
			t.Errorf("/backups lacks %q:\n%s", want, got)
		}
	}
}
