// Package vfile reads monitora.yaml (vigia.yaml before 4.0; decisions 0005, 0012): the
// settings, thresholds, profiles, hosts, checks, permanent acks and serve's panel in one file
// that a pipeline writes. Since 3.0 it is the only place for a setting: secrets stay in
// worker.env or the environment (with where things are: MONITORA_DB, MONITORA_CONFIG,
// MONITORA_DIR, MONITORA_LOG, MONITORA_LISTEN), and the file refuses any key it does not know.
// Each setting stands for one variable name and goes through config's checks.
//
// monitora must keep watching when someone commits a broken file, so the last accepted body is
// kept next to it (a file, not the database: the database may be what is down). A refused file
// runs on that copy and says so.
package vfile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gitlab.gutocarvalho.net/open/base/goweb/confkit"
	"go.yaml.in/yaml/v4"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
)

// Name is the file's default name in monitora's directory; MONITORA_CONFIG names another
// path (the file keeps this name: decision 0012).
const Name = "monitora.yaml"

// OldName is Name before 4.0: a file by that name is refused, naming the rename.
const OldName = "vigia.yaml"

// LastGoodName is the copy of the last accepted file, next to it.
const LastGoodName = "." + Name + ".lastgood"

// Thresholds are the per-host limits (the base under `thresholds`, or a profile). Values are
// kept as written: alert messages print them verbatim.
type Thresholds struct {
	DiskPct          *string `yaml:"disk_pct,omitempty"`
	DiskInodePct     *string `yaml:"disk_inode_pct,omitempty"`
	MemPct           *string `yaml:"mem_pct,omitempty"`
	MemMinDuration   *string `yaml:"mem_min_duration,omitempty"`
	LoadFactor       *string `yaml:"load_factor,omitempty"`
	ReachMinDuration *string `yaml:"reach_min_duration,omitempty"`
	Renotify         *string `yaml:"renotify,omitempty"`
	// Registered are the thresholds checks bring with them (decision 0011), by key; a key no
	// check registered is refused by config.ValidateThresholds.
	Registered map[string]string `yaml:",inline"`
}

func (t Thresholds) vars() map[string]string {
	out := map[string]string{}
	for k, v := range map[string]*string{
		"DISK_PCT": t.DiskPct, "DISK_INODE_PCT": t.DiskInodePct, "MEM_PCT": t.MemPct,
		"MEM_MIN_DURATION": t.MemMinDuration, "LOAD_FACTOR": t.LoadFactor,
		"REACH_MIN_DURATION": t.ReachMinDuration, "RENOTIFY": t.Renotify,
	} {
		if v != nil {
			out[k] = *v
		}
	}
	for k, v := range t.Registered {
		if name, ok := config.ThresholdVar(k); ok {
			out[name] = v
		} else {
			out[k] = v // "<key> is not a threshold"
		}
	}
	return out
}

// Settings are the global ones. Each stands for the variable named in its comment (the name
// monitora uses inside; since 3.0 only this file may set it).
type Settings struct {
	Lang        *string `yaml:"lang,omitempty"`         // MONITORA_LANG
	Label       *string `yaml:"label,omitempty"`        // WATCH_LABEL
	Parallel    *string `yaml:"parallel,omitempty"`     // MONITORA_PARALLEL
	GCRuns      *string `yaml:"gc_runs,omitempty"`      // MONITORA_GC_RUNS
	LateMinutes *string `yaml:"late_minutes,omitempty"` // MONITORA_LATE_MINUTES
	Quiet       *struct {
		From *string `yaml:"from,omitempty"` // QUIET_START
		To   *string `yaml:"to,omitempty"`   // QUIET_END
	} `yaml:"quiet,omitempty"`
	Timeouts *struct {
		SSH         *string `yaml:"ssh,omitempty"`           // SSH_TIMEOUT
		Run         *string `yaml:"run,omitempty"`           // RUN_TIMEOUT
		PVEProbe    *string `yaml:"pve_probe,omitempty"`     // PVE_PROBE_TIMEOUT
		PVEExec     *string `yaml:"pve_exec,omitempty"`      // PVE_EXEC_TIMEOUT
		PVELockWait *string `yaml:"pve_lock_wait,omitempty"` // PVE_LOCK_WAIT
	} `yaml:"timeouts,omitempty"`
	SSH *struct {
		Config     *string `yaml:"config,omitempty"`      // MONITORA_SSH_CONFIG (relative: under DIR)
		KnownHosts *string `yaml:"known_hosts,omitempty"` // MONITORA_KNOWN_HOSTS, space-separated
	} `yaml:"ssh,omitempty"`
	// The channels' addresses; their secrets (MONITORA_MASTODON_TOKEN, MONITORA_NTFY_TOPIC, MONITORA_NTFY_TOKEN,
	// MONITORA_MATTERMOST_WEBHOOK) stay in worker.env. A refused file with no good copy still lends these
	// keys to the alert that says so (Channels, rule 13).
	Mastodon *struct {
		URL      *string `yaml:"url,omitempty"`       // MASTODON_URL
		Target   *string `yaml:"target,omitempty"`    // MASTODON_TARGET
		MaxChars *string `yaml:"max_chars,omitempty"` // MASTODON_MAX_CHARS
	} `yaml:"mastodon,omitempty"`
	Ntfy *struct {
		URL *string `yaml:"url,omitempty"` // NTFY_URL
	} `yaml:"ntfy,omitempty"`
	// The central platform, as the family's other apps: vigia_central and instance, in
	// report.go.
	ReportSettings `yaml:",inline"` // remove this line with report.go
}

