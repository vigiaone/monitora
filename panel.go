package main

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"gitlab.gutocarvalho.net/open/base/goweb/apidocs"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/feedback"
	"gitlab.gutocarvalho.net/open/base/goweb/release"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/relnotes"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
)

// The panel (decision 0006): the fleet as the API sees it, behind goweb's sign-in. Viewers
// read; editors ack, unack and ask for a run now (CSRF on every POST). It shows what the file
// holds as locked. The look is open/base/ui (VISUAL.md), in pt and en.

//go:embed templates/*.html
var templateFS embed.FS

//go:embed assets
var assetFS embed.FS

//go:embed CHANGELOG.md
var changelog string

var releases = relnotes.MustParse(changelog)

const langCookie = "vigia_lang"

// panelCSP: the panel's own files only; no inline script, style or handler. script-src 'self'
// is for one file, goweb's /api-docs.js (the API page's copy buttons, decision 0007).
const panelCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

var tz = func() *time.Location {
	if l, err := time.LoadLocation("America/Sao_Paulo"); err == nil {
		return l
	}
	return time.UTC
}()

var panelFuncs = template.FuncMap{
	// dict builds the argument of a sub-template: (dict "P" $ "S" .)
	"dict": func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			if k, ok := kv[i].(string); ok {
				m[k] = kv[i+1]
			}
		}
		return m
	},
	"stateClass": func(s string) string {
		switch s {
		case state.Alerting:
			return "danger"
		case state.Pending:
			return "warn"
		}
		return "ok"
	},
}

func parseTemplates() *template.Template {
	t := template.Must(template.New("").Funcs(panelFuncs).Funcs(apidocs.Funcs).ParseFS(templateFS, "templates/*.html"))
	return template.Must(t.Parse(apidocs.Template)) // the API page (goweb apidocs)
}

// page is what every template gets.
type page struct {
	Lang, Family, Version, Path string
	Release                     release.View  // the version, the notice of a new one, where it runs
	Feedback                    feedback.View // the links to report a problem or ask for a feature
	T                           map[string]string
	User                        *auth.User
	Editor                      bool
	Local, Admin                bool // a local account: links to /account; admins to /admin/users
	CSRF                        template.HTML
	Flash                       string // a T key
	FlashBad                    bool
	Next                        string // this page, for the forms to come back to
	Durations                   []string
	Data                        any
}

// language: ?lang= (kept in a cookie), the cookie, Accept-Language, then MONITORA_LANG.
func (s *server) language(w http.ResponseWriter, r *http.Request) string {
	if l := r.URL.Query().Get("lang"); panelT[l] != nil {
		http.SetCookie(w, &http.Cookie{Name: langCookie, Value: l, Path: "/", MaxAge: 365 * 24 * 3600,
			HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		return l
	}
	if c, err := r.Cookie(langCookie); err == nil && panelT[c.Value] != nil {
		return c.Value
	}
	for _, part := range strings.Split(r.Header.Get("Accept-Language"), ",") {
		tag := strings.ToLower(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]))
		if base := strings.SplitN(tag, "-", 2)[0]; panelT[base] != nil {
			return base
		}
	}
	return s.app.cfg.Lang
}

func (s *server) newPage(w http.ResponseWriter, r *http.Request) page {
	lang := s.language(w, r)
	p := page{Lang: lang, Family: "gcn", Version: version, Release: s.latest.View("monitora", version, lang, false), Path: r.URL.Path, T: panelT[lang],
		Feedback: s.app.cfg.Feedback.View("monitora", version, lang),
		Next:     r.URL.Path, Durations: ackDurations}
	if r.URL.RawQuery != "" {
		q := r.URL.Query()
		q.Del("msg")
		q.Del("lang")
		if enc := q.Encode(); enc != "" {
			p.Next += "?" + enc
		}
	}
	if u, ok := s.auth.User(r); ok {
		p.Release = s.latest.View("monitora", version, lang, u.Level >= auth.Admin)
		p.User = &u
		p.Editor = u.Level >= auth.Editor
		p.Local = u.Provider == "local"
		p.Admin = p.Local && u.Level >= auth.Admin
	}
	if p.User != nil {
		p.CSRF = s.auth.CSRFInput(w, r)
	}
	if m := r.URL.Query().Get("msg"); flashes[m] != "" {
		p.Flash, p.FlashBad = flashes[m], strings.HasPrefix(m, "err-")
	}
	return p
}

