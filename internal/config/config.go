// Package config reads monitora's settings the way the bash version did: defaults, then the
// process environment, then watch.env (it was sourced, so it won over the environment), and
// per host a profile from profiles.d/ on top. watch.env and profiles are shell-style
// KEY=value files; anything that would need a shell to evaluate is rejected, never guessed.
package config

import (
	"bufio"
	"fmt"
	"gitlab.gutocarvalho.net/open/base/goweb/report"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Tunables are the per-host thresholds a profile may change. Raw keeps the text as written
// (the alert messages print it verbatim, as bash did).
type Tunables struct {
	DiskPct          int
	DiskInodePct     int
	MemPct           int
	MemMinDuration   int64
	LoadFactor       float64
	ReachMinDuration int64
	Renotify         int64
	Raw              map[string]string
}

// TunableNames are the variables a profile can set (TUNABLES in the bash version).
var TunableNames = []string{"DISK_PCT", "DISK_INODE_PCT", "MEM_PCT", "MEM_MIN_DURATION", "LOAD_FACTOR", "REACH_MIN_DURATION", "RENOTIFY"}

var tunableDefaults = map[string]string{
	"DISK_PCT": "85", "DISK_INODE_PCT": "85", "MEM_PCT": "90", "MEM_MIN_DURATION": "900",
	"LOAD_FACTOR": "1.0", "REACH_MIN_DURATION": "0", "RENOTIFY": "21600",
}

// Config is everything a run needs.
type Config struct {
	Dir       string // base directory (hosts.list, profiles.d/, watch.env, state.db)
	Hosts     string // WATCH_HOSTS or <dir>/hosts.list
	Profiles  string // <dir>/profiles.d
	Checks    string // VIGIA_CHECKS or <dir>/checks.toml
	DB        string // VIGIA_DB or <dir>/state.db
	LogFile   string // VIGIA_LOG or <dir>/watch.log ("-" = stderr only)
	Lang      string // VIGIA_LANG: en (default) or pt
	Label     string // WATCH_LABEL: name in the digest header and ntfy titles
	Base      Tunables
	vars      map[string]string
	QuietFrom string // QUIET_START HH:MM
	QuietTo   string // QUIET_END HH:MM

	SSHTimeout      int // SSH_TIMEOUT (s)
	RunTimeout      int // RUN_TIMEOUT (s)
	PVEProbeTimeout int
	PVEExecTimeout  int
	PVELockWait     int
	Parallel        int // VIGIA_PARALLEL: hosts swept at once
	GCRuns          int // VIGIA_GC_RUNS: forget a key not seen for N runs (0 = never)
	SSHConfig       string
	KnownHosts      []string

	MastodonURL      string
	MastodonTarget   string
	MastodonToken    string
	MastodonMaxChars int
	MattermostHook   string
	NtfyURL          string
	NtfyTopic        string
	NtfyToken        string
	KumaPushURL      string // VIGIA_KUMA_PUSH_URL: heartbeat at the end of each run (off when empty)

	// The central platform (vigia, goweb/report): after each run the state goes there too.
	CentralURL      string // VIGIA_CENTRAL_URL (off when empty)
	CentralTokenEnv string // VIGIA_CENTRAL_TOKEN_ENV: the name of the variable with the token (VIGIA_CENTRAL_*)
	Instance        string // VIGIA_INSTANCE_NAME: how the platform names this installation (default: the host name)

	Listen   string // VIGIA_LISTEN: serve's address (default :8080)
	Tokens   string // VIGIA_TOKENS or <dir>/tokens.json: the API's tokens
	LateMins int    // VIGIA_LATE_MINUTES: serve's health degrades when the last run is older (default 45)

	yamlProfiles map[string]map[string]string // from vigia.yaml; nil = profiles.d/
}

func overlayProfiles(ov *Overlay) map[string]map[string]string {
	if ov == nil {
		return nil
	}
	if ov.Profiles == nil {
		return map[string]map[string]string{}
	}
	return ov.Profiles
}

// Central is the platform's settings (zero: reporting off).
func (c *Config) Central() report.Settings {
	return report.Settings{URL: c.CentralURL, TokenEnv: c.CentralTokenEnv}
}

// Get returns a setting as read (env + watch.env + vigia.yaml), or "".
func (c *Config) Get(k string) string { return c.vars[k] }

// Overlay is what vigia.yaml sets (decision 0005): variables over watch.env, and the profiles
// (name → threshold variables) in place of profiles.d/.
type Overlay struct {
	Vars     map[string]string
	Profiles map[string]map[string]string
}

// Load reads <dir>/watch.env over the environment and validates everything.
func Load(dir string, environ []string) (*Config, error) { return LoadWith(dir, environ, nil) }

// LoadWith is Load with vigia.yaml's overlay on top (nil = none): defaults < environment <
// watch.env < vigia.yaml. The file's values go through the same checks as the variables.
func LoadWith(dir string, environ []string, ov *Overlay) (*Config, error) {
	vars := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	envFile := filepath.Join(dir, "watch.env")
	if _, err := os.Stat(envFile); err == nil && dir != "" { // dir "": validate values only
		fileVars, err := ParseEnvFile(envFile)
		if err != nil {
			return nil, err
		}
		for k, v := range fileVars {
			vars[k] = v
		}
	}
	if ov != nil {
		for k, v := range ov.Vars {
			vars[k] = v
		}
	}
	home, _ := os.UserHomeDir()
	get := func(k, def string) string {
		if v, ok := vars[k]; ok && v != "" {
			return v
		}
		return def
	}
	c := &Config{
		Dir:             dir,
		yamlProfiles:    overlayProfiles(ov),
		vars:            vars,
		Hosts:           get("WATCH_HOSTS", filepath.Join(dir, "hosts.list")),
		Profiles:        filepath.Join(dir, "profiles.d"),
		Checks:          get("VIGIA_CHECKS", filepath.Join(dir, "checks.toml")),
		DB:              get("VIGIA_DB", filepath.Join(dir, "state.db")),
		LogFile:         get("VIGIA_LOG", filepath.Join(dir, "watch.log")),
		Lang:            get("VIGIA_LANG", "en"),
		Label:           get("WATCH_LABEL", "monitora"),
		QuietFrom:       get("QUIET_START", ""),
		QuietTo:         get("QUIET_END", ""),
		SSHConfig:       get("VIGIA_SSH_CONFIG", filepath.Join(home, ".ssh", "config")),
		KnownHosts:      strings.Fields(get("VIGIA_KNOWN_HOSTS", filepath.Join(home, ".ssh", "known_hosts"))),
		MastodonURL:     get("MASTODON_URL", ""),
		MastodonTarget:  get("MASTODON_TARGET", ""),
		MastodonToken:   get("MASTODON_TOKEN", ""),
		MattermostHook:  get("MATTERMOST_WEBHOOK", ""),
		NtfyURL:         get("NTFY_URL", ""),
		NtfyTopic:       get("NTFY_TOPIC", ""),
		NtfyToken:       get("NTFY_TOKEN", ""),
		KumaPushURL:     get("VIGIA_KUMA_PUSH_URL", ""),
		CentralURL:      strings.TrimSpace(get("VIGIA_CENTRAL_URL", "")),
		CentralTokenEnv: strings.TrimSpace(get("VIGIA_CENTRAL_TOKEN_ENV", "")),
		Instance:        get("VIGIA_INSTANCE_NAME", ""),
		Listen:          get("VIGIA_LISTEN", ":8080"),
		Tokens:          get("VIGIA_TOKENS", filepath.Join(dir, "tokens.json")),
	}
	var errs []string
	intVar := func(k, def string, min int) int {
		n, err := strconv.Atoi(get(k, def))
		if err != nil || n < min {
			errs = append(errs, fmt.Sprintf("%s must be an integer >= %d", k, min))
		}
		return n
	}
	c.SSHTimeout = intVar("SSH_TIMEOUT", "10", 1)
	c.RunTimeout = intVar("RUN_TIMEOUT", "90", 1)
	c.PVEProbeTimeout = intVar("PVE_PROBE_TIMEOUT", "5", 1)
	c.PVEExecTimeout = intVar("PVE_EXEC_TIMEOUT", "60", 1)
	c.PVELockWait = intVar("PVE_LOCK_WAIT", "20", 0)
	c.Parallel = intVar("VIGIA_PARALLEL", "8", 1)
	c.GCRuns = intVar("VIGIA_GC_RUNS", "72", 0)
	c.MastodonMaxChars = intVar("MASTODON_MAX_CHARS", "500", 100)
	c.LateMins = intVar("VIGIA_LATE_MINUTES", "45", 5)
	if _, port, err := net.SplitHostPort(c.Listen); err != nil || port == "" {
		errs = append(errs, "VIGIA_LISTEN must be host:port or :port")
	}
	if c.Lang != "en" && c.Lang != "pt" {
		errs = append(errs, "VIGIA_LANG must be en or pt")
	}
	for _, q := range []struct{ k, v string }{{"QUIET_START", c.QuietFrom}, {"QUIET_END", c.QuietTo}} {
		if q.v != "" {
			if _, err := hhmm(q.v); err != nil {
				errs = append(errs, q.k+" must be HH:MM")
			}
		}
	}
	raw := map[string]string{}
	for _, k := range TunableNames {
		raw[k] = get(k, tunableDefaults[k])
	}
	base, err := ParseTunables(raw)
	if err != nil {
		errs = append(errs, err.Error())
	}
	c.Base = base
	if c.MastodonToken != "" && (c.MastodonURL == "" || c.MastodonTarget == "") {
		errs = append(errs, "MASTODON_TOKEN needs MASTODON_URL and MASTODON_TARGET")
	}
	if c.NtfyTopic != "" && !strings.HasPrefix(c.NtfyURL, "https://") {
		errs = append(errs, "NTFY_TOPIC needs NTFY_URL (https://)")
	}
	if c.MattermostHook != "" && !strings.HasPrefix(c.MattermostHook, "https://") {
		errs = append(errs, "MATTERMOST_WEBHOOK must be https://")
	}
	if err := c.Central().Check("VIGIA_CENTRAL"); err != nil {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("config: %s", strings.Join(errs, "; "))
	}
	return c, nil
}

// ParseTunables validates the raw values.
func ParseTunables(raw map[string]string) (Tunables, error) {
	t := Tunables{Raw: raw}
	var bad []string
	i := func(k string) int64 {
		n, err := strconv.ParseInt(raw[k], 10, 64)
		if err != nil || n < 0 {
			bad = append(bad, k)
		}
		return n
	}
	t.DiskPct = int(i("DISK_PCT"))
	t.DiskInodePct = int(i("DISK_INODE_PCT"))
	t.MemPct = int(i("MEM_PCT"))
	t.MemMinDuration = i("MEM_MIN_DURATION")
	t.ReachMinDuration = i("REACH_MIN_DURATION")
	t.Renotify = i("RENOTIFY")
	f, err := strconv.ParseFloat(raw["LOAD_FACTOR"], 64)
	if err != nil || f <= 0 {
		bad = append(bad, "LOAD_FACTOR")
	}
	t.LoadFactor = f
	if len(bad) > 0 {
		return t, fmt.Errorf("bad threshold value for %s", strings.Join(bad, ", "))
	}
	return t, nil
}

// ValidateThresholds checks threshold variables (a profile's, or vigia.yaml's) over the
// defaults: only names a profile can set, with valid values.
func ValidateThresholds(vars map[string]string) error {
	raw := map[string]string{}
	for k, v := range tunableDefaults {
		raw[k] = v
	}
	for k, v := range vars {
		if _, ok := tunableDefaults[k]; !ok {
			return fmt.Errorf("%s is not a threshold", k)
		}
		raw[k] = v
	}
	_, err := ParseTunables(raw)
	return err
}

// Profile returns the thresholds for a host: the base, plus profiles.d/<name>.conf when name
// is set, not "default" and the file exists (a missing profile silently means the base, as
// in bash). Only tunables are taken from a profile.
func (c *Config) Profile(name string) (Tunables, error) {
	if name == "" || name == "default" {
		return c.Base, nil
	}
	var vars map[string]string
	f := filepath.Join(c.Profiles, name+".conf")
	if c.yamlProfiles != nil { // vigia.yaml: its profiles only (a host naming a missing one was refused there)
		f = "vigia.yaml profiles." + name
		if vars = c.yamlProfiles[name]; vars == nil {
			return c.Base, nil
		}
	} else {
		if _, err := os.Stat(f); err != nil {
			return c.Base, nil
		}
		var err error
		if vars, err = ParseEnvFile(f); err != nil {
			return c.Base, err
		}
	}
	raw := map[string]string{}
	for k, v := range c.Base.Raw {
		raw[k] = v
	}
	for k, v := range vars {
		if _, ok := tunableDefaults[k]; !ok {
			return c.Base, fmt.Errorf("%s: %s is not a threshold a profile can set", f, k)
		}
		raw[k] = v
	}
	t, err := ParseTunables(raw)
	if err != nil {
		return c.Base, fmt.Errorf("%s: %v", f, err)
	}
	return t, nil
}

var assignRe = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)

