package vfile

import (
	"fmt"
	"sort"

	"go.yaml.in/yaml/v3"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
)

// fileKeys maps each watch.env variable the file can hold to its key. Variables not listed
// (secrets, paths, the listen address) stay in watch.env.
var fileKeys = []struct{ Var, Key string }{
	{"VIGIA_LANG", "settings.lang"}, {"WATCH_LABEL", "settings.label"},
	{"VIGIA_PARALLEL", "settings.parallel"}, {"VIGIA_GC_RUNS", "settings.gc_runs"},
	{"VIGIA_LATE_MINUTES", "settings.late_minutes"},
	{"QUIET_START", "settings.quiet.from"}, {"QUIET_END", "settings.quiet.to"},
	{"SSH_TIMEOUT", "settings.timeouts.ssh"}, {"RUN_TIMEOUT", "settings.timeouts.run"},
	{"PVE_PROBE_TIMEOUT", "settings.timeouts.pve_probe"}, {"PVE_EXEC_TIMEOUT", "settings.timeouts.pve_exec"},
	{"PVE_LOCK_WAIT", "settings.timeouts.pve_lock_wait"},
	{"MASTODON_MAX_CHARS", "settings.mastodon.max_chars"},
	{"DISK_PCT", "thresholds.disk_pct"}, {"DISK_INODE_PCT", "thresholds.disk_inode_pct"},
	{"MEM_PCT", "thresholds.mem_pct"}, {"MEM_MIN_DURATION", "thresholds.mem_min_duration"},
	{"LOAD_FACTOR", "thresholds.load_factor"}, {"REACH_MIN_DURATION", "thresholds.reach_min_duration"},
	{"RENOTIFY", "thresholds.renotify"},
}

func setThreshold(t *Thresholds, k, v string) bool {
	p := &v
	switch k {
	case "DISK_PCT":
		t.DiskPct = p
	case "DISK_INODE_PCT":
		t.DiskInodePct = p
	case "MEM_PCT":
		t.MemPct = p
	case "MEM_MIN_DURATION":
		t.MemMinDuration = p
	case "LOAD_FACTOR":
		t.LoadFactor = p
	case "REACH_MIN_DURATION":
		t.ReachMinDuration = p
	case "RENOTIFY":
		t.Renotify = p
	default:
		return false
	}
	return true
}

func setSetting(s *Settings, k, v string) bool {
	p := &v
	switch k {
	case "VIGIA_LANG":
		s.Lang = p
	case "WATCH_LABEL":
		s.Label = p
	case "VIGIA_PARALLEL":
		s.Parallel = p
	case "VIGIA_GC_RUNS":
		s.GCRuns = p
	case "VIGIA_LATE_MINUTES":
		s.LateMinutes = p
	case "QUIET_START", "QUIET_END":
		if s.Quiet == nil {
			s.Quiet = &struct {
				From *string `yaml:"from,omitempty"`
				To   *string `yaml:"to,omitempty"`
			}{}
		}
		if k == "QUIET_START" {
			s.Quiet.From = p
		} else {
			s.Quiet.To = p
		}
	case "SSH_TIMEOUT", "RUN_TIMEOUT", "PVE_PROBE_TIMEOUT", "PVE_EXEC_TIMEOUT", "PVE_LOCK_WAIT":
		if s.Timeouts == nil {
			s.Timeouts = &struct {
				SSH         *string `yaml:"ssh,omitempty"`
				Run         *string `yaml:"run,omitempty"`
				PVEProbe    *string `yaml:"pve_probe,omitempty"`
				PVEExec     *string `yaml:"pve_exec,omitempty"`
				PVELockWait *string `yaml:"pve_lock_wait,omitempty"`
			}{}
		}
		switch k {
		case "SSH_TIMEOUT":
			s.Timeouts.SSH = p
		case "RUN_TIMEOUT":
			s.Timeouts.Run = p
		case "PVE_PROBE_TIMEOUT":
			s.Timeouts.PVEProbe = p
		case "PVE_EXEC_TIMEOUT":
			s.Timeouts.PVEExec = p
		default:
			s.Timeouts.PVELockWait = p
		}
	case "MASTODON_MAX_CHARS":
		s.Mastodon = &struct {
			MaxChars *string `yaml:"max_chars,omitempty"`
		}{MaxChars: p}
	default:
		return false
	}
	return true
}