// Panel is what `monitora serve` reads: the API's tokens and the panel. The sign-in is goweb's
// providers file (named here, never inlined: its provider ids name people's sessions), and its
// secrets stay in the environment under the names the providers file gives.
type Panel struct {
	BaseURL        *string `yaml:"base_url,omitempty"`        // MONITORA_BASE_URL: the panel is off without it
	TokensFile     *string `yaml:"tokens_file,omitempty"`     // MONITORA_TOKENS (relative: under DIR)
	TrustedProxies *string `yaml:"trusted_proxies,omitempty"` // MONITORA_TRUSTED_PROXIES: whose X-Forwarded-For to believe
	SignIn         *struct {
		ProvidersFile *string `yaml:"providers_file,omitempty"` // MONITORA_AUTH_CONFIG (relative: under DIR)
		SessionsFile  *string `yaml:"sessions_file,omitempty"`  // MONITORA_SESSIONS_FILE (default: beside the tokens)
	} `yaml:"sign_in,omitempty"`
	Metrics *struct {
		Listen *string `yaml:"listen,omitempty"` // MONITORA_METRICS_LISTEN: serve's /metrics (goweb metrics)
	} `yaml:"metrics,omitempty"`
	Updates *struct {
		Check *string `yaml:"check,omitempty"` // MONITORA_UPDATES_CHECK: the panel's daily lookup of new versions (goweb release)
	} `yaml:"updates,omitempty"`
	Feedback *struct {
		Show *string `yaml:"show,omitempty"` // MONITORA_FEEDBACK_SHOW: the links to report a problem or ask for a feature (goweb feedback)
		URL  *string `yaml:"url,omitempty"`  // MONITORA_FEEDBACK_URL: another Relata
	} `yaml:"feedback,omitempty"`
}

func (p Panel) vars(set func(k string, v *string)) {
	set("MONITORA_BASE_URL", p.BaseURL)
	set("MONITORA_TOKENS", p.TokensFile)
	set("MONITORA_TRUSTED_PROXIES", p.TrustedProxies)
	if s := p.SignIn; s != nil {
		set("MONITORA_AUTH_CONFIG", s.ProvidersFile)
		set("MONITORA_SESSIONS_FILE", s.SessionsFile)
	}
	if m := p.Metrics; m != nil {
		set("MONITORA_METRICS_LISTEN", m.Listen)
	}
	if u := p.Updates; u != nil {
		set("MONITORA_UPDATES_CHECK", u.Check)
	}
	if f := p.Feedback; f != nil {
		set("MONITORA_FEEDBACK_SHOW", f.Show)
		set("MONITORA_FEEDBACK_URL", f.URL)
	}
}

// settingVars are the optional parts' settings (report.go: vigia_central, instance), as
// variables, after the others.
var settingVars []func(s Settings, set func(k string, v *string))

