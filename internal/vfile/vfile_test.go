package vfile

import (
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `settings:
  lang: pt
  label: frota
  quiet: {from: "23:00", to: "07:00"}
  mastodon: {max_chars: 480}
thresholds:
  disk_pct: "80"
profiles:
  big:
    disk_pct: "95"
    load_factor: "2.5"
hosts:
  - alias: local
    label: runner
  - alias: web1
    profile: big
  - alias: lxc:node1:101
    label: db1
checks:
  - name: nginx
    type: unit
    hosts: [web1]
    units: [nginx]
acks:
  - {host: web1, check: disk, subject: /srv, mode: weekly, note: "known, cleaning on fridays"}
  - {host: db1, check: mem, subject: ram}
`

func TestParseGood(t *testing.T) {
	f, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	v := f.Overlay().Vars
	for k, want := range map[string]string{"VIGIA_LANG": "pt", "WATCH_LABEL": "frota", "QUIET_START": "23:00",
		"QUIET_END": "07:00", "MASTODON_MAX_CHARS": "480", "DISK_PCT": "80"} {
		if v[k] != want {
			t.Errorf("%s = %q, want %q", k, v[k], want)
		}
	}
	if p := f.Overlay().Profiles["big"]; p["DISK_PCT"] != "95" || p["LOAD_FACTOR"] != "2.5" {
		t.Errorf("profile big = %v", p)
	}
	if len(f.Hosts) != 3 || f.Hosts[0].Label != "runner" || f.Hosts[1].Label != "web1" || f.Hosts[1].Profile != "big" || f.Hosts[2].Alias != "lxc:node1:101" {
		t.Errorf("hosts = %+v", f.Hosts)
	}
	if len(f.Specs) != 1 || f.Specs[0].CheckName != "nginx" {
		t.Errorf("specs = %+v", f.Specs)
	}
	if len(f.Acks) != 2 || f.Acks[0].Renotify != "604800" || f.Acks[1].Renotify != "mute" || f.Acks[0].Created != Name {
		t.Errorf("acks = %+v", f.Acks)
	}
	if strings.Join(f.Sets, ",") != "settings,thresholds,profiles,hosts,checks,acks" {
		t.Errorf("sets = %v", f.Sets)
	}
}

func TestParseRefuses(t *testing.T) {
	cases := map[string]string{
		"unknown key":      "hosts: [{alias: a}]\nsecret_token: x\n",
		"secret in file":   "hosts: [{alias: a}]\nsettings: {mastodon: {token: x}}\n",
		"no hosts":         "settings: {lang: pt}\n",
		"bad lang":         "hosts: [{alias: a}]\nsettings: {lang: fr}\n",
		"bad quiet":        "hosts: [{alias: a}]\nsettings: {quiet: {from: \"25:99\"}}\n",
		"bad threshold":    "hosts: [{alias: a}]\nthresholds: {disk_pct: \"lots\"}\n",
		"missing profile":  "hosts: [{alias: a, profile: nope}]\n",
		"bad alias":        "hosts: [{alias: \"a;rm -rf\"}]\n",
		"twice":            "hosts: [{alias: a}, {alias: a}]\n",
		"bad check":        "hosts: [{alias: a}]\nchecks: [{name: x, type: unit, hosts: [a]}]\n",
		"bad ack mode":     "hosts: [{alias: a}]\nacks: [{host: a, check: disk, subject: /, mode: forever}]\n",
		"ack twice":        "hosts: [{alias: a}]\nacks: [{host: a, check: disk, subject: /}, {host: a, check: disk, subject: /}]\n",
		"channel in file":  "hosts: [{alias: a}]\nsettings: {mastodon: {url: \"https://m.example\"}}\n",
		"two documents":    "hosts: [{alias: a}]\n---\nhosts: [{alias: b}]\n",
		"profile defaults": "hosts: [{alias: a}]\nprofiles: {default: {disk_pct: \"90\"}}\n",
	}
	for name, body := range cases {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestErrorsNeverEchoValues(t *testing.T) {
	_, err := Parse([]byte("hosts: [{alias: a}]\nsettings: {lang: s3cr3tvalue}\n"))
	if err == nil || strings.Contains(err.Error(), "s3cr3tvalue") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "settings.lang") {
		t.Errorf("error should name the key: %v", err)
	}
}

func TestLoadLastGoodKeep(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, Name)
	lg := filepath.Join(dir, LastGoodName)
	if f, err := Load(p); f != nil || err != nil {
		t.Fatalf("no file: %v %v", f, err)
	}
	if err := os.WriteFile(p, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load(p)
	if err != nil || f.FromLastGood {
		t.Fatalf("good: %v %+v", err, f)
	}
	if _, err := os.Stat(lg); err == nil {
		t.Fatal("Load saved a copy by itself")
	}
	f.Keep()
	if b, _ := os.ReadFile(lg); string(b) != good {
		t.Fatal("Keep did not save the body")
	}
	if err := os.WriteFile(p, []byte("hosts: [{alias: \"bad alias\"}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, refused := Load(p)
	if refused == nil {
		t.Fatal("broken file accepted")
	}
	f, err = LastGood(p, refused)
	if err != nil || !f.FromLastGood || f.Err != refused || len(f.Hosts) != 3 {
		t.Fatalf("last good: %v %+v", err, f)
	}
	f.Keep() // a copy never saves over itself
	os.Remove(lg)
	if _, err := LastGood(p, refused); err != refused {
		t.Fatalf("no copy: err = %v", err)
	}
}

func TestUnquotedScalarsKeepTheirText(t *testing.T) {
	f, err := Parse([]byte("hosts: [{alias: a}]\nthresholds: {disk_pct: 80, load_factor: 1.0}\nsettings: {quiet: {from: 23:00, to: 07:00}, parallel: 4}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"DISK_PCT": "80", "LOAD_FACTOR": "1.0", "QUIET_START": "23:00", "QUIET_END": "07:00", "VIGIA_PARALLEL": "4"} {
		if got := f.Overlay().Vars[k]; got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestAckOnCheckWithSymbols(t *testing.T) {
	f, err := Parse([]byte("hosts: [{alias: a}]\nacks: [{host: a, check: \"svc@x:1+y\", subject: s}]\n"))
	if err != nil || len(f.Acks) != 1 {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestExampleParses(t *testing.T) {
	b, err := os.ReadFile("../../vigia.yaml.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(b); err != nil {
		t.Fatal(err)
	}
}

// local's label is always written: serve runs in a container with another host name.
func TestConvertWritesLocalLabel(t *testing.T) {
	body, _, _, err := Convert(Old{Local: "runner", Hosts: []inventory.Host{{Alias: "local", Label: "runner", Line: 1}, {Alias: "web-1", Label: "web-1", Line: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	if f.Hosts[0].Label != "runner" || !strings.Contains(string(body), "label: runner") || strings.Contains(string(body), "label: web-1") {
		t.Errorf("%s", body)
	}
}
