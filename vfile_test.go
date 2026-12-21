package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

// loadApp builds the app the way run() does, for comparing two directories.
func loadApp(t *testing.T, dir string) *app {
	t.Helper()
	cfg, vf, err := loadConfig(dir, vfile.Path(dir, nil))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{cfg: cfg}
	a.file.Store(vf)
	return a
}

// what decides the state keys and the alerts, per host
type seen struct {
	Alias, Label string
	Tun          config.Tunables
}

func view(t *testing.T, a *app) ([]seen, []string, map[string]string) {
	t.Helper()
	hosts, err := a.hosts()
	if err != nil {
		t.Fatal(err)
	}
	var out []seen
	for _, h := range hosts {
		tun, err := a.cfg.Profile(h.Profile)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, seen{h.Alias, h.Label, tun})
	}
	cks, err := a.loadChecks()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range cks {
		names = append(names, c.Name())
	}
	settings := map[string]string{"lang": a.cfg.Lang, "label": a.cfg.Label, "quiet": a.cfg.QuietFrom + "-" + a.cfg.QuietTo,
		"token": a.cfg.MastodonToken, "url": a.cfg.MastodonURL, "parallel": fmt.Sprint(a.cfg.Parallel)}
	return out, names, settings
}

// TestConfigImportReadsTheSame: the converted vigia.yaml makes monitora see the same hosts,
// labels (so the same state keys), thresholds, checks and settings as the old files did.
func TestConfigImportReadsTheSame(t *testing.T) {
	old := t.TempDir()
	t.Setenv("HOME", old)
	w := func(dir, name, body string) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := "VIGIA_LOG=-\nVIGIA_LANG=pt\nWATCH_LABEL=frota\nDISK_PCT=80\nQUIET_START=23:00\nQUIET_END=07:00\nVIGIA_PARALLEL=3\n" +
		"MASTODON_URL=https://social.example\nMASTODON_TARGET=ops\nMASTODON_TOKEN=s3cr3t\n"
	w(old, "watch.env", env)
	w(old, "hosts.list", "# fleet\nlocal runner\nweb-1 web1 big\nweb-2 web2 nofile\nlxc:node1:101 db1 default\nvm:node1:200\n")
	w(old, "profiles.d/big.conf", "DISK_PCT=95\nLOAD_FACTOR=2.5\n")
	w(old, "profiles.d/unused.conf", "MEM_PCT=99\n")
	w(old, "checks.toml", "[[check]]\nname = \"nginx\"\ntype = \"unit\"\nhosts = [\"web1\", \"web2\"]\nunits = [\"nginx\"]\nmin_duration = \"20m\"\n")

	out, code := cli(t, old, "config", "import")
	if code != 0 {
		t.Fatalf("import: %d\n%s", code, out)
	}
	if strings.Contains(out, "s3cr3t") {
		t.Fatal("the import printed a secret")
	}
	body, notes, _ := strings.Cut(out, "note: ")
	if !strings.Contains(notes, `profile "nofile" has no file`) || !strings.Contains(notes, "unused.conf: no host uses it") ||
		!strings.Contains(notes, "remove from watch.env): VIGIA_LANG WATCH_LABEL VIGIA_PARALLEL QUIET_START QUIET_END DISK_PCT\n") {
		t.Errorf("notes: %s", notes)
	}

	nw := t.TempDir()
	// what is left after removing the moved ones: the channels stay, next to their token
	w(nw, "watch.env", "VIGIA_LOG=-\nMASTODON_URL=https://social.example\nMASTODON_TARGET=ops\nMASTODON_TOKEN=s3cr3t\n")
	w(nw, "vigia.yaml", body)
	h1, c1, s1 := view(t, loadApp(t, old))
	a2 := loadApp(t, nw)
	if a2.file.Load() == nil {
		t.Fatal("vigia.yaml not read")
	}
	h2, c2, s2 := view(t, a2)
	if !reflect.DeepEqual(h1, h2) {
		t.Errorf("hosts differ:\nold %+v\nnew %+v", h1, h2)
	}
	if !reflect.DeepEqual(c1, c2) || !reflect.DeepEqual(s1, s2) {
		t.Errorf("checks/settings differ:\n%v %v\n%v %v", c1, s1, c2, s2)
	}
	if out, code := cli(t, nw, "config", "import"); code != 2 || !strings.Contains(out, "already exists") {
		t.Errorf("second import: %d %s", code, out)
	}

	// a label the file cannot hold stops the import: renaming would start the host over
	w(old, "hosts.list", "web-3 # a comment where the label goes\n")
	if out, code := cli(t, old, "config", "import"); code != 1 || !strings.Contains(out, `label "#" cannot go into vigia.yaml`) {
		t.Errorf("bad label: %d %s", code, out)
	}
}

