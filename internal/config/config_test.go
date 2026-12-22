package config

import (
	"os"
	"path/filepath"
	"strings"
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

func TestLoadSecretsAndProfiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "watch.env", "MASTODON_TOKEN=from-file\nVIGIA_LOG=-\n")
	ov := &Overlay{
		Vars: map[string]string{"DISK_PCT": "80", "LOAD_FACTOR": "1.5", "MASTODON_URL": "https://social.example", "MASTODON_TARGET": "ops",
			"VIGIA_TOKENS": "db/tokens.json", "VIGIA_AUTH_CONFIG": "/auth/auth.yaml", "VIGIA_BASE_URL": "https://m.example"},
		Profiles: map[string]map[string]string{"small-box": {"LOAD_FACTOR": "2.0"}, "bad": {"SSH_TIMEOUT": "3"}},
	}
	// watch.env wins over the environment (it was sourced after it)
	c, err := LoadWith(dir, []string{"MASTODON_TOKEN=from-env", "HOME=" + dir}, ov)
	if err != nil {
		t.Fatal(err)
	}
	if c.MastodonToken != "from-file" || c.LogFile != "-" {
		t.Errorf("secrets: %q %q", c.MastodonToken, c.LogFile)
	}
	if c.Base.DiskPct != 80 || c.Base.MemPct != 90 || c.Base.LoadFactor != 1.5 || c.Base.Renotify != 21600 {
		t.Errorf("base = %+v", c.Base)
	}
	if c.Tokens != filepath.Join(dir, "db", "tokens.json") || c.Get("VIGIA_AUTH_CONFIG") != "/auth/auth.yaml" {
		t.Errorf("paths: relative under DIR, absolute kept: %q %q", c.Tokens, c.Get("VIGIA_AUTH_CONFIG"))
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
	if c.Lang != "en" || c.Label != "monitora" {
		t.Errorf("defaults: %q %q", c.Lang, c.Label)
	}
}

// TestFormerSettingsRefused: 3.0 takes settings only from vigia.yaml. A former setting in the
// environment or watch.env refuses the start, naming the variable, where it is and its key,
// never the value.
func TestFormerSettingsRefused(t *testing.T) {
	for _, mv := range Moved {
		dir := t.TempDir()
		_, err := Load(dir, []string{mv.Var + "=v4lu3-" + mv.Var})
		if err == nil || !strings.Contains(err.Error(), mv.Var+" is set in the environment") || !strings.Contains(err.Error(), mv.Key) || strings.Contains(err.Error(), "v4lu3") {
			t.Errorf("%s in the environment: %v", mv.Var, err)
		}
		write(t, dir, "watch.env", mv.Var+"=v4lu3\n")
		_, err = Load(dir, nil)
		if err == nil || !strings.Contains(err.Error(), mv.Var+" is set in watch.env") || strings.Contains(err.Error(), "v4lu3") {
			t.Errorf("%s in watch.env: %v", mv.Var, err)
		}
	}
	// the secrets and where things are stay
	env := []string{"MASTODON_TOKEN=x", "MATTERMOST_WEBHOOK=https://chat.example/hooks/x", "NTFY_TOPIC=t", "NTFY_TOKEN=x",
		"VIGIA_KUMA_PUSH_URL=https://kuma.example/api/push/x", "VIGIA_CENTRAL_TOKEN=x", "VIGIA_SECRET=x", "VIGIA_AUTH_KEY=x",
		"VIGIA_LOGIN_CLIENT_ID=x", "VIGIA_LOGIN_CLIENT_SECRET=x", "VIGIA_DB=x", "VIGIA_CONFIG=x", "VIGIA_DIR=x", "VIGIA_LOG=-", "VIGIA_LISTEN=:9090"}
	ov := &Overlay{Vars: map[string]string{"MASTODON_URL": "https://social.example", "MASTODON_TARGET": "ops", "NTFY_URL": "https://ntfy.example"}}
	if _, err := LoadWith(t.TempDir(), env, ov); err != nil {
		t.Errorf("secrets refused: %v", err)
	}
}

func TestLoadForAlertKeepsCompleteChannels(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "watch.env", "VIGIA_LANG=pt\nMASTODON_TOKEN=x\nMATTERMOST_WEBHOOK=https://chat.example/hooks/x\nNTFY_TOPIC=t\n")
	c := LoadForAlert(dir, nil, &Overlay{Vars: map[string]string{"NTFY_URL": "https://ntfy.example", "VIGIA_LANG": "pt"}})
	if c == nil || c.MastodonToken != "" || c.MattermostHook == "" || c.NtfyTopic != "t" || c.Lang != "pt" {
		t.Errorf("alert config = %+v", c)
	}
}

func TestLoadRejects(t *testing.T) {
	for _, vars := range []map[string]string{
		{"DISK_PCT": "lots"}, {"VIGIA_LANG": "fr"}, {"QUIET_START": "25:00"}, {"VIGIA_PARALLEL": "0"},
		{"VIGIA_BASE_URL": "https://m.example"},
	} {
		if _, err := LoadWith(t.TempDir(), nil, &Overlay{Vars: vars}); err == nil {
			t.Errorf("accepted %v", vars)
		}
	}
	for _, env := range [][]string{{"MASTODON_TOKEN=x"}, {"NTFY_TOPIC=x"}, {"MATTERMOST_WEBHOOK=http://x"}} {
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
