package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseEnvFile(t *testing.T) {
	dir := t.TempDir()
	p := write(t, dir, "watch.env", `# comment
MASTODON_URL="https://example.org"
export MASTODON_TARGET=someone   # trailing comment
NTFY_TOPIC='topic-$x'
EMPTY=
QUIET_START=03:00
`)
	v, err := ParseEnvFile(p)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"MASTODON_URL": "https://example.org", "MASTODON_TARGET": "someone", "NTFY_TOPIC": "topic-$x", "EMPTY": "", "QUIET_START": "03:00"}
	for k, w := range want {
		if v[k] != w {
			t.Errorf("%s = %q, want %q", k, v[k], w)
		}
	}
	for _, bad := range []string{"source other.env\n", "A=$(cat /etc/passwd)\n", "A=\"${HOME}/x\"\n", "A=\"open\n", "A=b c\n"} {
		p := write(t, dir, "bad.env", bad)
		if _, err := ParseEnvFile(p); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestLoadPrecedenceAndProfiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "watch.env", "DISK_PCT=80\nLOAD_FACTOR=1.5\n")
	write(t, dir, "profiles.d/small-box.conf", "# loose\nLOAD_FACTOR=2.0\n")
	write(t, dir, "profiles.d/bad.conf", "SSH_TIMEOUT=3\n")
	// watch.env wins over the environment (it was sourced after it)
	c, err := Load(dir, []string{"DISK_PCT=70", "MEM_PCT=95", "HOME=" + dir})
	if err != nil {
		t.Fatal(err)
	}
	if c.Base.DiskPct != 80 || c.Base.MemPct != 95 || c.Base.LoadFactor != 1.5 || c.Base.Renotify != 21600 {
		t.Errorf("base = %+v", c.Base)
	}
	p, err := c.Profile("small-box")
	if err != nil || p.LoadFactor != 2.0 || p.DiskPct != 80 || p.Raw["LOAD_FACTOR"] != "2.0" {
		t.Errorf("small-box = %+v, %v", p, err)
	}
	if p, err := c.Profile("missing"); err != nil || p.LoadFactor != 1.5 {
		t.Error("a missing profile is the base")
	}
	if p, _ := c.Profile("default"); p.LoadFactor != 1.5 {
		t.Error("default is the base")
	}
	if _, err := c.Profile("bad"); err == nil {
		t.Error("a profile may only set thresholds")
	}
	if c.Lang != "en" || c.Label != "monitora" || c.Hosts != filepath.Join(dir, "hosts.list") {
		t.Errorf("defaults: %q %q %q", c.Lang, c.Label, c.Hosts)
	}
}

func TestLoadRejects(t *testing.T) {
	for _, env := range [][]string{
		{"DISK_PCT=lots"}, {"VIGIA_LANG=fr"}, {"QUIET_START=25:00"}, {"MASTODON_TOKEN=x"}, {"NTFY_TOPIC=x"}, {"VIGIA_PARALLEL=0"},
	} {
		if _, err := Load(t.TempDir(), env); err == nil {
			t.Errorf("accepted %v", env)
		}
	}
}

func TestQuietWindow(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 1, 1, h, m, 0, 0, time.Local) }
	c := &Config{QuietFrom: "03:00", QuietTo: "06:00"}
	for _, x := range []struct {
		h, m int
		in   bool
	}{{2, 59, false}, {3, 0, true}, {5, 59, true}, {6, 0, false}} {
		if c.InQuietWindow(at(x.h, x.m)) != x.in {
			t.Errorf("%02d:%02d", x.h, x.m)
		}
	}
	c = &Config{QuietFrom: "23:00", QuietTo: "01:00"} // wraps midnight
	if !c.InQuietWindow(at(23, 30)) || !c.InQuietWindow(at(0, 30)) || c.InQuietWindow(at(1, 0)) {
		t.Error("window across midnight")
	}
	if (&Config{QuietFrom: "03:00"}).InQuietWindow(at(4, 0)) {
		t.Error("needs both ends")
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]int64{"30d": 2592000, "24h": 86400, "90m": 5400, "3600s": 3600, "120": 120} {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("%s = %d, %v", in, got, err)
		}
	}
	if _, err := ParseDuration("1w"); err == nil {
		t.Error("1w accepted")
	}
}
