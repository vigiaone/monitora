package state

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gitlab.gutocarvalho.net/open/base/goweb/dbkit"
	"gitlab.gutocarvalho.net/open/base/goweb/pgkit"
	"gitlab.gutocarvalho.net/open/base/goweb/sqlitekit"
)

// Schema: the key is the bash file name (see Key); label/check/subject are filled when the
// key is seen (imported rows start without them). last_seen is the run number that last
// measured the key, for garbage collection.
var schema = []string{
	`CREATE TABLE IF NOT EXISTS state (
		key TEXT PRIMARY KEY,
		label TEXT, check_name TEXT, subject TEXT,
		state TEXT NOT NULL,
		since INTEGER NOT NULL DEFAULT 0,
		last_notify INTEGER NOT NULL DEFAULT 0,
		last_seen INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE TABLE IF NOT EXISTS acks (
		key TEXT PRIMARY KEY,
		renotify TEXT NOT NULL,
		until INTEGER NOT NULL DEFAULT 0,
		label TEXT NOT NULL, check_name TEXT NOT NULL, subject TEXT NOT NULL,
		created TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT NOT NULL)`,
	// the optional parts append theirs (report.go: the queue for the central platform)
}

// pgMigrations is the same schema on PostgreSQL (decision 0004). Times stay Unix seconds
// (BIGINT): the state machine and the bash-compatible files count in seconds. Never edit a
// released migration: add one.
var pgMigrations = []pgkit.Migration{{Name: "vigia-1", SQL: `
CREATE TABLE IF NOT EXISTS state (
	key TEXT PRIMARY KEY,
	label TEXT, check_name TEXT, subject TEXT,
	state TEXT NOT NULL,
	since BIGINT NOT NULL DEFAULT 0,
	last_notify BIGINT NOT NULL DEFAULT 0,
	last_seen BIGINT NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS acks (
	key TEXT PRIMARY KEY,
	renotify TEXT NOT NULL,
	until BIGINT NOT NULL DEFAULT 0,
	label TEXT NOT NULL, check_name TEXT NOT NULL, subject TEXT NOT NULL,
	created TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT NOT NULL);
`}} // the optional parts append theirs (report.go: goweb-report-1)

// IsDSN tells a PostgreSQL connection string from a SQLite file path.
func IsDSN(target string) bool {
	return strings.HasPrefix(target, "postgres://") || strings.HasPrefix(target, "postgresql://")
}

// Store is the database: PostgreSQL (a DSN) or a SQLite file.
type Store struct {
	DB       *sql.DB
	ReadOnly bool
	pg       bool

	// FileAcks are the permanent acks of monitora.yaml (decision 0005), by key. They win over an
	// ack of the same key in the database, are never deleted by a recovery or by unack, and
	// are not stored.
	FileAcks map[string]Ack
}

// FromFile reports whether key's ack comes from monitora.yaml (read-only).
func (s *Store) FromFile(key string) bool { _, ok := s.FileAcks[key]; return ok }

// q writes a query for the store's database: SQL is written once, with ? placeholders.
func (s *Store) q(query string) string { return dbkit.Rebind(s.DB, query) }

// Postgres reports whether the store is PostgreSQL.
func (s *Store) Postgres() bool { return s.pg }

// Open opens (and creates) the database: target is a postgres:// DSN or a SQLite file.
// readOnly never writes: on PostgreSQL every session is read-only and migrations are skipped;
// on SQLite a missing file gives an empty in-memory store, so `report` works before any run.
func Open(target string, readOnly bool) (*Store, error) {
	if IsDSN(target) {
		db, err := pgkit.Open(target, pgkit.Options{ReadOnly: readOnly}, pgMigrations...)
		if err != nil {
			return nil, err
		}
		return &Store{DB: db, ReadOnly: readOnly, pg: true}, nil
	}
	path := target
	if readOnly {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			db, err := sqlitekit.Open(":memory:", false, schema...)
			if err != nil {
				return nil, err
			}
			return &Store{DB: db, ReadOnly: true}, nil
		}
	}
	db, err := sqlitekit.Open(path, readOnly, schema...)
	if err != nil {
		return nil, err
	}
	return &Store{DB: db, ReadOnly: readOnly}, nil
}

// empty says whether err only means "nothing stored yet": a read-only store on a PostgreSQL
// database no run has created the tables in (migrations are skipped when reading).
func (s *Store) empty(err error) bool { return s.ReadOnly && dbkit.MissingTable(err) }

