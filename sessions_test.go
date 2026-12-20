package main

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/gcn/goweb/auth"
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
