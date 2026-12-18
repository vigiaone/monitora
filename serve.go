package main

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"os/signal"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitlab.gutocarvalho.net/open/gcn/goweb/api"
	"gitlab.gutocarvalho.net/open/gcn/goweb/auth"

	"gitlab.gutocarvalho.net/open/gcn/vigia/internal/checks"
	"gitlab.gutocarvalho.net/open/gcn/vigia/internal/inventory"
	"gitlab.gutocarvalho.net/open/gcn/vigia/internal/state"
)

// `vigia serve` is the read-only API (goweb's api style, decision 0009 there; 0003 here),
// so the other apps can ask what is wrong in the fleet. It reads what `run` stored: it never
// takes the lock, writes the state, measures or sends, and it holds no secret (it needs no
// watch.env). Every route needs a token (auth.RequireBearer): vigia has no sign-in.

//go:embed openapi.yaml
var openapiDoc []byte

type server struct {
	app *app
	tk  *auth.Tokens
	now func() time.Time

	mu sync.Mutex
	pg *state.Store // PostgreSQL: one read-only pool for the process, opened on first use
}

// store opens the database read-only for one request. A SQLite file is opened per request
// (a run never waits for the API); PostgreSQL shares one read-only pool, opened again after a
// failure. release is called when the request is done with it.
func (s *server) store() (st *state.Store, release func(), err error) {
	if !state.IsDSN(s.app.cfg.DB) {
		st, err = state.Open(s.app.cfg.DB, true)
		if err != nil {
			return nil, nil, err
		}
		return st, func() { st.Close() }, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pg == nil {
		if s.pg, err = state.Open(s.app.cfg.DB, true); err != nil {
			s.pg = nil
			return nil, nil, err
		}
	}
	return s.pg, func() {}, nil
}

func (a *app) tokens() *auth.Tokens {
	return &auth.Tokens{Path: a.cfg.Tokens, Prefix: "vigia"}
}

// serve runs the API until SIGTERM/SIGINT.
func (a *app) serve(healthcheck bool) int {
	if healthcheck { // the container's probe: distroless has no curl
		port := a.cfg.Listen
		if i := strings.LastIndex(port, ":"); i >= 0 {
			port = port[i:]
		}
		c := &http.Client{Timeout: 3 * time.Second}
		resp, err := c.Get("http://127.0.0.1" + port + "/healthz")
		if err != nil {
			return 1
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 1
		}
		return 0
	}
	s := &server{app: a, tk: a.tokens(), now: time.Now}
	srv := &http.Server{Addr: a.cfg.Listen, Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	a.log("vigia %s serving the API on %s", version, a.cfg.Listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		a.log("serve: %v", err)
		return 1
	}
	return 0
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	s.routes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	})
}

// routes registers the API and returns its router (the tests hold it against openapi.yaml).
func (s *server) routes(mux *http.ServeMux) *api.Router {
	onEvent := func(r *http.Request, e auth.Event) {
		if e.Kind != "api" { // refusals only: a log line per accepted call would drown the log
			s.app.log("api %s %s %s", e.Kind, e.Account, r.URL.Path)
		}
	}
	guard := func(h http.Handler) http.Handler { return auth.RequireBearer(s.tk, onEvent, h) }
	r := api.NewRouter(mux, guard)
	r.Handle("GET /hosts", guard(http.HandlerFunc(s.apiHosts)))
	r.Handle("GET /states", guard(http.HandlerFunc(s.apiStates)))
	r.Handle("GET /problems", guard(http.HandlerFunc(s.apiProblems)))
	r.Handle("GET /checks", guard(http.HandlerFunc(s.apiChecks)))
	r.Handle("GET /acks", guard(http.HandlerFunc(s.apiAcks)))
	r.Handle("GET /health", guard(http.HandlerFunc(s.apiHealth)))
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
	now := s.now().Unix()
	acks := map[string]state.Ack{}
	for _, a := range all {
		if a.Active(now) { // never ActiveAck: it deletes expired acks
			acks[a.Key] = a
		}
	}
	return snapshot{rows, acks}, nil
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
	Since      *string `json:"since"`
	LastNotify *string `json:"last_notify"`
	Ack        *apiAck `json:"ack"`
}

func (snap snapshot) state(r state.Row) apiState {
	v := apiState{Key: r.Key, Host: r.Label, Check: r.Check, Subject: r.Subject, State: r.State,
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
	hosts, err := inventory.Parse(s.app.cfg.Hosts, inventory.ShortHostname())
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

// GET /api/v1/checks: the built-ins and the checks declared in checks.toml.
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
			Until: unixTime(a.Until), Created: a.Created})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	api.JSON(w, http.StatusOK, struct {
		Version string       `json:"version"`
		Acks    []apiAckItem `json:"acks"`
	}{version, out})
}

// GET /api/v1/health: the database answers and the last run is recent. A run inside the
// quiet window counts as a run (it measured nothing on purpose).
func (s *server) apiHealth(w http.ResponseWriter, _ *http.Request) {
	h := api.Health{App: "vigia", Version: version, Checks: map[string]api.Check{}}
	st, release, err := s.store()
	if err != nil {
		s.app.log("api health: %v", err)
		h.Checks["database"] = api.Check{Status: api.StatusDown, Detail: "the database does not open"}
		api.WriteHealth(w, h)
		return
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
	api.WriteHealth(w, h)
}