// Close closes the database.
func (s *Store) Close() error { return s.DB.Close() }

// Get returns the entry of key (zero value when unknown).
func (s *Store) Get(key string) (Entry, error) {
	var e Entry
	err := s.DB.QueryRow(s.q(`SELECT state, since, last_notify FROM state WHERE key=?`), key).Scan(&e.State, &e.Since, &e.LastNotify)
	if errors.Is(err, sql.ErrNoRows) || s.empty(err) {
		return Entry{}, nil
	}
	return e, err
}

// Put stores the entry and marks the key seen in run.
func (s *Store) Put(key, label, check, subject string, e Entry, run int64) error {
	_, err := s.DB.Exec(s.q(`INSERT INTO state(key, label, check_name, subject, state, since, last_notify, last_seen)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET label=excluded.label, check_name=excluded.check_name, subject=excluded.subject,
			state=excluded.state, since=excluded.since, last_notify=excluded.last_notify, last_seen=excluded.last_seen`),
		key, label, check, subject, e.State, e.Since, e.LastNotify, run)
	return err
}

// Touch marks as seen in run every key of a host (label) — or of one check of it when check
// is not "" — that was not measured this run: the host did not answer, or the check could
// not run. Garbage collection only forgets keys that were measurable and absent.
func (s *Store) Touch(label, check string, run int64) error {
	prefix := sanitize(label) + "__"
	if check != "" {
		prefix += sanitize(check) + "__"
	}
	like := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix) + "%"
	q := `UPDATE state SET last_seen=? WHERE (label=? AND (?='' OR check_name=?)) OR (label IS NULL AND key LIKE ? ESCAPE '\')`
	_, err := s.DB.Exec(s.q(q), run, label, check, check, like)
	return err
}

// NextRun increments and returns the run counter.
func (s *Store) NextRun() (int64, error) {
	var n int64
	err := s.DB.QueryRow(s.q(`SELECT CAST(v AS BIGINT) FROM meta WHERE k='run'`)).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	n++
	_, err = s.DB.Exec(s.q(`INSERT INTO meta(k, v) VALUES('run', ?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`), strconv.FormatInt(n, 10))
	return n, err
}

