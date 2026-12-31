package main

import (
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/auth/authdb"
	"gitlab.gutocarvalho.net/open/base/goweb/feedback"
	"gitlab.gutocarvalho.net/open/base/goweb/metrics"
	"gitlab.gutocarvalho.net/open/base/goweb/probe"
	"gitlab.gutocarvalho.net/open/base/goweb/release"

	"go.yaml.in/yaml/v4"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

// `monitora serve` is the read-only API (goweb's api style, decision 0009 there; 0003 here),
// so the other apps can ask what is wrong in the fleet. It reads what `run` stored: it never
// takes the lock, writes the state, measures or sends, and it holds no secret (it needs no
// worker.env). Every route needs a token (Auth.RequireBearer with the panel, so a local
// account's tokens end with it; auth.RequireBearer without). With MONITORA_BASE_URL set, serve
// also has the panel and three writes (decision 0006, panel.go and actions.go).

//go:embed openapi.yaml
var openapiDoc []byte

type server struct {
	latest *release.Checker // the latest version of the app; nil with updates.check off (goweb 0022)
	probes *probe.Probes    // /livez, /readyz and the stop
	app    *app
	tk     *auth.Tokens
	now    func() time.Time

	// the panel and the write API (decision 0006): nil when MONITORA_BASE_URL is not set, and
	// serve is the read-only API it was
	auth *auth.Auth
	tmpl *template.Template

	closeAuth func() // closes the sign-in database, if there is one (signInDB)

	mu  sync.Mutex
	pg  *state.Store // PostgreSQL: one read-only pool for the process, opened on first use
	pgw *state.Store // and one read-write pool for the panel's and the API's changes
}

// newServer builds the server; with MONITORA_BASE_URL set it adds goweb's sign-in (the same
// variables as the family's other apps: MONITORA_AUTH, MONITORA_SECRET, MONITORA_AUTH_KEY...).
func (a *app) newServer() (*server, error) {
	s := &server{app: a, tk: a.tokens(), now: time.Now, probes: probe.New()}
	s.probes.Check("database", s.ping)
	// the API's failure limit counts per client: behind the proxy that is X-Forwarded-For,
	// otherwise every caller shares the gateway's address and five bad tokens lock out all
	proxies, err := auth.ParseProxies(a.cfg.Get("MONITORA_TRUSTED_PROXIES"))
	if err != nil {
		return nil, fmt.Errorf("MONITORA_TRUSTED_PROXIES: %w", err)
	}
	s.tk.TrustedProxies = proxies
	if a.cfg.Get("MONITORA_BASE_URL") == "" {
		return s, s.signIn(&auth.Config{}) // the API alone: only its tokens
	}
	ac, err := a.authConfig()
	if err != nil {
		return nil, err
	}
	// sessions ended by sign-out (goweb 0015) live next to the API's tokens, which serve
	// already writes: in the container DIR (/data) is read-only and the tokens' mount is not
	if a.cfg.Get("MONITORA_SESSIONS_FILE") == "" {
		ac.SessionsFile = sessionsFile(a.cfg.Tokens)
	}
	ac.App, ac.Title, ac.Family, ac.Version = "vigia", "monitora", "gcn", version
	ac.Lang = s.language
	ac.OnError = func(w http.ResponseWriter, r *http.Request, status int, key string) {
		s.renderError(w, r, status, "auth_"+key)
	}
	ac.OnEvent = func(r *http.Request, e auth.Event) {
		if r != nil && r.Context().Value(readRouteKey{}) != nil {
			s.logRead(r, e) // the read routes keep the lines they had before the panel's guard
			return
		}
		a.log("access: %s provider=%s account=%q level=%s detail=%q", e.Kind, e.Provider, e.Account, e.Level, e.Detail)
	}
	if err := s.signIn(&ac); err != nil {
		return nil, err
	}
	if s.auth, err = auth.New(ac); err != nil {
		s.closeAuth()
		return nil, err
	}
	// /admin/users revokes the API tokens a local account made when it is disabled, demoted or
	// deleted, and a new account under an old name starts with none (goweb 0015)
	if l, ok := s.auth.Local(); ok {
		l.Tokens = s.tk
	}
	s.tmpl = parseTemplates()
	return s, nil
}

// authDBEnv names the sign-in database; it holds a password, so a variable.
const authDBEnv = "MONITORA_AUTH_DB"

// signInDB puts the accounts, API tokens, ended sessions and failed sign-ins in the database of
// MONITORA_AUTH_DB when it is set, so several replicas of the panel answer as one (decision
// 0013); without it they stay in their files. What the files hold comes in the first time.
// serve and the user and token commands all go through here. Call close when done.
func (a *app) signInDB(ac *auth.Config, t *auth.Tokens) (close func(), err error) {
	target := strings.TrimSpace(a.cfg.Get(authDBEnv))
	if target == "" {
		return func() {}, nil
	}
	d, err := authdb.Setup(target, ac, t)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", authDBEnv, err)
	}
	return func() { d.SQL.Close() }, nil
}

