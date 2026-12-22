package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/report"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/testdb"
)

func TestCentralStatus(t *testing.T) {
	now := time.Now().Unix()
	rows := []state.Row{
		{Key: state.Key("status", "reach", "ssh"), Label: "status", Check: "reach", Subject: "ssh", State: state.OK},
		{Key: state.Key("web", "mem", "ram"), Label: "web", Check: "mem", Subject: "ram", State: state.Pending, Since: now - 60},
		{Key: state.Key("web", "disk", "/"), Label: "web", Check: "disk", Subject: "/", State: state.Alerting, Since: now - 3600},
		{Key: state.Key("db", "load", "load15"), Label: "db", Check: "load", Subject: "load15", State: state.Alerting, Since: now - 7200},
		{Key: state.Key("db", "disk", "/srv"), Label: "db", Check: "disk", Subject: "/srv", State: state.Alerting, Since: now - 9000},
	}
	acks := map[string]state.Ack{
		state.Key("db", "load", "load15"): {Renotify: state.Mute},
		state.Key("web", "mem", "ram"):    {Renotify: "3600", Until: now + 60},
		state.Key("db", "disk", "/srv"):   {Renotify: state.Mute, Until: now - 1}, // expired
	}
	web := &checks.Host{Host: inventory.Host{Alias: "web-1", Label: "web"}}
	web.Report(checks.Obs{Check: "disk", Subject: "/", Bad: true, Msg: "91% used\x1b[31m", Detail: "SECRET command output"})
	s := centralStatus(time.Unix(now, 0), 3, 5, rows, acks, []*checks.Host{web}, now, centralWatch{})
	if s.Hosts != 3 || s.Checks != 5 || s.Keys != 5 || s.Alerting != 3 || s.Pending != 1 || s.Acked != 2 {
		t.Fatalf("counts: %+v", s)
	}
	order := []string{}
	for _, p := range s.Problems {
		order = append(order, p.Host+" "+p.Check+" "+p.Subject+" "+p.Ack)
	}
	if got := strings.Join(order, ","); got != "db disk /srv ,db load load15 mute,web disk / ,web mem ram renotify" {
		t.Errorf("order and acks: %s", got)
	}
	if s.Problems[2].Info != "91% used[31m" {
		t.Errorf("info: %q", s.Problems[2].Info)
	}
	b, _ := json.Marshal(s)
	if strings.Contains(string(b), "SECRET") || strings.Contains(string(b), "\x1b") {
		t.Errorf("detail or escape sent: %s", b)
	}

	// many problems: cut to the platform's limits, counts kept
	rows = nil
	for i := range 400 {
		rows = append(rows, state.Row{Key: strings.Repeat("k", 10) + string(rune('a'+i%26)) + string(rune('a'+i/26)), Label: strings.Repeat("h", 300),
			Check: "disk", Subject: strings.Repeat("s", 300), State: state.Alerting, Since: now})
	}
	s = centralStatus(time.Unix(now, 0), 1, 1, rows, nil, nil, now, centralWatch{})
	if s.Alerting != 400 || len(s.Problems) > maxCentralProblems || len(s.Problems[0].Host) != maxCentralText {
		t.Errorf("cut: alerting %d, lines %d, host %d", s.Alerting, len(s.Problems), len(s.Problems[0].Host))
	}
	if b, _ := json.Marshal(s); len(b) > report.MaxItemData {
		t.Errorf("item of %d bytes", len(b))
	}
}

