package main

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/base/goweb/auth"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
)

// testProviders is the panel's providers file in the tests: local accounts only, no TOTP.
const testProviders = `auth:
  providers:
    - {id: local, type: local, label: Local, totp_level: "off"}
`

// panelWorld is apiWorld's fleet behind the panel: a TLS server, a local account at level
// (signed in through the real form) and its client. anon follows no redirect.
type panelWorld struct {
	ts          *httptest.Server
	s           *server
	user, anon  *http.Client
	readToken   string
	dir, dbPath string
}

func newPanelWorld(t *testing.T, level string) *panelWorld {
	t.Helper()
	_, base, readTok := apiWorld(t)
	dir := base.app.cfg.Dir
	ts := httptest.NewUnstartedServer(nil)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	// the sign-in as deployed: goweb's providers file named in monitora.yaml, its secrets in
	// worker.env (where `monitora user` finds them too)
	if err := os.WriteFile(filepath.Join(dir, "auth.yaml"), []byte(testProviders), 0o600); err != nil {
		t.Fatal(err)
	}
	writeConf(t, dir, apiYAML, "MONITORA_DB="+base.app.cfg.DB+"\nMONITORA_SECRET="+strings.Repeat("s", 32)+"\nMONITORA_AUTH_KEY="+strings.Repeat("k", 32)+"\n")
	cfg, f := testConf(t, dir, apiYAML+"panel:\n  base_url: "+ts.URL+"\n  sign_in: {providers_file: auth.yaml}\n")
	a := newApp(cfg, f)
	l, closeAuth, err := a.localAccounts()
	if err != nil {
		t.Fatal(err)
	}
	defer closeAuth()
	if err := auth.RunCLI(l.Store, []string{"add", "ana", level, "--password-stdin"}, strings.NewReader("a good long password\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	s, err := a.newServer()
	if err != nil {
		t.Fatal(err)
	}
	if s.auth == nil {
		t.Fatal("no sign-in with MONITORA_BASE_URL set")
	}
	ts.Config.Handler = s.handler()
	jar, _ := cookiejar.New(nil)
	user := ts.Client()
	user.Jar = jar
	anon := &http.Client{Transport: ts.Client().Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	w := &panelWorld{ts: ts, s: s, user: user, anon: anon, readToken: readTok, dir: dir, dbPath: cfg.DB}
	res := w.post(t, user, "/login", url.Values{"name": {"ana"}, "password": {"a good long password"}, "next": {"/"}})
	if res.StatusCode != 200 {
		t.Fatalf("sign-in: %d", res.StatusCode)
	}
	return w
}

func (w *panelWorld) get(t *testing.T, c *http.Client, path string) (*http.Response, string) {
	t.Helper()
	res, err := c.Get(w.ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func (w *panelWorld) post(t *testing.T, c *http.Client, path string, v url.Values) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, w.ts.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res
}

var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// form posts a page's form: it reads the CSRF field from the page first, as a browser would.
func (w *panelWorld) form(t *testing.T, page, action string, v url.Values) *http.Response {
	t.Helper()
	_, body := w.get(t, w.user, page)
	m := csrfRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("%s has no CSRF field:\n%s", page, body)
	}
	v.Set("csrf", m[1])
	return w.post(t, w.user, action, v)
}

func (w *panelWorld) store(t *testing.T) *state.Store {
	t.Helper()
	st, err := state.Open(w.dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestPanelNeedsSignIn: every page but the assets, release notes and health needs a session.
func TestPanelNeedsSignIn(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	for _, p := range []string{"/", "/hosts", "/states", "/states?host=web", "/acks", "/checks", "/config"} {
		res, _ := w.get(t, w.anon, p)
		if res.StatusCode != http.StatusFound || !strings.HasPrefix(res.Header.Get("Location"), "/login") {
			t.Errorf("%s signed out: %d %s", p, res.StatusCode, res.Header.Get("Location"))
		}
	}
	for _, p := range []string{"/assets/style.css", "/assets/monitora.css", "/release-notes", "/release-notes.json", "/healthz", "/login", "/robots.txt"} {
		if res, _ := w.get(t, w.anon, p); res.StatusCode != 200 {
			t.Errorf("%s signed out: %d", p, res.StatusCode)
		}
	}
	if res := w.post(t, w.anon, "/run", url.Values{}); res.StatusCode == http.StatusSeeOther && strings.Contains(res.Header.Get("Location"), "requested") {
		t.Error("an anonymous POST requested a run")
	}
}

// TestPanelPages: every page renders for a viewer, in both languages, with the family's
// headers and nothing inline; a viewer sees no forms and cannot post.
func TestPanelPages(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	inline := regexp.MustCompile(`(?i)<script>|<script\s+[^>]*>[^<]|style=|\son[a-z]+=`)
	scriptTag := regexp.MustCompile(`(?i)<script\b[^>]*>`)
	for _, lang := range []string{"pt", "en"} {
		for _, p := range []string{"/", "/hosts", "/states", "/states?host=web&state=ALERTING", "/acks", "/checks", "/config", "/release-notes", "/api-docs", "/nope"} {
			res, body := w.get(t, w.user, p+map[bool]string{true: "&", false: "?"}[strings.Contains(p, "?")]+"lang="+lang)
			want := 200
			if p == "/nope" {
				want = 404
			}
			if res.StatusCode != want {
				t.Errorf("%s %s: %d", lang, p, res.StatusCode)
			}
			if csp := res.Header.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
				t.Errorf("%s CSP %q", p, csp)
			}
			if inline.MatchString(body) {
				t.Errorf("%s has something inline", p)
			}
			for _, tag := range scriptTag.FindAllString(body, -1) { // only the app's own files
				if tag != `<script src="/api-docs.js">` {
					t.Errorf("%s loads %s", p, tag)
				}
			}
			if !strings.Contains(body, `<html lang="`+lang+`" data-family="gcn">`) || !strings.Contains(body, "monitora "+version) {
				t.Errorf("%s %s: not the family's page", lang, p)
			}
			if strings.Contains(body, `action="/ack"`) || strings.Contains(body, `action="/run"`) {
				t.Errorf("%s: a viewer sees an editor's form", p)
			}
		}
	}
	_, body := w.get(t, w.user, "/?lang=en")
	// the family's header: release notes, the account, sign-out; accounts only for admins
	if !strings.Contains(body, `href="/account"`) || !strings.Contains(body, `action="/logout"`) || !strings.Contains(body, `href="/release-notes"`) || strings.Contains(body, `href="/admin/users"`) {
		t.Error("header: account, sign-out and release notes for everyone, accounts for admins only")
	}
	for _, want := range []string{"alerting", ">web<", "/", ">db<", "muted"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	if res := w.post(t, w.user, "/run", url.Values{}); res.StatusCode != http.StatusForbidden {
		t.Errorf("viewer POST /run: %d", res.StatusCode)
	}
	if _, ok, _ := w.store(t).GetRunRequest(); ok {
		t.Error("a viewer requested a run")
	}
}

// TestPanelFeedback: the links to Relata are on every page, with the version and the language, and
// panel.feedback turns them off or points them at another Relata.
func TestPanelFeedback(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	for _, p := range []string{"/", "/release-notes", "/nope"} {
		_, body := w.get(t, w.user, p+"?lang=pt")
		for _, what := range []string{"new", "feature"} {
			if !strings.Contains(body, `href="https://relata.gutocarvalho.net/`+what+`/monitora?lang=pt&amp;v=`+version+`" target="_blank" rel="noopener noreferrer"`) {
				t.Errorf("%s has no link to %s", p, what)
			}
		}
	}
	load := func(y string) {
		cfg, _ := testConf(t, w.dir, apiYAML+"panel:\n  base_url: "+w.ts.URL+"\n  sign_in: {providers_file: auth.yaml}\n"+y)
		w.s.app.cfg.Feedback = cfg.Feedback
	}
	if _, body := w.get(t, w.ts.Client(), "/login?lang=pt"); strings.Count(body, "report-top") != 1 || strings.Count(body, `<section class="report"`) != 1 || !strings.Contains(body, `/new/monitora?lang=pt`) {
		t.Error("the sign-in page does not say where to report")
	}
	load("  feedback: {show: false}\n")
	if _, body := w.get(t, w.user, "/"); strings.Contains(body, "relata.gutocarvalho.net") || strings.Contains(body, `class="report"`) {
		t.Error("turned off, and still there")
	}
	if _, body := w.get(t, w.ts.Client(), "/login"); strings.Contains(body, "report-top") {
		t.Error("turned off, and still on the sign-in page")
	}
	load("  feedback: {url: \"https://relata.example.org\"}\n")
	if _, body := w.get(t, w.user, "/"); !strings.Contains(body, `href="https://relata.example.org/new/monitora?`) || strings.Contains(body, "relata.gutocarvalho.net") {
		t.Error("another Relata is not used")
	}
}

// TestPanelEditorActs: an editor acks a stored key (who is kept), removes it, cannot touch the
// file's ack or a key that does not exist, and asks for a run once.
func TestPanelEditorActs(t *testing.T) {
	w := newPanelWorld(t, "editor")
	_ = os.WriteFile(filepath.Join(w.dir, "monitora.yaml"), []byte("hosts:\n  - {alias: web-1, label: web}\n  - {alias: db-1, label: db}\nacks:\n  - {host: db, check: load, subject: load15}\n"), 0o600)
	w.s.app.filePath = filepath.Join(w.dir, "monitora.yaml")
	key := state.Key("web", "disk", "/")
	loc := func(res *http.Response) string { return res.Header.Get("Location") }
	noFollow := func() {
		w.user.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	noFollow()

	if res := w.form(t, "/", "/ack", url.Values{"key": {key}, "mode": {"daily"}, "for": {"7d"}, "next": {"/states?host=web"}}); loc(res) != "/states?host=web&msg=acked" {
		t.Fatalf("ack: %d %s", res.StatusCode, loc(res))
	}
	a, err := w.store(t).Ack(key)
	if err != nil || a == nil || a.Renotify != "86400" || a.Until == 0 || !strings.HasSuffix(a.Created, "panel:ana") || a.Label != "web" {
		t.Fatalf("stored ack: %+v %v", a, err)
	}
	if _, body := w.get(t, w.user, "/states?host=web&msg=acked&lang=en"); !strings.Contains(body, "Ack saved.") || !strings.Contains(body, "daily reminder") {
		t.Error("ack not shown")
	}
	for name, v := range map[string]url.Values{
		"err-gone":  {"key": {state.Key("web", "disk", "/nope")}, "mode": {"mute"}},
		"err-file":  {"key": {state.Key("db", "load", "load15")}, "mode": {"mute"}},
		"err-input": {"key": {key}, "mode": {"forever"}},
	} {
		v.Set("next", "/")
		if res := w.form(t, "/", "/ack", v); loc(res) != "/?msg="+name {
			t.Errorf("%s: %s", name, loc(res))
		}
	}
	if res := w.form(t, "/acks", "/unack", url.Values{"key": {state.Key("db", "load", "load15")}, "next": {"/acks"}}); loc(res) != "/acks?msg=err-file" {
		t.Errorf("unack of the file's: %s", loc(res))
	}
	if res := w.form(t, "/acks", "/unack", url.Values{"key": {key}, "next": {"//evil.example/x"}}); loc(res) != "/?msg=unacked" {
		t.Errorf("unack (and an off-site next): %s", loc(res))
	}
	if a, _ := w.store(t).Ack(key); a != nil {
		t.Error("ack not removed")
	}
	if res := w.form(t, "/", "/run", url.Values{"next": {"/"}}); loc(res) != "/?msg=requested" {
		t.Errorf("run: %s", loc(res))
	}
	if res := w.form(t, "/", "/run", url.Values{"next": {"/"}}); loc(res) != "/?msg=waiting" {
		t.Errorf("second run: %s", loc(res))
	}
	if rr, ok, _ := w.store(t).GetRunRequest(); !ok || rr.By != "panel:ana" {
		t.Errorf("request: %+v %v", rr, ok)
	}
	if _, body := w.get(t, w.user, "/?lang=en"); !strings.Contains(body, "run requested by panel:ana") {
		t.Error("waiting request not shown")
	}
	// a POST from another site is refused (goweb: Sec-Fetch-Site, or the form field)
	for _, site := range []string{"cross-site", ""} {
		req, _ := http.NewRequest(http.MethodPost, w.ts.URL+"/unack", strings.NewReader("key="+key))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		res, err := w.user.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("POST with Sec-Fetch-Site %q and no CSRF field: %d", site, res.StatusCode)
		}
	}
}

func apiCall(t *testing.T, c *http.Client, method, u, tok, body string) int {
	t.Helper()
	req, _ := http.NewRequest(method, u, strings.NewReader(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res.StatusCode
}

// TestAPIWritesNeedScope: writes need a token with the scope; a read token, a session or the
// wrong scope never write. The file's ack is 409, an unknown key 404.
func TestAPIWritesNeedScope(t *testing.T) {
	w := newPanelWorld(t, "editor")
	_ = os.WriteFile(filepath.Join(w.dir, "monitora.yaml"), []byte("hosts:\n  - {alias: web-1, label: web}\n  - {alias: db-1, label: db}\nacks:\n  - {host: db, check: load, subject: load15}\n"), 0o600)
	w.s.app.filePath = filepath.Join(w.dir, "monitora.yaml")
	acksOnly, _, err := w.s.tk.CreateScoped("bot-acks", "test", 0, []string{scopeAcks})
	if err != nil {
		t.Fatal(err)
	}
	runsOnly, _, err := w.s.tk.CreateScoped("bot-runs", "test", 0, []string{scopeRuns})
	if err != nil {
		t.Fatal(err)
	}
	c := w.ts.Client()
	u := w.ts.URL + "/api/v1"
	key := state.Key("web", "disk", "/")
	ack := `{"key":"` + key + `","mode":"weekly","for":"2d"}`
	for name, tok := range map[string]string{"no token": "", "read token": w.readToken, "wrong scope": runsOnly} {
		if code := apiCall(t, c, "POST", u+"/acks", tok, ack); code != 401 && code != 403 {
			t.Errorf("%s POST /acks: %d", name, code)
		}
	}
	// a signed-in session is not a token
	if code := apiCall(t, w.user, "POST", u+"/runs", "", ""); code != 401 && code != 403 {
		t.Errorf("session POST /runs: %d", code)
	}
	if code := apiCall(t, c, "POST", u+"/runs", acksOnly, ""); code != 403 {
		t.Errorf("acks token POST /runs: %d", code)
	}
	if _, ok, _ := w.store(t).GetRunRequest(); ok {
		t.Fatal("a refused call requested a run")
	}
	if code := apiCall(t, c, "POST", u+"/acks", acksOnly, ack); code != 201 {
		t.Fatalf("POST /acks: %d", code)
	}
	if a, _ := w.store(t).Ack(key); a == nil || a.Renotify != "604800" || !strings.HasSuffix(a.Created, "token:bot-acks") {
		t.Errorf("stored: %+v", a)
	}
	for body, want := range map[string]int{
		`{"key":"` + state.Key("web", "disk", "/x") + `"}`:    404,
		`{"key":"` + state.Key("db", "load", "load15") + `"}`: 409,
		`{"key":"../../etc"}`:                                 400,
		`{"key":"` + key + `","mode":"never"}`:                400,
		`{"key":"` + key + `","mode":"1"}`:                    400, // a reminder every second
		`{"key":"` + key + `","mode":"3599"}`:                 400,
		`{"key":"` + key + `","extra":1}`:                     400,
	} {
		if code := apiCall(t, c, "POST", u+"/acks", acksOnly, body); code != want {
			t.Errorf("POST /acks %s: %d, want %d", body, code, want)
		}
	}
	if code := apiCall(t, c, "DELETE", u+"/acks/"+state.Key("db", "load", "load15"), acksOnly, ""); code != 409 {
		t.Errorf("DELETE the file's ack: %d", code)
	}
	if code := apiCall(t, c, "DELETE", u+"/acks/"+key, acksOnly, ""); code != 204 {
		t.Errorf("DELETE: %d", code)
	}
	if code := apiCall(t, c, "DELETE", u+"/acks/"+key, acksOnly, ""); code != 404 {
		t.Errorf("DELETE again: %d", code)
	}
	if code := apiCall(t, c, "POST", u+"/runs", runsOnly, ""); code != 202 {
		t.Errorf("POST /runs: %d", code)
	}
	if rr, ok, _ := w.store(t).GetRunRequest(); !ok || rr.By != "token:bot-runs" {
		t.Errorf("request: %+v", rr)
	}
	// the runner took it and ran: the next request waits runCooldown
	st, err := state.Open(w.dbPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, ok, err := st.TakeRunRequest(); !ok || err != nil {
		t.Fatal("no request to take")
	}
	now := time.Now().Unix()
	if err := st.SetLastRun(state.LastRun{At: now - 60, Status: "ok", RequestedBy: "token:bot-runs"}); err != nil {
		t.Fatal(err)
	}
	if code := apiCall(t, c, "POST", u+"/runs", runsOnly, ""); code != 429 {
		t.Errorf("POST /runs a minute after a requested run: %d, want 429", code)
	}
	if err := st.SetLastRun(state.LastRun{At: now - 60, Status: "ok"}); err != nil { // the timer's run
		t.Fatal(err)
	}
	if code := apiCall(t, c, "POST", u+"/runs", runsOnly, ""); code != 202 {
		t.Errorf("POST /runs after the timer's run: %d, want 202", code)
	}
}

// TestAPIFailuresCountPerClient: behind the proxy, five bad tokens from one client must not
// lock out the others (they all arrive from the proxy's address).
func TestAPIFailuresCountPerClient(t *testing.T) {
	_, base, readTok := apiWorld(t)
	cfg, f := testConf(t, base.app.cfg.Dir, apiYAML+"panel: {trusted_proxies: 192.0.2.1}\n", "MONITORA_DB="+base.app.cfg.DB)
	s, err := newApp(cfg, f).newServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.tk.Wait) // its own token store records the good token's use in the background
	h := s.handler()
	call := func(client, tok string) int {
		r := httptest.NewRequest("GET", "/api/v1/problems", nil) // RemoteAddr 192.0.2.1, the proxy
		r.Header.Set("X-Forwarded-For", client)
		r.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	for i := 0; i < 8; i++ {
		call("203.0.113.9", "vigia_wrong")
	}
	if code := call("203.0.113.9", "vigia_wrong"); code != 429 {
		t.Errorf("the failing client: %d, want 429", code)
	}
	if code := call("198.51.100.7", readTok); code != 200 {
		t.Errorf("another client with a good token: %d, want 200", code)
	}
}

// Without the panel (no MONITORA_BASE_URL) serve has no write route at all.
func TestNoWritesWithoutPanel(t *testing.T) {
	ts, _, tok := apiWorld(t)
	if code := apiCall(t, http.DefaultClient, "POST", ts.URL+"/api/v1/runs", tok, ""); code == 202 {
		t.Error("a write without the panel")
	}
}

func TestAPIContractWithPanel(t *testing.T) {
	w := newPanelWorld(t, "editor")
	if d := api.CheckSpec(openapiDoc, w.s.routes(http.NewServeMux()).Routes()); len(d) > 0 {
		t.Fatalf("openapi.yaml and the routes differ:\n%s", strings.Join(d, "\n"))
	}
}

func TestPanelTextsInBothLanguages(t *testing.T) {
	for k, v := range panelT["pt"] {
		if panelT["en"][k] == "" || v == "" {
			t.Errorf("%s missing or empty in a language", k)
		}
	}
	for k := range panelT["en"] {
		if panelT["pt"][k] == "" {
			t.Errorf("%s missing in pt", k)
		}
	}
	for _, f := range flashes {
		if panelT["pt"][f] == "" {
			t.Errorf("flash %s has no text", f)
		}
	}
	// every {{.T.x}} and {{$p.T.x}} in the templates exists
	ref := regexp.MustCompile(`\.T\.([a-z_A-Z]+)`)
	ents, _ := templateFS.ReadDir("templates")
	for _, e := range ents {
		b, _ := templateFS.ReadFile("templates/" + e.Name())
		for _, m := range ref.FindAllStringSubmatch(string(b), -1) {
			if panelT["pt"][m[1]] == "" {
				t.Errorf("%s uses T.%s, which has no text", e.Name(), m[1])
			}
		}
	}
}

// TestChannelsShownWithoutSecrets: run records where it notifies; the panel and the API show
// the channel, on or off and the server, never a token, a webhook path or a topic.
func TestChannelsShownWithoutSecrets(t *testing.T) {
	dir := t.TempDir()
	cfg, _ := testConf(t, dir, `settings:
  lang: en
  mastodon: {url: "https://social.example/api?k=SECRET1", target: "@ops"}
  ntfy: {url: "https://push.example"}
  quiet: {from: "23:00", to: "07:00"}
hosts: [{alias: a}]
`, "MONITORA_DB="+filepath.Join(dir, "x.db"), "MONITORA_MASTODON_TOKEN=SECRET2", "MONITORA_MATTERMOST_WEBHOOK=https://chat.example/hooks/SECRET3", "MONITORA_NTFY_TOPIC=SECRET4")
	ch := (&app{cfg: cfg}).channels()
	got := map[string]state.Channel{}
	for _, c := range ch {
		got[c.Name] = c
	}
	if got["mastodon"].Where != "https://social.example @ops" || got["mattermost"].Where != "https://chat.example" ||
		got["ntfy"].Where != "https://push.example" || got["kuma"].On || got["kuma"].Where != "" {
		t.Errorf("channels: %+v", ch)
	}

	w := newPanelWorld(t, "viewer")
	st, err := state.Open(w.dbPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, body := w.get(t, w.user, "/config?lang=en")
	if !strings.Contains(body, "No run has recorded the channels yet") {
		t.Error("before a run: no channels message")
	}
	if err := st.SetLastRun(state.LastRun{At: time.Now().Unix(), Status: "ok", Channels: ch, Quiet: "23:00-07:00"}); err != nil {
		t.Fatal(err)
	}
	_, body = w.get(t, w.user, "/config?lang=en")
	for _, want := range []string{"Mastodon (DM)", "https://chat.example", "23:00-07:00", "Uptime Kuma (heartbeat)"} {
		if !strings.Contains(body, want) {
			t.Errorf("config page lacks %q", want)
		}
	}
	req, _ := http.NewRequest("GET", w.ts.URL+"/api/v1/config", nil)
	req.Header.Set("Authorization", "Bearer "+w.readToken)
	res, err := w.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	var cfgOut struct {
		Channels []state.Channel `json:"channels"`
		Quiet    string          `json:"quiet"`
	}
	if err := json.Unmarshal(b, &cfgOut); err != nil || len(cfgOut.Channels) != 4 || !cfgOut.Channels[1].On || cfgOut.Quiet != "23:00-07:00" {
		t.Errorf("API config: %s", b)
	}
	for _, out := range []string{body, string(b)} {
		for _, secret := range []string{"SECRET1", "SECRET2", "SECRET3", "SECRET4", "/hooks/"} {
			if strings.Contains(out, secret) {
				t.Errorf("%s shown", secret)
			}
		}
	}
}

// TestBodiesAreLimited: a panel form over maxForm changes nothing, and an API write over
// maxAPIBody is a 413 in the API's shape (rule 14 of the template).
func TestBodiesAreLimited(t *testing.T) {
	w := newPanelWorld(t, "editor")
	w.user.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	key := state.Key("web", "disk", "/")
	w.form(t, "/", "/ack", url.Values{"key": {key}, "mode": {"mute"}, "next": {"/"}, "pad": {strings.Repeat("x", maxForm)}})
	if a, _ := w.store(t).Ack(key); a != nil {
		t.Fatal("an oversized form was acted on")
	}
	tok, _, err := w.s.tk.CreateScoped("bot-acks", "test", 0, []string{scopeAcks})
	if err != nil {
		t.Fatal(err)
	}
	big := `{"key":"` + key + `","for":"` + strings.Repeat("x", maxAPIBody) + `"}`
	if code := apiCall(t, w.ts.Client(), "POST", w.ts.URL+"/api/v1/acks", tok, big); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized POST /acks: %d, want 413", code)
	}
	if code := apiCall(t, w.ts.Client(), "POST", w.ts.URL+"/api/v1/acks", tok, `{"key":"`+key+`"}`); code != 201 {
		t.Errorf("POST /acks after the oversized one: %d", code)
	}
}

// checkSecurityHeaders: what every response carries (rule 10 of the template).
func checkSecurityHeaders(t *testing.T, what string, h http.Header) {
	t.Helper()
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%s: no nosniff", what)
	}
	csp := h.Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe") {
		t.Errorf("%s: weak CSP %q", what, csp)
	}
	if h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Frame-Options") != "DENY" {
		t.Errorf("%s: no Referrer-Policy or frame denial", what)
	}
}

// TestSecurityHeadersEverywhere: assets, the API (refused and answered), health, a 404, the
// sign-in, a panel page and a panic all carry the headers, with the panel and headless.
func TestSecurityHeadersEverywhere(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	tok := func(tk string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tk) }
	}
	do := func(c *http.Client, base, path string, opt func(*http.Request)) http.Header {
		req, _ := http.NewRequest("GET", base+path, nil)
		if opt != nil {
			opt(req)
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.Header
	}
	for _, p := range []string{"/assets/style.css", "/api/v1/hosts", "/healthz", "/nope", "/login", "/release-notes", "/api-docs", "/"} {
		checkSecurityHeaders(t, "anon "+p, do(w.anon, w.ts.URL, p, nil))
	}
	checkSecurityHeaders(t, "api with token", do(w.anon, w.ts.URL, "/api/v1/hosts", tok(w.readToken)))
	for _, p := range []string{"/", "/states", "/api-docs", "/nope"} {
		checkSecurityHeaders(t, "signed in "+p, do(w.user, w.ts.URL, p, nil))
	}
	rec := httptest.NewRecorder()
	w.s.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })).ServeHTTP(rec, httptest.NewRequest("GET", "/states", nil))
	checkSecurityHeaders(t, "panic", rec.Header())

	ts, _, readTok := apiWorld(t) // headless: no panel
	for _, p := range []string{"/api/v1/hosts", "/healthz", "/nope", "/"} {
		checkSecurityHeaders(t, "headless "+p, do(ts.Client(), ts.URL, p, nil))
	}
	checkSecurityHeaders(t, "headless api with token", do(ts.Client(), ts.URL, "/api/v1/hosts", tok(readTok)))
}

// TestPanicIsContained: a panic costs one request a 500 and never shows its text: the panel's
// translated error page, the API's `internal`, the plain status headless.
func TestPanicIsContained(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	boom := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret detail") })
	serve := func(s *server, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path+"?lang=en", nil)
		s.wrap(boom).ServeHTTP(rec, req)
		if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("%s: %d %q", path, rec.Code, rec.Body.String())
		}
		return rec
	}
	if rec := serve(w.s, "/states"); !strings.Contains(rec.Body.String(), "Internal error.") || !strings.Contains(rec.Body.String(), `data-family="gcn"`) {
		t.Errorf("panel panic: not the translated error page: %s", rec.Body.String())
	}
	if rec := serve(w.s, "/api/v1/hosts"); !strings.Contains(rec.Body.String(), `"internal"`) {
		t.Errorf("api panic: %s", rec.Body.String())
	}
	_, headless, _ := apiWorld(t)
	serve(headless, "/")
	// the server is still there for the next request
	if res, _ := w.get(t, w.user, "/states"); res.StatusCode != 200 {
		t.Errorf("after a panic: %d", res.StatusCode)
	}
}