// signIn is signInDB for the server, which is not ready without that database.
func (s *server) signIn(ac *auth.Config) (err error) {
	if s.closeAuth, err = s.app.signInDB(ac, s.tk); err == nil && ac.DB != nil {
		s.probes.Check("sign-in database", ac.DB.SQL.PingContext)
	}
	return err
}

// store opens the database read-only for one request. A SQLite file is opened per request
// (a run never waits for the API); PostgreSQL shares one read-only pool, opened again after a
// failure. release is called when the request is done with it.
// refresh re-reads monitora.yaml (or the last good copy) so a pipeline's change shows without a
// restart, as hosts.list always did. serve never writes the copy. On a file that does not
// pass at all it keeps what it had and logs.
func (s *server) refresh() {
	if s.app.filePath == "" {
		return
	}
	vf, err := vfile.Load(s.app.filePath)
	if err != nil {
		lg, lerr := vfile.LastGood(s.app.filePath, err)
		if lerr != nil {
			if cur := s.app.file.Load(); cur == nil || cur.Err == nil {
				s.app.log("%v — the API keeps the configuration it had", err)
			}
			return
		}
		vf = lg
	}
	s.app.file.Store(vf)
}

func (s *server) store() (st *state.Store, release func(), err error) {
	if !state.IsDSN(s.app.cfg.DB) {
		st, err = s.app.open(true)
		if err != nil {
			return nil, nil, err
		}
		return st, func() { st.Close() }, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pg == nil {
		if s.pg, err = s.app.open(true); err != nil {
			s.pg = nil
			return nil, nil, err
		}
	}
	cp := *s.pg // the pool is shared; the file's acks are this request's
	cp.FileAcks = s.app.file.Load().AckMap()
	return &cp, func() {}, nil
}

// sessionsFile is the default MONITORA_SESSIONS_FILE: sessions.json beside the tokens file.
func sessionsFile(tokens string) string {
	return filepath.Join(filepath.Dir(tokens), "sessions.json")
}

// authConfig is goweb's sign-in from the providers file, once its *_env keys name no variable
// 4.0 renamed (checkProvidersEnv).
func (a *app) authConfig() (auth.Config, error) {
	if err := checkProvidersEnv(a.cfg.Get(envPrefix + "_AUTH_CONFIG")); err != nil {
		return auth.Config{}, err
	}
	c, err := auth.FromEnv(envPrefix, a.cfg.Get, a.cfg.Dir)
	c.Feedback = func(lang string) feedback.View { return a.cfg.Feedback.View("monitora", version, lang) } // the sign-in pages too
	return c, err
}

// checkProvidersEnv refuses a providers file whose client_id_env or client_secret_env names a
// 3.x variable (VIGIA_LOGIN_CLIENT_ID...): since 4.0 monitora's variables start with
// MONITORA_ (decision 0012). The central platform's VIGIA_CENTRAL_* names are not monitora's.
// The message names the key and both variables, never a value. A file that cannot be read is
// left to goweb, which says why.
func checkProvidersEnv(path string) error {
	if path == "" {
		return nil
	}
	body, err := os.ReadFile(path) // #nosec G304 -- the operator's providers file
	if err != nil {
		return nil
	}
	var y struct {
		Auth struct {
			Providers []struct {
				ID              string `yaml:"id"`
				ClientIDEnv     string `yaml:"client_id_env"`
				ClientSecretEnv string `yaml:"client_secret_env"`
			} `yaml:"providers"`
		} `yaml:"auth"`
	}
	if yaml.Unmarshal(body, &y) != nil {
		return nil
	}
	var bad []string
	for _, p := range y.Auth.Providers {
		for _, k := range []struct{ key, name string }{{"client_id_env", p.ClientIDEnv}, {"client_secret_env", p.ClientSecretEnv}} {
			nk := config.RenamedTo(k.name)
			if rest, ok := strings.CutPrefix(k.name, "VIGIA_"); ok && nk == "" && !strings.HasPrefix(k.name, "VIGIA_CENTRAL_") {
				nk = envPrefix + "_" + rest
			}
			if nk != "" {
				bad = append(bad, fmt.Sprintf("auth.providers.%s.%s names %s, no longer read since 4.0: name %s (and rename the variable)", p.ID, k.key, k.name, nk))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s: %s", path, strings.Join(bad, "; "))
	}
	return nil
}

// envPrefix starts monitora's own variables (goweb's auth reads <envPrefix>_SECRET,
// <envPrefix>_AUTH_KEY...). The identity it does not touch is pinned by TestProductionIdentity.
const envPrefix = "MONITORA"

func (a *app) tokens() *auth.Tokens {
	return &auth.Tokens{Path: a.cfg.Tokens, Prefix: "vigia"}
}

// healthURL is where the container healthcheck finds the server. It follows MONITORA_LISTEN in
// every form: a wildcard or empty host means "this machine", a specific address (IPv6 in
// brackets included) is probed as it is.
func healthURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}

// serve runs the API until SIGTERM/SIGINT.
func (a *app) serve(healthcheck bool) int {
	if healthcheck { // the container's probe: distroless has no curl
		u, err := healthURL(a.cfg.Listen)
		if err != nil {
			a.log("healthcheck: %v", err)
			return 1
		}
		c := &http.Client{Timeout: 3 * time.Second}
		resp, err := c.Get(u) // #nosec G107 -- local health probe, URL built from our own listen address
		if err != nil {
			return 1
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 1
		}
		return 0
	}
	a.serving = true
	s, err := a.newServer()
	if err != nil {
		slog.Error("serve: " + err.Error())
		return 1
	}
	defer s.closeAuth()
	m := s.newMetrics()
	srv := &http.Server{Addr: a.cfg.Listen, Handler: m.HTTP(s.handler()), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 16 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if s.auth != nil && a.cfg.Updates {
		s.latest = release.New("open/vigia", "monitora")
		go s.latest.Run(ctx)
	}
	if err := m.Start(ctx, a.cfg.Metrics.Listen); err != nil {
		slog.Error("serve: " + err.Error())
		return 1
	}
	if s.auth != nil {
		a.log("monitora %s serving the panel and the API on %s", version, a.cfg.Listen)
	} else {
		a.log("monitora %s serving the API on %s", version, a.cfg.Listen)
	}
	if err := s.probes.Serve(ctx, srv); err != nil {
		a.log("serve: %v", err)
		return 1
	}
	return 0
}

// ping is /readyz's check: the database opens and answers.
func (s *server) ping(ctx context.Context) error {
	st, release, err := s.store()
	if err != nil {
		return err
	}
	defer release()
	return st.DB.PingContext(ctx)
}

// isProbe: the paths a machine asks, answered in plain text.
func isProbe(path string) bool { return path == "/healthz" || path == "/livez" || path == "/readyz" }

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	s.probes.Register(mux)                      // /livez and /readyz
	mux.Handle("GET /healthz", s.probes.Live()) // docker's healthcheck and Uptime Kuma
	s.routes(mux)
	if s.auth != nil {
		s.panelRoutes(mux)
	}
	return s.wrap(mux)
}

// wrap puts the security headers on every response (errors, assets, sign-in, the API and a
// panic's 500 included) and contains a panic to its own request.
func (s *server) wrap(next http.Handler) http.Handler {
	return s.recoverPanics(s.securityHeaders(next))
}

func (s *server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") || isProbe(r.URL.Path) || s.auth == nil {
			h.Set("Content-Security-Policy", "default-src 'none'; font-src 'self'; frame-ancestors 'none'")
		} else {
			h.Set("Content-Security-Policy", panelCSP)
			if strings.HasPrefix(r.URL.Path, "/assets/") {
				h.Set("Cache-Control", "public, max-age=3600") // versioned by ?v=
			}
		}
		next.ServeHTTP(w, r)
	})
}

