package main

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/base/goweb/apidocs"
)

// TestAPIDocsPage (decision 0007): the API page shows the documentation to everyone; signed
// in, a viewer makes a read token there that reads the API and never writes.
func TestAPIDocsPage(t *testing.T) {
	w := newPanelWorld(t, "viewer")
	res, body := w.get(t, w.anon, "/api-docs")
	if res.StatusCode != 200 || !strings.Contains(body, `href="/login?next=/api-docs"`) || strings.Contains(body, "<form method") {
		t.Fatalf("signed out: %d", res.StatusCode)
	}
	d, err := api.ReadDocs(openapiDoc)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range d.Operations {
		if !strings.Contains(body, string(apidocs.Path(o.Path))) {
			t.Errorf("the page misses %s %s", o.Method, o.Path)
		}
	}
	if _, body := w.get(t, w.user, "/"); !strings.Contains(body, `href="/api-docs"`) {
		t.Error("the menu has no API link")
	}
	req, _ := http.NewRequest(http.MethodPost, w.ts.URL+"/api-docs", strings.NewReader(url.Values{"action": {"create"}, "name": {"script"}, "days": {"7"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	res, err = w.user.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	tok := regexp.MustCompile(`vigia_[0-9a-f]{16}_[A-Za-z0-9_-]+`).FindString(string(b))
	if tok == "" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("no token on the page, or cacheable")
	}
	if code := apiCall(t, w.anon, "GET", w.ts.URL+"/api/v1/states", tok, ""); code != 200 {
		t.Fatalf("the token reads: %d", code)
	}
	if code := apiCall(t, w.anon, "POST", w.ts.URL+"/api/v1/runs", tok, "{}"); code != 403 {
		t.Fatalf("a web token writes: %d", code)
	}
}