// Old is what monitora read before vigia.yaml: watch.env's own variables (not the process
// environment), the inventory, the profile files that exist, and checks.toml.
type Old struct {
	EnvFile  map[string]string
	Hosts    []inventory.Host
	Profiles map[string]map[string]string // name → variables, files that exist
	Checks   []checks.Spec
	Local    string // the runner's short host name
}

// Convert writes the vigia.yaml that makes monitora read Old the same way: the same labels (so the
// same state keys), thresholds and checks. moved lists the watch.env variables now in the file
// (remove them from watch.env, which would otherwise be overridden anyway); notes say what
// changed form. A label the file cannot hold is an error, never renamed: renaming would start
// every key of that host over.
func Convert(o Old) (body []byte, moved, notes []string, err error) {
	var d doc
	for _, fk := range fileKeys {
		v, ok := o.EnvFile[fk.Var]
		if !ok || v == "" {
			continue
		}
		if setSetting(&d.Settings, fk.Var, v) || setThreshold(&d.Thresholds, fk.Var, v) {
			moved = append(moved, fk.Var)
		}
	}
	used := map[string]bool{}
	for _, h := range o.Hosts {
		if !reAlias.MatchString(h.Alias) {
			return nil, nil, nil, fmt.Errorf("hosts.list line %d: alias %q cannot go into vigia.yaml", h.Line, h.Alias)
		}
		if h.Label != h.Alias && !reLabel.MatchString(h.Label) {
			return nil, nil, nil, fmt.Errorf("hosts.list line %d: label %q cannot go into vigia.yaml (fix hosts.list first; renaming starts that host's states over)", h.Line, h.Label)
		}
		y := Host{Alias: h.Alias}
		// local's default label is the host name of whoever reads the file, and serve runs in
		// a container with another one: always write it, so run and serve agree
		if h.Label != h.Alias || h.Alias == "local" {
			y.Label = h.Label
		}
		switch _, ok := o.Profiles[h.Profile]; {
		case h.Profile == "" || h.Profile == "default":
		case !ok:
			notes = append(notes, fmt.Sprintf("hosts.list line %d: profile %q has no file (it meant the base thresholds): left out", h.Line, h.Profile))
		default:
			y.Profile = h.Profile
			used[h.Profile] = true
		}
		d.Hosts = append(d.Hosts, y)
	}
	names := make([]string, 0, len(o.Profiles))
	for n := range o.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !used[n] {
			notes = append(notes, fmt.Sprintf("profiles.d/%s.conf: no host uses it: left out", n))
			continue
		}
		if !reProfile.MatchString(n) || n == "default" {
			return nil, nil, nil, fmt.Errorf("profiles.d/%s.conf: the name cannot go into vigia.yaml", n)
		}
		var t Thresholds
		for k, v := range o.Profiles[n] {
			if !setThreshold(&t, k, v) {
				return nil, nil, nil, fmt.Errorf("profiles.d/%s.conf: %s is not a threshold", n, k)
			}
		}
		if d.Profiles == nil {
			d.Profiles = map[string]Thresholds{}
		}
		d.Profiles[n] = t
	}
	d.Checks = o.Checks
	out, err := yaml.Marshal(&d)
	if err != nil {
		return nil, nil, nil, err
	}
	body = append([]byte("# vigia.yaml (decision 0005), written by `monitora config import`.\n# Secrets, paths and the listen address stay in watch.env.\n"), out...)
	if _, err := Parse(body); err != nil {
		return nil, nil, nil, fmt.Errorf("the converted file does not pass: %v", err)
	}
	return body, moved, notes, nil
}
