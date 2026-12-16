package checks

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPCheck(t *testing.T) {
	status := 200
	body := "{\n \"name\":\"Example API\",\n \"version\":\"0.17.3\" }\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	cs := loadSpecs(t, fmt.Sprintf(`
[[check]]
name = "api"
type = "http"
hosts = ["local"]
subject = "api"
url = "%[1]s/about"
contains = '"name":"Example API"'
extract = '"version":"[^"]*"'
fail = true
ok = "app API responde ({extract})"
bad = "app API falhou: {body}"

[[check]]
name = "health"
type = "http"
hosts = ["local"]
subject = "healthz"
url = "%[1]s/redirect"
status = 200
bad = "app falhou: HTTP {code}"
`, srv.URL))
	runAll := func() []Obs {
		h := &Host{Host: hostLocal(), Lang: "pt", Log: func(string, ...any) {}}
		for _, c := range cs {
			c.Run(context.Background(), h)
		}
		return h.Obs
	}
	obs := runAll()
	if obs[0].Bad || obs[0].Msg != `app API responde ("version":"0.17.3")` {
		t.Errorf("ok: %+v", obs[0])
	}
	// redirects are not followed (curl did not follow them either)
	if !obs[1].Bad || obs[1].Msg != "app falhou: HTTP 302" {
		t.Errorf("redirect: %+v", obs[1])
	}
	status, body = 502, "<html>\n<b>Bad Gateway</b></html>"
	obs = runAll()
	if !obs[0].Bad || obs[0].Msg != "app API falhou: HTTP 502" {
		t.Errorf("502 with fail: %+v", obs[0])
	}
	srv.Close()
	obs = runAll()
	if !obs[0].Bad || !strings.HasPrefix(obs[0].Msg, "app API falhou: ") || !obs[1].Bad || obs[1].Msg != "app falhou: HTTP 000" {
		t.Errorf("down: %+v", obs)
	}
}

// TestHTTPSecretsStayOut: userinfo and query string (tokens) never reach the message, also
// when the request fails and the error quotes the URL.
func TestHTTPSecretsStayOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	addr := srv.URL
	srv.Close() // refused: the error path
	cs := loadSpecs(t, fmt.Sprintf(`
[[check]]
name = "web"
type = "http"
hosts = ["local"]
url = "%s/health?token=SECRET123"
bad = "{url} falhou: {body}"
`, strings.Replace(addr, "http://", "http://user:PASSW0RD@", 1)))
	h := &Host{Host: hostLocal(), Lang: "pt", Log: func(string, ...any) {}}
	cs[0].Run(context.Background(), h)
	m := h.Obs[0].Msg
	if strings.Contains(m, "SECRET123") || strings.Contains(m, "PASSW0RD") || strings.Contains(m, "user") {
		t.Errorf("secret in message: %q", m)
	}
	if !strings.Contains(m, "/health falhou") {
		t.Errorf("message lost the redacted URL: %q", m)
	}
	if got := RedactURL("https://u:p@h.example/a?b=c#d"); got != "https://h.example/a" {
		t.Errorf("RedactURL = %q", got)
	}
}

// TestControlCharsStripped: escapes in measured text never reach the report or the alerts.
func TestControlCharsStripped(t *testing.T) {
	h := &Host{}
	h.Report(Obs{Check: "web", Subject: "/mnt/\x1b[2Jx", Msg: "ok\x1b]0;pwned\x07\r\nFAKE\u009b31m\tdone", Detail: "a\x00b"})
	o := h.Obs[0]
	if o.Subject != "/mnt/[2Jx" || o.Msg != "ok]0;pwnedFAKE31m\tdone" || o.Detail != "ab" {
		t.Errorf("got %q %q %q", o.Subject, o.Msg, o.Detail)
	}
}