func (s Settings) vars() map[string]string {
	out := map[string]string{}
	set := func(k string, v *string) {
		if v != nil {
			out[k] = *v
		}
	}
	set("MONITORA_LANG", s.Lang)
	set("WATCH_LABEL", s.Label)
	set("MONITORA_PARALLEL", s.Parallel)
	set("MONITORA_GC_RUNS", s.GCRuns)
	set("MONITORA_LATE_MINUTES", s.LateMinutes)
	if q := s.Quiet; q != nil {
		set("QUIET_START", q.From)
		set("QUIET_END", q.To)
	}
	if t := s.Timeouts; t != nil {
		set("SSH_TIMEOUT", t.SSH)
		set("RUN_TIMEOUT", t.Run)
		set("PVE_PROBE_TIMEOUT", t.PVEProbe)
		set("PVE_EXEC_TIMEOUT", t.PVEExec)
		set("PVE_LOCK_WAIT", t.PVELockWait)
	}
	if x := s.SSH; x != nil {
		set("MONITORA_SSH_CONFIG", x.Config)
		set("MONITORA_KNOWN_HOSTS", x.KnownHosts)
	}
	if m := s.Mastodon; m != nil {
		set("MASTODON_URL", m.URL)
		set("MASTODON_TARGET", m.Target)
		set("MASTODON_MAX_CHARS", m.MaxChars)
	}
	if n := s.Ntfy; n != nil {
		set("NTFY_URL", n.URL)
	}
	for _, f := range settingVars {
		f(s, set)
	}
	return out
}

// Host is one inventory entry.
type Host struct {
	Alias   string `yaml:"alias"`             // local, an ssh alias, lxc:<node>:<vmid>, vm:<node>:<vmid>
	Label   string `yaml:"label,omitempty"`   // as alerts name it (default: the alias)
	Profile string `yaml:"profile,omitempty"` // a key of profiles (default: the thresholds)
}

// Ack is a permanent ack kept in the file: read-only for the CLI and the API.
type Ack struct {
	Host    string `yaml:"host"`
	Check   string `yaml:"check"`
	Subject string `yaml:"subject"`
	Mode    string `yaml:"mode,omitempty"` // mute (default), daily, weekly, hourly or seconds
	Note    string `yaml:"note,omitempty"` // why, for the people reading the file
}

// doc is the file as written.
type doc struct {
	Settings   Settings              `yaml:"settings,omitempty"`
	Panel      Panel                 `yaml:"panel,omitempty"`
	Thresholds Thresholds            `yaml:"thresholds,omitempty"`
	Profiles   map[string]Thresholds `yaml:"profiles,omitempty"`
	Hosts      []Host                `yaml:"hosts"`
	Checks     []checks.Spec         `yaml:"checks,omitempty"`
	Acks       []Ack                 `yaml:"acks,omitempty"`
}

// File is an accepted monitora.yaml.
type File struct {
	Path   string
	Digest string // first 16 hex characters of the body's SHA-256
	// FromLastGood: the file was refused (Err says why) and this is the last accepted copy.
	FromLastGood bool
	Err          error

	overlay *config.Overlay
	Hosts   []inventory.Host
	Specs   []checks.Spec
	Acks    []state.Ack // Created = "monitora.yaml"
	Sets    []string    // the sections the file sets, for the API

	body []byte
}

var (
	reAlias   = regexp.MustCompile(`^(?:local|[A-Za-z0-9][A-Za-z0-9._-]{0,62}|(?:lxc|vm):[A-Za-z0-9][A-Za-z0-9._-]{0,62}:[0-9]{1,9})$`)
	reLabel   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	reCheck   = regexp.MustCompile(`^[A-Za-z0-9@._:+-]{1,64}$`) // checks.Spec's name rule
	reProfile = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	reSubject = regexp.MustCompile(`^[^\x00-\x1f\x7f]{1,200}$`)
)

// Path returns where monitora.yaml is: MONITORA_CONFIG (worker.env over the environment, as
// every other variable), else <dir>/config/monitora.yaml when there is one (the host layout,
// go-app-template decision 0004: ~/monitora/config/monitora.yaml), else <dir>/monitora.yaml.
func Path(dir string, environ []string) string {
	return path(dir, environ, "MONITORA_CONFIG", config.EnvFile, Name)
}

// AlertPath is Path that also follows 3.x's names (VIGIA_CONFIG, watch.env, vigia.yaml) when
// 4.0's are not there: only for the alert that says the configuration was refused (rule 13),
// so a half-done rename still reaches people on the channels the old file names.
func AlertPath(dir string, environ []string) string {
	if p := Path(dir, environ); exists(p) {
		return p
	}
	return path(dir, environ, "VIGIA_CONFIG", config.OldEnvFile, OldName)
}