// ParseEnvFile reads KEY=value lines: blank lines and comments are skipped, "export" is
// allowed, values may be single- or double-quoted, an unquoted value ends at " #". A line
// that is not an assignment, or a value that would need the shell (expansion, command
// substitution), is an error.
func ParseEnvFile(file string) (map[string]string, error) {
	f, err := os.Open(file) // #nosec G304 -- the operator's own config file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := assignRe.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("%s:%d: not a KEY=value line", file, n)
		}
		v, err := shellValue(m[2])
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %s: %v", file, n, m[1], err)
		}
		out[m[1]] = v
	}
	return out, sc.Err()
}

func shellValue(s string) (string, error) {
	switch {
	case strings.HasPrefix(s, "'"):
		end := strings.Index(s[1:], "'")
		if end < 0 {
			return "", fmt.Errorf("unterminated quote")
		}
		if rest := strings.TrimSpace(s[end+2:]); rest != "" && !strings.HasPrefix(rest, "#") {
			return "", fmt.Errorf("text after the closing quote")
		}
		return s[1 : end+1], nil
	case strings.HasPrefix(s, `"`):
		end := strings.Index(s[1:], `"`)
		if end < 0 {
			return "", fmt.Errorf("unterminated quote")
		}
		v := s[1 : end+1]
		if strings.ContainsAny(v, "$`\\") {
			return "", fmt.Errorf("needs shell expansion ($, ` or \\), write the literal value")
		}
		if rest := strings.TrimSpace(s[end+2:]); rest != "" && !strings.HasPrefix(rest, "#") {
			return "", fmt.Errorf("text after the closing quote")
		}
		return v, nil
	default:
		if i := strings.Index(s, " #"); i >= 0 {
			s = s[:i]
		}
		s = strings.TrimSpace(s)
		if strings.ContainsAny(s, "$`\\\"' \t;&|<>()") {
			return "", fmt.Errorf("needs the shell to evaluate; quote it or write the literal value")
		}
		return s, nil
	}
}

