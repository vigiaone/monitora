package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/testdb"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

// TestChangelogHasVersion: every VERSION needs its "## X.Y.Z" entry in CHANGELOG.md.
func TestChangelogHasVersion(t *testing.T) {
	v := strings.TrimSpace(versionFile)
	b, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^## \[?v?` + regexp.QuoteMeta(v) + `([^0-9A-Za-z.]|$)`).Match(b) {
		t.Errorf("CHANGELOG.md has no '## %s' entry", v)
	}
}

// writeConf writes DIR's monitora.yaml and, when env is not empty, worker.env (secrets only).
func writeConf(t *testing.T, dir, yaml, env string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, vfile.Name), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	if env != "" {
		if err := os.WriteFile(filepath.Join(dir, "worker.env"), []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// testConf writes monitora.yaml into dir and loads it as run does, with environ as the process
// environment.
func testConf(t *testing.T, dir, yaml string, environ ...string) (*config.Config, *vfile.File) {
	t.Helper()
	writeConf(t, dir, yaml, "")
	f, err := vfile.Load(filepath.Join(dir, vfile.Name))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadWith(dir, environ, f.Overlay())
	if err != nil {
		t.Fatal(err)
	}
	return cfg, f
}

// newApp is the app run builds, on a loaded configuration.
func newApp(cfg *config.Config, f *vfile.File) *app {
	a := &app{cfg: cfg, lang: i18n.Lang(cfg.Lang), stdout: io.Discard, stderr: io.Discard}
	if f != nil {
		a.filePath = f.Path
	}
	a.file.Store(f)
	return a
}

// runYAML is the fleet of the run tests: the runner alone, its built-in checks never firing,
// one declared http check on url, and Mastodon at masto.
func runYAML(masto, url string) string {
	return `settings:
  lang: pt
  label: test-watch
  mastodon: {url: "` + masto + `", target: someone}
thresholds: {disk_pct: "100", disk_inode_pct: "100", mem_pct: "100", load_factor: "10000", packages_security_days: 0, packages_lists_days: 0, reboot_days: 0}
hosts: [{alias: local, label: runner}]
checks:
  - {name: web, type: http, hosts: [local], url: "` + url + `", status: 200}
`
}

func cli(t *testing.T, dir string, args ...string) (string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	if testdb.Postgres() && os.Getenv("MONITORA_DB") == "" {
		testdb.Use(t, dir) // one database per test, kept across its commands
	}
	code := run(append(args[:1:1], append([]string{"--dir", dir}, args[1:]...)...), &out, &errb)
	return out.String() + errb.String(), code
}

// TestAckCommands follows watch.sh ack/unack/acks.
func TestAckCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	// a directory without monitora.yaml is refused (the ack would land where the timer never looks)
	if out, code := cli(t, dir, "ack", "web-1", "disk", "/opt"); code != 2 || !strings.Contains(out, "monitora.yaml not found") {
		t.Fatalf("ack outside monitora's directory: %q %d", out, code)
	}
	writeConf(t, dir, "settings: {lang: pt}\nhosts: [{alias: web-1}]\n", "")
	if out, code := cli(t, dir, "acks"); code != 0 || out != "(nenhum ack ativo)\n" {
		t.Fatalf("empty acks: %q %d", out, code)
	}
	if out, code := cli(t, dir, "ack", "web-1", "disk", "/opt"); code != 0 || out != "ack: web-1 disk /opt  modo=mute\n" {
		t.Errorf("ack: %q", out)
	}
	if out, _ := cli(t, dir, "ack", "web-1", "load", "load15", "daily", "2h"); !strings.HasPrefix(out, "ack: web-1 load load15  modo=daily  até ") {
		t.Errorf("ack daily: %q", out)
	}
	if out, code := cli(t, dir, "ack", "web-1", "load", "load15", "often"); code != 2 || !strings.Contains(out, "modo inválido: often") {
		t.Errorf("bad mode: %q %d", out, code)
	}
	out, _ := cli(t, dir, "acks")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || lines[0] != "web-1            disk   /opt               modo=mute     sem expiração" ||
		!strings.HasPrefix(lines[1], "web-1            load   load15             modo=86400    até ") {
		t.Errorf("acks:\n%s", out)
	}
	if out, _ := cli(t, dir, "unack", "web-1", "disk", "/opt"); out != "ack removido: web-1 disk /opt\n" {
		t.Errorf("unack: %q", out)
	}
	if out, _ := cli(t, dir, "unack", "web-1", "disk", "/opt"); out != "sem ack pra: web-1 disk /opt\n" {
		t.Errorf("unack again: %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); err != nil && !testdb.Postgres() {
		t.Error("state.db not created")
	}
}

// TestRunLocal sweeps a "local" inventory with a dry run and a report (Linux only: the
// checks read /proc).
func TestRunLocal(t *testing.T) {
	if _, err := os.Stat("/proc/meminfo"); err != nil {
		t.Skip("needs Linux /proc")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	writeConf(t, dir, "settings: {lang: pt}\nhosts: [{alias: local, label: runner}]\n", "MONITORA_LOG=-\n")
	if out, code := cli(t, dir, "run", "--dry-run", "--claude-fmt"); code != 0 || !strings.Contains(out, "STATE|runner|reach|ssh|OK") || !strings.Contains(out, fmt.Sprintf("SUMMARY|hosts=1|checks=%d|", len(checks.Builtins()))) {
		t.Errorf("run: %d\n%s", code, out)
	}
	if out, code := cli(t, dir, "report"); code != 0 || !strings.Contains(out, "runner  reach") {
		t.Errorf("report: %d\n%s", code, out)
	}
}

// TestRunSendsEndToEnd: a real `run` with a failing declared check reaches Mastodon and the
// Kuma push (fake listeners; ntfy and Mattermost insist on https and are covered in alert), then the next run is quiet and a third run with the check
// fixed sends the recovery.
func TestRunSendsEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var masto, kuma []string
	healthy := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/api/v1/statuses":
			masto = append(masto, string(b))
			fmt.Fprint(w, `{"id":"1"}`)
		case r.URL.Path == "/push":
			kuma = append(kuma, r.URL.Query().Get("status"))
		case r.URL.Path == "/health":
			if !healthy {
				w.WriteHeader(503)
			}
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	writeConf(t, dir, runYAML(srv.URL, srv.URL+"/health"), "MONITORA_LOG=-\nMONITORA_MASTODON_TOKEN=tok\nMONITORA_KUMA_PUSH_URL="+srv.URL+"/push\n")
	if out, code := cli(t, dir, "run"); code != 0 {
		t.Fatalf("run 1: %d\n%s", code, out)
	}
	if len(masto) != 1 || !strings.Contains(masto[0], "@someone 🚨 test-watch") || !strings.Contains(masto[0], "🔴 runner [web/http]") {
		t.Errorf("mastodon: %q", masto)
	}
	cli(t, dir, "run") // still bad, inside RENOTIFY: nothing
	healthy = true
	cli(t, dir, "run")
	if len(masto) != 2 || !strings.Contains(masto[1], "✅ (ok) runner [web/http]") {
		t.Errorf("recovery: masto=%q", masto)
	}
	if strings.Join(kuma, ",") != "up,up,up" {
		t.Errorf("kuma pushes: %v", kuma)
	}
	// each run leaves what it did for the API's health
	target := os.Getenv("MONITORA_DB")
	if target == "" {
		target = filepath.Join(dir, "state.db")
	}
	st, err := state.Open(target, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if lr, ok, err := st.GetLastRun(); err != nil || !ok || lr.Status != "ok" || lr.Run != 3 || lr.Hosts != 1 || lr.Checks != len(checks.Builtins())+1 || lr.Events != 1 || lr.At == 0 {
		t.Errorf("last run: %+v %v %v", lr, ok, err)
	}
}

// TestStoreDownStillAlerts: with the state database unreachable a run still alerts (once,
// then every storeRenotify), the heartbeat goes down, and the first run that reaches the
// database again sends the recovery (decision 0004).
func TestStoreDownStillAlerts(t *testing.T) {
	var mu sync.Mutex
	var masto, kuma []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/api/v1/statuses":
			masto = append(masto, string(b))
			fmt.Fprint(w, `{"id":"1"}`)
		case r.URL.Path == "/push":
			kuma = append(kuma, r.URL.Query().Get("status"))
		default:
			w.WriteHeader(503) // the declared check fails: one problem measured
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	writeConf(t, dir, runYAML(srv.URL, srv.URL+"/health"), "MONITORA_LOG=-\nMONITORA_MASTODON_TOKEN=tok\nMONITORA_KUMA_PUSH_URL="+srv.URL+"/push\n")
	good := testdb.Target(t, dir)
	t.Setenv("MONITORA_DB", "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	marker := filepath.Join(dir, storeMarker)

	if out, code := cli(t, dir, "run"); code != 1 {
		t.Fatalf("run with the database down: %d\n%s", code, out)
	}
	if len(masto) != 1 || !strings.Contains(masto[0], "🔴 test-watch [monitora/state] banco de estado inacessível — 1 problemas") {
		t.Fatalf("store down alert: %q", masto)
	}
	if strings.Contains(masto[0], "nobody") || strings.Contains(masto[0], "127.0.0.1") {
		t.Errorf("the alert shows the DSN: %q", masto[0])
	}
	cli(t, dir, "run") // announced less than storeRenotify ago: quiet
	if len(masto) != 1 {
		t.Fatalf("second run repeated the alert: %q", masto)
	}
	// six hours later: a reminder
	first, _ := os.ReadFile(marker)
	f, _, _ := strings.Cut(strings.TrimSpace(string(first)), "|")
	_ = os.WriteFile(marker, []byte(fmt.Sprintf("%s|%d\n", f, time.Now().Add(-storeRenotify-time.Minute).Unix())), 0o600)
	cli(t, dir, "run")
	if len(masto) != 2 || !strings.Contains(masto[1], "🔁 (ainda) test-watch [monitora/state]") {
		t.Fatalf("reminder: %q", masto)
	}
	if strings.Join(kuma, ",") != "down,down,down" {
		t.Errorf("kuma pushes: %v", kuma)
	}
	// the database is back: recovery, marker gone, the run judges the problem again
	t.Setenv("MONITORA_DB", good)
	if out, code := cli(t, dir, "run"); code != 0 {
		t.Fatalf("run with the database back: %d\n%s", code, out)
	}
	all := strings.Join(masto[2:], "\n")
	if !strings.Contains(all, "✅ (ok) test-watch [monitora/state] banco de estado de volta depois de") || !strings.Contains(all, "🔴 runner [web/http]") {
		t.Errorf("after recovery: %q", masto[2:])
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("marker left behind")
	}
}

// TestImportSQLite copies a SQLite state.db into PostgreSQL: every key, ack and counter the
// same (a different key would re-alert the whole fleet), a second import refused, and the
// DSN's password never printed.
func TestImportSQLite(t *testing.T) {
	if !testdb.Postgres() {
		t.Skip("PostgreSQL only (GOWEB_TEST_BACKEND=postgres)")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	writeConf(t, dir, "hosts: [{alias: web-1, label: web}]\n", "")
	file := filepath.Join(dir, "old.db")
	src, err := state.Open(file, false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := src.NextRun(); err != nil {
			t.Fatal(err)
		}
	}
	_ = src.Put(state.Key("web", "disk", "/"), "web", "disk", "/", state.Entry{State: state.Alerting, Since: 100, LastNotify: 200}, 5)
	_ = src.Put(state.Key("web", "mem", "ram"), "web", "mem", "ram", state.Entry{State: state.Pending, Since: 300}, 4)
	_ = os.MkdirAll(filepath.Join(dir, "bash", "state"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "bash", "state", "old-host___reach___ssh_"), []byte("OK|0|0\n"), 0o600)
	if _, err := src.Import(filepath.Join(dir, "bash", "state"), "", 5); err != nil { // a row with no label yet
		t.Fatal(err)
	}
	_ = src.PutAck(state.Ack{Key: state.Key("web", "disk", "/"), Renotify: "mute", Label: "web", Check: "disk", Subject: "/", Created: "2026-12-16 01:00"})
	_ = src.SetLastRun(state.LastRun{At: 1700000000, Status: "ok", Hosts: 1, Run: 5})
	wantRows, _ := src.Rows()
	wantAcks, _ := src.Acks()
	src.Close()

	dsn := testdb.Use(t, dir)
	u, _ := url.Parse(dsn)
	u.User = url.UserPassword(u.User.Username(), "s3cret-pass")
	t.Setenv("MONITORA_DB", u.String()) // pgtest trusts any password: this one only checks the output
	out, code := cli(t, dir, "import-sqlite", file)
	if code != 0 || !strings.Contains(out, "copied 3 states, 1 acks and 2 meta rows") {
		t.Fatalf("import: %d %s", code, out)
	}
	if strings.Contains(out, "s3cret-pass") {
		t.Errorf("the password was printed: %s", out)
	}
	if out, code := cli(t, dir, "import-sqlite", file); code != 1 || !strings.Contains(out, "import only into an empty database") {
		t.Errorf("second import: %d %s", code, out)
	}
	dst, err := state.Open(dsn, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	rows, _ := dst.Rows()
	acks, _ := dst.Acks()
	run, _ := dst.CurrentRun()
	lr, ok, _ := dst.GetLastRun()
	if fmt.Sprint(rows) != fmt.Sprint(wantRows) || fmt.Sprint(acks) != fmt.Sprint(wantAcks) || run != 5 || !ok || lr.At != 1700000000 {
		t.Errorf("copy differs:\nrows %v\nwant %v\nacks %v\nwant %v\nrun %d last %+v", rows, wantRows, acks, wantAcks, run, lr)
	}
	// and a run on the copy goes on counting from there
	if n, err := func() (int64, error) {
		w, err := state.Open(dsn, false)
		if err != nil {
			return 0, err
		}
		defer w.Close()
		return w.NextRun()
	}(); err != nil || n != 6 {
		t.Errorf("next run after the import: %d %v", n, err)
	}
}
