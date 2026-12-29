// Package checks measures hosts. A check only measures and reports observations (BAD or OK
// with a message); everything about notifying lives in the state machine. reach runs first
// and, when the host does not answer, the other checks skip it.
package checks

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
)

// Obs is one observation: report <check> <subject> <BAD|OK> <msg> <detail> [min_duration].
type Obs struct {
	Check, Subject string
	Bad            bool
	Msg, Detail    string
	MinDur         int64
}

// Info is the message with its detail, as alerts, the report table and the panel show it.
func (o Obs) Info() string {
	if o.Detail == "" {
		return o.Msg
	}
	return o.Msg + " — " + o.Detail
}

// Host is one inventory host while it is being checked.
type Host struct {
	inventory.Host
	T          remote.Target
	Tun        config.Tunables
	Lang       i18n.Lang
	SSHTimeout int
	Log        func(format string, a ...any)

	Skip       bool     // reach failed: the other checks do nothing
	Obs        []Obs    // in the order they were reported
	Unmeasured []string // checks that could not measure (their keys are kept alive)
}

// Report adds an observation. Subject, message and detail carry text measured on the host
// (mount names, HTTP bodies, command output): control characters are dropped here, once, so
// the report, the log and the alerts never carry terminal escapes or forged lines.
func (h *Host) Report(o Obs) {
	o.Subject, o.Msg, o.Detail = StripControl(o.Subject), StripControl(o.Msg), StripControl(o.Detail)
	h.Obs = append(h.Obs, o)
}

// StripControl removes C0 (except tab), DEL and C1 control characters.
func StripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return -1
		}
		return r
	}, s)
}

// Warn logs a check that could not measure; its keys are not garbage-collected.
func (h *Host) Warn(check, format string, a ...any) {
	h.Unmeasured = append(h.Unmeasured, check)
	if h.Log != nil {
		h.Log(format, a...)
	}
}

// Check is one kind of measurement.
type Check interface {
	Name() string
	// Run measures h; it must return at once when h.Skip is set (except reach).
	Run(ctx context.Context, h *Host)
}

// The built-ins of the bash version register in its order (00-reach, 10-disk, 20-mem,
// 30-load); a new check is a file of its own with its Register (registry.go, decision 0011).
func init() {
	Register(Info{Check: Reach{}, Order: 0,
		What:       [2]string{"Does the host answer? A no-op command over SSH (or pct/qm exec for Proxmox guests).", "O host responde? Um comando vazio por SSH (ou pct/qm exec nos guests do Proxmox)."},
		Alert:      [2]string{"When it does not answer, after {REACH_MIN_DURATION} s; the other checks then skip it.", "Quando não responde, depois de {REACH_MIN_DURATION} s; aí as outras checagens pulam o host."},
		Thresholds: []string{"REACH_MIN_DURATION"}})
	Register(Info{Check: Disk{}, Order: 10, Reports: []string{"disk", "inode"},
		What:       [2]string{"Space and inodes used on each real filesystem (df).", "Espaço e inodes usados em cada sistema de arquivos real (df)."},
		Alert:      [2]string{"Above {DISK_PCT}% of space or {DISK_INODE_PCT}% of inodes, right away.", "Acima de {DISK_PCT}% do espaço ou de {DISK_INODE_PCT}% dos inodes, na hora."},
		Thresholds: []string{"DISK_PCT", "DISK_INODE_PCT"}})
	Register(Info{Check: Mem{}, Order: 20,
		What:       [2]string{"Memory in use: MemTotal minus MemAvailable (/proc/meminfo).", "Memória em uso: MemTotal menos MemAvailable (/proc/meminfo)."},
		Alert:      [2]string{"Above {MEM_PCT}% for {MEM_MIN_DURATION} s.", "Acima de {MEM_PCT}% por {MEM_MIN_DURATION} s."},
		Thresholds: []string{"MEM_PCT", "MEM_MIN_DURATION"}})
	Register(Info{Check: Load{}, Order: 30,
		What:       [2]string{"The 15-minute load average against the number of CPUs (/proc/loadavg, nproc).", "A carga média de 15 minutos contra o número de CPUs (/proc/loadavg, nproc)."},
		Alert:      [2]string{"When load15 passes CPUs × {LOAD_FACTOR}.", "Quando o load15 passa de CPUs × {LOAD_FACTOR}."},
		Thresholds: []string{"LOAD_FACTOR"}})
}

// ---------------------------------------------------------------- reach

// Reach: does the host answer? It runs `true` through the target.
type Reach struct{}

func (Reach) Name() string { return "reach" }