// recoverPanics turns a panic into a 500 for that request only and logs it. The visitor never
// sees the panic text: the API answers its `internal` error, the panel its translated error
// page, anything else the plain status.
func (s *server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			slog.Error("panic", "method", r.Method, "path", r.URL.Path, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			switch {
			case strings.HasPrefix(r.URL.Path, "/api/"):
				api.Error(w, http.StatusInternalServerError, api.CodeInternal, "")
			case s.auth != nil && !isProbe(r.URL.Path):
				s.panicPage(w, r)
			default:
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// panicPage is the panel's error page for a panic; if the page itself fails, the plain status.
func (s *server) panicPage(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if v := recover(); v != nil {
			s.app.log("panic page %s: %v", r.URL.Path, v)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}
	}()
	s.renderError(w, r, http.StatusInternalServerError, "err_internal")
}

// readRouteKey marks a request to a read route, so the panel's Config.OnEvent logs its
// events as the read guard always did.
type readRouteKey struct{}

// logRead logs a read route's event: refusals only, a log line per accepted call would drown
// the log.
func (s *server) logRead(r *http.Request, e auth.Event) {
	if e.Kind != "api" {
		s.app.log("api %s %s %s", e.Kind, e.Account, r.URL.Path)
	}
}

// routes registers the API and returns its router (the tests hold it against openapi.yaml).
func (s *server) routes(mux *http.ServeMux) *api.Router {
	guard := func(h http.Handler) http.Handler {
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.refresh() // one view of monitora.yaml per request, before hosts, checks or acks are read
			h.ServeHTTP(w, r)
		})
		if s.auth == nil { // headless: no accounts, so no token has an owner to check
			return auth.RequireBearer(s.tk, s.logRead, next)
		}
		// with the panel, the sign-in module's guard: a token a local account made on the web
		// ends when that account is deleted, disabled, demoted or made again (goweb 0015)
		bearer := s.auth.RequireBearer(s.tk, next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bearer.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), readRouteKey{}, true)))
		})
	}
	r := api.NewRouter(mux, guard)
	r.Handle("GET /hosts", guard(http.HandlerFunc(s.apiHosts)))
	r.Handle("GET /states", guard(http.HandlerFunc(s.apiStates)))
	r.Handle("GET /problems", guard(http.HandlerFunc(s.apiProblems)))
	r.Handle("GET /checks", guard(http.HandlerFunc(s.apiChecks)))
	r.Handle("GET /acks", guard(http.HandlerFunc(s.apiAcks)))
	r.Handle("GET /health", guard(http.HandlerFunc(s.apiHealth)))
	r.Handle("GET /config", guard(http.HandlerFunc(s.apiConfig)))
	if s.auth != nil { // writes need the sign-in module's scope check (decision 0006)
		write := func(scope string, h http.HandlerFunc) http.Handler {
			return s.auth.RequireScope(s.tk, scope, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				s.refresh()
				h(w, r)
			}))
		}
		r.Handle("POST /acks", write(scopeAcks, s.apiAckCreate))
		r.Handle("DELETE /acks/{key}", write(scopeAcks, s.apiAckDelete))
		r.Handle("POST /runs", write(scopeRuns, s.apiRunCreate))
	}
	if err := r.ServeSpec(openapiDoc); err != nil {
		panic(err) // the embedded document is checked by the tests
	}
	return r
}