// TestPanelWatchBox: the overview explains what monitora watches from the checks' registry
// (decision 0011): every built-in with its limits filled in from the configuration, the
// declared types with their counts, and what is left to Kuma; the checks page says what each
// built-in measures.
func TestPanelWatchBox(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	_, body := w.get(t, w.user, "/?lang=pt")
	for _, want := range []string{"o que o monitora vigia", "disk · inode", "files", "Acima de 80% do limite",
		"fica com o Kuma", `<span class="pill info">http</span> <b>`, `href="/checks"`} {
		if !strings.Contains(body, want) {
			t.Errorf("overview (pt) lacks %q", want)
		}
	}
	if strings.Contains(body, "{") && regexp.MustCompile(`\{[A-Z_]+\}`).MatchString(body) {
		t.Error("a threshold placeholder was left unfilled")
	}
	for _, i := range checks.Registered() {
		if !strings.Contains(body, html.EscapeString(i.What[1])) {
			t.Errorf("overview lacks what %s measures", i.Check.Name())
		}
	}
	_, body = w.get(t, w.user, "/?lang=en")
	if !strings.Contains(body, "what monitora watches") || !strings.Contains(body, "left to Kuma") {
		t.Error("overview (en) lacks the box")
	}
	_, body = w.get(t, w.user, "/checks?lang=en")
	if !strings.Contains(body, html.EscapeString(builtinWhat("mem", "en"))) {
		t.Error("checks page lacks what mem measures")
	}
}