func (Reach) Run(ctx context.Context, h *Host) {
	md := h.Tun.ReachMinDuration
	if h.T.Kind() == "local" {
		h.Report(Obs{Check: "reach", Subject: "ssh", Msg: h.Lang.T("reach.local"), MinDur: md})
		return
	}
	r := h.T.Run(ctx, "true")
	switch {
	case r.RC == 0:
		h.Report(Obs{Check: "reach", Subject: "ssh", Msg: h.Lang.T("reach.ok"), MinDur: md})
	case r.RC == remote.RCStuck:
		// lxc:/vm: whose node has /etc/pve (pmxcfs) stuck: the guest was not tested
		h.Report(Obs{Check: "reach", Subject: "ssh", Bad: true, Msg: h.Lang.T("reach.stuck"), MinDur: md})
		h.Skip = true
	default:
		h.Report(Obs{Check: "reach", Subject: "ssh", Bad: true, Msg: h.Lang.T("reach.bad", strconv.Itoa(h.SSHTimeout)), MinDur: md})
		h.Skip = true
	}
	if r.Err != nil && h.Log != nil {
		h.Log("reach %s: rc=%d: %v", h.Label, r.RC, r.Err)
	}
}

// ---------------------------------------------------------------- disk + inode

// diskBlock are the pseudo filesystems disk and inode ignore.
var diskBlock = map[string]bool{}

func init() {
	for _, t := range strings.Split("tmpfs|devtmpfs|overlay|squashfs|efivarfs|proc|sysfs|cgroup|cgroup2|mqueue|nsfs|tracefs|debugfs|autofs|binfmt_misc|configfs|ramfs|fuse.gvfsd-fuse|fuseblk", "|") {
		diskBlock[t] = true
	}
}

// Disk: bytes and inode use per mount. No hold: a full disk does not wait.
type Disk struct{}

func (Disk) Name() string { return "disk" }

const dfCmd = `LC_ALL=C df -P -T -k 2>/dev/null; echo "==INODES=="; LC_ALL=C df -P -T -i 2>/dev/null`

// DFRow is one df -P -T line: fs type total used avail capacity mount.
type DFRow struct {
	FS, Type, Total, Used, Avail, Cap, Mount string
}

// ParseDF splits the output of dfCmd into the byte and inode tables, keeping only the rows
// the check uses (real filesystems with a mount and a numeric percentage).
func ParseDF(out string) (bytesRows, inodeRows []DFRow) {
	cur := &bytesRows
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "==INODES==" {
			cur = &inodeRows
			continue
		}
		r, ok := dfLine(line)
		if !ok || r.FS == "Filesystem" || diskBlock[r.Type] || r.Mount == "" {
			continue
		}
		if _, ok := pct(r.Cap); !ok {
			continue
		}
		*cur = append(*cur, r)
	}
	return
}

// dfLine splits like `read -r fs type size used avail cap mount`: six words, then the rest
// of the line (trimmed) is the mount, spaces and all.
func dfLine(line string) (DFRow, bool) {
	rest := strings.TrimLeft(line, " \t")
	var w [6]string
	for i := range w {
		if rest == "" {
			if i == 0 {
				return DFRow{}, false
			}
			break
		}
		j := strings.IndexAny(rest, " \t")
		if j < 0 {
			w[i], rest = rest, ""
		} else {
			w[i], rest = rest[:j], strings.TrimLeft(rest[j:], " \t")
		}
	}
	return DFRow{FS: w[0], Type: w[1], Total: w[2], Used: w[3], Avail: w[4], Cap: w[5], Mount: strings.TrimRight(rest, " \t\r")}, true
}

func pct(c string) (int, bool) {
	c = strings.TrimSuffix(c, "%")
	if c == "" {
		return 0, false
	}
	for _, ch := range c {
		if ch < '0' || ch > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(c)
	return n, err == nil
}

// gib is awk's printf "%.1f", k/1024/1024 (awk reads the leading number of the text).
func gib(k string) string {
	f, _ := strconv.ParseFloat(leadingNumber(k), 64)
	return strconv.FormatFloat(f/1024/1024, 'f', 1, 64)
}

func leadingNumber(s string) string {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.' || end == 0 && (s[end] == '-' || s[end] == '+')) {
		end++
	}
	return s[:end]
}

func (Disk) Run(ctx context.Context, h *Host) {
	if h.Skip {
		return
	}
	r := h.T.Run(ctx, dfCmd)
	if r.RC != 0 {
		h.Warn("disk", "%s", h.Lang.T("warn.df", h.Label))
		h.Unmeasured = append(h.Unmeasured, "inode")
		return
	}
	b, in := ParseDF(r.Out)
	for _, row := range b {
		p, _ := pct(row.Cap)
		if p >= h.Tun.DiskPct {
			h.Report(Obs{Check: "disk", Subject: row.Mount, Bad: true,
				Msg:    h.Lang.T("disk.bad", p, h.Tun.Raw["DISK_PCT"]),
				Detail: h.Lang.T("disk.free", gib(row.Avail))})
		} else {
			h.Report(Obs{Check: "disk", Subject: row.Mount, Msg: h.Lang.T("disk.ok", p)})
		}
	}
	for _, row := range in {
		p, _ := pct(row.Cap)
		if p >= h.Tun.DiskInodePct {
			h.Report(Obs{Check: "inode", Subject: row.Mount, Bad: true,
				Msg:    h.Lang.T("inode.bad", p, h.Tun.Raw["DISK_INODE_PCT"]),
				Detail: h.Lang.T("inode.free", row.Avail)})
		} else {
			h.Report(Obs{Check: "inode", Subject: row.Mount, Msg: h.Lang.T("inode.ok", p)})
		}
	}
}

