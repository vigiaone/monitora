// Package config reads monitora's settings (3.0): every setting comes from vigia.yaml (the
// overlay vfile builds), and the environment and watch.env hold only secrets and where things
// are (VIGIA_DB, VIGIA_CONFIG, VIGIA_DIR, VIGIA_LOG, VIGIA_LISTEN). A former setting still set
// there refuses the start, naming the variable and its key, never the value. watch.env is a
// shell-style KEY=value file (it wins over the environment, as when bash sourced it); anything
// that would need a shell to evaluate is rejected, never guessed.
package config

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// EnvFile is the secrets file in monitora's directory (it wins over the environment).
const EnvFile = "watch.env"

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

// Moved lists every setting the environment or watch.env could hold before 3.0, with where it
// lives now. The variable names stay the settings' names inside monitora (vfile maps the
// file's keys onto them, Get reads them), but only vigia.yaml may set them: one of them in the
// environment or watch.env refuses the start.
var Moved = []struct{ Var, Key string }{
	{"VIGIA_LANG", "settings.lang"}, {"WATCH_LABEL", "settings.label"},
	{"VIGIA_PARALLEL", "settings.parallel"}, {"VIGIA_GC_RUNS", "settings.gc_runs"},
	{"VIGIA_LATE_MINUTES", "settings.late_minutes"},
	{"QUIET_START", "settings.quiet.from"}, {"QUIET_END", "settings.quiet.to"},
	{"SSH_TIMEOUT", "settings.timeouts.ssh"}, {"RUN_TIMEOUT", "settings.timeouts.run"},
	{"PVE_PROBE_TIMEOUT", "settings.timeouts.pve_probe"}, {"PVE_EXEC_TIMEOUT", "settings.timeouts.pve_exec"},
	{"PVE_LOCK_WAIT", "settings.timeouts.pve_lock_wait"},
	{"VIGIA_SSH_CONFIG", "settings.ssh.config"}, {"VIGIA_KNOWN_HOSTS", "settings.ssh.known_hosts"},
	{"MASTODON_URL", "settings.mastodon.url"}, {"MASTODON_TARGET", "settings.mastodon.target"},
	{"MASTODON_MAX_CHARS", "settings.mastodon.max_chars"}, {"NTFY_URL", "settings.ntfy.url"},
	{"VIGIA_CENTRAL_URL", "settings.vigia_central.url"}, {"VIGIA_CENTRAL_TOKEN_ENV", "settings.vigia_central.token_env"},
	{"VIGIA_INSTANCE_NAME", "settings.instance"},
	{"DISK_PCT", "thresholds.disk_pct"}, {"DISK_INODE_PCT", "thresholds.disk_inode_pct"},
	{"MEM_PCT", "thresholds.mem_pct"}, {"MEM_MIN_DURATION", "thresholds.mem_min_duration"},
	{"LOAD_FACTOR", "thresholds.load_factor"}, {"REACH_MIN_DURATION", "thresholds.reach_min_duration"},
	{"RENOTIFY", "thresholds.renotify"},
	{"VIGIA_BASE_URL", "panel.base_url"}, {"VIGIA_AUTH_CONFIG", "panel.sign_in.providers_file"},
	{"VIGIA_SESSIONS_FILE", "panel.sign_in.sessions_file"}, {"VIGIA_TOKENS", "panel.tokens_file"},
	{"VIGIA_TRUSTED_PROXIES", "panel.trusted_proxies"},
	// gone, not moved: their place is named instead of a key
	{"WATCH_HOSTS", "hosts in vigia.yaml"}, {"VIGIA_CHECKS", "checks in vigia.yaml"},
	{"VIGIA_SESSION_TTL", "auth.session_ttl in the providers file"},
	{"VIGIA_AUTH", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_ROLES", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_GLOBAL_ADMINS", "auth.global_admins in the providers file"},
	{"VIGIA_USERS_FILE", "users_file of the local provider in the providers file"},
	{"VIGIA_TOTP_LEVEL", "totp_level of the local provider in the providers file"},
	{"VIGIA_INSTANCE", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_OIDC_ISSUER", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_OIDC_SCOPES", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_OIDC_ROLES_CLAIM", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_OIDC_ORG_ROLES_CLAIM", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_OIDC_ROLES_ORG", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_OIDC_END_SESSION", "the providers file (panel.sign_in.providers_file)"},
	{"VIGIA_OIDC_PROMPT", "the providers file (panel.sign_in.providers_file)"},
}

var movedKey = func() map[string]string {
	m := make(map[string]string, len(Moved))
	for _, mv := range Moved {
		m[mv.Var] = mv.Key
	}
	return m
}()

