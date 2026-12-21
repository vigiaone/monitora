package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
)

// TestLogoutEndsTheSession: after sign-out a copy of the session cookie no longer opens the
// panel, and the revocation is kept in sessions.json beside the tokens file (goweb 0015).
func TestLogoutEndsTheSession(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	u, _ := url.Parse(w.ts.URL)
	copied := w.user.Jar.Cookies(u)
	if len(copied) == 0 {
		t.Fatal("no session cookie")
	}
	withCopy := func() *http.Response {
		req, _ := http.NewRequest("GET", w.ts.URL+"/", nil)
		for _, c := range copied {
			req.AddCookie(c)
		}
		res, err := w.anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	if res := withCopy(); res.StatusCode != 200 {
		t.Fatalf("the copy before sign-out: %d", res.StatusCode)
	}
	w.post(t, w.user, "/logout", nil)
	if res := withCopy(); res.StatusCode != http.StatusFound || !strings.HasPrefix(res.Header.Get("Location"), "/login") {
		t.Fatalf("a copied cookie survived sign-out: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	path := filepath.Join(filepath.Dir(w.s.app.cfg.Tokens), "sessions.json")
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("sessions file not written: %v", err)
	}
}

// TestSessionsFileBesideTokens: in the container DIR is read-only and only the tokens'
// mount is writable, so the default sessions file follows VIGIA_TOKENS.
func TestSessionsFileBesideTokens(t *testing.T) {
	if got := sessionsFile("/data/db/tokens.json"); got != "/data/db/sessions.json" {
		t.Fatalf("sessions file: %q", got)
	}
}

// TestUserDeleteRevokesTokens: deleting a local account with `monitora user delete` revokes
// the API tokens it made on the web (goweb 0015).
func TestUserDeleteRevokesTokens(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	req, _ := http.NewRequest(http.MethodPost, w.ts.URL+"/api-docs", strings.NewReader(url.Values{"action": {"create"}, "name": {"script"}, "days": {"7"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res, err := w.user.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	tok := regexp.MustCompile(`vigia_[0-9a-f]{16}_[A-Za-z0-9_-]+`).FindString(string(b))
	if tok == "" {
		t.Fatal("no token on the page")
	}
	if code := apiCall(t, w.anon, "GET", w.ts.URL+"/api/v1/states", tok, ""); code != 200 {
		t.Fatalf("the token reads: %d", code)
	}
	for k, v := range map[string]string{"VIGIA_AUTH": "local", "VIGIA_AUTH_KEY": strings.Repeat("k", 32), "VIGIA_TOKENS": w.s.app.cfg.Tokens} {
		t.Setenv(k, v)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"user", "--dir", w.dir, "delete", "ana"}, &out, &errb); code != 0 {
		t.Fatalf("user delete: %d %s", code, errb.String())
	}
	toks, err := (&auth.Tokens{Path: w.s.app.cfg.Tokens, Prefix: "vigia"}).List()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range toks {
		if k.Owner != "" {
			t.Fatalf("the account's token is still stored: %+v", k)
		}
	}
	if code := apiCall(t, w.anon, "GET", w.ts.URL+"/api/v1/states", tok, ""); code != http.StatusUnauthorized {
		t.Fatalf("a deleted account's token still reads: %d", code)
	}
}

// signInAs adds a local account at level and signs it in with a client of its own.
func (w *panelWorld) signInAs(t *testing.T, name, level string) *http.Client {
	t.Helper()
	l, ok := w.s.auth.Local()
	if !ok {
		t.Fatal("no local provider")
	}
	if err := auth.RunCLI(l.Store, []string{"add", name, level, "--password-stdin"}, strings.NewReader("another long password\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Transport: w.ts.Client().Transport, Jar: jar} // ts.Client() is shared with w.user
	if res := w.post(t, c, "/login", url.Values{"name": {name}, "password": {"another long password"}, "next": {"/"}}); res.StatusCode != 200 {
		t.Fatalf("sign-in as %s: %d", name, res.StatusCode)
	}
	return c
}

// mintToken makes a read token on /api-docs as the client's account, as a person would.
func (w *panelWorld) mintToken(t *testing.T, c *http.Client) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, w.ts.URL+"/api-docs", strings.NewReader(url.Values{"action": {"create"}, "name": {"script"}, "days": {"7"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	tok := regexp.MustCompile(`vigia_[0-9a-f]{16}_[A-Za-z0-9_-]+`).FindString(string(b))
	if tok == "" {
		t.Fatal("no token on the page")
	}
	return tok
}

// TestLocalTokensEndWithTheirOwner: a token a local account made on the web stops reading
// the API once that account is disabled or demoted, on the admin page, with `monitora user`,
// or by a change that revokes nothing (plain RunCLI, an edited accounts file): the read
// routes check the owner on every use (goweb 0.26.0, Auth.RequireBearer). The last cases
// fail on the package's auth.RequireBearer, which has no accounts to look at.
func TestLocalTokensEndWithTheirOwner(t *testing.T) {
	cases := []struct {
		name    string
		revokes bool // the change deletes the token too; otherwise only the owner check stops it
		change  func(t *testing.T, w *panelWorld)
	}{
		{"admin page disable", true, func(t *testing.T, w *panelWorld) {
			w.form(t, "/admin/users", "/admin/users/bia/disable", url.Values{})
		}},
		{"admin page demote", true, func(t *testing.T, w *panelWorld) {
			w.form(t, "/admin/users", "/admin/users/bia/level", url.Values{"level": {"viewer"}})
		}},
		{"monitora user disable", true, func(t *testing.T, w *panelWorld) { w.userCLI(t, "disable", "bia") }},
		{"monitora user level", true, func(t *testing.T, w *panelWorld) { w.userCLI(t, "level", "bia", "viewer") }},
		{"disabled, nothing revoked", false, func(t *testing.T, w *panelWorld) { w.plainCLI(t, "disable", "bia") }},
		{"demoted, nothing revoked", false, func(t *testing.T, w *panelWorld) { w.plainCLI(t, "level", "bia", "viewer") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newPanelWorld(t, "admin") // a fresh world: each 401 counts toward the failure limit
			bia := w.signInAs(t, "bia", "editor")
			tok := w.mintToken(t, bia)
			if code := apiCall(t, w.anon, "GET", w.ts.URL+"/api/v1/states", tok, ""); code != 200 {
				t.Fatalf("the token reads before: %d", code)
			}
			tc.change(t, w)
			toks, err := (&auth.Tokens{Path: w.s.app.cfg.Tokens, Prefix: "vigia"}).List()
			if err != nil {
				t.Fatal(err)
			}
			stored := false
			for _, k := range toks {
				stored = stored || k.Owner != ""
			}
			if stored == tc.revokes {
				t.Fatalf("token still stored = %v, want %v", stored, !tc.revokes)
			}
			if code := apiCall(t, w.anon, "GET", w.ts.URL+"/api/v1/states", tok, ""); code != http.StatusUnauthorized {
				t.Fatalf("the token still reads: %d", code)
			}
		})
	}
}

// userCLI runs `monitora user ...` against the world's accounts and tokens.
func (w *panelWorld) userCLI(t *testing.T, args ...string) {
	t.Helper()
	for k, v := range map[string]string{"VIGIA_AUTH": "local", "VIGIA_AUTH_KEY": strings.Repeat("k", 32), "VIGIA_TOKENS": w.s.app.cfg.Tokens} {
		t.Setenv(k, v)
	}
	var out, errb bytes.Buffer
	if code := run(append([]string{"user", "--dir", w.dir}, args...), &out, &errb); code != 0 {
		t.Fatalf("user %v: %d %s", args, code, errb.String())
	}
}

// plainCLI changes an account with goweb's RunCLI, which revokes no token.
func (w *panelWorld) plainCLI(t *testing.T, args ...string) {
	t.Helper()
	l, _ := w.s.auth.Local()
	if err := auth.RunCLI(l.Store, args, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
}

// lockedBuffer is a log the server's goroutines can write while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.b.String()
	l.b.Reset()
	return s
}

// TestAPILogLinesKept: behind the panel's guard the read routes log as they always did
// (refusals only, "api <kind> <account> <path>"), and the write routes keep "access: ...".
func TestAPILogLinesKept(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	var log lockedBuffer
	w.s.app.stderr = &log
	if code := apiCall(t, w.anon, "GET", w.ts.URL+"/api/v1/states", w.readToken, ""); code != 200 {
		t.Fatalf("read: %d", code)
	}
	if got := log.take(); got != "" {
		t.Fatalf("an accepted read was logged: %q", got)
	}
	if code := apiCall(t, w.anon, "GET", w.ts.URL+"/api/v1/states", "vigia_0000000000000000_bad", ""); code != http.StatusUnauthorized {
		t.Fatalf("bad token read: %d", code)
	}
	if got := log.take(); !strings.Contains(got, "] api api-denied  /api/v1/states") || strings.Contains(got, "access:") {
		t.Fatalf("read refusal logged as %q", got)
	}
	if code := apiCall(t, w.anon, "POST", w.ts.URL+"/api/v1/acks", "vigia_0000000000000000_bad", "{}"); code != http.StatusUnauthorized {
		t.Fatalf("bad token write: %d", code)
	}
	if got := log.take(); !strings.Contains(got, `access: api-denied provider= account="" level=`) {
		t.Fatalf("write refusal logged as %q", got)
	}
}