func (s *server) fail(w http.ResponseWriter, what string, err error) {
	s.app.log("api %s: %v", what, err)
	api.Error(w, http.StatusInternalServerError, api.CodeInternal, "")
}

// snapshot is what one request reads: the stored keys and the acks active now. The store is
// opened read-only per request, so a run in progress never waits for the API.
type snapshot struct {
	rows []state.Row
	acks map[string]state.Ack
	// messages: what each key measured last, by key
	messages map[string]string
}

func (s *server) read() (snapshot, error) {
	st, release, err := s.store()
	if err != nil {
		return snapshot{}, err
	}
	defer release()
	rows, err := st.Rows()
	if err != nil {
		return snapshot{}, err
	}
	all, err := st.Acks()
	if err != nil {
		return snapshot{}, err
	}
	messages, err := st.Messages()
	if err != nil {
		return snapshot{}, err
	}
	now := s.now().Unix()
	acks := map[string]state.Ack{}
	for _, a := range all {
		if a.Active(now) { // never ActiveAck: it deletes expired acks
			acks[a.Key] = a
		}
	}
	return snapshot{rows, acks, messages}, nil
}

func unixTime(sec int64) *string {
	if sec <= 0 {
		return nil
	}
	return api.Time(time.Unix(sec, 0))
}

