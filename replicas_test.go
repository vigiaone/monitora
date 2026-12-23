package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/pgkit/pgtest"
)

// TestReplicas: with MONITORA_AUTH_DB two panels answer as one, the commands included, and what
// the files held is there (decision 0013).
func TestReplicas(t *testing.T) {
	w := newPanelWorld(t, "admin") // on files: the account ana and a read token
	target := filepath.Join(t.TempDir(), "auth.db")
	if os.Getenv(pgtest.BackendEnv) == "postgres" {
		target = pgtest.DSN(t)
	}
	env, err := os.ReadFile(filepath.Join(w.dir, "worker.env"))
	if err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(filepath.Join(w.dir, "monitora.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	replica := func(dir string) *panelWorld {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "auth.yaml"), []byte(testProviders), 0o600); err != nil {
			t.Fatal(err)
		}
		writeConf(t, dir, string(conf), string(env)+authDBEnv+"="+target+"\n")
		s, err := newApp(testConf(t, dir, string(conf))).newServer()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.closeAuth)
		t.Cleanup(s.tk.Wait)
		ts := httptest.NewTLSServer(s.handler())
		t.Cleanup(ts.Close)
		return &panelWorld{ts: ts, s: s, dir: dir}
	}
	a := replica(w.dir)
	b := replica(t.TempDir()) // no files of the first, as a pod without a volume

	jar, _ := cookiejar.New(nil) // cookies don't look at the port: one browser, two replicas
	c := &http.Client{Transport: w.anon.Transport, Jar: jar, CheckRedirect: w.anon.CheckRedirect}
	page := func(x *panelWorld, path string) int {
		t.Helper()
		res, err := c.Get(x.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}
	both := func(what string, want int, f func(*panelWorld) int) {
		t.Helper()
		if x, y := f(a), f(b); x != want || y != want {
			t.Fatalf("%s: %d %d, want %d", what, x, y, want)
		}
	}
	home := func(x *panelWorld) int { return page(x, "/") }
	reads := func(tok string) func(*panelWorld) int {
		return func(x *panelWorld) int {
			return apiCall(t, w.anon, "GET", x.ts.URL+"/api/v1/states", tok, "")
		}
	}
	login := url.Values{"name": {"ana"}, "password": {"a good long password"}, "next": {"/"}}
	b.post(t, c, "/login", login)
	both("signed in at one", 200, home)
	a.post(t, c, "/logout", nil)
	both("signed out at one", http.StatusFound, home)

	both("the token of before", 200, reads(w.readToken))
	var out, errb bytes.Buffer
	if code := run([]string{"token", "--dir", a.dir, "add", "new"}, &out, &errb); code != 0 {
		t.Fatalf("token add: %s", errb.String())
	}
	f := strings.Fields(out.String())
	fresh := f[len(f)-1]
	both("a token of the command line", 200, reads(fresh))
	if code := run([]string{"token", "--dir", b.dir, "revoke", strings.Split(fresh, "_")[1]}, &out, &errb); code != 0 {
		t.Fatalf("token revoke: %s", errb.String())
	}
	both("a revoked token", 401, reads(fresh))

	// the command line disables the account under the open session
	a.post(t, c, "/login", login)
	both("signed in again", 200, home)
	l, _ := b.s.auth.Local() // another admin: the last one cannot be disabled
	if err := auth.RunCLI(l.Store, []string{"add", "bia", "admin", "--password-stdin"}, strings.NewReader("another long password\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	a.userCLI(t, "disable", "ana")
	both("a disabled account", http.StatusFound, home)

	b.s.closeAuth() // a replica that lost the sign-in database takes no requests
	time.Sleep(1100 * time.Millisecond)
	if x, y := page(a, "/readyz"), page(b, "/readyz"); x != 200 || y != 503 {
		t.Fatalf("readyz: %d %d", x, y)
	}
}
