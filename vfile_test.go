package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

// TestFormerSettingRefusesTheStart: 3.0 reads settings only from monitora.yaml. A former setting
// left in worker.env (or the environment) stops run, serve and config with the variable and its
// key, never the value, and a real run still alerts through the channels the file names.
func TestFormerSettingRefusesTheStart(t *testing.T) {
	healthy := true
	srv, masto, _ := fakeMasto(t, &healthy)
	dir := yamlDir(t, srv.URL)
	_ = os.WriteFile(filepath.Join(dir, "monitora.yaml"), []byte(yamlBody(srv.URL, "")), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "worker.env"), []byte("MONITORA_LOG=-\nMONITORA_MASTODON_TOKEN=tok\nNTFY_URL=https://ntfy.example/v4lu3\n"), 0o600)
	for _, args := range [][]string{{"config"}, {"serve"}, {"run", "--dry-run"}, {"run"}} {
		out, code := cli(t, dir, args...)
		if code != 1 || !strings.Contains(out, "NTFY_URL is set in worker.env: since 3.0 it is settings.ntfy.url") || strings.Contains(out, "v4lu3") {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
	if m := masto(); len(m) != 1 || !strings.Contains(m[0], "monitora.yaml recusado e sem cópia boa") {
		t.Errorf("the refused start did not alert: %q", m)
	}
	t.Setenv("MONITORA_LANG", "pt")
	_ = os.WriteFile(filepath.Join(dir, "worker.env"), []byte("MONITORA_LOG=-\nMONITORA_MASTODON_TOKEN=tok\n"), 0o600)
	if out, code := cli(t, dir, "config"); code != 1 || !strings.Contains(out, "MONITORA_LANG is set in the environment: since 3.0 it is settings.lang") {
		t.Errorf("from the environment: %d %q", code, out)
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
	_ = os.WriteFile(filepath.Join(dir, "worker.env"), []byte(`MONITORA_LOG=-
MONITORA_MASTODON_TOKEN=tok
MONITORA_KUMA_PUSH_URL=`+srvURL+`/push
`), 0o600)
	return dir
}

func yamlBody(srvURL, extra string) string {
	return `settings: {label: test-watch, lang: pt, mastodon: {url: "` + srvURL + `", target: someone}}
thresholds: {disk_pct: 100, disk_inode_pct: 100, mem_pct: 100, load_factor: 10000, packages_security_days: 0, packages_lists_days: 0, reboot_days: 0}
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

// TestRunFromYAML: a run reads hosts and checks from monitora.yaml (no hosts.list at all), and a
// file ack mutes, survives a recovery (a database ack would be cleared) and cannot be changed
// from the CLI.
func TestRunFromYAML(t *testing.T) {
	healthy := false
	srv, masto, _ := fakeMasto(t, &healthy)
	dir := yamlDir(t, srv.URL)
	_ = os.WriteFile(filepath.Join(dir, "monitora.yaml"), []byte(yamlBody(srv.URL, "")), 0o600)
	if out, code := cli(t, dir, "run", "--dry-run", "--claude-fmt"); code != 0 || !strings.Contains(out, "STATE|runner|web|http|") {
		t.Fatalf("dry run: %d\n%s", code, out)
	}
	_ = os.WriteFile(filepath.Join(dir, "monitora.yaml"), []byte(yamlBody(srv.URL, "acks:\n  - {host: runner, check: web, subject: http, note: known}\n")), 0o600)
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
	if out, _ := cli(t, dir, "acks"); !strings.Contains(out, "runner") || !strings.Contains(out, "monitora.yaml") {
		t.Errorf("acks: %q", out)
	}
	for _, args := range [][]string{{"unack", "runner", "web", "http"}, {"ack", "runner", "web", "http", "daily"}} {
		if out, code := cli(t, dir, args...); code != 2 || !strings.Contains(out, "tem ack no monitora.yaml") {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, vfile.LastGoodName)); err != nil {
		t.Error("run did not keep the last good copy")
	}
}

// TestConfigRefusedStillAlerts: a broken monitora.yaml runs on the last good copy and says so
// (once, then every storeRenotify, then a recovery when fixed); with no good copy the run does
// not happen but still alerts and sends the heartbeat down (rule 13).
func TestConfigRefusedStillAlerts(t *testing.T) {
	healthy := true
	srv, masto, kuma := fakeMasto(t, &healthy)
	dir := yamlDir(t, srv.URL)
	p := filepath.Join(dir, "monitora.yaml")
	marker := filepath.Join(dir, configMarker)
	_ = os.WriteFile(p, []byte(yamlBody(srv.URL, "")), 0o600)
	cli(t, dir, "run")
	_ = os.WriteFile(p, []byte(yamlBody(srv.URL, "surprise: 1\n")), 0o600)
	if out, code := cli(t, dir, "run", "--claude-fmt"); code != 0 || !strings.Contains(out, "STATE|runner|web|http|OK") {
		t.Fatalf("run on the last good copy: %d\n%s", code, out)
	}
	if m := masto(); len(m) != 1 || !strings.Contains(m[0], "🔴 test-watch [monitora/config] monitora.yaml recusado — rodando com a última cópia boa") {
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
	if m := masto(); len(m) != 3 || !strings.Contains(m[2], "✅ (ok) test-watch [monitora/config] monitora.yaml aceito de novo depois de") {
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
	if m := masto(); len(m) != 4 || !strings.Contains(m[3], "monitora.yaml recusado e sem cópia boa") {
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
	_ = os.WriteFile(filepath.Join(dir, "monitora.yaml"), []byte(strings.Replace(yamlBody(srv.URL, ""),
		"settings: {label: test-watch,", `settings: {quiet: {from: "00:00", to: "23:59"}, label: test-watch,`, 1)), 0o600)
	if out, code := cli(t, dir, "run", "--if-requested"); code != 0 || out != "" {
		t.Fatalf("no request: %d %q", code, out)
	}
	if len(kuma()) != 0 || len(masto()) != 0 {
		t.Fatalf("no request still sent: %v %v", kuma(), masto())
	}
	target := os.Getenv("MONITORA_DB")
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

// TestRegisteredThresholdsInTheFile: a threshold a check registered (decision 0011) is a key
// under thresholds and profiles like the built-in ones; a key no check registered, or a value
// its kind refuses, refuses the file.
func TestRegisteredThresholdsInTheFile(t *testing.T) {
	f, err := vfile.Parse([]byte("hosts: [{alias: a}]\nthresholds: {files_pct: 70}\nprofiles: {big: {files_pct: 95}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Overlay().Vars["FILES_PCT"]; got != "70" {
		t.Fatalf("FILES_PCT = %q", got)
	}
	for name, body := range map[string]string{
		"unknown key":      "hosts: [{alias: a}]\nthresholds: {files_pctx: 70}\n",
		"bad value":        "hosts: [{alias: a}]\nthresholds: {files_pct: lots}\n",
		"in a profile too": "hosts: [{alias: a}]\nprofiles: {big: {nope_pct: 1}}\n",
	} {
		if _, err := vfile.Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