// flashes are the messages a POST may leave (?msg=), each a T key.
var flashes = map[string]string{
	"acked": "flash_acked", "unacked": "flash_unacked", "requested": "flash_requested", "waiting": "flash_waiting",
	"err-file": "flash_file", "err-gone": "flash_gone", "err-input": "flash_input", "err-db": "flash_db", "err-soon": "flash_soon",
}

func (s *server) render(w http.ResponseWriter, name string, p page) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, p); err != nil {
		s.app.log("panel %s: %v", name, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

// renderError is the translated error page; details go to the log only.
func (s *server) renderError(w http.ResponseWriter, r *http.Request, status int, key string) {
	p := s.newPage(w, r)
	msg := p.T[key]
	if msg == "" {
		msg = http.StatusText(status)
	}
	p.Data = struct {
		Status int
		Msg    string
	}{status, msg}
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, "error.html", p); err != nil {
		http.Error(w, msg, status)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// panelRoutes adds the pages, the sign-in and the assets.
func (s *server) panelRoutes(mux *http.ServeMux) {
	sub, _ := fs.Sub(assetFS, "assets")
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(sub)))
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /\n"))
	})
	mux.HandleFunc("GET /release-notes", s.pageNotes)
	mux.HandleFunc("GET /api-docs", s.pageAPIDocs)
	mux.Handle("POST /api-docs", limitBody(s.auth.CSRF(http.HandlerFunc(s.pageAPIDocs))))
	apidocs.Register(mux)
	mux.Handle("GET /release-notes.json", relnotes.JSONHandler("monitora", version, releases))
	s.auth.Register(mux)
	view := func(h http.HandlerFunc) http.Handler {
		return s.auth.Require(auth.Viewer, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.refresh()
			h(w, r)
		}))
	}
	edit := func(h http.HandlerFunc) http.Handler {
		return s.auth.Require(auth.Editor, limitBody(s.auth.CSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.refresh()
			h(w, r)
		}))))
	}
	mux.Handle("GET /{$}", view(s.pageOverview))
	mux.Handle("GET /hosts", view(s.pageHosts))
	mux.Handle("GET /states", view(s.pageStates))
	mux.Handle("GET /acks", view(s.pageAcks))
	mux.Handle("GET /checks", view(s.pageChecks))
	mux.Handle("GET /config", view(s.pageConfig))
	mux.Handle("POST /ack", edit(s.postAck))
	mux.Handle("POST /unack", edit(s.postUnack))
	mux.Handle("POST /run", edit(s.postRun))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.renderError(w, r, http.StatusNotFound, "err_notfound")
	})
}

// maxForm caps a panel form's body: a key, a mode, a duration, a token's name; nothing here
// takes uploads. Outside CSRF, so the check itself reads a limited body.
const maxForm = 64 << 10

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- view models

type viewState struct {
	Key, Host, Check, Subject, State string
	Message                          string // what was measured last ("" = nothing yet)
	Since                            string // "há 2 h" / "2 h ago"
	Ack                              string // the mode in words ("" = none)
	AckUntil                         string
	AckFile                          bool
}

type viewRun struct {
	When, Ago, Status, RequestedBy string
	Hosts, Checks, Events          int
	Duration                       string
	Late                           bool
	Request                        *viewRequest
}

type viewRequest struct{ Ago, By string }

func (s *server) ago(unix int64, t map[string]string) string {
	if unix <= 0 {
		return ""
	}
	d := s.now().Sub(time.Unix(unix, 0))
	if d < 0 {
		d = 0
	}
	var n int
	var unit string
	switch {
	case d < time.Minute:
		return t["just_now"]
	case d < time.Hour:
		n, unit = int(d/time.Minute), "min"
	case d < 48*time.Hour:
		n, unit = int(d/time.Hour), "h"
	default:
		n, unit = int(d/(24*time.Hour)), t["days_short"]
	}
	return fmt.Sprintf(t["ago_fmt"], fmt.Sprintf("%d %s", n, unit))
}

func when(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return time.Unix(unix, 0).In(tz).Format("2006-01-02 15:04")
}