func path(dir string, environ []string, name, envFile, file string) string {
	p := ""
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			p = v
		}
	}
	if vars, err := config.ParseEnvFile(filepath.Join(dir, envFile)); err == nil && vars[name] != "" {
		p = vars[name]
	}
	if p == "" {
		p = filepath.Join(dir, file)
		if c := filepath.Join(dir, ConfigDir, file); exists(c) {
			p = c
		}
	}
	return p
}

// ConfigDir is the settings folder in DIR (the host layout): Path looks there first.
const ConfigDir = "config"

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// Load reads and validates the file at path. It returns nil, nil when there is no file (3.0
// refuses to start then: the caller says so). Nothing falls back here: the caller decides
// (LastGood), because only it can tell whether the settings also pass with worker.env.
func Load(path string) (*File, error) {
	if filepath.Base(path) == OldName {
		return nil, fmt.Errorf("%s: %s is no longer read since 4.0: rename it to %s (and MONITORA_CONFIG with it)", path, OldName, Name)
	}
	body, err := confkit.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	f, err := Parse(body)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	f.Path, f.body = path, body
	return f, nil
}

// LastGood reads the last accepted copy kept next to path, marked FromLastGood with refused as
// the reason. It fails when there is no copy or it no longer passes.
func LastGood(path string, refused error) (*File, error) {
	body, err := confkit.Read(filepath.Join(filepath.Dir(path), LastGoodName))
	if err != nil {
		return nil, refused
	}
	f, err := Parse(body)
	if err != nil {
		return nil, refused
	}
	f.Path, f.FromLastGood, f.Err = path, true, refused
	return f, nil
}

// Channels reads only what the alert about a refused configuration needs (rule 13): the
// channels' addresses, the language and the label, from the last good copy, else from the file
// at path, leniently (anything else in it is ignored, and a value is only used if config takes
// it). nil when neither can be read. Only that alert uses it.
func Channels(path string) *config.Overlay {
	var y struct {
		Settings struct {
			Lang     *string `yaml:"lang"`
			Label    *string `yaml:"label"`
			Mastodon struct {
				URL    *string `yaml:"url"`
				Target *string `yaml:"target"`
			} `yaml:"mastodon"`
			Ntfy struct {
				URL *string `yaml:"url"`
			} `yaml:"ntfy"`
		} `yaml:"settings"`
	}
	for _, p := range []string{filepath.Join(filepath.Dir(path), LastGoodName), path} {
		body, err := confkit.Read(p)
		if err != nil || yaml.Unmarshal(body, &y) != nil {
			continue
		}
		vars := map[string]string{}
		for k, v := range map[string]*string{"MONITORA_LANG": y.Settings.Lang, "WATCH_LABEL": y.Settings.Label,
			"MASTODON_URL": y.Settings.Mastodon.URL, "MASTODON_TARGET": y.Settings.Mastodon.Target, "NTFY_URL": y.Settings.Ntfy.URL} {
			if v != nil {
				vars[k] = *v
			}
		}
		return &config.Overlay{Vars: vars}
	}
	return nil
}

// Overlay is the file's settings and profiles; nil for no file.
func (f *File) Overlay() *config.Overlay {
	if f == nil {
		return nil
	}
	return f.overlay
}

// AckMap is the file's acks by key (nil for no file).
func (f *File) AckMap() map[string]state.Ack {
	if f == nil {
		return nil
	}
	m := make(map[string]state.Ack, len(f.Acks))
	for _, a := range f.Acks {
		m[a.Key] = a
	}
	return m
}