// Key is where a setting is written (its vigia.yaml key), or the name itself.
func Key(name string) string {
	if k, ok := movedKey[name]; ok {
		return k
	}
	return name
}

// paths are the settings that name a file: a relative one is under DIR.
var paths = []string{"VIGIA_TOKENS", "VIGIA_SESSIONS_FILE", "VIGIA_AUTH_CONFIG", "VIGIA_SSH_CONFIG"}

// Config is everything a run needs.
type Config struct {
	Dir       string // base directory (watch.env, vigia.yaml, state.db)
	DB        string // VIGIA_DB or <dir>/state.db
	LogFile   string // VIGIA_LOG or <dir>/watch.log ("-" = stderr only)
	Lang      string // settings.lang: en (default) or pt
	Label     string // settings.label: name in the digest header and ntfy titles
	Base      Tunables
	vars      map[string]string
	QuietFrom string // settings.quiet.from HH:MM
	QuietTo   string // settings.quiet.to HH:MM

	SSHTimeout      int // settings.timeouts.ssh (s)
	RunTimeout      int // settings.timeouts.run (s)
	PVEProbeTimeout int
	PVEExecTimeout  int
	PVELockWait     int
	Parallel        int // settings.parallel: hosts swept at once
	GCRuns          int // settings.gc_runs: forget a key not seen for N runs (0 = never)
	SSHConfig       string
	KnownHosts      []string

	MastodonURL      string
	MastodonTarget   string
	MastodonToken    string // secret
	MastodonMaxChars int
	MattermostHook   string // secret
	NtfyURL          string
	NtfyTopic        string // secret: whoever knows a topic can read and post to it
	NtfyToken        string // secret
	KumaPushURL      string // VIGIA_KUMA_PUSH_URL, secret: heartbeat at the end of each run (off when empty)

	// The central platform (vigia, goweb/report): after each run the state goes there too.
	// CentralURL, CentralTokenEnv and Instance, in report.go.
	Reporting // remove this line with report.go

	Listen   string // VIGIA_LISTEN: serve's address (default :8080)
	Tokens   string // panel.tokens_file or <dir>/tokens.json: the API's tokens
	LateMins int    // settings.late_minutes: serve's health degrades when the last run is older (default 45)

	yamlProfiles map[string]map[string]string // from vigia.yaml
}

func overlayProfiles(ov *Overlay) map[string]map[string]string {
	if ov == nil || ov.Profiles == nil {
		return map[string]map[string]string{}
	}
	return ov.Profiles
}

// loads are the optional parts' settings (report.go: settings.vigia_central), read through get
// after the others are checked; an error joins the others'.
var loads []func(c *Config, get func(k, def string) string) error

// Get returns a setting as read (a secret from the environment or watch.env, any other from
// vigia.yaml), or "".
func (c *Config) Get(k string) string { return c.vars[k] }

// Overlay is what vigia.yaml sets (decision 0005): the settings, by their variable names, and
// the profiles (name → threshold variables).
type Overlay struct {
	Vars     map[string]string
	Profiles map[string]map[string]string
}

// Load reads <dir>/watch.env over the environment, with no vigia.yaml.
func Load(dir string, environ []string) (*Config, error) { return LoadWith(dir, environ, nil) }

// LoadWith reads the secrets (environment < watch.env) and vigia.yaml's overlay (nil = none)
// and validates everything. A former setting in the environment or watch.env is an error.
func LoadWith(dir string, environ []string, ov *Overlay) (*Config, error) {
	return load(dir, environ, ov, false)
}

// LoadForAlert is LoadWith for telling people the configuration was refused: it never fails,
// keeps every channel that is complete and turns off the others. Nothing else may use it.
func LoadForAlert(dir string, environ []string, ov *Overlay) *Config {
	c, _ := load(dir, environ, ov, true)
	return c
}