// A real run's state reaches the platform: one batch, monitora's component, the token only in
// the header, and what was not taken stays queued for the next run.
func TestReportCentral(t *testing.T) {
	var mu sync.Mutex
	var got []report.Batch
	var auth []string
	status := http.StatusAccepted
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := report.ReadBatch(io.LimitReader(r.Body, 1<<20))
		mu.Lock()
		defer mu.Unlock()
		got, auth = append(got, b), append(auth, r.Header.Get("Authorization"))
		w.WriteHeader(status)
	}))
	defer ts.Close()

	dir := t.TempDir()
	// the token only in worker.env, as deployed (the timer exports nothing)
	if err := os.WriteFile(filepath.Join(dir, "worker.env"), []byte("VIGIA_CENTRAL_TOKEN=vigia_test_secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, f := testConf(t, dir, `settings:
  instance: monitora (test)
  vigia_central: {url: "`+ts.URL+`", token_env: VIGIA_CENTRAL_TOKEN}
thresholds: {disk_pct: 77}
hosts: [{alias: web-1, label: web}]
checks:
  - {name: site, type: http, hosts: [web-1], url: "https://site.example/health", status: 200}
`, "MONITORA_DB="+testdb.Target(t, dir), "MONITORA_LOG=-")
	st, err := state.Open(cfg.DB, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Put(state.Key("web", "disk", "/"), "web", "disk", "/", state.Entry{State: state.Alerting, Since: time.Now().Unix() - 60}, 1); err != nil {
		t.Fatal(err)
	}
	a := newApp(cfg, f)
	a.quiet = true

	status = http.StatusServiceUnavailable // the platform is away: queued
	a.reportCentral(st, nil, 1, 4, time.Now())
	status = http.StatusAccepted
	a.reportCentral(st, nil, 1, 4, time.Now()) // the next run replaces the queued state and sends it
	mu.Lock()
	defer mu.Unlock()
	// the batch the platform missed goes again, then this run's state
	if len(got) != 3 || got[1].BatchID != got[0].BatchID {
		t.Fatalf("%d batches", len(got))
	}
	b := got[2]
	if b.Component != "monitora" || b.Instance != "monitora (test)" || len(b.Items) != 1 || auth[2] != "Bearer vigia_test_secret" {
		t.Fatalf("batch: %s %q %d items, auth %q", b.Component, b.Instance, len(b.Items), auth[2])
	}
	it := b.Items[0]
	var s report.MonitoraStatus
	if err := json.Unmarshal(it.Data, &s); err != nil || it.Kind != report.KindMonitoraStatus || it.Key != report.MonitoraStatusKey {
		t.Fatalf("item %s/%s: %v", it.Kind, it.Key, err)
	}
	if s.Alerting != 1 || s.Keys != 1 || s.Checks != 4 || len(s.Problems) != 1 || s.Problems[0].Host != "web" {
		t.Errorf("status: %+v", s)
	}
	// what monitora watches (decision 0011): every built-in, the limits in use, the declared counts
	if len(s.Watches) != len(checks.Registered()) || s.Watches[0].Check != "reach" {
		t.Fatalf("watches: %+v", s.Watches)
	}
	var disk report.MonitoraWatch
	for _, w := range s.Watches {
		if w.Check == "disk · inode" {
			disk = w
		}
		if w.What.En == "" || w.What.Pt == "" || w.Alert.En == "" || w.Alert.Pt == "" || strings.Contains(w.Alert.En+w.Alert.Pt, "{") {
			t.Errorf("watch %s: %+v", w.Check, w)
		}
	}
	if !strings.Contains(disk.Alert.En, "77%") || !strings.Contains(disk.Alert.Pt, "77%") {
		t.Errorf("disk's limit as configured: %+v", disk.Alert)
	}
	declared := map[string]int{}
	for _, d := range s.Declared {
		declared[d.Type] = d.Count
	}
	if declared["http"] != 1 || declared["unit"] != 0 || len(s.Declared) != len(declaredTypes) {
		t.Errorf("declared: %+v", s.Declared)
	}
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM report_queue`).Scan(&n); err != nil || n != 0 {
		t.Errorf("queue after a taken batch: %d (%v)", n, err)
	}
}

// Reporting off by default; a token variable outside VIGIA_CENTRAL_* is refused.
func TestCentralSettings(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir, nil)
	if err != nil || cfg.Central().Enabled() {
		t.Fatalf("default: %v %v", err, cfg.Central())
	}
	central := func(url, env string) error {
		_, err := config.LoadWith(dir, nil, &config.Overlay{Vars: map[string]string{"MONITORA_CENTRAL_URL": url, "MONITORA_CENTRAL_TOKEN_ENV": env}})
		return err
	}
	if err := central("https://central.example", "MONITORA_MASTODON_TOKEN"); err == nil {
		t.Error("a token from another variable accepted")
	}
	if err := central("http://central.example", "VIGIA_CENTRAL_TOKEN"); err == nil {
		t.Error("plain http accepted")
	}
	if err := central("https://central.example", "VIGIA_CENTRAL_TOKEN"); err != nil {
		t.Error(err)
	}
}

