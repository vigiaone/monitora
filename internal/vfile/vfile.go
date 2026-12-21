// Package vfile reads vigia.yaml (decision 0005): the settings, thresholds, profiles, hosts,
// checks and permanent acks in one file that a pipeline writes. Secrets and paths are not in
// it: they stay in watch.env or the environment, and the file refuses any key it does not know.
// Each setting stands for one watch.env variable and goes through the same checks.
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

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
)

// Name is the file's default name in monitora's directory; VIGIA_CONFIG names another.
const Name = "vigia.yaml"

// LastGoodName is the copy of the last accepted file, next to it.
const LastGoodName = ".vigia.yaml.lastgood"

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
	return out
}

// Settings are the global ones. Each stands for the variable named in its comment.
type Settings struct {
	Lang        *string `yaml:"lang,omitempty"`         // VIGIA_LANG
	Label       *string `yaml:"label,omitempty"`        // WATCH_LABEL
	Parallel    *string `yaml:"parallel,omitempty"`     // VIGIA_PARALLEL
	GCRuns      *string `yaml:"gc_runs,omitempty"`      // VIGIA_GC_RUNS
	LateMinutes *string `yaml:"late_minutes,omitempty"` // VIGIA_LATE_MINUTES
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
	// The channels (Mastodon URL, target and token, ntfy, Mattermost) stay in watch.env, next
	// to their tokens: a refused file with no good copy must still be able to alert from
	// watch.env alone (rule 13).
	Mastodon *struct {
		MaxChars *string `yaml:"max_chars,omitempty"` // MASTODON_MAX_CHARS
	} `yaml:"mastodon,omitempty"`
	// The central platform, as the family's other apps: the token only by variable name.
	VigiaCentral *struct {
		URL      *string `yaml:"url,omitempty"`       // VIGIA_CENTRAL_URL
		TokenEnv *string `yaml:"token_env,omitempty"` // VIGIA_CENTRAL_TOKEN_ENV
	} `yaml:"vigia_central,omitempty"`
	Instance *string `yaml:"instance,omitempty"` // VIGIA_INSTANCE_NAME
}

func (s Settings) vars() map[string]string {
	out := map[string]string{}
	set := func(k string, v *string) {
		if v != nil {
			out[k] = *v
		}
	}
	set("VIGIA_LANG", s.Lang)
	set("WATCH_LABEL", s.Label)
	set("VIGIA_PARALLEL", s.Parallel)
	set("VIGIA_GC_RUNS", s.GCRuns)
	set("VIGIA_LATE_MINUTES", s.LateMinutes)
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
	if m := s.Mastodon; m != nil {
		set("MASTODON_MAX_CHARS", m.MaxChars)
	}
	if v := s.VigiaCentral; v != nil {
		set("VIGIA_CENTRAL_URL", v.URL)
		set("VIGIA_CENTRAL_TOKEN_ENV", v.TokenEnv)
	}
	set("VIGIA_INSTANCE_NAME", s.Instance)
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
	Thresholds Thresholds            `yaml:"thresholds,omitempty"`
	Profiles   map[string]Thresholds `yaml:"profiles,omitempty"`
	Hosts      []Host                `yaml:"hosts"`
	Checks     []checks.Spec         `yaml:"checks,omitempty"`
	Acks       []Ack                 `yaml:"acks,omitempty"`
}

// File is an accepted vigia.yaml.
type File struct {
	Path   string
	Digest string // first 16 hex characters of the body's SHA-256
	// FromLastGood: the file was refused (Err says why) and this is the last accepted copy.
	FromLastGood bool
	Err          error

	overlay *config.Overlay
	Hosts   []inventory.Host
	Specs   []checks.Spec
	Acks    []state.Ack // Created = "vigia.yaml"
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

// Path returns where vigia.yaml is: VIGIA_CONFIG (watch.env over the environment, as every
// other setting) or <dir>/vigia.yaml.
func Path(dir string, environ []string) string {
	p := ""
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "VIGIA_CONFIG" {
			p = v
		}
	}
	if vars, err := config.ParseEnvFile(filepath.Join(dir, "watch.env")); err == nil && vars["VIGIA_CONFIG"] != "" {
		p = vars["VIGIA_CONFIG"]
	}
	if p == "" {
		p = filepath.Join(dir, Name)
	}
	return p
}

// Load reads and validates the file at path. It returns nil, nil when there is no file (monitora
// then reads hosts.list, profiles.d/ and checks.toml). Nothing falls back here: the caller
// decides (LastGood), because only it can tell whether the settings also pass with watch.env.
func Load(path string) (*File, error) {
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

// Overlay is what the file sets over watch.env; nil for no file.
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
	}{{"settings", len(d.Settings.vars()) > 0}, {"thresholds", len(d.Thresholds.vars()) > 0},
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
	keys := append([]struct{ Var, Key string }(nil), fileKeys...)
	sort.Slice(keys, func(i, j int) bool { return len(keys[i].Var) > len(keys[j].Var) })
	for _, fk := range keys {
		pairs = append(pairs, fk.Var, fk.Key)
	}
	return strings.NewReplacer(pairs...).Replace(msg)
}