// fakeMasto records Mastodon posts and Kuma pushes; /health answers *healthy.
func fakeMasto(t *testing.T, healthy *bool) (*httptest.Server, func() []string, func() []string) {
	var mu sync.Mutex
	var masto, kuma []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/api/v1/statuses":
			masto = append(masto, string(b))
			fmt.Fprint(w, `{"id":"1"}`)
		case "/push":
			kuma = append(kuma, r.URL.Query().Get("status"))
		case "/health":
			if !*healthy {
				w.WriteHeader(503)
			}
		}
	}))
	t.Cleanup(srv.Close)
	get := func(p *[]string) func() []string {
		return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), *p...) }
	}
	return srv, get(&masto), get(&kuma)
}

func yamlDir(t *testing.T, srvURL string) string {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	_ = os.WriteFile(filepath.Join(dir, "watch.env"), []byte(`VIGIA_LOG=-
MASTODON_URL=`+srvURL+`
MASTODON_TOKEN=tok
MASTODON_TARGET=someone
VIGIA_KUMA_PUSH_URL=`+srvURL+`/push
`), 0o600)
	return dir
}

func yamlBody(srvURL, extra string) string {
	return `settings: {label: test-watch}
thresholds: {disk_pct: 100, disk_inode_pct: 100, mem_pct: 100, load_factor: 10000}
hosts:
  - {alias: local, label: runner}
checks:
  - name: web
    type: http
    hosts: [local]
    url: "` + srvURL + `/health"
    status: 200
` + extra
}

// TestRunFromYAML: a run reads hosts and checks from vigia.yaml (no hosts.list at all), and a
// file ack mutes, survives a recovery (a database ack would be cleared) and cannot be changed
// from the CLI.
func TestRunFromYAML(t *testing.T) {
	healthy := false
	srv, masto, _ := fakeMasto(t, &healthy)
	dir := yamlDir(t, srv.URL)
	_ = os.WriteFile(filepath.Join(dir, "vigia.yaml"), []byte(yamlBody(srv.URL, "")), 0o600)
	if out, code := cli(t, dir, "run", "--dry-run", "--claude-fmt"); code != 0 || !strings.Contains(out, "STATE|runner|web|http|") {
		t.Fatalf("dry run: %d\n%s", code, out)
	}
	_ = os.WriteFile(filepath.Join(dir, "vigia.yaml"), []byte(yamlBody(srv.URL, "acks:\n  - {host: runner, check: web, subject: http, note: known}\n")), 0o600)
	for i := 0; i < 2; i++ {
		if out, code := cli(t, dir, "run"); code != 0 {
			t.Fatalf("run: %d\n%s", code, out)
		}
		healthy = !healthy // bad, then good (recovery clears database acks), then bad again below
	}
	healthy = false
	cli(t, dir, "run")
	for _, m := range masto() {
		if strings.Contains(m, "🔴 runner [web/http]") {
			t.Fatalf("a file ack did not mute (or did not survive the recovery): %q", masto())
		}
	}
	if out, _ := cli(t, dir, "acks"); !strings.Contains(out, "runner") || !strings.Contains(out, "vigia.yaml") {
		t.Errorf("acks: %q", out)
	}
	for _, args := range [][]string{{"unack", "runner", "web", "http"}, {"ack", "runner", "web", "http", "daily"}} {
		if out, code := cli(t, dir, args...); code != 2 || !strings.Contains(out, "tem ack no vigia.yaml") {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, vfile.LastGoodName)); err != nil {
		t.Error("run did not keep the last good copy")
	}
}