// ---------------------------------------------------------------- mem

// Mem: (MemTotal-MemAvailable)/MemTotal, alerting only when it lasts MEM_MIN_DURATION.
type Mem struct{}

func (Mem) Name() string { return "mem" }

const memCmd = `awk '/^MemTotal:/{t=$2} /^MemAvailable:/{a=$2} END{print t, a}' /proc/meminfo`

// ParseMem reads "total available" (kB). ok is false when total is not a number.
func ParseMem(out string) (total, avail int64, ok bool) {
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(line)
	if len(f) == 0 {
		return 0, 0, false
	}
	t, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil || t < 0 || strings.ContainsAny(f[0], "+-") {
		return 0, 0, false
	}
	if len(f) > 1 {
		avail, _ = strconv.ParseInt(f[1], 10, 64) // bash arithmetic: empty or junk is 0
	}
	return t, avail, true
}

func (Mem) Run(ctx context.Context, h *Host) {
	if h.Skip {
		return
	}
	r := h.T.Run(ctx, memCmd)
	if strings.TrimSpace(r.Out) == "" {
		h.Warn("mem", "%s", h.Lang.T("warn.meminfo", h.Label))
		return
	}
	mt, ma, ok := ParseMem(r.Out)
	if !ok {
		h.Warn("mem", "%s", h.Lang.T("warn.memtotal", h.Label))
		return
	}
	if mt == 0 {
		return
	}
	p := (mt - ma) * 100 / mt
	md := h.Tun.MemMinDuration
	if p >= int64(h.Tun.MemPct) {
		h.Report(Obs{Check: "mem", Subject: "ram", Bad: true, MinDur: md,
			Msg:    h.Lang.T("mem.bad", p, h.Tun.Raw["MEM_PCT"], h.Tun.Raw["MEM_MIN_DURATION"]),
			Detail: h.Lang.T("mem.free", strconv.FormatFloat(float64(ma)/1024/1024, 'f', 1, 64))})
	} else {
		h.Report(Obs{Check: "mem", Subject: "ram", MinDur: md, Msg: h.Lang.T("mem.ok", p)})
	}
}

// ---------------------------------------------------------------- load

// Load: load15 against nproc × LOAD_FACTOR (load15 is already a 15-minute average).
type Load struct{}

func (Load) Name() string { return "load" }

const loadCmd = `awk '{print $3}' /proc/loadavg; nproc`

// ParseLoad reads the two lines of loadCmd. ok is false when nproc is not a number.
func ParseLoad(out string) (load15, ncpu string, ok bool) {
	f := strings.Fields(out)
	if len(f) < 2 {
		if len(f) == 1 {
			return f[0], "", false
		}
		return "", "", false
	}
	if _, err := strconv.Atoi(f[1]); err != nil || strings.ContainsAny(f[1], "+-") {
		return f[0], f[1], false
	}
	return f[0], f[1], true
}

func (Load) Run(ctx context.Context, h *Host) {
	if h.Skip {
		return
	}
	r := h.T.Run(ctx, loadCmd)
	if strings.TrimSpace(r.Out) == "" {
		h.Warn("load", "%s", h.Lang.T("warn.loadavg", h.Label))
		return
	}
	l15, ncpu, ok := ParseLoad(r.Out)
	if !ok {
		h.Warn("load", "%s", h.Lang.T("warn.nproc", h.Label))
		return
	}
	l, _ := strconv.ParseFloat(l15, 64)
	n, _ := strconv.ParseFloat(ncpu, 64)
	if l > n*h.Tun.LoadFactor {
		h.Report(Obs{Check: "load", Subject: "load15", Bad: true, Msg: h.Lang.T("load.bad", l15, ncpu)})
	} else {
		h.Report(Obs{Check: "load", Subject: "load15", Msg: h.Lang.T("load.ok", l15, ncpu)})
	}
}

// Line is the digest line of an observation: "<label> [<check>/<subject>] <msg>[ — <detail>]".
func Line(label string, o Obs, withDetail bool) string {
	s := fmt.Sprintf("%s [%s/%s] %s", label, o.Check, o.Subject, o.Msg)
	if withDetail && o.Detail != "" {
		s += " — " + o.Detail
	}
	return s
}
