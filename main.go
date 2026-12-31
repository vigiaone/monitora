// Command monitora is a minimalist fleet watcher: it sweeps an inventory of hosts (local, SSH,
// Proxmox LXC/VM guests), keeps a state machine per host+check+subject and only nudges you
// (Mastodon DM, Mattermost, ntfy) when something crosses a threshold, reminds you while it
// lasts and tells you when it is back.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/logkit"
	"gitlab.gutocarvalho.net/open/base/goweb/notify"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/alert"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/sweep"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

const usage = `usage: monitora <command> [--dir DIR] [options]

  run [--dry-run] [--claude-fmt]   one sweep: state machine + notifications
                                   (--dry-run: prints the digest instead of sending)
  report                           read-only table of the whole fleet (no state, no lock, no messages)
  ack <label> <check> <subject> [mute|daily|weekly|hourly|<sec>] [<Nd|Nh|Nm|Ns>]
  unack <label> <check> <subject>
  acks                             list the acks
  import [--state DIR] [--acks DIR]  import the bash version's state/ and acks/ (default: DIR/state, DIR/acks)
  import-sqlite <file>             copy a SQLite state.db into the empty PostgreSQL database of $MONITORA_DB
                                   (takes the run lock: no run starts while it copies)
  config                           validate the configuration (monitora.yaml and worker.env) and the ssh config
  commands                         every command a run sends to each SSH alias, with its SHA-256 (connects nowhere;
                                   for deploy/monitora-gate, which lets the key run only those)
  serve [--healthcheck]            the API on $MONITORA_LISTEN (default :8080); with panel.base_url also the panel
  run --if-requested               a run only if the panel or the API asked for one (for a minute timer)
  token add <name> [--days N] [--scope acks:write] [--scope runs:write] | list | revoke <id>
                                   the API's tokens (panel.tokens_file, default DIR/tokens.json); no scope = read only
  user add <name> viewer|editor|admin | list | ...   the panel's local accounts (the providers file's local provider)
  version

DIR (default $MONITORA_DIR, else the current directory) holds worker.env, state.db and, unless
$MONITORA_CONFIG names it elsewhere (config/monitora.yaml on a host), monitora.yaml. Every setting
is in monitora.yaml; the environment and worker.env hold only secrets and where things are
(MONITORA_DB, MONITORA_CONFIG, MONITORA_DIR, MONITORA_LOG, MONITORA_LISTEN): a former setting there
refuses the start and names its key, and so does a 3.x name (VIGIA_DB, watch.env, vigia.yaml...).
`

// lockName is the single-instance lock in DIR (the bash version's file).
const lockName = ".lock"