// modeWords says an ack's mode in the page's language.
func modeWords(rn string, t map[string]string) string {
	switch rn {
	case state.Mute:
		return t["mode_mute"]
	case "86400":
		return t["mode_daily"]
	case "604800":
		return t["mode_weekly"]
	case "3600":
		return t["mode_hourly"]
	}
	if n, err := strconv.ParseInt(rn, 10, 64); err == nil {
		return fmt.Sprintf(t["mode_every"], (time.Duration(n) * time.Second).String())
	}
	return rn
}

func (s *server) viewOf(r state.Row, snap snapshot, t map[string]string) viewState {
	v := viewState{Key: r.Key, Host: r.Label, Check: r.Check, Subject: r.Subject, State: r.State, Message: snap.messages[r.Key]}
	if r.State != state.OK {
		v.Since = s.ago(r.Since, t)
	}
	if a, ok := snap.acks[r.Key]; ok {
		v.Ack, v.AckFile = modeWords(a.Renotify, t), fromFile(a)
		if a.Until > 0 {
			v.AckUntil = when(a.Until)
		}
	}
	return v
}

func (s *server) lastRun(t map[string]string) (*viewRun, error) {
	st, release, err := s.store()
	if err != nil {
		return nil, err
	}
	defer release()
	lr, ok, err := st.GetLastRun()
	if err != nil {
		return nil, err
	}
	v := &viewRun{}
	if ok {
		v.When, v.Ago, v.Status = when(lr.At), s.ago(lr.At, t), t["run_"+lr.Status]
		if v.Status == "" {
			v.Status = lr.Status
		}
		v.Hosts, v.Checks, v.Events, v.RequestedBy = lr.Hosts, lr.Checks, lr.Events, lr.RequestedBy
		v.Duration = (time.Duration(lr.DurationMS) * time.Millisecond).Round(time.Second).String()
		v.Late = s.now().Sub(time.Unix(lr.At, 0)) > time.Duration(s.app.cfg.LateMins)*time.Minute
	}
	if rr, ok, err := st.GetRunRequest(); err == nil && ok {
		v.Request = &viewRequest{Ago: s.ago(rr.At, t), By: rr.By}
	}
	return v, nil
}

// ---------------------------------------------------------------- pages

func (s *server) pageOverview(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	snap, err := s.read()
	if err != nil {
		s.app.log("panel: %v", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "err_db")
		return
	}
	hosts, _ := s.app.hosts()
	run, err := s.lastRun(p.T)
	if err != nil {
		s.app.log("panel: %v", err)
	}
	var problems []viewState
	alerting, pending := 0, 0
	for _, row := range snap.rows {
		switch row.State {
		case state.Alerting:
			alerting++
		case state.Pending:
			pending++
		default:
			continue
		}
		problems = append(problems, s.viewOf(row, snap, p.T))
	}
	sortProblems(problems)
	p.Data = struct {
		Hosts, Alerting, Pending, Acks, Keys int
		Problems                             []viewState
		Run                                  *viewRun
		Watch                                viewWatch
	}{len(hosts), alerting, pending, len(snap.acks), len(snap.rows), problems, run, s.watchView(p.Lang, p.T)}
	s.render(w, "overview.html", p)
}

// alerting first, then by host, check, subject
func sortProblems(v []viewState) {
	rank := map[string]int{state.Alerting: 0, state.Pending: 1, state.OK: 2}
	sort.SliceStable(v, func(i, j int) bool {
		if rank[v[i].State] != rank[v[j].State] {
			return rank[v[i].State] < rank[v[j].State]
		}
		return v[i].Host+"\x00"+v[i].Check+"\x00"+v[i].Subject < v[j].Host+"\x00"+v[j].Check+"\x00"+v[j].Subject
	})
}

