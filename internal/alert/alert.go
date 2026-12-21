// Package alert turns a run's events into messages: one digest for Mastodon (split into a
// thread when it is long) and Mattermost, one ntfy message per event with a severity, and an
// optional Uptime Kuma push heartbeat.
package alert

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/notify"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
)

// Event is one notification-worthy change.
type Event struct {
	Kind    int // state.EvNew, EvRenotify, EvRecovery
	Label   string
	Check   string
	Subject string
	Msg     string // with " — detail" for alerts, without for recoveries (as bash did)
}

// Kinds (same numbers as state.Ev*; repeated so this package does not import state).
const (
	New      = 1
	Renotify = 2
	Recovery = 3
)

// Defang breaks mentions in text that comes from the monitored side (a disk label, an HTTP
// body, a unit state): a zero-width space after every "@", so "@someone" or "@channel" in a
// measured value can never notify anybody. Only the configured target is a real mention.
func Defang(s string) string { return strings.ReplaceAll(s, "@", "@\u200b") }

// EscapeMarkup escapes the three characters Mattermost/Slack read markup from (<, >, &), so a
// measured value cannot form <!channel> or a link.
func EscapeMarkup(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// defanged returns the events with their measured fields (subject, message) defanged.
func defanged(evs []Event) []Event {
	out := make([]Event, len(evs))
	for i, e := range evs {
		e.Subject, e.Msg = Defang(e.Subject), Defang(e.Msg)
		out[i] = e
	}
	return out
}

// Line is "<label> [<check>/<subject>] <msg>".
func (e Event) Line() string { return fmt.Sprintf("%s [%s/%s] %s", e.Label, e.Check, e.Subject, e.Msg) }

// Digest is the bash digest: a header, then new alerts, reminders and recoveries.
func Digest(lang i18n.Lang, name string, at time.Time, evs []Event) (header string, lines []string) {
	header = lang.T("digest.header", name, at.Format("2006-01-02 15:04:05"))
	for _, kind := range []int{New, Renotify, Recovery} {
		for _, e := range evs {
			if e.Kind != kind {
				continue
			}
			switch kind {
			case New:
				lines = append(lines, lang.T("digest.new", e.Line()))
			case Renotify:
				lines = append(lines, lang.T("digest.still", e.Line()))
			case Recovery:
				lines = append(lines, lang.T("digest.ok", e.Line()))
			}
		}
	}
	return header, lines
}

// Text is the digest as one message (Mattermost, dry-run).
func Text(header string, lines []string) string {
	return strings.Join(append([]string{header}, lines...), "\n")
}

// Split cuts the digest into posts of at most limit characters (runes), each starting with
// prefix (the mention) and the header, numbered " (i/n)" when there is more than one. Lines
// are never split unless a single line is longer than a post can hold; then it is cut.
func Split(prefix, header string, lines []string, limit int) []string {
	build := func(n int) []string {
		var posts []string
		var cur []string
		head := func(i int) string {
			if n > 1 {
				return fmt.Sprintf("%s%s (%d/%d)", prefix, header, i, n)
			}
			return prefix + header
		}
		size := func(p []string, i int) int {
			return runeLen(strings.Join(append([]string{head(i)}, p...), "\n"))
		}
		for _, l := range lines {
			i := len(posts) + 1
			if room := limit - runeLen(head(i)) - 1; runeLen(l) > room {
				l = cutTo(l, room)
			}
			if len(cur) > 0 && size(append(cur, l), i) > limit {
				posts = append(posts, strings.Join(append([]string{head(i)}, cur...), "\n"))
				cur = nil
			}
			cur = append(cur, l)
		}
		posts = append(posts, strings.Join(append([]string{head(len(posts) + 1)}, cur...), "\n"))
		return posts
	}
	// the "(i/n)" suffix changes the room, so repeat until the count is stable
	n := 1
	for range 5 {
		p := build(n)
		if len(p) == n {
			return p
		}
		n = len(p)
	}
	return build(n)
}

func runeLen(s string) int { return len([]rune(s)) }

func cutTo(s string, n int) string {
	if n < 1 {
		n = 1
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n > 1 {
		return string(r[:n-1]) + "…"
	}
	return string(r[:n])
}

// ---------------------------------------------------------------- ntfy

// Push is one ntfy message.
type Push struct {
	Title, Priority, Tags, Body string
}

var firstPct = regexp.MustCompile(`[0-9]+%`)

// Severity maps a check to the ntfy severity, as bash did:
// error = host down (reach), services and ports, disk/inode >= 95%; warning = load, memory,
// disk/inode below 95%.
func Severity(check, msg string) string {
	switch check {
	case "load", "mem":
		return "warning"
	case "disk", "inode":
		if m := firstPct.FindString(msg); m != "" {
			if n, _ := strconv.Atoi(strings.TrimSuffix(m, "%")); n >= 95 {
				return "error"
			}
		}
		return "warning"
	}
	return "error"
}

// NtfyFor builds the ntfy message of an event.
func NtfyFor(lang i18n.Lang, e Event) Push {
	title := fmt.Sprintf("%s: %s %s", e.Label, e.Check, e.Subject)
	if e.Kind == Recovery {
		return Push{Title: title, Priority: "default", Tags: "white_check_mark", Body: e.Msg}
	}
	prefix := ""
	if e.Kind == Renotify {
		prefix = lang.T("ntfy.still")
	}
	if Severity(e.Check, e.Msg) == "error" {
		return Push{Title: title, Priority: "urgent", Tags: "rotating_light", Body: prefix + e.Msg}
	}
	return Push{Title: title, Priority: "high", Tags: "warning", Body: prefix + e.Msg}
}

// Pusher sends ntfy messages. The transport is goweb notify's (JSON API, so the topic never
// appears in a URL or an error); the interface keeps tests and callers independent of it.
type Pusher interface {
	Push(ctx context.Context, p Push) error
}

type notifyPusher struct{ t notify.Transport }

// NewNtfy publishes to topic on server (https) with an optional access token.
func NewNtfy(server, topic, token string) Pusher {
	k, _ := notify.KindByName("ntfy")
	return notifyPusher{k.New(notify.Values{"server": server, "topic": topic, "token": token})}
}

func (n notifyPusher) Push(ctx context.Context, p Push) error {
	var tags []string
	for _, t := range strings.Split(p.Tags, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	return n.t.Send(ctx, notify.Message{Subject: p.Title, Text: p.Body, Priority: p.Priority, Tags: tags})
}

// Sleep is replaceable in tests.
var Sleep = time.Sleep

// send makes one request with one retry. Errors name only scheme://host (the topic and push
// token are secrets).
func send(ctx context.Context, c *http.Client, method, target string, body []byte, headers map[string]string, what string) error {
	var last error
	for attempt := range 2 {
		if attempt > 0 {
			Sleep(3 * time.Second)
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("%s: bad request", what)
		}
		req.Header.Set("User-Agent", notify.UserAgent)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req) // #nosec G107 -- the operator's configured endpoint
		if err != nil {
			e := err
			if u := errors.Unwrap(err); u != nil {
				e = u
			}
			last = fmt.Errorf("%s: %s", what, strings.ReplaceAll(e.Error(), target, notify.Where(target)))
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode < 300 {
			return nil
		}
		last = fmt.Errorf("%s: HTTP %d", what, resp.StatusCode)
		if resp.StatusCode != 429 && resp.StatusCode < 500 {
			return last
		}
	}
	return last
}

// ---------------------------------------------------------------- Kuma push

// KumaPush calls an Uptime Kuma push URL with status "up" or "down", a short message and
// the run time.
func KumaPush(ctx context.Context, pushURL, status, msg string, took time.Duration) error {
	u, err := url.Parse(pushURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("kuma push: bad URL")
	}
	q := u.Query()
	q.Set("status", status)
	q.Set("msg", msg)
	q.Set("ping", strconv.FormatInt(took.Milliseconds(), 10))
	u.RawQuery = q.Encode()
	return send(ctx, &http.Client{Timeout: 15 * time.Second}, http.MethodGet, u.String(), nil, nil, "kuma push "+notify.Where(pushURL))
}

// ---------------------------------------------------------------- Mastodon / Mattermost

// Sender delivers a run's digest and events to the configured channels.
type Sender struct {
	Lang           i18n.Lang
	Name           string
	Mastodon       notify.Transport // nil = off
	MastodonTarget string
	MastodonLimit  int
	Mattermost     notify.Transport // nil = off
	Ntfy           Pusher           // nil = off
}

// NewSender builds the transports from the settings; an empty secret leaves the channel off.
func NewSender(lang i18n.Lang, name, mastoURL, mastoToken, mastoTarget string, mastoLimit int, mmHook string, ntfy Pusher) (*Sender, error) {
	s := &Sender{Lang: lang, Name: name, MastodonTarget: mastoTarget, MastodonLimit: mastoLimit, Ntfy: ntfy}
	if mastoToken != "" {
		k, _ := notify.KindByName("mastodon")
		s.Mastodon = k.New(notify.Values{"instance": mastoURL, "token": mastoToken, "visibility": "direct", "max_chars": strconv.Itoa(mastoLimit)})
	}
	if mmHook != "" {
		k, _ := notify.KindByName("mattermost")
		s.Mattermost = k.New(notify.Values{"webhook_url": mmHook})
	}
	return s, nil
}

// Send delivers everything; it keeps going when one channel fails and returns all errors.
func (s *Sender) Send(ctx context.Context, at time.Time, evs []Event) error {
	header, lines := Digest(s.Lang, s.Name, at, defanged(evs))
	var errs []error
	if s.Mattermost != nil {
		if err := s.Mattermost.Send(ctx, notify.Message{Subject: s.Name, Text: EscapeMarkup(Text(header, lines))}); err != nil {
			errs = append(errs, fmt.Errorf("mattermost: %w", err))
		}
	}
	if s.Mastodon != nil {
		posts := Split("@"+strings.TrimPrefix(s.MastodonTarget, "@")+" ", header, lines, s.MastodonLimit)
		ms := make([]notify.Message, len(posts))
		for i, p := range posts {
			sum := sha256.Sum256([]byte(p))
			ms[i] = notify.Message{Subject: s.Name, Text: p, Key: hex.EncodeToString(sum[:16])}
		}
		var err error
		if th, ok := s.Mastodon.(notify.Threader); ok {
			err = th.Thread(ctx, ms)
		} else {
			for _, m := range ms {
				if err = s.Mastodon.Send(ctx, m); err != nil {
					break
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("mastodon: %w", err))
		}
	}
	if s.Ntfy != nil {
		for _, kind := range []int{New, Renotify, Recovery} {
			for _, e := range evs {
				if e.Kind == kind {
					if err := s.Ntfy.Push(ctx, NtfyFor(s.Lang, e)); err != nil {
						errs = append(errs, err)
					}
				}
			}
		}
	}
	return errors.Join(errs...)
}
