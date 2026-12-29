package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/dbkit"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/alert"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/sweep"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/testdb"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

// The fixed test secrets of TestProductionIdentity.
var (
	idSecret  = strings.Repeat("s", 40)
	idAuthKey = strings.Repeat("k", 40)
)

// idAuthYAML is production's providers file (infra-config vigia/panel-setup.sh), with test
// values; env is the prefix of the two variables it names (client_id_env, client_secret_env).
func idAuthYAML(t *testing.T, dir, env string) string {
	t.Helper()
	p := filepath.Join(dir, "auth.yaml")
	yml := `auth:
  providers:
    - id: local
      type: local
      label: Conta local
      users_file: ` + filepath.Join(dir, "db", "users.json") + `
      totp_level: editor
      trusted_proxies: [172.21.0.1, 172.22.0.1]
    - id: vigia
      type: oidc
      label: Vigia
      issuer: https://central.vigia.example
      client_id_env: ` + env + `LOGIN_CLIENT_ID
      client_secret_env: ` + env + `LOGIN_CLIENT_SECRET
      scopes: [openid, profile, email]
      roles_claim: "urn:zitadel:iam:org:project:1:roles"
      roles_org: "2"
      roles: {owner: admin, admin: admin, editor: editor, viewer: viewer}
      end_session: true
`
	if err := os.MkdirAll(filepath.Join(dir, "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestProductionIdentity: production's shape (the panel's secrets in the environment under
// monitora's prefix, the settings in its settings file's panel: section, the providers file
// with a local and a vigia provider, as panel-setup.sh writes them) keeps what 3.x built from
// it: the same TOTP sealing key, files, provider ids, token prefix and cookie names, the same
// database tables, migrations and keys, the same lock, log and marker files. Pinned as
// literals, and compared with goweb's own call on 3.x's VIGIA_* names. Only the names that a
// rename moves (envPrefix, config.EnvFile, vfile.Name) are read from the code. Keep this test
// as it is across renames: it is the proof that accounts, sessions, tokens, states and acks
// keep working.
func TestProductionIdentity(t *testing.T) {
	dir := t.TempDir()
	p := envPrefix + "_"
	t.Setenv(p+"SECRET", idSecret)
	t.Setenv(p+"AUTH_KEY", idAuthKey)
	t.Setenv(p+"LOGIN_CLIENT_ID", "client-id")
	t.Setenv(p+"LOGIN_CLIENT_SECRET", "client-secret")
	db := testdb.Target(t, dir)
	t.Setenv(p+"DB", db)
	authFile := idAuthYAML(t, dir, p)
	yml := "settings:\n  lang: pt\n  label: monitora\n" +
		"panel:\n  base_url: https://monitora.example\n  tokens_file: db/tokens.json\n" +
		"  trusted_proxies: 172.21.0.1,172.22.0.1\n  sign_in:\n    providers_file: " + authFile + "\n" +
		"hosts:\n  - {alias: local, label: status}\n  - {alias: web-1, label: web}\n"
	if err := os.WriteFile(filepath.Join(dir, vfile.Name), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	vpath := vfile.Path(dir, os.Environ())
	if vpath != filepath.Join(dir, vfile.Name) {
		t.Fatalf("settings file %s", vpath)
	}
	cfg, vf, err := loadConfig(dir, vpath)
	if err != nil {
		t.Fatal(err)
	}
	a := newApp(cfg, vf)

	// files
	if cfg.DB != db || cfg.LogFile != filepath.Join(dir, "watch.log") || cfg.Tokens != filepath.Join(dir, "db", "tokens.json") ||
		sessionsFile(cfg.Tokens) != filepath.Join(dir, "db", "sessions.json") {
		t.Fatalf("files: db %s log %s tokens %s", state.Describe(cfg.DB), cfg.LogFile, cfg.Tokens)
	}
	if lockName != ".lock" || storeMarker != ".store-down" || configMarker != ".config-refused" ||
		remote.PVELock != "/run/bolha-watch/pve.lock" {
		t.Fatalf("lock and markers: %s %s %s %s", lockName, storeMarker, configMarker, remote.PVELock)
	}

	// the sign-in
	s, err := a.newServer()
	if err != nil {
		t.Fatal(err)
	}
	if s.auth == nil || s.tk.Prefix != "vigia" || a.tokens().Prefix != "vigia" || fmt.Sprint(s.tk.TrustedProxies) != "[172.21.0.1/32 172.22.0.1/32]" {
		t.Fatalf("API tokens: prefix %q proxies %v", s.tk.Prefix, s.tk.TrustedProxies)
	}
	raw, _, err := s.tk.Create("identity", "test", time.Hour)
	if err != nil || !strings.HasPrefix(raw, "vigia_") {
		t.Fatalf("a token starts with vigia_: %v", err)
	}
	s.tk.Wait()
	l, ok := s.auth.Local()
	if !ok || l.ID != "local" || l.RequireTOTP != auth.Editor || fmt.Sprint(l.TrustedProxies) != "[172.21.0.1/32 172.22.0.1/32]" {
		t.Fatal("local provider: id, TOTP level or proxies")
	}
	if fs, ok := l.Store.(*auth.FileStore); !ok || fs.Path != filepath.Join(dir, "db", "users.json") {
		t.Fatal("local accounts file")
	}
	// sha256 of the AUTH_KEY: the key the TOTP secrets in users.json are sealed with
	if got := hex.EncodeToString(l.Key); got != "dc4c5d17d972b66638dd360cf701ca3d0d7ef3b06c5156cd4de5da931555d567" {
		t.Fatalf("TOTP sealing key %s", got)
	}
	cl, closeAuth, err := a.localAccounts() // `monitora user`: the same accounts and key
	if err != nil || !bytes.Equal(cl.Key, l.Key) || cl.Store.(*auth.FileStore).Path != filepath.Join(dir, "db", "users.json") {
		t.Fatalf("monitora user's accounts: %v", err)
	}
	closeAuth()
	ac, err := auth.FromEnv(envPrefix, a.cfg.Get, a.cfg.Dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, pr := range ac.Providers {
		switch pr := pr.(type) {
		case *auth.Local:
			ids = append(ids, pr.ID)
		case *auth.OIDC:
			ids = append(ids, pr.ID)
			if pr.ClientID != "client-id" || pr.ClientSecret != "client-secret" {
				t.Fatal("the vigia provider's client")
			}
		}
	}
	if fmt.Sprint(ids) != "[local vigia]" || !bytes.Equal(ac.Secret, []byte(idSecret)) {
		t.Fatalf("provider ids %v (or the session secret)", ids)
	}
	// the same as 3.x's own call on its VIGIA_* environment (secrets compared, never printed)
	old := map[string]string{
		"VIGIA_BASE_URL": "https://monitora.example", "VIGIA_SECRET": idSecret, "VIGIA_AUTH_KEY": idAuthKey,
		"VIGIA_AUTH_CONFIG": idAuthYAML(t, t.TempDir(), "VIGIA_"), "VIGIA_SESSIONS_FILE": sessionsFile(cfg.Tokens),
		"VIGIA_LOGIN_CLIENT_ID": "client-id", "VIGIA_LOGIN_CLIENT_SECRET": "client-secret",
	}
	oc, err := auth.FromEnv("VIGIA", func(k string) string { return old[k] }, dir)
	if err != nil {
		t.Fatal(err)
	}
	ol, _ := oc.Providers[0].(*auth.Local)
	if !bytes.Equal(oc.Secret, ac.Secret) || oc.SessionTTL != ac.SessionTTL || ol == nil || !bytes.Equal(ol.Key, l.Key) ||
		ol.ID != l.ID || ol.RequireTOTP != l.RequireTOTP {
		t.Fatal("sign-in differs from 3.x's (secret, session length, TOTP sealing key, level or id)")
	}

	// the cookies: __Host-vigia* (the session, state and CSRF) and the language's
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "https://monitora.example/login?lang=en", nil))
	cs := rec.Header().Values("Set-Cookie")
	if !slices.ContainsFunc(cs, func(v string) bool { return strings.HasPrefix(v, "__Host-vigia") }) ||
		!slices.ContainsFunc(cs, func(v string) bool { return strings.HasPrefix(v, "vigia_lang=en") }) {
		t.Fatalf("cookies %v", cs)
	}
	if langCookie != "vigia_lang" {
		t.Fatalf("language cookie %s", langCookie)
	}

	// the database: 3.x's tables and keys, written as 3.x wrote them, go on as they were
	st, err := a.open(false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key := state.Key("web", "disk", "/var/lib")
	ackKey := state.Key("status", "load", "load15")
	if key != "web___disk____var_lib_" || ackKey != "status___load___load15_" {
		t.Fatalf("keys %s %s", key, ackKey)
	}
	now := time.Now().Unix()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO state(key, label, check_name, subject, state, since, last_notify, last_seen) VALUES(?,?,?,?,?,?,?,?)`,
			[]any{key, "web", "disk", "/var/lib", "ALERTING", now - 3600, now - 600, 41}},
		{`INSERT INTO state(key, label, check_name, subject, state, since, last_notify, last_seen) VALUES(?,?,?,?,?,?,?,?)`,
			[]any{ackKey, "status", "load", "load15", "ALERTING", now - 7200, now - 7200, 41}},
		{`INSERT INTO acks(key, renotify, until, label, check_name, subject, created) VALUES(?,?,?,?,?,?,?)`,
			[]any{ackKey, "mute", 0, "status", "load", "load15", "2026-12-20 10:00:00"}},
		{`INSERT INTO meta(k, v) VALUES('run', '41')`, nil},
	} {
		if _, err := st.DB.Exec(dbkit.Rebind(st.DB, q.sql), q.args...); err != nil {
			t.Fatalf("3.x's schema: %v", err)
		}
	}
	if testdb.Postgres() {
		rows, err := st.DB.Query(`SELECT name FROM schema_migrations`)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			names = append(names, n)
		}
		rows.Close()
		sort.Strings(names)
		if fmt.Sprint(names) != "[goweb-report-1 monitora-2 vigia-1]" {
			t.Fatalf("migrations %v", names)
		}
	}
	hosts := []*checks.Host{
		{Host: inventory.Host{Label: "web"}, Tun: config.Tunables{Renotify: 21600}},
		{Host: inventory.Host{Label: "status"}, Tun: config.Tunables{Renotify: 21600}},
	}
	hosts[0].Report(checks.Obs{Check: "disk", Subject: "/var/lib", Bad: true, Msg: "91% used"})
	hosts[1].Report(checks.Obs{Check: "load", Subject: "load15", Bad: true, Msg: "load 9"})
	res, err := sweep.Apply(st, hosts, func() int64 { return now }, 72)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range res.Events {
		if e.Kind == alert.New || e.Kind == alert.Renotify {
			t.Fatalf("a 3.x state alerted again: %s", e.Line())
		}
	}
	if res.Run != 42 {
		t.Fatalf("run %d after 3.x's 41", res.Run)
	}
	if ak, err := st.Ack(ackKey); err != nil || ak == nil || ak.Renotify != "mute" {
		t.Fatalf("3.x's ack: %v", err)
	}
	if e, err := st.Get(key); err != nil || e.State != state.Alerting || e.Since != now-3600 {
		t.Fatalf("3.x's state: %+v %v", e, err)
	}
	var lr string
	if err := st.DB.QueryRow(`SELECT v FROM meta WHERE k='run'`).Scan(&lr); err != nil || lr != "42" {
		t.Fatalf("meta run %q %v", lr, err)
	}
}