func main() {
	stderr := io.Writer(os.Stderr)
	if len(os.Args) > 1 && os.Args[1] == "serve" { // a server: one JSON object per line (goweb 0018)
		logkit.Init("monitora", version)
		stderr = log.Writer()
	}
	os.Exit(run(os.Args[1:], os.Stdout, stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	cmd, args := args[0], args[1:]
	if cmd == "version" || cmd == "--version" {
		fmt.Fprintln(stdout, "monitora", version)
		return 0
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", os.Getenv("MONITORA_DIR"), "base directory")
	dry := fs.Bool("dry-run", false, "run: send nothing, print the digest")
	claude := fs.Bool("claude-fmt", false, "run: print STATE|... and SUMMARY|... lines")
	stateDir := fs.String("state", "", "import: the bash state/ directory")
	ackDir := fs.String("acks", "", "import: the bash acks/ directory")
	healthcheck := fs.Bool("healthcheck", false, "serve: exit 0 if the API answers (for the container)")
	ifRequested := fs.Bool("if-requested", false, "run: only when the panel or the API asked for a run (silent otherwise)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" {
		*dir = "."
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	vpath := vfile.Path(abs, os.Environ())
	cfg, vf, err := loadConfig(abs, vpath)
	code := 1
	if err == nil && vf == nil {
		code = 2
		// only the settings file is read: refusing a DIR without one also keeps an ack typed in
		// the wrong directory out of a state.db the timer does not read
		err = fmt.Errorf("%s not found: run in monitora's directory or pass --dir (or set MONITORA_DIR)", vpath)
		for _, old := range []string{filepath.Join(filepath.Dir(vpath), vfile.OldName),
			filepath.Join(abs, vfile.ConfigDir, vfile.OldName), filepath.Join(abs, "conf", vfile.OldName)} {
			if fileExists(old) { // 3.x's file, where 3.x kept it
				err = fmt.Errorf("%s not found, %s is: %s is no longer read since 4.0: move it to %s (CHANGELOG 4.0, Upgrading)",
					vpath, old, vfile.OldName, filepath.Join(abs, vfile.ConfigDir, vfile.Name))
				break
			}
		}
	}
	if err != nil {
		// nothing usable: say so where people look, not only on stderr (rule 13), with the
		// channels worker.env and whatever of the file can still be read make complete
		if cmd == "run" && !*dry {
			base := config.LoadForAlert(abs, os.Environ(), vfile.Channels(vfile.AlertPath(abs, os.Environ())))
			a := &app{cfg: base, lang: i18n.Lang(base.Lang), stdout: stdout, stderr: stderr, quiet: *claude}
			a.log("%v", err)
			a.selfAlert(context.Background(), configMarker, configSubject, a.lang.T("config.refused.none"))
			a.heartbeat("down", "configuration refused", time.Now())
		}
		fmt.Fprintln(stderr, err)
		return code
	}
	app := &app{cfg: cfg, filePath: vpath, lang: i18n.Lang(cfg.Lang), stdout: stdout, stderr: stderr, quiet: *claude}
	app.file.Store(vf)
	if vf.Err != nil {
		app.log("%v — running on the last good copy", vf.Err)
	} else if cmd == "run" && !*dry {
		vf.Keep() // the whole config passed: this file is the one to fall back on
	}
	switch cmd {
	case "run":
		if *ifRequested {
			// a frequent timer: say nothing and touch nothing unless a run was asked for
			if !app.runRequested() {
				return 0
			}
			app.silentLock = true
		}
		return app.sweep(false, *dry, *claude)
	case "report":
		return app.sweep(true, false, false)
	case "ack":
		return app.ack(fs.Args())
	case "unack":
		return app.unack(fs.Args())
	case "acks":
		return app.acks()
	case "import":
		return app.importBash(*stateDir, *ackDir)
	case "import-sqlite":
		return app.importSQLite(fs.Args())
	case "config":
		return app.checkConfig()
	case "commands":
		return app.commands()
	case "serve":
		return app.serve(*healthcheck)
	case "user": // the panel's local accounts: the providers file's local provider
		l, closeAuth, err := app.localAccounts()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer closeAuth()
		// deleting, disabling or demoting an account also revokes the API tokens it made on the web,
		// and a new account under an old name starts with none (goweb 0015)
		if err := l.CLI().Run(fs.Args(), os.Stdin, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	case "token":
		t := app.tokens()
		closeAuth, err := app.signInDB(&auth.Config{}, t)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer closeAuth()
		if err := auth.RunTokenCLI(t, fs.Args(), stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n%s", cmd, usage)
	return 2
}

type app struct {
	cfg      *config.Config
	file     atomic.Pointer[vfile.File] // monitora.yaml (or its last good copy); serve swaps it
	filePath string
	lang     i18n.Lang
	stdout   io.Writer
	stderr   io.Writer
	quiet    bool // --claude-fmt: log only to the file
	serving  bool // serve: log through the log package

	silentLock  bool   // run --if-requested: a run in progress is not worth a log line
	requestedBy string // this run answers a request (panel or API)
}

// log writes "[YYYY-MM-DD HH:MM:SS] msg" to the log file and, unless quiet, to stderr; serve's
// lines go to the log package instead, which logkit turns into JSON.
func (a *app) log(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	line := fmt.Sprintf("[%s] %s", time.Now().Format("2006-01-02 15:04:05"), msg)
	if a.cfg.LogFile != "" && a.cfg.LogFile != "-" {
		if f, err := os.OpenFile(a.cfg.LogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil { // #nosec G304 -- MONITORA_LOG
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
	switch {
	case a.serving:
		log.Print(msg)
	case !a.quiet:
		fmt.Fprintln(a.stderr, line)
	}
}

// fileExists reports whether p exists. Its only caller words an error about the operator's own
// --dir (or MONITORA_DIR): no path comes from a request.
func fileExists(p string) bool {
	_, err := os.Stat(p) // #nosec G703 -- the operator's --dir/MONITORA_DIR, only to word an error
	return err == nil
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// loadConfig reads worker.env's secrets and monitora.yaml together (decision 0005). No file is
// vf == nil with no error (the caller refuses it). A file that is refused,
// alone or with worker.env, falls back to the last good copy (FromLastGood); the error means
// neither passes.
func loadConfig(dir, vpath string) (*config.Config, *vfile.File, error) {
	vf, err := vfile.Load(vpath)
	if err == nil {
		var cfg *config.Config
		if cfg, err = config.LoadWith(dir, os.Environ(), vf.Overlay()); err == nil {
			return cfg, vf, nil
		}
		if vf == nil {
			return nil, nil, err
		}
		err = fmt.Errorf("%s: %v", vpath, err)
	}
	lg, lerr := vfile.LastGood(vpath, err)
	if lerr != nil {
		return nil, nil, err
	}
	cfg, cerr := config.LoadWith(dir, os.Environ(), lg.Overlay())
	if cerr != nil {
		return nil, nil, err
	}
	return cfg, lg, nil
}

func (a *app) loadChecks() ([]checks.Check, error) {
	f := a.file.Load()
	if f == nil {
		return nil, errors.New("no monitora.yaml")
	}
	specs, err := checks.FromSpecs(f.Path, f.Specs)
	if err != nil {
		return nil, err
	}
	return append(checks.Builtins(), specs...), nil
}

// hosts is the inventory: monitora.yaml's hosts.
func (a *app) hosts() ([]inventory.Host, error) {
	f := a.file.Load()
	if f == nil {
		return nil, errors.New("no monitora.yaml")
	}
	return f.Hosts, nil
}

// localAccounts is the providers file's local provider (panel.sign_in.providers_file), for the
// user command: the same accounts file and TOTP rule the panel uses.
func (a *app) localAccounts() (l *auth.Local, closeAuth func(), err error) {
	if a.cfg.Get("MONITORA_AUTH_CONFIG") == "" {
		return nil, nil, errors.New("no local accounts: set panel.base_url and panel.sign_in.providers_file in monitora.yaml, with a provider of type local")
	}
	ac, err := a.authConfig()
	if err != nil {
		return nil, nil, err
	}
	for _, p := range ac.Providers {
		if l, ok := p.(*auth.Local); ok {
			l.Tokens = a.tokens()
			if closeAuth, err = a.signInDB(&ac, l.Tokens); err != nil {
				return nil, nil, err
			}
			return l, closeAuth, nil
		}
	}
	return nil, nil, errors.New("the providers file has no provider of type local")
}

// fileAck refuses (with a message) to change an ack that monitora.yaml holds.
func (a *app) fileAck(label, check, subject string) bool {
	if _, ok := a.file.Load().AckMap()[state.Key(label, check, subject)]; ok {
		fmt.Fprintln(a.stdout, a.lang.T("ack.fromfile", label, check, subject))
		return true
	}
	return false
}

// open opens the state database with monitora.yaml's permanent acks.
func (a *app) open(readOnly bool) (*state.Store, error) {
	st, err := state.Open(a.cfg.DB, readOnly)
	if err != nil {
		return nil, err
	}
	st.FileAcks = a.file.Load().AckMap()
	return st, nil
}

func (a *app) runner() (*remote.Runner, *remote.Pool, error) {
	sc, err := remote.ParseSSHConfig(a.cfg.SSHConfig)
	if err != nil {
		return nil, nil, err
	}
	pool := &remote.Pool{Config: sc, KnownHosts: a.cfg.KnownHosts, ConnectTimeout: time.Duration(a.cfg.SSHTimeout) * time.Second}
	r := &remote.Runner{Pool: pool, Log: a.log, Settings: remote.Settings{
		RunTimeout:      time.Duration(a.cfg.RunTimeout) * time.Second,
		PVEProbeTimeout: a.cfg.PVEProbeTimeout,
		PVEExecTimeout:  a.cfg.PVEExecTimeout,
		PVELockWait:     a.cfg.PVELockWait,
	}}
	return r, pool, nil
}

// Optional parts plug in from their own file's init (report.go does), so removing a part is
// deleting its files and the lines marked "remove this line with report.go"; nothing else
// calls it.
var (
	// a run in the quiet window, once recorded
	quietRuns []func(a *app)
	// a real run's end, once recorded: its store, what it measured, the counts and the time
	runEnds []func(a *app, st *state.Store, measured []*checks.Host, hosts, checksN int, at time.Time)
)

// sweep is `run` and `report`.
func (a *app) sweep(report, dry, claude bool) int {
	start := time.Now()
	if !report {
		release, ok, err := lock(filepath.Join(a.cfg.Dir, lockName))
		if err != nil {
			a.log("lock: %v", err)
			return 1
		}
		if !ok {
			if !a.silentLock {
				a.log("%s", a.lang.T("log.locked"))
			}
			return 0
		}
		defer release()
		if !dry {
			a.takeRequest()
		}
		if !dry && a.requestedBy == "" && a.cfg.InQuietWindow(start) { // a person asking overrides the quiet window
			a.log("%s", a.lang.T("log.quiet", a.cfg.QuietFrom, a.cfg.QuietTo))
			a.heartbeat("up", "quiet window", start)
			a.recordRun(state.LastRun{Status: "quiet"}, start)
			for _, f := range quietRuns { // optional parts (report.go)
				f(a)
			}
			return 0
		}
	}
	cks, err := a.loadChecks()
	if err != nil {
		a.log("%v", err)
		return 1
	}
	hosts, err := a.hosts()
	if err != nil {
		a.log("%v", err)
		return 1
	}
	r, pool, err := a.runner()
	if err != nil {
		a.log("%v", err)
		return 1
	}
	defer pool.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sw := &sweep.Sweep{Cfg: a.cfg, Lang: a.lang, Hosts: hosts, Checks: cks, Runner: r, Log: a.log}
	if report && isTerminal(a.stderr) {
		sw.Progress = a.stderr
	}
	measured, err := sw.Collect(ctx)
	if err != nil {
		a.log("%v", err)
		return 1
	}

	if report {
		st, err := a.open(true)
		if err != nil {
			a.log("%v", err)
			return 1
		}
		defer st.Close()
		rows, err := sweep.Rows(st, measured, time.Now().Unix())
		if err != nil {
			a.log("%v", err)
			return 1
		}
		sweep.Render(a.stdout, a.lang, rows, time.Now(), isTerminal(a.stdout))
		return 0
	}

	st, err := a.open(false)
	if err != nil {
		return a.storeDown(ctx, measured, err, dry, start)
	}
	defer st.Close()
	res, err := sweep.Apply(st, measured, func() int64 { return time.Now().Unix() }, a.cfg.GCRuns)
	if err != nil {
		return a.storeDown(ctx, measured, err, dry, start)
	}
	a.storeBack(ctx, dry)
	a.configState(ctx, dry)
	if claude {
		for _, l := range res.State {
			fmt.Fprintln(a.stdout, l)
		}
	}
	if res.GCed > 0 {
		a.log("gc: forgot %d keys not seen for %d runs", res.GCed, a.cfg.GCRuns)
	}
	n := map[int]int{}
	for _, e := range res.Events {
		n[e.Kind]++
	}
	code := 0
	switch {
	case len(res.Events) == 0:
		a.log("%s", a.lang.T("log.noevents"))
	case dry:
		a.log("%s", a.lang.T("log.dry"))
		h, lines := alert.Digest(a.lang, a.cfg.Label, time.Now(), res.Events)
		fmt.Fprintln(a.stderr, alert.Text(h, lines))
	default:
		if err := a.send(ctx, res.Events); err != nil {
			a.log("send: %v", err)
			code = 1
		}
		a.log("%s", a.lang.T("log.sent", n[alert.New], n[alert.Renotify], n[alert.Recovery]))
	}
	if claude {
		d := 0
		if dry {
			d = 1
		}
		fmt.Fprintf(a.stdout, "SUMMARY|hosts=%d|checks=%d|new=%d|renotify=%d|recovery=%d|dry=%d\n",
			len(hosts), len(cks), n[alert.New], n[alert.Renotify], n[alert.Recovery], d)
	}
	if !dry {
		status, msg := "up", fmt.Sprintf("%d hosts, %d events", len(hosts), len(res.Events))
		if code != 0 {
			status, msg = "down", "notification failed"
		}
		a.heartbeat(status, msg, start)
		lr := state.LastRun{Status: "ok", Hosts: len(hosts), Checks: len(cks), Events: len(res.Events)}
		if code != 0 {
			lr.Status = "notify_failed"
		}
		a.recordRun(lr, start)
		at := time.Now()
		for _, f := range runEnds { // optional parts (report.go)
			f(a, st, measured, len(hosts), len(cks), at)
		}
	}
	return code
}

// recordRun writes what this run did for the API's health (`monitora serve`). A failure is only
// logged: it must never fail the run.
// channels says where a run notifies, for the panel: on or off and the server only.
func (a *app) channels() []state.Channel {
	c := a.cfg
	masto := state.Channel{Name: "mastodon", On: c.MastodonToken != ""}
	if masto.On {
		masto.Where = serverOf(c.MastodonURL) + " @" + strings.TrimPrefix(c.MastodonTarget, "@")
	}
	ch := []state.Channel{masto,
		{Name: "mattermost", On: c.MattermostHook != ""},
		{Name: "ntfy", On: c.NtfyURL != "" && c.NtfyTopic != ""},
		{Name: "kuma", On: c.KumaPushURL != ""}}
	for i, u := range []string{"", c.MattermostHook, c.NtfyURL, c.KumaPushURL} {
		if i > 0 && ch[i].On {
			ch[i].Where = serverOf(u)
		}
	}
	return ch
}

// serverOf keeps scheme://host of a URL: the path of a webhook or a push URL is its secret.
func serverOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Hostname()
}

// runRequested says whether a run was asked for (decision 0006). Any error means no: the
// frequent timer never logs, alerts or sends a heartbeat (the regular run does).
func (a *app) runRequested() bool {
	st, err := a.open(true)
	if err != nil {
		return false
	}
	defer st.Close()
	_, ok, err := st.GetRunRequest()
	return err == nil && ok
}

// takeRequest consumes the waiting request, if any: this run answers it.
func (a *app) takeRequest() {
	st, err := a.open(false)
	if err != nil {
		return // the run itself reports the database
	}
	defer st.Close()
	if rr, ok, err := st.TakeRunRequest(); err == nil && ok {
		a.requestedBy = rr.By
		a.log("%s", a.lang.T("log.requested", rr.By))
	}
}

func (a *app) recordRun(lr state.LastRun, start time.Time) {
	st, err := a.open(false)
	if err != nil {
		a.log("last run: %v", err)
		return
	}
	defer st.Close()
	lr.At, lr.DurationMS = start.Unix(), time.Since(start).Milliseconds()
	lr.RequestedBy = a.requestedBy
	lr.Channels = a.channels()
	if a.cfg.QuietFrom != "" && a.cfg.QuietTo != "" {
		lr.Quiet = a.cfg.QuietFrom + "-" + a.cfg.QuietTo
	}
	if lr.Run, err = st.CurrentRun(); err == nil {
		err = st.SetLastRun(lr)
	}
	if err != nil {
		a.log("last run: %v", err)
	}
}

func (a *app) send(ctx context.Context, evs []alert.Event) error {
	notify.UserAgent = "monitora/" + version
	var push alert.Pusher
	if a.cfg.NtfyTopic != "" {
		push = alert.NewNtfy(a.cfg.NtfyURL, a.cfg.NtfyTopic, a.cfg.NtfyToken)
	}
	s, err := alert.NewSender(a.lang, a.cfg.Label, a.cfg.MastodonURL, a.cfg.MastodonToken, a.cfg.MastodonTarget,
		a.cfg.MastodonMaxChars, a.cfg.MattermostHook, push)
	if err != nil {
		return err
	}
	return s.Send(ctx, time.Now(), evs)
}

func (a *app) heartbeat(status, msg string, start time.Time) {
	if a.cfg.KumaPushURL == "" {
		return
	}
	notify.UserAgent = "monitora/" + version
	if err := alert.KumaPush(context.Background(), a.cfg.KumaPushURL, status, msg, time.Since(start)); err != nil {
		a.log("%v", err)
	}
}

// ---------------------------------------------------------------- acks

func (a *app) ack(args []string) int {
	if len(args) < 3 {
		fmt.Fprintln(a.stdout, a.lang.T("ack.usage"))
		return 2
	}
	label, check, subject := args[0], args[1], args[2]
	mode, forr := "mute", ""
	if len(args) > 3 {
		mode = args[3]
	}
	if len(args) > 4 {
		forr = args[4]
	}
	if a.fileAck(label, check, subject) {
		return 2
	}
	rn, ok := state.ParseMode(mode)
	if !ok {
		fmt.Fprintln(a.stdout, a.lang.T("ack.badmode", mode))
		return 2
	}
	var until int64
	if forr != "" {
		d, err := config.ParseDuration(forr)
		if err != nil {
			fmt.Fprintln(a.stderr, err)
			return 2
		}
		until = time.Now().Unix() + d
	}
	st, err := a.open(false)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	defer st.Close()
	if err := st.PutAck(state.Ack{Key: state.Key(label, check, subject), Renotify: rn, Until: until,
		Label: label, Check: check, Subject: subject, Created: time.Now().Format("2006-01-02 15:04:05")}); err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	out := a.lang.T("ack.done", label, check, subject, mode)
	if until > 0 {
		out += a.lang.T("ack.until", sweep.ShortDate(until))
	}
	fmt.Fprintln(a.stdout, out)
	return 0
}

func (a *app) unack(args []string) int {
	if len(args) < 3 {
		fmt.Fprintln(a.stdout, a.lang.T("unack.usage"))
		return 2
	}
	st, err := a.open(false)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	defer st.Close()
	if a.fileAck(args[0], args[1], args[2]) {
		return 2
	}
	key := state.Key(args[0], args[1], args[2])
	have, err := st.Ack(key)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	if have == nil {
		fmt.Fprintln(a.stdout, a.lang.T("unack.none", args[0], args[1], args[2]))
		return 0
	}
	if err := st.DeleteAck(key); err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	fmt.Fprintln(a.stdout, a.lang.T("unack.done", args[0], args[1], args[2]))
	return 0
}

func (a *app) acks() int {
	st, err := a.open(true)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	defer st.Close()
	list, err := st.Acks()
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, a.lang.T("acks.none"))
		return 0
	}
	for _, k := range list {
		exp := a.lang.T("acks.forever")
		if k.Until > 0 {
			exp = a.lang.T("acks.until", sweep.ShortDate(k.Until))
		}
		line := a.lang.T("acks.line", k.Label, k.Check, k.Subject, k.Renotify, exp)
		if k.Created == vfile.Name {
			line += "  (monitora.yaml)"
		}
		fmt.Fprintln(a.stdout, line)
	}
	return 0
}

func (a *app) importBash(stateDir, ackDir string) int {
	if stateDir == "" {
		stateDir = filepath.Join(a.cfg.Dir, "state")
	}
	if ackDir == "" {
		ackDir = filepath.Join(a.cfg.Dir, "acks")
	}
	st, err := a.open(false)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	defer st.Close()
	run, err := st.NextRun()
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	res, err := st.Import(stateDir, ackDir, run)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	fmt.Fprintf(a.stdout, "imported %d states and %d acks (%d unreadable files skipped) into %s\n", res.States, res.Acks, res.Skipped, state.Describe(a.cfg.DB))
	return 0
}

// importSQLite copies a SQLite state.db into the PostgreSQL database of MONITORA_DB (decision
// 0004), under the run lock, so a timer run cannot write to either side meanwhile.
func (a *app) importSQLite(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(a.stderr, "usage: monitora import-sqlite <state.db>")
		return 2
	}
	if !state.IsDSN(a.cfg.DB) {
		fmt.Fprintln(a.stderr, "MONITORA_DB must be a postgres:// DSN: the target of the import")
		return 2
	}
	if _, err := os.Stat(args[0]); err != nil { // #nosec G703 -- the operator's own file
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	release, ok, err := lock(filepath.Join(a.cfg.Dir, lockName))
	if err != nil {
		fmt.Fprintln(a.stderr, "lock:", err)
		return 1
	}
	if !ok {
		fmt.Fprintln(a.stderr, "a run is in progress: try again when it ends")
		return 1
	}
	defer release()
	src, err := state.Open(args[0], true)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	defer src.Close()
	dst, err := a.open(false)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	defer dst.Close()
	res, err := dst.CopyFrom(src)
	if err != nil {
		fmt.Fprintln(a.stderr, err)
		return 1
	}
	fmt.Fprintf(a.stdout, "copied %d states, %d acks and %d meta rows from %s into %s\n", res.States, res.Acks, res.Meta, args[0], state.Describe(a.cfg.DB))
	return 0
}

// checkConfig validates every input without connecting anywhere or printing a secret.
func (a *app) checkConfig() int {
	var problems []string
	cks, err := a.loadChecks()
	if err != nil {
		problems = append(problems, err.Error())
	}
	hosts, err := a.hosts()
	if err != nil {
		problems = append(problems, err.Error())
	}
	r, _, err := a.runner()
	if err != nil {
		problems = append(problems, err.Error())
	}
	profiles := map[string]bool{}
	for _, h := range hosts {
		if _, err := a.cfg.Profile(h.Profile); err != nil {
			problems = append(problems, err.Error())
		}
		profiles[h.Profile] = true
		if r != nil {
			if _, err := r.Target(h.Alias); err != nil {
				problems = append(problems, err.Error())
			}
		}
	}
	on := func(set bool) string {
		if set {
			return "on"
		}
		return "off"
	}
	fmt.Fprintf(a.stdout, "dir %s\n", a.cfg.Dir)
	switch f := a.file.Load(); {
	case f.FromLastGood:
		fmt.Fprintf(a.stdout, "config: %s REFUSED, running on the last good copy %s\n", f.Path, f.Digest)
		problems = append(problems, f.Err.Error())
	default:
		fmt.Fprintf(a.stdout, "config: %s %s (secrets from the environment and worker.env)\n", f.Path, f.Digest)
	}
	fmt.Fprintf(a.stdout, "hosts %d, checks %d, language %s, label %q\n", len(hosts), len(cks), a.cfg.Lang, a.cfg.Label)
	fmt.Fprintf(a.stdout, "channels: mastodon %s, mattermost %s, ntfy %s, kuma push %s\n",
		on(a.cfg.MastodonToken != ""), on(a.cfg.MattermostHook != ""), on(a.cfg.NtfyTopic != ""), on(a.cfg.KumaPushURL != ""))
	if len(problems) > 0 {
		fmt.Fprintln(a.stdout, "problems:")
		for _, p := range problems {
			fmt.Fprintln(a.stdout, "  "+p)
		}
		return 1
	}
	fmt.Fprintln(a.stdout, "ok")
	return 0
}