type apiAck struct {
	Mode  string  `json:"mode"` // mute, or seconds between reminders
	Until *string `json:"until"`
}

type apiState struct {
	Key        string  `json:"key"`
	Host       string  `json:"host"`
	Check      string  `json:"check"`
	Subject    string  `json:"subject"`
	State      string  `json:"state"`
	Message    string  `json:"message"`
	Since      *string `json:"since"`
	LastNotify *string `json:"last_notify"`
	Ack        *apiAck `json:"ack"`
}

func (snap snapshot) state(r state.Row) apiState {
	v := apiState{Key: r.Key, Host: r.Label, Check: r.Check, Subject: r.Subject, State: r.State, Message: snap.messages[r.Key],
		LastNotify: unixTime(r.LastNotify)}
	if r.State != state.OK {
		v.Since = unixTime(r.Since)
	}
	if a, ok := snap.acks[r.Key]; ok {
		v.Ack = &apiAck{Mode: a.Renotify, Until: unixTime(a.Until)}
	}
	return v
}

var (
	apiStateNames = map[string]bool{state.OK: true, state.Pending: true, state.Alerting: true}
	apiName       = regexp.MustCompile(`^[\x21-\x7e]{1,100}$`)
)

// GET /api/v1/states?host=&check=&state=&limit=&offset=: every stored key.
func (s *server) apiStates(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	host, check, st := q.Get("host"), q.Get("check"), q.Get("state")
	page, err := api.ParsePage(r)
	if err != nil || (host != "" && !apiName.MatchString(host)) || (check != "" && !apiName.MatchString(check)) ||
		(st != "" && !apiStateNames[st]) {
		api.Error(w, http.StatusBadRequest, api.CodeBadParameter, "host and check: a name; state: OK, PENDING or ALERTING; limit 1-200")
		return
	}
	snap, err := s.read()
	if err != nil {
		s.fail(w, "states", err)
		return
	}
	all := []apiState{}
	for _, row := range snap.rows {
		if (host != "" && row.Label != host) || (check != "" && row.Check != check) || (st != "" && row.State != st) {
			continue
		}
		all = append(all, snap.state(row))
	}
	window, list := api.Window(all, page)
	api.JSON(w, http.StatusOK, struct {
		Version string `json:"version"`
		api.List
		States []apiState `json:"states"`
	}{version, list, window})
}

// GET /api/v1/problems: what is not OK now, alerting first, oldest first (not paged).
func (s *server) apiProblems(w http.ResponseWriter, _ *http.Request) {
	snap, err := s.read()
	if err != nil {
		s.fail(w, "problems", err)
		return
	}
	out := []apiState{}
	var since []int64
	for _, row := range snap.rows {
		if row.State != state.OK {
			out = append(out, snap.state(row))
			since = append(since, row.Since)
		}
	}
	idx := make([]int, len(out))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		ia, ib := idx[a], idx[b]
		if (out[ia].State == state.Alerting) != (out[ib].State == state.Alerting) {
			return out[ia].State == state.Alerting
		}
		return since[ia] < since[ib]
	})
	sorted := make([]apiState, len(out))
	alerting := 0
	for i, j := range idx {
		sorted[i] = out[j]
		if out[j].State == state.Alerting {
			alerting++
		}
	}
	api.JSON(w, http.StatusOK, struct {
		Version  string     `json:"version"`
		Alerting int        `json:"alerting"`
		Pending  int        `json:"pending"`
		Problems []apiState `json:"problems"`
	}{version, alerting, len(sorted) - alerting, sorted})
}