// Keep saves an accepted file as the last good copy (the runner does, once the whole config
// passed; the read-only API never writes). A copy is never saved over by itself.
func (f *File) Keep() {
	if f == nil || f.FromLastGood || f.body == nil {
		return
	}
	path := filepath.Join(filepath.Dir(f.Path), LastGoodName)
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, f.body) { // #nosec G304 -- next to the operator's config
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, f.body, 0o600); err != nil {
		return // a read-only directory: nothing to keep, the file itself is fine
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

// Parse decodes and validates a body. Errors name the key, never echo a value.
func Parse(body []byte) (*File, error) {
	var d doc
	if err := confkit.Decode(body, &d); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	f := &File{Digest: hex.EncodeToString(sum[:])[:16]}
	var errs []string
	bad := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }

	ov := &config.Overlay{Vars: d.Settings.vars(), Profiles: map[string]map[string]string{}}
	panelVars := map[string]string{}
	d.Panel.vars(func(k string, v *string) {
		if v != nil {
			panelVars[k] = *v
		}
	})
	for k, v := range panelVars {
		ov.Vars[k] = v
	}
	for k, v := range d.Thresholds.vars() {
		ov.Vars[k] = v
	}
	if err := config.ValidateThresholds(d.Thresholds.vars()); err != nil {
		bad("thresholds: %v", err)
	}
	for name, t := range d.Profiles {
		if !reProfile.MatchString(name) || name == "default" {
			bad("profiles: bad name (letters, digits, ._-; not \"default\")")
			continue
		}
		if err := config.ValidateThresholds(t.vars()); err != nil {
			bad("profiles.%s: %v", name, err)
		}
		ov.Profiles[name] = t.vars()
	}
	f.overlay = ov

	seen := map[string]bool{}
	for i, h := range d.Hosts {
		where := fmt.Sprintf("hosts[%d]", i)
		if !reAlias.MatchString(h.Alias) {
			bad("%s.alias: local, an ssh alias, lxc:<node>:<vmid> or vm:<node>:<vmid>", where)
			continue
		}
		if seen[h.Alias] {
			bad("%s.alias: listed twice", where)
		}
		seen[h.Alias] = true
		label := h.Label
		if label == "" {
			label = h.Alias // already checked
		} else if !reLabel.MatchString(label) {
			bad("%s.label: letters, digits, ._-", where)
		}
		if h.Profile != "" && h.Profile != "default" {
			if _, ok := d.Profiles[h.Profile]; !ok {
				bad("%s.profile: no such profile", where)
			}
		}
		if h.Alias == "local" && h.Label == "" {
			label = inventory.ShortHostname()
		}
		f.Hosts = append(f.Hosts, inventory.Host{Alias: h.Alias, Label: label, Profile: h.Profile, Line: i + 1})
	}
	if _, err := checks.FromSpecs("checks", d.Checks); err != nil {
		bad("%v", err)
	}
	f.Specs = d.Checks

	acked := map[string]bool{}
	for i, a := range d.Acks {
		where := fmt.Sprintf("acks[%d]", i)
		if !(reLabel.MatchString(a.Host) || reAlias.MatchString(a.Host)) || !reCheck.MatchString(a.Check) || !reSubject.MatchString(a.Subject) {
			bad("%s: host, check and subject are required", where)
			continue
		}
		mode := a.Mode
		if mode == "" {
			mode = "mute"
		}
		rn, ok := state.ParseMode(mode)
		if !ok {
			bad("%s.mode: mute, daily, weekly, hourly or seconds", where)
			continue
		}
		key := state.Key(a.Host, a.Check, a.Subject)
		if acked[key] {
			bad("%s: listed twice", where)
		}
		acked[key] = true
		f.Acks = append(f.Acks, state.Ack{Key: key, Renotify: rn, Label: a.Host, Check: a.Check, Subject: a.Subject, Created: Name})
	}
	for _, s := range []struct {
		name string
		set  bool
	}{{"settings", len(d.Settings.vars()) > 0}, {"panel", len(panelVars) > 0}, {"thresholds", len(d.Thresholds.vars()) > 0},
		{"profiles", len(d.Profiles) > 0}, {"hosts", len(d.Hosts) > 0}, {"checks", len(d.Checks) > 0}, {"acks", len(d.Acks) > 0}} {
		if s.set {
			f.Sets = append(f.Sets, s.name)
		}
	}
	if len(d.Hosts) == 0 {
		bad("hosts: at least one")
	}
	if len(errs) > 0 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	// the settings themselves: through config's checks, on the file's values alone
	if _, err := config.LoadWith("", nil, ov); err != nil {
		return nil, fmt.Errorf("settings: %s", fileNames(err.Error()))
	}
	return f, nil
}

// fileNames rewrites variable names in config's errors as the file's keys.
func fileNames(msg string) string {
	pairs := []string{"config: ", ""}
	// longest first, so MASTODON_MAX_CHARS is not caught by a shorter name
	keys := append([]struct{ Var, Key string }(nil), config.Moved...)
	sort.Slice(keys, func(i, j int) bool { return len(keys[i].Var) > len(keys[j].Var) })
	for _, fk := range keys {
		pairs = append(pairs, fk.Var, fk.Key)
	}
	return strings.NewReplacer(pairs...).Replace(msg)
}
