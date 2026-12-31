package remote

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Result is what a command returned. Err explains a non-zero RC that did not come from the
// command itself (connection, timeout); it is for the log, never for a notification.
type Result struct {
	Out string
	RC  int
	Err error
}

// Target runs shell commands somewhere.
type Target interface {
	Run(ctx context.Context, cmd string) Result
	// Kind is "local", "ssh", "lxc" or "vm".
	Kind() string
}

// RCStuck means the PVE node's /etc/pve did not answer or a previous pct/qm still holds the
// node's lock: the guest was not tested.
const RCStuck = 75

// Settings are the timeouts (seconds in the env, durations here).
type Settings struct {
	RunTimeout      time.Duration // RUN_TIMEOUT: ceiling for one command
	PVEProbeTimeout int           // PVE_PROBE_TIMEOUT (s), the /etc/pve probe
	PVEExecTimeout  int           // PVE_EXEC_TIMEOUT (s), pct/qm on the node
	PVELockWait     int           // PVE_LOCK_WAIT (s), wait for the node lock
}

// PVELock is the lock file on the node: a root-only directory, because /run/lock is world
// writable and a symlink planted there would be truncated by root.
const PVELock = "/run/bolha-watch/pve.lock"

// Runner builds targets and owns what they share: the SSH pool, one mutex per PVE node (guests
// of a node run one at a time, so the run never queues on its own remote lock) and the list of
// nodes found stuck in this run.
type Runner struct {
	Pool     *Pool
	Settings Settings
	Log      func(format string, a ...any)

	// Record, when set, receives what would be sent to each SSH alias, and nothing is sent: every
	// command "succeeds" with no output.
	Record func(alias, cmd string)

	mu    sync.Mutex
	nodes map[string]*sync.Mutex
	stuck map[string]bool
}

// Target parses an inventory alias: "local", "lxc:<node>:<id>", "vm:<node>:<id>" or an SSH alias.
func (r *Runner) Target(alias string) (Target, error) {
	switch {
	case alias == "local":
		return localTarget{r}, nil
	case strings.HasPrefix(alias, "lxc:"), strings.HasPrefix(alias, "vm:"):
		kind, rest, _ := strings.Cut(alias, ":")
		node, id, ok := strings.Cut(rest, ":")
		if !ok || node == "" || !digits(id) {
			return nil, fmt.Errorf("bad target %q (want %s:<node>:<vmid>)", alias, kind)
		}
		return guestTarget{r: r, kind: kind, node: node, id: id}, nil
	default:
		return sshTarget{r: r, alias: alias}, nil
	}
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (r *Runner) logf(format string, a ...any) {
	if r.Log != nil {
		r.Log(format, a...)
	}
}

// Stuck reports whether node was marked stuck in this run.
func (r *Runner) Stuck(node string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stuck[node]
}

func (r *Runner) nodeLock(node string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.nodes == nil {
		r.nodes = map[string]*sync.Mutex{}
		r.stuck = map[string]bool{}
	}
	m, ok := r.nodes[node]
	if !ok {
		m = &sync.Mutex{}
		r.nodes[node] = m
	}
	return m
}

// ---------------------------------------------------------------- local

type localTarget struct{ r *Runner }

func (localTarget) Kind() string { return "local" }

func (t localTarget) Run(ctx context.Context, cmd string) Result {
	if t.r.Settings.RunTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.r.Settings.RunTimeout)
		defer cancel()
	}
	// the command is built by a check from constants and validated monitora.yaml check values
	c := exec.CommandContext(ctx, "bash", "-c", cmd) // #nosec G204 nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	var out bytes.Buffer
	c.Stdout = &limitWriter{w: &out, n: maxOutput}
	err := c.Run()
	if ctx.Err() != nil {
		return Result{Out: out.String(), RC: RCTimeout, Err: ctx.Err()}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return Result{Out: out.String(), RC: ee.ExitCode()}
	}
	if err != nil {
		return Result{RC: 127, Err: err}
	}
	return Result{Out: out.String()}
}

// ---------------------------------------------------------------- ssh

type sshTarget struct {
	r     *Runner
	alias string
}

func (sshTarget) Kind() string { return "ssh" }

func (t sshTarget) Run(ctx context.Context, cmd string) Result {
	if t.r.Record != nil {
		t.r.Record(t.alias, cmd)
		return Result{}
	}
	out, rc, err := t.r.Pool.Run(ctx, t.alias, cmd, t.r.Settings.RunTimeout)
	return Result{Out: string(out), RC: rc, Err: err}
}

// ---------------------------------------------------------------- pct / qm

type guestTarget struct {
	r              *Runner
	kind, node, id string
}