type apiHost struct {
	Alias    string `json:"alias"`
	Label    string `json:"label"`
	Profile  string `json:"profile,omitempty"`
	Status   string `json:"status"` // OK, PENDING or ALERTING: the worst of its keys
	Keys     int    `json:"keys"`
	Problems int    `json:"problems"`
}

// GET /api/v1/hosts: the inventory, in its order, each with the worst state of its keys.
func (s *server) apiHosts(w http.ResponseWriter, _ *http.Request) {
	hosts, err := s.app.hosts()
	if err != nil {
		s.fail(w, "hosts", err)
		return
	}
	snap, err := s.read()
	if err != nil {
		s.fail(w, "hosts", err)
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
	out := []apiHost{}
	for _, h := range hosts {
		v := apiHost{Alias: h.Alias, Label: h.Label, Profile: h.Profile, Status: state.OK}
		if a := by[h.Label]; a != nil {
			v.Keys, v.Problems, v.Status = a.keys, a.problems, names[a.worst]
		}
		out = append(out, v)
	}
	api.JSON(w, http.StatusOK, struct {
		Version string    `json:"version"`
		Hosts   []apiHost `json:"hosts"`
	}{version, out})
}

type apiCheck struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"` // builtin, unit, port, http, dig, cert
	Hosts       []string `json:"hosts"`
	Subject     string   `json:"subject,omitempty"`
	MinDuration string   `json:"min_duration,omitempty"`
	Units       []string `json:"units,omitempty"`
	Port        int      `json:"port,omitempty"`
	URL         string   `json:"url,omitempty"` // without user, password or query: a URL may carry a secret
	Query       string   `json:"query,omitempty"`
	File        string   `json:"file,omitempty"`
}

// GET /api/v1/checks: the built-ins and the checks declared in monitora.yaml.
func (s *server) apiChecks(w http.ResponseWriter, _ *http.Request) {
	cks, err := s.app.loadChecks()
	if err != nil {
		s.fail(w, "checks", err)
		return
	}
	out := []apiCheck{}
	for _, c := range cks {
		sp, ok := c.(*checks.Spec)
		if !ok {
			out = append(out, apiCheck{Name: c.Name(), Type: "builtin", Hosts: []string{"*"}})
			continue
		}
		v := apiCheck{Name: sp.CheckName, Type: sp.Type, Hosts: sp.Hosts, Subject: sp.Subject, MinDuration: sp.MinDuration,
			Units: sp.Units, Port: sp.Port, Query: sp.Query, File: sp.File}
		if sp.URL != "" {
			v.URL = checks.RedactURL(sp.URL)
		}
		if v.Hosts == nil {
			v.Hosts = []string{}
		}
		out = append(out, v)
	}
	api.JSON(w, http.StatusOK, struct {
		Version string     `json:"version"`
		Checks  []apiCheck `json:"checks"`
	}{version, out})
}

type apiAckItem struct {
	Key     string  `json:"key"`
	Host    string  `json:"host"`
	Check   string  `json:"check"`
	Subject string  `json:"subject"`
	Mode    string  `json:"mode"`
	Until   *string `json:"until"`
	Created string  `json:"created"`
	// ReadOnly: the ack is in monitora.yaml; only a change to the file removes it
	ReadOnly bool `json:"read_only"`
}

// channels reads where runs notify from the last run (run has the settings; serve does not).
func (s *server) channels() ([]state.Channel, string) {
	st, release, err := s.store()
	if err != nil {
		return nil, ""
	}
	defer release()
	lr, ok, err := st.GetLastRun()
	if err != nil || !ok {
		return nil, ""
	}
	return lr.Channels, lr.Quiet
}

