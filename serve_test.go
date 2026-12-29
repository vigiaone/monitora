package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/base/goweb/probe"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/testdb"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

// apiYAML is apiWorld's fleet.
const apiYAML = `settings: {lang: en}
hosts:
  - {alias: local, label: status}
  - {alias: web-1, label: web}
  - {alias: db-1, label: db}
checks:
  - {name: site, type: http, hosts: [local], url: "https://user:pass@site.example/health?token=SECRET"}
`

// apiWorld: a monitora directory with an inventory, a declared check carrying a secret in its
// URL, a stored state and one ack; and the API on top of it.
func apiWorld(t *testing.T) (*httptest.Server, *server, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	cfg, f := testConf(t, dir, apiYAML, "MONITORA_DB="+testdb.Target(t, dir))
	st, err := state.Open(cfg.DB, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	put := func(label, check, subject, s string, since int64) {
		if err := st.Put(state.Key(label, check, subject), label, check, subject, state.Entry{State: s, Since: since, LastNotify: since}, 1); err != nil {
			t.Fatal(err)
		}
	}
	put("status", "reach", "ssh", state.OK, 0)
	put("web", "disk", "/", state.Alerting, now-3600)
	put("web", "mem", "ram", state.Pending, now-60)
	put("db", "load", "load15", state.Alerting, now-7200)
	if err := st.PutAck(state.Ack{Key: state.Key("db", "load", "load15"), Renotify: "mute", Label: "db", Check: "load", Subject: "load15", Created: "2026-12-16 01:00"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutMessage(state.Key("web", "disk", "/"), "93% used <b>"); err != nil {
		t.Fatal(err)
	}
	// an expired ack: left out, and never deleted by a read
	if err := st.PutAck(state.Ack{Key: state.Key("web", "mem", "ram"), Renotify: "3600", Until: now - 10, Label: "web", Check: "mem", Subject: "ram", Created: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.NextRun(); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLastRun(state.LastRun{At: now - 120, Status: "ok", Hosts: 3, Checks: 5, Events: 1, Run: 1}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	a := newApp(cfg, f)
	s := &server{app: a, tk: a.tokens(), now: time.Now, probes: probe.New()}
	s.probes.Check("database", s.ping)
	// a request with a token records its last use in the background: wait for that write
	// before TempDir removes the directory (registered first, so it runs after the server closes)
	t.Cleanup(s.tk.Wait)
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	tok, _, err := s.tk.Create("cve-watch", "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	return ts, s, tok
}

func apiGet(t *testing.T, url, tok string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%s: not JSON (%d): %s", url, resp.StatusCode, b)
	}
	return resp.StatusCode, v
}

// openapi.yaml lists exactly the routes served; everything but the document needs a token.
func TestAPIContract(t *testing.T) {
	ts, s, _ := apiWorld(t)
	// without the panel the three writes are not served (TestAPIContractWithPanel: all are)
	d := api.CheckSpec(openapiDoc, s.routes(http.NewServeMux()).Routes())
	if strings.Join(d, "\n") != "not served: DELETE /api/v1/acks/{key}\nnot served: POST /api/v1/acks\nnot served: POST /api/v1/runs" {
		t.Fatalf("openapi.yaml and the routes differ:\n%s", strings.Join(d, "\n"))
	}
	if code, v := apiGet(t, ts.URL+"/api/v1/openapi.json", ""); code != 200 || v["openapi"] != "3.1.0" {
		t.Fatalf("openapi.json: %d", code)
	}
	for _, p := range []string{"hosts", "states", "problems", "checks", "acks", "health", "nothing"} {
		if code, v := apiGet(t, ts.URL+"/api/v1/"+p, ""); code != 401 || v["error"] != "unauthorized" {
			t.Errorf("%s without a token: %d %v", p, code, v)
		}
	}
	if code, _ := apiGet(t, ts.URL+"/api/v1/hosts", "vigia_0000000000000000_bad"); code != 401 {
		t.Errorf("bad token: %d", code)
	}
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("healthz: %v %v", err, resp)
	}
}

func TestAPIReads(t *testing.T) {
	ts, s, tok := apiWorld(t)
	code, v := apiGet(t, ts.URL+"/api/v1/hosts", tok)
	hosts, _ := v["hosts"].([]any)
	if code != 200 || len(hosts) != 3 {
		t.Fatalf("hosts: %d %v", code, v)
	}
	if h := hosts[1].(map[string]any); h["label"] != "web" || h["status"] != "ALERTING" || h["problems"] != 2.0 {
		t.Fatalf("web: %v", h)
	}
	if h := hosts[0].(map[string]any); h["status"] != "OK" || h["keys"] != 1.0 {
		t.Fatalf("status host: %v", h)
	}

	_, v = apiGet(t, ts.URL+"/api/v1/problems", tok)
	ps := v["problems"].([]any)
	if v["alerting"] != 2.0 || v["pending"] != 1.0 || len(ps) != 3 {
		t.Fatalf("problems: %v", v)
	}
	first := ps[0].(map[string]any)
	if first["host"] != "db" || first["since"] == nil || first["ack"].(map[string]any)["mode"] != "mute" {
		t.Fatalf("oldest alerting first, with its ack: %v", first)
	}
	if last := ps[2].(map[string]any); last["state"] != "PENDING" || last["ack"] != nil {
		t.Fatalf("pending last, expired ack left out: %v", last)
	}

	if _, v = apiGet(t, ts.URL+"/api/v1/states?host=web&limit=1", tok); v["total"] != 2.0 || len(v["states"].([]any)) != 1 {
		t.Fatalf("states filtered: %v", v)
	}
	if first := v["states"].([]any)[0].(map[string]any); first["message"] != "93% used <b>" {
		t.Fatalf("message: %v", first)
	}
	if _, v = apiGet(t, ts.URL+"/api/v1/states?state=OK", tok); v["total"] != 1.0 ||
		v["states"].([]any)[0].(map[string]any)["since"] != nil {
		t.Fatalf("OK has no since: %v", v)
	}

	code, v = apiGet(t, ts.URL+"/api/v1/checks", tok)
	body, _ := json.Marshal(v)
	if code != 200 || strings.Contains(string(body), "SECRET") || strings.Contains(string(body), "pass") ||
		!strings.Contains(string(body), `"url":"https://site.example/health"`) {
		t.Fatalf("checks (the URL must be reduced): %s", body)
	}
	if n := len(v["checks"].([]any)); n != len(checks.Builtins())+1 { // the built-ins + site
		t.Fatalf("checks: %d", n)
	}

	_, v = apiGet(t, ts.URL+"/api/v1/acks", tok)
	if acks := v["acks"].([]any); len(acks) != 1 || acks[0].(map[string]any)["host"] != "db" {
		t.Fatalf("acks: %v", v)
	}
	// the expired ack is still in the store: the API never writes
	st, _ := state.Open(s.app.cfg.DB, true)
	all, _ := st.Acks()
	st.Close()
	if len(all) != 2 {
		t.Fatalf("a read deleted an ack: %d left", len(all))
	}

	code, v = apiGet(t, ts.URL+"/api/v1/health", tok)
	if code != 200 || v["status"] != "ok" || v["app"] != "monitora" {
		t.Fatalf("health: %d %v", code, v)
	}
	s.now = func() time.Time { return time.Now().Add(time.Hour) }
	if _, v = apiGet(t, ts.URL+"/api/v1/health", tok); v["status"] != "degraded" {
		t.Fatalf("late run: %v", v)
	}

	for _, bad := range []string{"?state=BAD", "?limit=0", "?host=a%20b", "?check=" + strings.Repeat("x", 101)} {
		if code, v := apiGet(t, ts.URL+"/api/v1/states"+bad, tok); code != 400 || v["error"] != "bad_parameter" {
			t.Errorf("%s: %d", bad, code)
		}
	}
}

// Before any run the API answers with empty lists and a degraded health, never an error.
func TestAPIBeforeFirstRun(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	cfg, f := testConf(t, dir, "hosts: [{alias: web-1}]\n", "MONITORA_DB="+testdb.Target(t, dir))
	a := newApp(cfg, f)
	s := &server{app: a, tk: a.tokens(), now: time.Now, probes: probe.New()}
	s.probes.Check("database", s.ping)
	// a request with a token records its last use in the background: wait for that write
	// before TempDir removes the directory (registered first, so it runs after the server closes)
	t.Cleanup(s.tk.Wait)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	tok, _, _ := s.tk.Create("x", "test", 0)
	if code, v := apiGet(t, ts.URL+"/api/v1/problems", tok); code != 200 || len(v["problems"].([]any)) != 0 {
		t.Fatalf("problems: %d %v", code, v)
	}
	if code, v := apiGet(t, ts.URL+"/api/v1/health", tok); code != 200 || v["status"] != "degraded" {
		t.Fatalf("health: %d %v", code, v)
	}
	if _, err := os.Stat(cfg.DB); err == nil && !testdb.Postgres() {
		t.Fatal("serve created the database")
	}
}

// TestAPIFollowsVigiaYAML: serve reads monitora.yaml on every request (a pipeline's change shows
// without a restart), marks the file's acks read-only, falls back to the last good copy, never
// writes that copy, and keeps what it had when nothing passes.
func TestAPIFollowsVigiaYAML(t *testing.T) {
	ts, s, tok := apiWorld(t)
	dir := s.app.cfg.Dir
	p := filepath.Join(dir, "monitora.yaml")
	if _, v := apiGet(t, ts.URL+"/api/v1/hosts", tok); len(v["hosts"].([]any)) != 3 {
		t.Fatalf("hosts before the change: %v", v)
	}
	yml := "hosts:\n  - {alias: web-1, label: web}\n  - {alias: cache-1, label: cache}\nacks:\n  - {host: web, check: disk, subject: /, mode: daily}\n"
	_ = os.WriteFile(p, []byte(yml), 0o600)
	_, v := apiGet(t, ts.URL+"/api/v1/hosts", tok)
	if hs := v["hosts"].([]any); len(hs) != 2 || hs[1].(map[string]any)["label"] != "cache" {
		t.Fatalf("hosts after the file: %v", v)
	}
	_, v = apiGet(t, ts.URL+"/api/v1/acks", tok)
	found := false
	for _, a := range v["acks"].([]any) {
		m := a.(map[string]any)
		if m["host"] == "web" && m["check"] == "disk" {
			found = m["read_only"] == true && m["mode"] == "86400"
		}
		if m["host"] == "db" && m["read_only"] != false {
			t.Errorf("database ack marked read-only: %v", m)
		}
	}
	if !found {
		t.Errorf("file ack: %v", v)
	}
	_, v = apiGet(t, ts.URL+"/api/v1/config", tok)
	if v["source"] != "file" || v["from_last_good"] != false || len(v["digest"].(string)) != 16 {
		t.Errorf("config: %v", v)
	}
	if _, err := os.Stat(filepath.Join(dir, vfile.LastGoodName)); err == nil {
		t.Error("serve wrote the last good copy")
	}
	// broken, no copy: the API keeps the file it had
	_ = os.WriteFile(p, []byte("hosts: [{alias: \"no good\"}]\n"), 0o600)
	if _, v = apiGet(t, ts.URL+"/api/v1/hosts", tok); len(v["hosts"].([]any)) != 2 {
		t.Errorf("hosts with a broken file: %v", v)
	}
	// broken, with a copy (the runner keeps one): the copy, and the API says so
	_ = os.WriteFile(filepath.Join(dir, vfile.LastGoodName), []byte("hosts:\n  - {alias: only-1}\n"), 0o600)
	if _, v = apiGet(t, ts.URL+"/api/v1/hosts", tok); len(v["hosts"].([]any)) != 1 {
		t.Errorf("hosts from the copy: %v", v)
	}
	if _, v = apiGet(t, ts.URL+"/api/v1/config", tok); v["from_last_good"] != true {
		t.Errorf("config from the copy: %v", v)
	}
}

// The container healthcheck must follow MONITORA_LISTEN, whatever form it takes.
func TestHealthURL(t *testing.T) {
	for listen, want := range map[string]string{
		":8080":          "http://127.0.0.1:8080/healthz",
		"0.0.0.0:9000":   "http://127.0.0.1:9000/healthz",
		"[::]:9000":      "http://127.0.0.1:9000/healthz",
		"127.0.0.1:7000": "http://127.0.0.1:7000/healthz",
		"[::1]:7000":     "http://[::1]:7000/healthz",
		"10.0.0.5:8080":  "http://10.0.0.5:8080/healthz",
	} {
		got, err := healthURL(listen)
		if err != nil || got != want {
			t.Errorf("healthURL(%q) = %q, %v; want %q", listen, got, err, want)
		}
	}
	if _, err := healthURL("8080"); err == nil {
		t.Error("a bare port without ':' must be rejected")
	}
}