// GC forgets keys not seen for keep runs (keep 0 = never). It returns how many went.
func (s *Store) GC(run int64, keep int) (int64, error) {
	if keep <= 0 {
		return 0, nil
	}
	r, err := s.DB.Exec(s.q(`DELETE FROM state WHERE last_seen < ?`), run-int64(keep))
	if err != nil {
		return 0, err
	}
	if _, err := s.DB.Exec(`DELETE FROM measured WHERE key NOT IN (SELECT key FROM state)`); err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// ---------------------------------------------------------------- acks

// Ack returns the ack of key, or nil.
func (s *Store) Ack(key string) (*Ack, error) {
	if fa, ok := s.FileAcks[key]; ok {
		return &fa, nil
	}
	a := Ack{Key: key}
	err := s.DB.QueryRow(s.q(`SELECT renotify, until, label, check_name, subject, created FROM acks WHERE key=?`), key).
		Scan(&a.Renotify, &a.Until, &a.Label, &a.Check, &a.Subject, &a.Created)
	if errors.Is(err, sql.ErrNoRows) || s.empty(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// ActiveAck is ack_active: the key's ack if it applies at now. An expired ack is deleted,
// except on a read-only store (report mode never writes).
func (s *Store) ActiveAck(key string, now int64) (*Ack, error) {
	a, err := s.Ack(key)
	if err != nil || a == nil {
		return nil, err
	}
	if !a.Active(now) {
		if !s.ReadOnly && !s.FromFile(key) {
			if err := s.DeleteAck(key); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	return a, nil
}

// PutAck stores an ack (replacing the key's previous one).
func (s *Store) PutAck(a Ack) error {
	_, err := s.DB.Exec(s.q(`INSERT INTO acks(key, renotify, until, label, check_name, subject, created) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET renotify=excluded.renotify, until=excluded.until, label=excluded.label,
			check_name=excluded.check_name, subject=excluded.subject, created=excluded.created`),
		a.Key, a.Renotify, a.Until, a.Label, a.Check, a.Subject, a.Created)
	return err
}

// DeleteAck removes key's ack; it reports whether there was one.
func (s *Store) DeleteAck(key string) error {
	if s.FromFile(key) {
		return nil // the file's: it stays until the file drops it
	}
	_, err := s.DB.Exec(s.q(`DELETE FROM acks WHERE key=?`), key)
	return err
}

// Acks lists every ack, by key (the order of the bash glob).
func (s *Store) Acks() ([]Ack, error) {
	// sorted here, not in SQL: SQLite and PostgreSQL collate differently
	var out []Ack
	for _, a := range s.FileAcks {
		out = append(out, a)
	}
	rows, err := s.DB.Query(s.q(`SELECT key, renotify, until, label, check_name, subject, created FROM acks`))
	if s.empty(err) {
		sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a Ack
		if err := rows.Scan(&a.Key, &a.Renotify, &a.Until, &a.Label, &a.Check, &a.Subject, &a.Created); err != nil {
			return nil, err
		}
		if !s.FromFile(a.Key) {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, rows.Err()
}

// ---------------------------------------------------------------- import

// ImportResult counts what Import read.
type ImportResult struct{ States, Acks, Skipped int }

// Import reads the bash version's state/ and acks/ directories: state files hold
// "STATE|since|last_notify" and are named by Key; ack files hold
// "renotify|until|label|check|subject|created". Sub-directories (e.g. .orphans-*) are
// skipped. Existing keys are overwritten. Imported state rows are marked seen in run.
func (s *Store) Import(stateDir, ackDir string, run int64) (ImportResult, error) {
	var res ImportResult
	tx, err := s.DB.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if stateDir != "" {
		files, err := os.ReadDir(stateDir)
		if err != nil {
			return res, err
		}
		for _, f := range files {
			if f.IsDir() || strings.HasPrefix(f.Name(), ".") {
				continue
			}
			line, err := firstLine(filepath.Join(stateDir, f.Name()))
			if err != nil {
				return res, err
			}
			p := strings.Split(line, "|")
			st := p[0]
			if st != OK && st != Pending && st != Alerting || len(p) < 3 {
				res.Skipped++
				continue
			}
			since, _ := strconv.ParseInt(p[1], 10, 64)
			last, _ := strconv.ParseInt(p[2], 10, 64)
			if _, err := tx.Exec(s.q(`INSERT INTO state(key, state, since, last_notify, last_seen) VALUES(?,?,?,?,?)
				ON CONFLICT(key) DO UPDATE SET state=excluded.state, since=excluded.since, last_notify=excluded.last_notify, last_seen=excluded.last_seen`),
				f.Name(), st, since, last, run); err != nil {
				return res, err
			}
			res.States++
		}
	}
	if ackDir != "" {
		files, err := os.ReadDir(ackDir)
		if err != nil {
			return res, err
		}
		for _, f := range files {
			if f.IsDir() || strings.HasPrefix(f.Name(), ".") {
				continue
			}
			line, err := firstLine(filepath.Join(ackDir, f.Name()))
			if err != nil {
				return res, err
			}
			p := strings.SplitN(line, "|", 6)
			if len(p) < 6 {
				res.Skipped++
				continue
			}
			until, _ := strconv.ParseInt(p[1], 10, 64)
			if _, err := tx.Exec(s.q(`INSERT INTO acks(key, renotify, until, label, check_name, subject, created) VALUES(?,?,?,?,?,?,?)
				ON CONFLICT(key) DO UPDATE SET renotify=excluded.renotify, until=excluded.until, label=excluded.label,
					check_name=excluded.check_name, subject=excluded.subject, created=excluded.created`),
				f.Name(), p[0], until, p[2], p[3], p[4], p[5]); err != nil {
				return res, err
			}
			res.Acks++
		}
	}
	return res, tx.Commit()
}

func firstLine(file string) (string, error) {
	f, err := os.Open(file) // #nosec G304 -- files of the bash state directory
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if sc.Scan() {
		return strings.TrimRight(sc.Text(), "\r"), nil
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("%s: %v", file, err)
	}
	return "", nil
}

// ---------------------------------------------------------------- read side (the API)

// Row is one stored key. Label, Check and Subject are "" for rows imported from bash that no
// run has measured since.
type Row struct {
	Key, Label, Check, Subject string
	State                      string
	Since, LastNotify          int64
	LastSeen                   int64 // run number
}

// Rows lists every stored key in inventory-independent order (label, check, subject, key).
func (s *Store) Rows() ([]Row, error) {
	rows, err := s.DB.Query(s.q(`SELECT key, COALESCE(label, ''), COALESCE(check_name, ''), COALESCE(subject, ''),
		state, since, last_notify, last_seen FROM state`))
	if s.empty(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Key, &r.Label, &r.Check, &r.Subject, &r.State, &r.Since, &r.LastNotify, &r.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	// SQLite's order (NULL label first, byte order), the same on PostgreSQL
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Label != b.Label {
			return a.Label < b.Label
		}
		if a.Check != b.Check {
			return a.Check < b.Check
		}
		if a.Subject != b.Subject {
			return a.Subject < b.Subject
		}
		return a.Key < b.Key
	})
	return out, rows.Err()
}

// LastRun is what the last `run` did, for the API's health. Status: ok, quiet (inside the
// quiet window, nothing measured), notify_failed.
type LastRun struct {
	At         int64  `json:"at"`
	Status     string `json:"status"`
	Hosts      int    `json:"hosts"`
	Checks     int    `json:"checks"`
	Events     int    `json:"events"`
	DurationMS int64  `json:"duration_ms"`
	Run        int64  `json:"run"`
	// RequestedBy: the run was asked for from the panel or the API (who), not the timer
	RequestedBy string `json:"requested_by,omitempty"`
	// Channels: where this run notifies, as run saw its settings (serve has no worker.env)
	Channels []Channel `json:"channels,omitempty"`
	// Quiet: the quiet window "HH:MM-HH:MM" ("" = none)
	Quiet string `json:"quiet,omitempty"`
}

// Channel is one notification channel as the panel shows it: never a token, a webhook path
// or a topic, only the server (scheme://host) and, for Mastodon, who gets the DM.
type Channel struct {
	Name  string `json:"name"` // mastodon, mattermost, ntfy, kuma
	On    bool   `json:"on"`
	Where string `json:"where,omitempty"`
}

// RunRequest is a person's or a token's request for a run now (decision 0006). There is at
// most one: asking again while one waits returns it.
type RunRequest struct {
	At int64  `json:"at"`
	By string `json:"by"`
}

// RequestRun stores a request unless one already waits; it returns the waiting one and
// whether this call made it.
func (s *Store) RequestRun(by string, at int64) (RunRequest, bool, error) {
	b, err := json.Marshal(RunRequest{At: at, By: by})
	if err != nil {
		return RunRequest{}, false, err
	}
	res, err := s.DB.Exec(s.q(`INSERT INTO meta(k, v) VALUES('run_request', ?) ON CONFLICT(k) DO NOTHING`), string(b))
	if err != nil {
		return RunRequest{}, false, err
	}
	n, _ := res.RowsAffected()
	rr, ok, err := s.GetRunRequest()
	if err != nil || !ok {
		return RunRequest{}, false, fmt.Errorf("run request: not stored (%v)", err)
	}
	return rr, n == 1, nil
}

// GetRunRequest returns the waiting request, if any.
func (s *Store) GetRunRequest() (RunRequest, bool, error) {
	var v string
	err := s.DB.QueryRow(s.q(`SELECT v FROM meta WHERE k='run_request'`)).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) || s.empty(err) {
		return RunRequest{}, false, nil
	}
	if err != nil {
		return RunRequest{}, false, err
	}
	var rr RunRequest
	if err := json.Unmarshal([]byte(v), &rr); err != nil {
		return RunRequest{}, false, err
	}
	return rr, true, nil
}

// TakeRunRequest removes the waiting request and returns it: the run that starts now answers
// it (a request made while this run is measuring waits for the next one).
func (s *Store) TakeRunRequest() (RunRequest, bool, error) {
	rr, ok, err := s.GetRunRequest()
	if err != nil || !ok {
		return rr, ok, err
	}
	if _, err := s.DB.Exec(s.q(`DELETE FROM meta WHERE k='run_request'`)); err != nil {
		return RunRequest{}, false, err
	}
	return rr, true, nil
}

// Row returns one stored key, if there is one.
func (s *Store) Row(key string) (Row, bool, error) {
	var r Row
	err := s.DB.QueryRow(s.q(`SELECT key, COALESCE(label, ''), COALESCE(check_name, ''), COALESCE(subject, ''),
		state, since, last_notify, last_seen FROM state WHERE key=?`), key).Scan(&r.Key, &r.Label, &r.Check, &r.Subject, &r.State, &r.Since, &r.LastNotify, &r.LastSeen)
	if errors.Is(err, sql.ErrNoRows) || s.empty(err) {
		return Row{}, false, nil
	}
	return r, err == nil, err
}

// SetLastRun records the run (in meta, as JSON).
func (s *Store) SetLastRun(lr LastRun) error {
	b, err := json.Marshal(lr)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(s.q(`INSERT INTO meta(k, v) VALUES('last_run', ?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`), string(b))
	return err
}

// GetLastRun returns the last recorded run; ok is false before the first one (or before 2.1).
func (s *Store) GetLastRun() (LastRun, bool, error) {
	var v string
	err := s.DB.QueryRow(s.q(`SELECT v FROM meta WHERE k='last_run'`)).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) || s.empty(err) {
		return LastRun{}, false, nil
	}
	if err != nil {
		return LastRun{}, false, err
	}
	var lr LastRun
	if err := json.Unmarshal([]byte(v), &lr); err != nil {
		return LastRun{}, false, err
	}
	return lr, true, nil
}

// CurrentRun is the run counter without moving it (0 before the first run).
func (s *Store) CurrentRun() (int64, error) {
	var n int64
	err := s.DB.QueryRow(s.q(`SELECT CAST(v AS BIGINT) FROM meta WHERE k='run'`)).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) || s.empty(err) {
		return 0, nil
	}
	return n, err
}

// ---------------------------------------------------------------- SQLite → PostgreSQL

// Describe names a database without its credentials: postgres://host/name, or the file path.
func Describe(target string) string {
	if !IsDSN(target) {
		return target
	}
	u, err := url.Parse(target)
	if err != nil {
		return "postgres://(unparsable DSN)"
	}
	return "postgres://" + u.Host + u.Path
}

// CopyResult counts what CopyFrom copied.
type CopyResult struct{ States, Acks, Meta int }

// CopyFrom copies every row of src (a SQLite store) into s, in one transaction. s must be
// empty: an import never merges, so a second one cannot double or overwrite a live state.
// The counts are checked against src before committing.
func (s *Store) CopyFrom(src *Store) (CopyResult, error) {
	var res CopyResult
	tx, err := s.DB.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	for _, t := range []string{"state", "acks", "meta"} {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM ` + t).Scan(&n); err != nil { // #nosec G202 -- t is one of three constant table names
			return res, err
		}
		if n > 0 {
			return res, fmt.Errorf("the target already has %d rows in %s: import only into an empty database", n, t)
		}
	}
	rows, err := src.DB.Query(`SELECT key, label, check_name, subject, state, since, last_notify, last_seen FROM state`)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var key, st string
		var label, check, subject sql.NullString
		var since, last, seen int64
		if err := rows.Scan(&key, &label, &check, &subject, &st, &since, &last, &seen); err != nil {
			rows.Close()
			return res, err
		}
		if _, err := tx.Exec(s.q(`INSERT INTO state(key, label, check_name, subject, state, since, last_notify, last_seen) VALUES(?,?,?,?,?,?,?,?)`),
			key, label, check, subject, st, since, last, seen); err != nil {
			rows.Close()
			return res, err
		}
		res.States++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	acks, err := src.Acks()
	if err != nil {
		return res, err
	}
	for _, a := range acks {
		if _, err := tx.Exec(s.q(`INSERT INTO acks(key, renotify, until, label, check_name, subject, created) VALUES(?,?,?,?,?,?,?)`),
			a.Key, a.Renotify, a.Until, a.Label, a.Check, a.Subject, a.Created); err != nil {
			return res, err
		}
		res.Acks++
	}
	mrows, err := src.DB.Query(`SELECT k, v FROM meta`)
	if err != nil {
		return res, err
	}
	for mrows.Next() {
		var k, v string
		if err := mrows.Scan(&k, &v); err != nil {
			mrows.Close()
			return res, err
		}
		if _, err := tx.Exec(s.q(`INSERT INTO meta(k, v) VALUES(?,?)`), k, v); err != nil {
			mrows.Close()
			return res, err
		}
		res.Meta++
	}
	mrows.Close()
	if err := mrows.Err(); err != nil {
		return res, err
	}
	for t, want := range map[string]int{"state": res.States, "acks": res.Acks, "meta": res.Meta} {
		var n int
		if err := src.DB.QueryRow(`SELECT COUNT(*) FROM ` + t).Scan(&n); err != nil { // #nosec G202 -- constant table names
			return res, err
		}
		if n != want {
			return res, fmt.Errorf("%s: copied %d of %d rows", t, want, n)
		}
	}
	return res, tx.Commit()
}