// A run in the quiet window measures nothing (no SSH here) but still sends the stored state.
func TestReportCentralQuiet(t *testing.T) {
	var mu sync.Mutex
	var got []report.Batch
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := report.ReadBatch(io.LimitReader(r.Body, 1<<20))
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer ts.Close()
	dir := t.TempDir()
	now := time.Now()
	writeConf(t, dir, `settings:
  quiet: {from: "`+now.Add(-time.Hour).Format("15:04")+`", to: "`+now.Add(time.Hour).Format("15:04")+`"}
  vigia_central: {url: "`+ts.URL+`", token_env: VIGIA_CENTRAL_TOKEN}
hosts: [{alias: web-1, label: web}, {alias: db-1, label: db}]
`, "MONITORA_LOG=-\nMONITORA_DB="+testdb.Target(t, dir)+"\n")
	t.Setenv("VIGIA_CENTRAL_TOKEN", "vigia_test_secret")
	if code := run([]string{"run", "--dir", dir}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("run: %d", code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || len(got[0].Items) != 1 {
		t.Fatalf("%d batches", len(got))
	}
	var s report.MonitoraStatus
	if err := json.Unmarshal(got[0].Items[0].Data, &s); err != nil || s.Hosts != 2 {
		t.Errorf("status: %+v %v", s, err)
	}
}

// reportFiles are the files of the reporting part, in the four packages it plugs into
// (internal/sweep/report.go is the terminal report, not this).
var reportFiles = []string{"report.go", "report_test.go", "internal/config/report.go", "internal/state/report.go",
	"internal/vfile/report.go"}

// reportless is how TestBuildsWithoutReport runs the app without reporting: `monitora config`
// on a temporary directory, which reads the whole config and opens nothing remote.
func reportless(t *testing.T, dir string) (env, args []string) {
	for name, body := range map[string]string{"monitora.yaml": "hosts: [{alias: local, label: runner}]\n", "worker.env": "MONITORA_LOG=-\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"HOME=" + dir, "MONITORA_DB=" + filepath.Join(dir, "state.db"), "MONITORA_CONFIG="}, []string{"config", "--dir", dir}
}

// TestBuildsWithoutReport removes reporting as report.go says (reportFiles deleted, the lines
// marked "remove this line with report.go" dropped), then vets every package with its tests,
// builds the app and runs it (reportless): the part plugs in from its init and nothing else
// needs it, goweb/report included.
func TestBuildsWithoutReport(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil || testing.Short() {
		t.Skip("needs the go command (and not -short): it builds the app")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	replace := map[string]string{}
	for _, f := range reportFiles {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Fatalf("%s: %v (reportFiles is out of date)", f, err)
		}
		replace[filepath.Join(root, f)] = "" // deleted
	}
	marked := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if _, gone := replace[path]; gone {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var kept []string
		for _, l := range strings.SplitAfter(string(b), "\n") {
			if strings.HasSuffix(strings.TrimSpace(l), "// remove this line with report.go") {
				marked++
				continue
			}
			kept = append(kept, l)
		}
		if len(kept) == len(strings.SplitAfter(string(b), "\n")) {
			return nil
		}
		out := filepath.Join(dir, fmt.Sprintf("%d.go", len(replace)))
		replace[path] = out
		return os.WriteFile(out, []byte(strings.Join(kept, "")), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if marked == 0 {
		t.Fatal("no line marked \"remove this line with report.go\"")
	}
	overlay, _ := json.Marshal(map[string]any{"Replace": replace})
	ov := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(ov, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	env, args := reportless(t, dir)
	run := func(env []string, name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), env...)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", filepath.Base(name), strings.Join(args, " "), err, b)
		}
		return string(b)
	}
	if deps := run(nil, goBin, "list", "-overlay", ov, "-deps", "."); strings.Contains(deps, "goweb/report") {
		t.Fatal("without report.go the app still depends on goweb/report")
	}
	run(nil, goBin, "vet", "-overlay", ov, "./...")
	bin := filepath.Join(dir, "app")
	run(nil, goBin, "build", "-overlay", ov, "-o", bin, ".")
	run(env, bin, args...) // the environment only for the app: the go commands keep theirs
}