func (s *server) pageHosts(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	hosts, err := s.app.hosts()
	if err != nil {
		s.app.log("panel hosts: %v", err)
		s.renderError(w, r, http.StatusInternalServerError, "err_internal")
		return
	}
	snap, err := s.read()
	if err != nil {
		s.app.log("panel: %v", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "err_db")
		return
	}
	type agg struct{ keys, problems, worst int }
	rank := map[string]int{state.OK: 0, state.Pending: 1, state.Alerting: 2}
	by := map[string]*agg{}
	for _, row := range snap.rows {
		a := by[row.Label]
		if a == nil {
			a = &agg{}
			by[row.Label] = a
		}
		a.keys++
		if row.State != state.OK {
			a.problems++
		}
		a.worst = max(a.worst, rank[row.State])
	}
	names := []string{state.OK, state.Pending, state.Alerting}
	type vh struct {
		Label, Alias, Profile, State string
		Keys, Problems               int
		Link                         string
	}
	var out []vh
	for _, h := range hosts {
		v := vh{Label: h.Label, Alias: h.Alias, Profile: h.Profile, State: state.OK, Link: "/states?host=" + url.QueryEscape(h.Label)}
		if a := by[h.Label]; a != nil {
			v.Keys, v.Problems, v.State = a.keys, a.problems, names[a.worst]
		}
		out = append(out, v)
	}
	p.Data = struct {
		Hosts    []vh
		FromFile bool
	}{out, s.app.file.Load() != nil}
	s.render(w, "hosts.html", p)
}

func (s *server) pageStates(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	host, want := r.URL.Query().Get("host"), r.URL.Query().Get("state")
	if want != "" && !apiStateNames[want] {
		want = ""
	}
	snap, err := s.read()
	if err != nil {
		s.app.log("panel: %v", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "err_db")
		return
	}
	var out []viewState
	for _, row := range snap.rows {
		if (host != "" && row.Label != host) || (want != "" && row.State != want) {
			continue
		}
		out = append(out, s.viewOf(row, snap, p.T))
	}
	sortProblems(out)
	const limit = 500
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	type filter struct {
		Label, Href string
		On          bool
	}
	var filters []filter
	for _, f := range []string{"", state.Alerting, state.Pending, state.OK} {
		q := url.Values{}
		if host != "" {
			q.Set("host", host)
		}
		if f != "" {
			q.Set("state", f)
		}
		href := "/states"
		if enc := q.Encode(); enc != "" {
			href += "?" + enc
		}
		label := p.T["filter_all"]
		if f != "" {
			label = p.T["state_"+f]
		}
		filters = append(filters, filter{label, href, f == want})
	}
	p.Data = struct {
		Host    string
		Filters []filter
		States  []viewState
		More    bool
	}{host, filters, out, more}
	s.render(w, "states.html", p)
}

