package alert

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/gcn/goweb/notify"

	"gitlab.gutocarvalho.net/open/gcn/vigia/internal/i18n"
)

var at = time.Date(2026, 12, 15, 16, 29, 16, 0, time.UTC)

var evs = []Event{
	{Kind: Recovery, Label: "irc", Check: "irc", Subject: "cert", Msg: "cert do ircd vence em 60 dias"},
	{Kind: New, Label: "pve-1", Check: "disk", Subject: "/mnt/backup", Msg: "96% usado (limite 85%) — livre 37.2GiB"},
	{Kind: Renotify, Label: "db-1", Check: "mem", Subject: "ram", Msg: "93% usada (limite 90% por 900s) — 1.1GiB livre"},
	{Kind: New, Label: "ns2", Check: "reach", Subject: "ssh", Msg: "SSH não respondeu (10s)"},
}

func golden(t *testing.T, file, got string) {
	t.Helper()
	if os.Getenv("UPDATE_GOLDEN") != "" {
		_ = os.WriteFile(file, []byte(got), 0o600)
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs:\n--- got\n%s\n--- want\n%s", file, got, want)
	}
}

// TestDigest pins the digest to the bash text (new, then reminders, then recoveries).
func TestDigest(t *testing.T) {
	h, lines := Digest("pt", "watch-pt", at, evs)
	golden(t, "testdata/digest.pt.golden", Text(h, lines)+"\n")
	h, lines = Digest("en", "vigia", at, evs)
	golden(t, "testdata/digest.en.golden", Text(h, lines)+"\n")
}

func TestNtfyFor(t *testing.T) {
	var b strings.Builder
	for _, e := range evs {
		p := NtfyFor("pt", e)
		fmt.Fprintf(&b, "Title: %s\nPriority: %s\nTags: %s\n%s\n\n", p.Title, p.Priority, p.Tags, p.Body)
	}
	golden(t, "testdata/ntfy.pt.golden", b.String())
	for _, c := range []struct{ check, msg, want string }{
		{"disk", "96% usado (limite 85%)", "error"},
		{"disk", "94% usado (limite 85%)", "warning"},
		{"inode", "inode 99% usado", "error"},
		{"load", "load15 9 > 4 cpus", "warning"},
		{"mem", "99% usada", "warning"},
		{"reach", "SSH não respondeu", "error"},
		{"irc", "ircd.service failed", "error"},
	} {
		if got := Severity(c.check, c.msg); got != c.want {
			t.Errorf("Severity(%s, %q) = %s", c.check, c.msg, got)
		}
	}
}

func TestSplit(t *testing.T) {
	h := "🚨 watch-pt — 2026-12-15 16:29:16"
	var lines []string
	for i := 0; i < 30; i++ {
		lines = append(lines, fmt.Sprintf("🔴 host-%02d [disk//var/lib/docker] 96%% usado (limite 85%%) — livre 1.0GiB", i))
	}
	posts := Split("@someone ", h, lines, 500)
	if len(posts) < 2 {
		t.Fatalf("expected several posts, got %d", len(posts))
	}
	seen := 0
	for i, p := range posts {
		if n := len([]rune(p)); n > 500 {
			t.Errorf("post %d has %d chars", i, n)
		}
		if !strings.HasPrefix(p, fmt.Sprintf("@someone %s (%d/%d)\n", h, i+1, len(posts))) {
			t.Errorf("post %d header: %q", i, strings.SplitN(p, "\n", 2)[0])
		}
		seen += strings.Count(p, "🔴 ")
	}
	if seen != 30 {
		t.Errorf("lines lost: %d of 30", seen)
	}
	// a short digest is one post, unnumbered
	if p := Split("@someone ", h, lines[:2], 500); len(p) != 1 || strings.Contains(p[0], "(1/1)") {
		t.Errorf("short digest: %q", p)
	}
	// a single line longer than a post is cut, not dropped
	long := strings.Repeat("x", 900)
	p := Split("@s ", h, []string{long}, 500)
	if len(p) != 1 || len([]rune(p[0])) > 500 || !strings.HasSuffix(p[0], "…") {
		t.Errorf("long line: %d posts, %d chars", len(p), len([]rune(p[0])))
	}
}

func TestNtfyPush(t *testing.T) {
	Sleep = func(time.Duration) {}
	var mu sync.Mutex
	var got []*http.Request
	var bodies []string
	status := []int{502, 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		got = append(got, r)
		bodies = append(bodies, string(b))
		w.WriteHeader(status[0])
		status = status[1:]
	}))
	defer srv.Close()
	n := &Ntfy{URL: srv.URL, Topic: "secret-topic", Token: "tok"}
	p := NtfyFor("pt", evs[1])
	if err := n.Push(context.Background(), p); err != nil {
		t.Fatalf("push with one retry: %v", err)
	}
	if len(got) != 2 || got[1].URL.Path != "/secret-topic" || got[1].Header.Get("Priority") != "urgent" ||
		got[1].Header.Get("Title") != "pve-1: disk /mnt/backup" || got[1].Header.Get("Authorization") != "Bearer tok" || bodies[1] != evs[1].Msg {
		t.Errorf("request: %+v %q", got[len(got)-1].Header, bodies)
	}
	// a 4xx is not retried and the error does not carry the topic
	status = []int{403, 200}
	got = nil
	err := n.Push(context.Background(), p)
	if err == nil || strings.Contains(err.Error(), "secret-topic") || len(got) != 1 {
		t.Errorf("403: err=%v requests=%d", err, len(got))
	}
}

func TestSenderMastodonThread(t *testing.T) {
	notify.Sleep = func(time.Duration) {}
	var posts []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		b, _ := io.ReadAll(r.Body)
		_ = jsonUnmarshal(b, &body)
		v := url.Values{}
		for k, x := range body {
			v.Set(k, x)
		}
		v.Set("auth", r.Header.Get("Authorization"))
		posts = append(posts, v)
		fmt.Fprintf(w, `{"id":"%d"}`, len(posts))
	}))
	defer srv.Close()
	s, _ := NewSender("pt", "watch-pt", srv.URL, "tok", "@someone", 200, "", nil)
	if err := s.Send(context.Background(), at, evs); err != nil {
		t.Fatal(err)
	}
	if len(posts) < 2 {
		t.Fatalf("want a thread, got %d posts", len(posts))
	}
	for i, p := range posts {
		if !strings.HasPrefix(p.Get("status"), "@someone 🚨 watch-pt") || p.Get("visibility") != "direct" || p.Get("auth") != "Bearer tok" {
			t.Errorf("post %d: %v", i, p)
		}
		if i > 0 && p.Get("in_reply_to_id") != fmt.Sprint(i) {
			t.Errorf("post %d not a reply: %v", i, p)
		}
	}
}

func TestKumaPush(t *testing.T) {
	var q url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { q = r.URL.Query() }))
	defer srv.Close()
	if err := KumaPush(context.Background(), srv.URL+"/api/push/abc?status=down", "up", "53 hosts, 0 events", 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if q.Get("status") != "up" || q.Get("msg") != "53 hosts, 0 events" || q.Get("ping") != "1500" {
		t.Errorf("query = %v", q)
	}
}

var _ = i18n.Lang("pt")