// GET /api/v1/config: where the configuration comes from (no value, no secret).
func (s *server) apiConfig(w http.ResponseWriter, _ *http.Request) {
	type out struct {
		Version      string   `json:"version"`
		Source       string   `json:"source"` // "file" (monitora.yaml): since 3.0 the only one
		Digest       string   `json:"digest,omitempty"`
		FromLastGood bool     `json:"from_last_good"`
		Sets         []string `json:"sets"`
		Language     string   `json:"language"`
		Label        string   `json:"label"`
		// where runs notify, as the last run saw its settings (empty before the first one)
		Channels []state.Channel `json:"channels"`
		Quiet    string          `json:"quiet,omitempty"`
	}
	v := out{Version: version, Source: "file", Sets: []string{}, Language: s.app.cfg.Lang, Label: s.app.cfg.Label}
	v.Channels, v.Quiet = s.channels()
	if v.Channels == nil {
		v.Channels = []state.Channel{}
	}
	if f := s.app.file.Load(); f != nil {
		v.Digest, v.FromLastGood = f.Digest, f.FromLastGood
		if f.Sets != nil {
			v.Sets = f.Sets
		}
		if l := f.Overlay().Vars["MONITORA_LANG"]; l != "" { // the file as it is now (run reads it each time)
			v.Language = l
		}
		if l := f.Overlay().Vars["WATCH_LABEL"]; l != "" {
			v.Label = l
		}
	}
	api.JSON(w, http.StatusOK, v)
}

// GET /api/v1/acks: the acks active now (expired ones are left out, never deleted here).
func (s *server) apiAcks(w http.ResponseWriter, _ *http.Request) {
	snap, err := s.read()
	if err != nil {
		s.fail(w, "acks", err)
		return
	}
	out := []apiAckItem{}
	for _, a := range snap.acks {
		out = append(out, apiAckItem{Key: a.Key, Host: a.Label, Check: a.Check, Subject: a.Subject, Mode: a.Renotify,
			Until: unixTime(a.Until), Created: a.Created, ReadOnly: a.Created == vfile.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	api.JSON(w, http.StatusOK, struct {
		Version string       `json:"version"`
		Acks    []apiAckItem `json:"acks"`
	}{version, out})
}

// GET /api/v1/health: the database answers and the last run is recent. A run inside the
// quiet window counts as a run (it measured nothing on purpose).
func (s *server) apiHealth(w http.ResponseWriter, r *http.Request) {
	api.WriteHealth(w, s.health(r.Context()))
}

// newMetrics is what /metrics shows (goweb metrics): the requests and the health's checks. The
// runs are another process's (run, on a timer): they show as the last_run check.
func (s *server) newMetrics() *metrics.Registry {
	m := metrics.New("monitora", version)
	m.Health(s.health)
	return m
}

// health is the answer of /api/v1/health, read by /metrics too.
func (s *server) health(context.Context) api.Health {
	h := api.Health{App: "monitora", Version: version, Checks: map[string]api.Check{}}
	st, release, err := s.store()
	if err != nil {
		s.app.log("api health: %v", err)
		h.Checks["database"] = api.Check{Status: api.StatusDown, Detail: "the database does not open"}
		return h
	}
	defer release()
	lr, ok, err := st.GetLastRun()
	switch {
	case err != nil:
		s.app.log("api health: %v", err)
		h.Checks["database"] = api.Check{Status: api.StatusDown, Detail: "the database does not answer"}
	case !ok:
		h.Checks["database"] = api.Check{Status: api.StatusOK}
		h.Checks["last_run"] = api.Check{Status: api.StatusDegraded, Detail: "no run recorded yet"}
	default:
		h.Checks["database"] = api.Check{Status: api.StatusOK}
		at := time.Unix(lr.At, 0)
		late := time.Duration(s.app.cfg.LateMins) * time.Minute
		c := api.Check{Status: api.StatusOK, At: api.Time(at),
			Detail: lr.Status + ", " + strconv.Itoa(lr.Hosts) + " hosts, " + strconv.Itoa(lr.Events) + " events"}
		switch {
		case s.now().Sub(at) > late:
			c.Status, c.Detail = api.StatusDegraded, "the last run is late ("+lr.Status+")"
		case lr.Status == "notify_failed":
			c.Status = api.StatusDegraded
		}
		h.Checks["last_run"] = c
	}
	return h
}