func (t guestTarget) Kind() string { return t.kind }

// Run runs cmd inside the guest. The command travels base64-encoded (no quoting problems) and
// is wrapped by GuardCommand on the node.
func (t guestTarget) Run(ctx context.Context, cmd string) Result {
	b64 := base64.StdEncoding.EncodeToString([]byte(cmd))
	s := t.r.Settings
	var conf, inner string
	if t.kind == "lxc" {
		conf = "lxc/" + t.id + ".conf"
		inner = fmt.Sprintf("timeout -k 5 %d pct exec %s -- sh -c 'echo %s | base64 -d | sh'", s.PVEExecTimeout, t.id, b64)
	} else {
		conf = "qemu-server/" + t.id + ".conf"
		inner = fmt.Sprintf("timeout -k 5 %d qm guest exec %s --timeout 60 -- sh -c 'echo %s | base64 -d | sh' 2>/dev/null", s.PVEExecTimeout, t.id, b64)
	}
	res := t.r.pveRun(ctx, t.node, conf, inner)
	if t.kind == "vm" && res.Err == nil && res.RC != RCStuck {
		// The bash version piped qm's JSON through perl, so the status was perl's: 0 when
		// the JSON decoded (whatever the guest command returned), a failure otherwise.
		out, err := QMOutData(res.Out)
		if err != nil {
			return Result{RC: RCConnect, Err: fmt.Errorf("vm:%s:%s: %w", t.node, t.id, err)}
		}
		return Result{Out: out}
	}
	return res
}

// GuardCommand is the shell run on a PVE node around a pct/qm command (incident 2026-10-27:
// /etc/pve hung and hundreds of pct processes piled up in D state; a local timeout only killed
// ssh). A process in D cannot be killed, so the goal is to not start new ones:
//  1. flock -w on one lock per node: a stuck pct/qm inherits the fd and keeps the lock, so the
//     next runs leave at once (exit 75); at most one stuck process per node.
//  2. probe the guest's config in /etc/pve with a short timeout before pct/qm.
//  3. timeout -k on the pct/qm itself; its 124 becomes 76 (the guest's problem, not the node's).
func GuardCommand(conf, inner string, s Settings) string {
	return fmt.Sprintf("mkdir -p -m 0700 /run/bolha-watch && [ ! -L %[1]s ] || exit 75; exec 9>%[1]s; flock -w %[2]d 9 || exit 75; "+
		"timeout -k 2 %[3]d cat /etc/pve/local/%[4]s >/dev/null 2>&1; r=$?; [ $r -ge 124 ] && exit 75; "+
		"%[5]s; r=$?; [ $r -eq 124 ] && r=76; exit $r",
		PVELock, s.PVELockWait, s.PVEProbeTimeout, conf, inner)
}

func (r *Runner) pveRun(ctx context.Context, node, conf, inner string) Result {
	if r.Stuck(node) {
		return Result{RC: RCStuck, Err: fmt.Errorf("%s already marked stuck", node)}
	}
	m := r.nodeLock(node)
	m.Lock()
	defer m.Unlock()
	if r.Stuck(node) { // marked while this call waited
		return Result{RC: RCStuck, Err: fmt.Errorf("%s already marked stuck", node)}
	}
	return r.pveExec(ctx, node, GuardCommand(conf, inner, r.Settings))
}

// pveExec runs the guarded command on the node and marks the node stuck when needed.
func (r *Runner) pveExec(ctx context.Context, node, full string) Result {
	if r.Record != nil {
		r.Record(node, full)
		return Result{}
	}
	out, rc, err := r.Pool.Run(ctx, node, full, r.Settings.RunTimeout)
	// 75 = the remote guard; 124/137 = a local timeout (ssh or probe stuck)
	if rc == RCStuck || rc == RCTimeout || rc == 137 {
		r.mu.Lock()
		if r.stuck == nil {
			r.stuck = map[string]bool{}
		}
		r.stuck[node] = true
		r.mu.Unlock()
		r.logf("warn: /etc/pve of %s stuck or a previous pct/qm still running (rc=%d), skipping its lxc/vm this run", node, rc)
	}
	return Result{Out: string(out), RC: rc, Err: err}
}

// QMOutData takes "out-data" from `qm guest exec` JSON. Empty or invalid JSON is an error
// (qm failed: no agent, guest off, timeout).
func QMOutData(s string) (string, error) {
	var j map[string]any
	if err := json.Unmarshal([]byte(s), &j); err != nil {
		return "", fmt.Errorf("qm guest exec: no JSON (%v)", err)
	}
	if v, ok := j["out-data"].(string); ok {
		return v, nil
	}
	return "", nil
}