func load(dir string, environ []string, ov *Overlay, lenient bool) (*Config, error) {
	var errs []string
	vars := map[string]string{}
	from := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k], from[k] = v, "the environment"
		}
	}
	envFile := filepath.Join(dir, EnvFile)
	if _, err := os.Stat(envFile); err == nil && dir != "" { // dir "": validate values only
		fileVars, err := ParseEnvFile(envFile)
		if err != nil && !lenient {
			return nil, err
		}
		for k, v := range fileVars {
			vars[k], from[k] = v, EnvFile
		}
	}
	var stale []string
	for k, where := range from {
		if _, moved := movedKey[k]; moved {
			stale = append(stale, fmt.Sprintf("%s is set in %s: since 3.0 it is %s (the environment and watch.env hold only secrets)", k, where, Key(k)))
			delete(vars, k)
		}
	}
	sort.Strings(stale)
	errs = append(errs, stale...)
	if ov != nil {
		for k, v := range ov.Vars {
			vars[k] = v
		}
	}
	for _, k := range paths {
		if v := vars[k]; v != "" && dir != "" && !filepath.IsAbs(v) {
			vars[k] = filepath.Join(dir, v)
		}
	}
	home, _ := os.UserHomeDir()
	get := func(k, def string) string {
		if v, ok := vars[k]; ok && v != "" {
			return v
		}
		return def
	}
	var known []string
	for _, f := range strings.Fields(get("VIGIA_KNOWN_HOSTS", filepath.Join(home, ".ssh", "known_hosts"))) {
		if dir != "" && !filepath.IsAbs(f) {
			f = filepath.Join(dir, f)
		}
		known = append(known, f)
	}
	c := &Config{
		Dir:            dir,
		yamlProfiles:   overlayProfiles(ov),
		vars:           vars,
		DB:             get("VIGIA_DB", filepath.Join(dir, "state.db")),
		LogFile:        get("VIGIA_LOG", filepath.Join(dir, "watch.log")),
		Lang:           get("VIGIA_LANG", "en"),
		Label:          get("WATCH_LABEL", "monitora"),
		QuietFrom:      get("QUIET_START", ""),
		QuietTo:        get("QUIET_END", ""),
		SSHConfig:      get("VIGIA_SSH_CONFIG", filepath.Join(home, ".ssh", "config")),
		KnownHosts:     known,
		MastodonURL:    get("MASTODON_URL", ""),
		MastodonTarget: get("MASTODON_TARGET", ""),
		MastodonToken:  get("MASTODON_TOKEN", ""),
		MattermostHook: get("MATTERMOST_WEBHOOK", ""),
		NtfyURL:        get("NTFY_URL", ""),
		NtfyTopic:      get("NTFY_TOPIC", ""),
		NtfyToken:      get("NTFY_TOKEN", ""),
		KumaPushURL:    get("VIGIA_KUMA_PUSH_URL", ""),
		Listen:         get("VIGIA_LISTEN", ":8080"),
		Tokens:         get("VIGIA_TOKENS", filepath.Join(dir, "tokens.json")),
	}
	intVar := func(k, def string, min int) int {
		n, err := strconv.Atoi(get(k, def))
		if err != nil || n < min {
			errs = append(errs, fmt.Sprintf("%s must be an integer >= %d", Key(k), min))
			n, _ = strconv.Atoi(def)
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
		errs = append(errs, "settings.lang must be en or pt")
		c.Lang = "en"
	}
	for _, q := range []struct {
		k string
		v *string
	}{{"QUIET_START", &c.QuietFrom}, {"QUIET_END", &c.QuietTo}} {
		if *q.v != "" {
			if _, err := hhmm(*q.v); err != nil {
				errs = append(errs, Key(q.k)+" must be HH:MM")
				*q.v = ""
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
		base, _ = ParseTunables(tunableDefaults)
	}
	c.Base = base
	if c.MastodonToken != "" && (c.MastodonURL == "" || c.MastodonTarget == "") {
		errs = append(errs, "MASTODON_TOKEN needs settings.mastodon.url and settings.mastodon.target")
		c.MastodonToken = ""
	}
	if c.NtfyTopic != "" && !strings.HasPrefix(c.NtfyURL, "https://") {
		errs = append(errs, "NTFY_TOPIC needs settings.ntfy.url (https://)")
		c.NtfyTopic = ""
	}
	if c.MattermostHook != "" && !strings.HasPrefix(c.MattermostHook, "https://") {
		errs = append(errs, "MATTERMOST_WEBHOOK must be https://")
		c.MattermostHook = ""
	}
	if get("VIGIA_BASE_URL", "") != "" && get("VIGIA_AUTH_CONFIG", "") == "" {
		errs = append(errs, "panel.base_url needs panel.sign_in.providers_file (goweb's providers file)")
	}
	for _, load := range loads {
		if err := load(c, get); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		if lenient {
			return c, nil
		}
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
	for _, x := range extraThresholds { // registered by checks (decision 0011)
		v, ok := raw[x.Var]
		if !ok {
			v = x.Default
			if t.Raw != nil {
				t.Raw[x.Var] = v
			}
		}
		if x.check(v) != nil {
			bad = append(bad, x.Var)
		}
	}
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

// Profile returns the thresholds for a host: the base, plus vigia.yaml's profiles.<name> when
// name is set and not "default" (a host naming a missing profile was refused by vfile; here a
// missing one silently means the base, as in bash). Only tunables are taken from a profile.
func (c *Config) Profile(name string) (Tunables, error) {
	if name == "" || name == "default" {
		return c.Base, nil
	}
	f := "vigia.yaml profiles." + name
	vars := c.yamlProfiles[name]
	if vars == nil {
		return c.Base, nil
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