// TestConfigRefusedStillAlerts: a broken vigia.yaml runs on the last good copy and says so
// (once, then every storeRenotify, then a recovery when fixed); with no good copy the run does
// not happen but still alerts and sends the heartbeat down (rule 13).
func TestConfigRefusedStillAlerts(t *testing.T) {
	healthy := true
	srv, masto, kuma := fakeMasto(t, &healthy)
	dir := yamlDir(t, srv.URL)
	p := filepath.Join(dir, "vigia.yaml")
	marker := filepath.Join(dir, configMarker)
	_ = os.WriteFile(p, []byte(yamlBody(srv.URL, "")), 0o600)
	cli(t, dir, "run")
	_ = os.WriteFile(p, []byte(yamlBody(srv.URL, "surprise: 1\n")), 0o600)
	if out, code := cli(t, dir, "run", "--claude-fmt"); code != 0 || !strings.Contains(out, "STATE|runner|web|http|OK") {
		t.Fatalf("run on the last good copy: %d\n%s", code, out)
	}
	if m := masto(); len(m) != 1 || !strings.Contains(m[0], "🔴 test-watch [monitora/config] vigia.yaml recusado — rodando com a última cópia boa") {
		t.Fatalf("refused alert: %q", m)
	}
	cli(t, dir, "run")
	if len(masto()) != 1 {
		t.Fatalf("repeated: %q", masto())
	}
	first, _ := os.ReadFile(marker)
	f, _, _ := strings.Cut(strings.TrimSpace(string(first)), "|")
	_ = os.WriteFile(marker, []byte(fmt.Sprintf("%s|%d\n", f, time.Now().Add(-storeRenotify-time.Minute).Unix())), 0o600)
	cli(t, dir, "run")
	if m := masto(); len(m) != 2 || !strings.Contains(m[1], "🔁 (ainda) test-watch [monitora/config]") {
		t.Fatalf("reminder: %q", m)
	}
	_ = os.WriteFile(p, []byte(yamlBody(srv.URL, "")), 0o600)
	cli(t, dir, "run")
	if m := masto(); len(m) != 3 || !strings.Contains(m[2], "✅ (ok) test-watch [monitora/config] vigia.yaml aceito de novo depois de") {
		t.Fatalf("recovery: %q", m)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("marker left behind")
	}

	// no good copy: no run, but an alert and the heartbeat down
	_ = os.Remove(filepath.Join(dir, vfile.LastGoodName))
	_ = os.WriteFile(p, []byte(yamlBody(srv.URL, "surprise: 1\n")), 0o600)
	if out, code := cli(t, dir, "run"); code != 1 || !strings.Contains(out, "surprise") {
		t.Fatalf("run with nothing usable: %d\n%s", code, out)
	}
	if m := masto(); len(m) != 4 || !strings.Contains(m[3], "vigia.yaml recusado e sem cópia boa") {
		t.Fatalf("no copy alert: %q", m)
	}
	if k := kuma(); k[len(k)-1] != "down" {
		t.Errorf("kuma: %v", k)
	}
}

// TestRunIfRequested: the minute timer (`run --if-requested`) is silent with no request (no
// log, no heartbeat, no last run); with one it runs even inside the quiet window, records who
// asked, and consumes the request.
func TestRunIfRequested(t *testing.T) {
	healthy := true
	srv, masto, kuma := fakeMasto(t, &healthy)
	dir := yamlDir(t, srv.URL)
	_ = os.WriteFile(filepath.Join(dir, "vigia.yaml"), []byte(strings.Replace(yamlBody(srv.URL, ""),
		"settings: {label: test-watch}", `settings: {label: test-watch, quiet: {from: "00:00", to: "23:59"}}`, 1)), 0o600)
	if out, code := cli(t, dir, "run", "--if-requested"); code != 0 || out != "" {
		t.Fatalf("no request: %d %q", code, out)
	}
	if len(kuma()) != 0 || len(masto()) != 0 {
		t.Fatalf("no request still sent: %v %v", kuma(), masto())
	}
	target := os.Getenv("VIGIA_DB")
	if target == "" {
		target = filepath.Join(dir, "state.db")
	}
	st, err := state.Open(target, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, ok, _ := st.GetLastRun(); ok {
		t.Fatal("a last run without a run")
	}
	if _, created, err := st.RequestRun("panel:ana", time.Now().Unix()); err != nil || !created {
		t.Fatal(err)
	}
	if out, code := cli(t, dir, "run", "--if-requested", "--claude-fmt"); code != 0 || !strings.Contains(out, "STATE|runner|web|http|OK") {
		t.Fatalf("requested run: %d\n%s", code, out)
	}
	if lr, ok, _ := st.GetLastRun(); !ok || lr.RequestedBy != "panel:ana" || lr.Status != "ok" {
		t.Errorf("last run: %+v", lr)
	}
	if _, ok, _ := st.GetRunRequest(); ok {
		t.Error("request not consumed")
	}
	// the regular run inside the quiet window stays quiet
	if out, code := cli(t, dir, "run", "--claude-fmt"); code != 0 || strings.Contains(out, "STATE|") {
		t.Errorf("regular run in the quiet window measured: %d\n%s", code, out)
	}
}
