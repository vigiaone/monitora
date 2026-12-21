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
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/notify"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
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
	h, lines = Digest("en", "monitora", at, evs)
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

type fakeTransport struct{ got []notify.Message }

func (f *fakeTransport) Send(_ context.Context, m notify.Message) error {
	f.got = append(f.got, m)
	return nil
}

// TestNtfyAdapter: the Push reaches goweb notify's ntfy as title, body, priority and tags.
func TestNtfyAdapter(t *testing.T) {
	f := &fakeTransport{}
	p := notifyPusher{f}
	if err := p.Push(context.Background(), NtfyFor("pt", evs[1])); err != nil {
		t.Fatal(err)
	}
	m := f.got[0]
	if m.Subject != "pve-1: disk /mnt/backup" || m.Priority != "urgent" || len(m.Tags) != 1 || m.Tags[0] != "rotating_light" || m.Text != evs[1].Msg {
		t.Errorf("message = %+v", m)
	}
	// the real transport refuses a plain-http server (the topic is a secret)
	if err := NewNtfy("http://ntfy.example.org", "t", "").Push(context.Background(), Push{Body: "x"}); err == nil {
		t.Error("http ntfy server accepted")
	}
}

// TestNoMentionInjection: text measured on a host cannot mention anyone or form markup; only
// the configured target is a real mention.
func TestNoMentionInjection(t *testing.T) {
	mm, masto := &fakeTransport{}, &fakeTransport{}
	s := &Sender{Lang: "pt", Name: "watch-pt", Mattermost: mm, Mastodon: masto, MastodonTarget: "someone", MastodonLimit: 500}
	bad := []Event{{Kind: New, Label: "web-1", Check: "web", Subject: "/mnt/@all", Msg: "falhou: @channel @here @admin@evil.example <!channel> <https://x|y> & co"}}
	if err := s.Send(context.Background(), at, bad); err != nil {
		t.Fatal(err)
	}
	post := masto.got[0].Text
	if !strings.HasPrefix(post, "@someone 🚨") {
		t.Errorf("target mention lost: %q", post)
	}
	if n := strings.Count(post, "@") - strings.Count(post, "@\u200b"); n != 1 {
		t.Errorf("mastodon post has %d live mentions, want only the target: %q", n, post)
	}
	text := mm.got[0].Text
	if strings.Contains(strings.ReplaceAll(text, "@\u200b", ""), "@") {
		t.Errorf("mattermost text has a live @: %q", text)
	}
	if strings.ContainsAny(text, "<>") || !strings.Contains(text, "&lt;!channel&gt;") || !strings.Contains(text, "&amp; co") {
		t.Errorf("mattermost markup not escaped: %q", text)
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