func hhmm(s string) (int, error) {
	h, m, ok := strings.Cut(s, ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, fmt.Errorf("bad time %q", s)
	}
	return hh*60 + mm, nil
}

// InQuietWindow reports whether t is inside [QUIET_START, QUIET_END), wrapping midnight.
// Both must be set.
func (c *Config) InQuietWindow(t time.Time) bool {
	if c.QuietFrom == "" || c.QuietTo == "" {
		return false
	}
	s, _ := hhmm(c.QuietFrom)
	e, _ := hhmm(c.QuietTo)
	now := t.Hour()*60 + t.Minute()
	if s <= e {
		return now >= s && now < e
	}
	return now >= s || now < e
}

// ParseDuration reads "30d", "24h", "90m", "3600s" or plain seconds (the ack's expiry).
func ParseDuration(s string) (int64, error) {
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "d"):
		mult, s = 86400, strings.TrimSuffix(s, "d")
	case strings.HasSuffix(s, "h"):
		mult, s = 3600, strings.TrimSuffix(s, "h")
	case strings.HasSuffix(s, "m"):
		mult, s = 60, strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "s"):
		s = strings.TrimSuffix(s, "s")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("bad duration %q (use Nd, Nh, Nm, Ns or seconds)", s)
	}
	return n * mult, nil
}
