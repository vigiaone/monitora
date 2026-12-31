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
	p := write(t, dir, "worker.env", `# comment
MASTODON_URL="https://example.org"
export MASTODON_TARGET=someone   # trailing comment
MONITORA_NTFY_TOPIC='topic-$x'
EMPTY=
QUIET_START=03:00
`)
	v, err := ParseEnvFile(p)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"MASTODON_URL": "https://example.org", "MASTODON_TARGET": "someone", "MONITORA_NTFY_TOPIC": "topic-$x", "EMPTY": "", "QUIET_START": "03:00"}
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
	write(t, dir, "worker.env", "MONITORA_MASTODON_TOKEN=from-file\nMONITORA_LOG=-\n")
	ov := &Overlay{
		Vars: map[string]string{"DISK_PCT": "80", "LOAD_FACTOR": "1.5", "MASTODON_URL": "https://social.example", "MASTODON_TARGET": "ops",
			"MONITORA_TOKENS": "db/tokens.json", "MONITORA_AUTH_CONFIG": "/auth/auth.yaml", "MONITORA_BASE_URL": "https://m.example"},
		Profiles: map[string]map[string]string{"small-box": {"LOAD_FACTOR": "2.0"}, "bad": {"SSH_TIMEOUT": "3"}},
	}
	// worker.env wins over the environment (it was sourced after it)
	c, err := LoadWith(dir, []string{"MONITORA_MASTODON_TOKEN=from-env", "HOME=" + dir}, ov)
	if err != nil {
		t.Fatal(err)
	}
	if c.MastodonToken != "from-file" || c.LogFile != "-" {
		t.Errorf("secrets: %q %q", c.MastodonToken, c.LogFile)
	}
	if c.Base.DiskPct != 80 || c.Base.MemPct != 90 || c.Base.LoadFactor != 1.5 || c.Base.Renotify != 21600 {
		t.Errorf("base = %+v", c.Base)
	}
	if c.Tokens != filepath.Join(dir, "db", "tokens.json") || c.Get("MONITORA_AUTH_CONFIG") != "/auth/auth.yaml" {
		t.Errorf("paths: relative under DIR, absolute kept: %q %q", c.Tokens, c.Get("MONITORA_AUTH_CONFIG"))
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

// TestFormerSettingsRefused: 3.0 takes settings only from monitora.yaml. A former setting in the
// environment or worker.env refuses the start, naming the variable, where it is and its key,
// never the value.
func TestFormerSettingsRefused(t *testing.T) {
	for _, mv := range Moved {
		dir := t.TempDir()
		_, err := Load(dir, []string{mv.Var + "=v4lu3-" + mv.Var})
		if err == nil || !strings.Contains(err.Error(), mv.Var+" is set in the environment") || !strings.Contains(err.Error(), mv.Key) || strings.Contains(err.Error(), "v4lu3") {
			t.Errorf("%s in the environment: %v", mv.Var, err)
		}
		write(t, dir, "worker.env", mv.Var+"=v4lu3\n")
		_, err = Load(dir, nil)
		if err == nil || !strings.Contains(err.Error(), mv.Var+" is set in worker.env") || strings.Contains(err.Error(), "v4lu3") {
			t.Errorf("%s in worker.env: %v", mv.Var, err)
		}
	}
	// the secrets and where things are stay
	env := []string{"MONITORA_MASTODON_TOKEN=x", "MONITORA_MATTERMOST_WEBHOOK=https://chat.example/hooks/x", "MONITORA_NTFY_TOPIC=t", "MONITORA_NTFY_TOKEN=x",
		"MONITORA_KUMA_PUSH_URL=https://kuma.example/api/push/x", "VIGIA_CENTRAL_TOKEN=x", "MONITORA_SECRET=x", "MONITORA_AUTH_KEY=x",
		"MONITORA_LOGIN_CLIENT_ID=x", "MONITORA_LOGIN_CLIENT_SECRET=x", "MONITORA_DB=x", "MONITORA_CONFIG=x", "MONITORA_DIR=x", "MONITORA_LOG=-", "MONITORA_LISTEN=:9090"}
	ov := &Overlay{Vars: map[string]string{"MASTODON_URL": "https://social.example", "MASTODON_TARGET": "ops", "NTFY_URL": "https://ntfy.example"}}
	if _, err := LoadWith(t.TempDir(), env, ov); err != nil {
		t.Errorf("secrets refused: %v", err)
	}
}

func TestLoadForAlertKeepsCompleteChannels(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "worker.env", "MONITORA_LANG=pt\nMONITORA_MASTODON_TOKEN=x\nMONITORA_MATTERMOST_WEBHOOK=https://chat.example/hooks/x\nMONITORA_NTFY_TOPIC=t\n")
	c := LoadForAlert(dir, nil, &Overlay{Vars: map[string]string{"NTFY_URL": "https://ntfy.example", "MONITORA_LANG": "pt"}})
	if c == nil || c.MastodonToken != "" || c.MattermostHook == "" || c.NtfyTopic != "t" || c.Lang != "pt" {
		t.Errorf("alert config = %+v", c)
	}
}