func (s *server) pageAcks(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	snap, err := s.read()
	if err != nil {
		s.app.log("panel: %v", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "err_db")
		return
	}
	type va struct {
		Key, Host, Check, Subject, Mode, Until, Created string
		File                                            bool
	}
	var out []va
	for _, a := range snap.acks {
		v := va{Key: a.Key, Host: a.Label, Check: a.Check, Subject: a.Subject, Mode: modeWords(a.Renotify, p.T),
			Until: when(a.Until), Created: a.Created, File: fromFile(a)}
		if v.File {
			v.Created = ""
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	p.Data = out
	s.render(w, "acks.html", p)
}

func (s *server) pageChecks(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	cks, err := s.app.loadChecks()
	if err != nil {
		s.app.log("panel checks: %v", err)
		s.renderError(w, r, http.StatusInternalServerError, "err_internal")
		return
	}
	type vc struct {
		Name, Type, Hosts, Detail string
		Builtin                   bool
	}
	var out []vc
	for _, c := range cks {
		sp, ok := c.(*checks.Spec)
		if !ok {
			out = append(out, vc{Name: c.Name(), Type: "builtin", Hosts: "*", Builtin: true, Detail: builtinWhat(c.Name(), p.Lang)})
			continue
		}
		detail := strings.Join(sp.Units, ", ")
		switch {
		case sp.URL != "":
			detail = checks.RedactURL(sp.URL)
		case sp.Port != 0 && sp.Type == "port":
			detail = strconv.Itoa(sp.Port)
		case sp.Query != "":
			detail = sp.Query
		case sp.File != "":
			detail = sp.File
		case sp.Connect != "":
			detail = sp.Connect
		}
		out = append(out, vc{Name: sp.CheckName, Type: sp.Type, Hosts: strings.Join(sp.Hosts, ", "), Detail: detail})
	}
	p.Data = struct {
		Checks   []vc
		FromFile bool
	}{out, s.app.file.Load() != nil}
	s.render(w, "checks.html", p)
}

func (s *server) pageConfig(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	type vcfg struct {
		Source, Digest, Path string
		FromLastGood         bool
		Sets                 []string
		Lang, Label          string
		Database             string
		Channels             []state.Channel // as the last run saw them (nil = not recorded yet)
		Quiet                string
	}
	v := vcfg{Source: "file", Lang: s.app.cfg.Lang, Label: s.app.cfg.Label, Database: dbKind(s.app.cfg.DB)}
	if f := s.app.file.Load(); f != nil {
		v.Source, v.Digest, v.FromLastGood, v.Sets = "file", f.Digest, f.FromLastGood, f.Sets
	}
	v.Channels, v.Quiet = s.channels()
	p.Data = v
	s.render(w, "config.html", p)
}

func dbKind(target string) string {
	if state.IsDSN(target) {
		return "PostgreSQL"
	}
	return "SQLite"
}

// pageAPIDocs is the API page (goweb apidocs; decision 0007): the documentation for everyone
// and, signed in at viewer or more, the person's own read tokens in the tokens file. Write
// scopes (acks:write, runs:write) stay on the command line.
func (s *server) pageAPIDocs(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	T, base := p.T, strings.TrimRight(s.app.cfg.Get("MONITORA_BASE_URL"), "/")
	o := apidocs.Options{App: "monitora", Kicker: "vigia · monitora", BaseURL: base, Lang: p.Lang, Lede: T["api_lede"], Rule: T["api_rule"],
		Scopes: []apidocs.Def{{Name: "read", What: T["api_scope_read"]}, {Name: scopeAcks, What: T["api_scope_acks"]}, {Name: scopeRuns, What: T["api_scope_runs"]}},
		Examples: []apidocs.Example{
			{Title: T["api_ex_states"], Code: "TOKEN=vigia_…   # " + T["api_from_vault"] + "\nAPI=" + base + "/api/v1\ncurl -s -H \"Authorization: Bearer $TOKEN\" $API/states"},
			{Title: T["api_ex_health"], Code: "curl -s -H \"Authorization: Bearer $TOKEN\" $API/health"}}}
	ap, err := apidocs.New(w, r, s.auth, &auth.WebTokens{Tokens: s.tk}, openapiDoc, o)
	if err != nil {
		s.app.log("panel api docs: %v", err)
		s.renderError(w, r, http.StatusInternalServerError, "")
		return
	}
	p.Data = &ap
	s.render(w, "apidocs.html", p)
}

func (s *server) pageNotes(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	p.Data = relnotes.HTML(releases)
	s.render(w, "notes.html", p)
}

// ---------------------------------------------------------------- actions

// back sends the person to the page the form came from (same site only), with a message.
func back(w http.ResponseWriter, r *http.Request, msg string) {
	next := r.PostFormValue("next")
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.IndexFunc(next, func(c rune) bool { return c == '\\' || c < 0x20 || c == 0x7f }) >= 0 {
		next = "/"
	}
	sep := "?"
	if strings.Contains(next, "?") {
		sep = "&"
	}
	http.Redirect(w, r, next+sep+"msg="+msg, http.StatusSeeOther)
}

func who(u auth.User) string { return "panel:" + u.Name }

func (s *server) actionMsg(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errFromFile):
		return "err-file"
	case errors.Is(err, errNotFound):
		return "err-gone"
	case errors.Is(err, errBadInput):
		return "err-input"
	case errors.Is(err, errTooSoon):
		return "err-soon"
	}
	s.app.log("panel action: %v", err)
	return "err-db"
}

func (s *server) postAck(w http.ResponseWriter, r *http.Request) {
	u, _ := s.auth.User(r)
	_, err := s.doAck(r.PostFormValue("key"), r.PostFormValue("mode"), r.PostFormValue("for"), who(u))
	if m := s.actionMsg(err); m != "" {
		back(w, r, m)
		return
	}
	back(w, r, "acked")
}

func (s *server) postUnack(w http.ResponseWriter, r *http.Request) {
	u, _ := s.auth.User(r)
	if m := s.actionMsg(s.doUnack(r.PostFormValue("key"), who(u))); m != "" {
		back(w, r, m)
		return
	}
	back(w, r, "unacked")
}

func (s *server) postRun(w http.ResponseWriter, r *http.Request) {
	u, _ := s.auth.User(r)
	_, created, err := s.doRequestRun(who(u))
	if m := s.actionMsg(err); m != "" {
		back(w, r, m)
		return
	}
	if !created {
		back(w, r, "waiting")
		return
	}
	back(w, r, "requested")
}