func TestLoadRejects(t *testing.T) {
	for _, vars := range []map[string]string{
		{"DISK_PCT": "lots"}, {"MONITORA_LANG": "fr"}, {"QUIET_START": "25:00"}, {"MONITORA_PARALLEL": "0"},
		{"MONITORA_BASE_URL": "https://m.example"},
		{"MONITORA_FEEDBACK_SHOW": "no"}, {"MONITORA_FEEDBACK_URL": "http://relata.example.org"},
	} {
		if _, err := LoadWith(t.TempDir(), nil, &Overlay{Vars: vars}); err == nil {
			t.Errorf("accepted %v", vars)
		}
	}
	for _, env := range [][]string{{"MONITORA_MASTODON_TOKEN=x"}, {"MONITORA_NTFY_TOPIC=x"}, {"MONITORA_MATTERMOST_WEBHOOK=http://x"}} {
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

// TestRenamedRefused: a variable 4.0 renamed (decision 0012) refuses the start with its new
// name, never the value: a VIGIA_* one wherever it is set, an unprefixed one (MASTODON_TOKEN)
// in the env file, where only monitora reads it. VIGIA_CENTRAL_TOKEN keeps its name, and
// compose's own MONITORA_* variables are not monitora's to refuse.
func TestRenamedRefused(t *testing.T) {
	for _, r := range Renamed {
		want := r.Old + " is no longer read: rename it to " + r.New
		if strings.HasPrefix(r.Old, "VIGIA_") {
			_, err := Load(t.TempDir(), []string{r.Old + "=v4lu3"})
			if err == nil || !strings.Contains(err.Error(), want+" (in the environment)") || strings.Contains(err.Error(), "v4lu3") {
				t.Errorf("%s in the environment: %v", r.Old, err)
			}
		} else if _, err := Load(t.TempDir(), []string{r.Old + "=v4lu3"}); err != nil {
			t.Errorf("%s in the environment is another tool's, not refused: %v", r.Old, err)
		}
		dir := t.TempDir()
		write(t, dir, EnvFile, r.Old+"=v4lu3\n")
		_, err := Load(dir, nil)
		if err == nil || !strings.Contains(err.Error(), want+" (in worker.env)") || strings.Contains(err.Error(), "v4lu3") {
			t.Errorf("%s in worker.env: %v", r.Old, err)
		}
	}
	// 3.x's setting names stay refused with their key; their 4.0 names too
	for _, v := range []string{"VIGIA_LANG", "MONITORA_LANG", "VIGIA_BASE_URL", "MONITORA_BASE_URL", "VIGIA_SESSION_TTL", "MONITORA_SESSION_TTL", "VIGIA_CENTRAL_URL", "MONITORA_CENTRAL_URL"} {
		if _, err := Load(t.TempDir(), []string{v + "=x"}); err == nil || !strings.Contains(err.Error(), v+" is set in the environment: since 3.0 it is ") {
			t.Errorf("%s: %v", v, err)
		}
	}
	if _, err := Load(t.TempDir(), []string{"VIGIA_CENTRAL_TOKEN=x", "MONITORA_DB_PASSWORD=x", "MONITORA_PORT=1", "MONITORA_IMAGE=x", "VIGIA_BASH_COMMON=x"}); err != nil {
		t.Errorf("not monitora's renamed names: %v", err)
	}
}

// TestOldEnvFileRefused: watch.env is no longer read; alone it names the rename, beside
// worker.env it asks to delete it. The alert about the refusal (LoadForAlert, rule 13) still
// takes its channels from it, under the old names, when 4.0's are not there.
func TestOldEnvFileRefused(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, OldEnvFile, "MASTODON_TOKEN=v4lu3\nMATTERMOST_WEBHOOK=https://chat.example/hooks/v4lu3\nVIGIA_KUMA_PUSH_URL=https://kuma.example/api/push/v4lu3\n")
	_, err := Load(dir, nil)
	if err == nil || !strings.Contains(err.Error(), "watch.env is no longer read since 4.0: rename it to worker.env") || strings.Contains(err.Error(), "v4lu3") {
		t.Fatalf("watch.env alone: %v", err)
	}
	c := LoadForAlert(dir, nil, &Overlay{Vars: map[string]string{"MASTODON_URL": "https://social.example", "MASTODON_TARGET": "ops"}})
	if c == nil || c.MastodonToken != "v4lu3" || c.MattermostHook == "" || c.KumaPushURL == "" {
		t.Fatalf("the alert lost the old file's channels: %+v", c)
	}
	write(t, dir, EnvFile, "MONITORA_LOG=-\n")
	if _, err := Load(dir, nil); err == nil || !strings.Contains(err.Error(), "watch.env is no longer read since 4.0: delete it") {
		t.Fatalf("watch.env beside worker.env: %v", err)
	}
	c = LoadForAlert(dir, []string{"VIGIA_DB=/tmp/old.db"}, nil)
	if c == nil || c.DB != "/tmp/old.db" {
		t.Fatalf("the alert lost VIGIA_DB: %+v", c)
	}
}
