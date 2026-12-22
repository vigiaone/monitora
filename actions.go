package main

import (
	"errors"
	"regexp"
	"strconv"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/vfile"
)

// The three things a person (panel) or a token (API) may change (decision 0006): an ack on a
// key the state already has, its removal, and a request for a run now. Hosts, checks and the
// file's acks change only in monitora.yaml. The panel and the API call these same functions.

var (
	errNotFound = errors.New("not found")
	errFromFile = errors.New("in monitora.yaml")
	errBadInput = errors.New("bad input")
	errTooSoon  = errors.New("too soon")
)

// reKey is state.Key's alphabet: an ack names a stored key, never a free-form triple.
var reKey = regexp.MustCompile(`^[A-Za-z0-9._-]{4,400}$`)

// writable opens the state database read-write for one change. PostgreSQL shares a second
// pool (the read pool stays read-only); SQLite is opened per change, as run does.
func (s *server) writable() (*state.Store, func(), error) {
	if !state.IsDSN(s.app.cfg.DB) {
		st, err := s.app.open(false)
		if err != nil {
			return nil, nil, err
		}
		return st, func() { st.Close() }, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pgw == nil {
		st, err := state.Open(s.app.cfg.DB, false)
		if err != nil {
			return nil, nil, err
		}
		s.pgw = st
	}
	cp := *s.pgw
	cp.FileAcks = s.app.file.Load().AckMap()
	return &cp, func() {}, nil
}

// ackDurations are the panel's choices for "for how long" ("" = until removed).
var ackDurations = []string{"", "1h", "6h", "1d", "3d", "7d", "30d"}

// doAck acks a stored key. mode: mute, daily, weekly, hourly or seconds; forr: a duration
// ("" = until removed). by is who asked, kept in the ack's created field.
func (s *server) doAck(key, mode, forr, by string) (state.Ack, error) {
	if !reKey.MatchString(key) {
		return state.Ack{}, errBadInput
	}
	rn, ok := state.ParseMode(mode)
	if !ok || !minMode(rn) {
		return state.Ack{}, errBadInput
	}
	var until int64
	if forr != "" {
		d, err := config.ParseDuration(forr)
		if err != nil || d <= 0 || d > 366*86400 {
			return state.Ack{}, errBadInput
		}
		until = s.now().Unix() + d
	}
	st, release, err := s.writable()
	if err != nil {
		return state.Ack{}, err
	}
	defer release()
	if st.FromFile(key) {
		return state.Ack{}, errFromFile
	}
	row, ok, err := st.Row(key)
	if err != nil {
		return state.Ack{}, err
	}
	if !ok {
		return state.Ack{}, errNotFound
	}
	a := state.Ack{Key: row.Key, Renotify: rn, Until: until, Label: row.Label, Check: row.Check, Subject: row.Subject,
		Created: s.now().Format("2006-01-02 15:04:05") + " " + by}
	if err := st.PutAck(a); err != nil {
		return state.Ack{}, err
	}
	s.app.log("ack %s %s %s mode=%s by %s", row.Label, row.Check, row.Subject, mode, by)
	return a, nil
}

// doUnack removes a database ack.
func (s *server) doUnack(key, by string) error {
	if !reKey.MatchString(key) {
		return errBadInput
	}
	st, release, err := s.writable()
	if err != nil {
		return err
	}
	defer release()
	if st.FromFile(key) {
		return errFromFile
	}
	have, err := st.Ack(key)
	if err != nil {
		return err
	}
	if have == nil {
		return errNotFound
	}
	if err := st.DeleteAck(key); err != nil {
		return err
	}
	s.app.log("unack %s %s %s by %s", have.Label, have.Check, have.Subject, by)
	return nil
}

// minAckSeconds is the shortest reminder an ack set here may ask for (the file may ask less):
// a shorter one plus "run now" would resend every alert each minute.
const minAckSeconds = 3600

// minMode: mute and the named modes pass; a number of seconds must be at least minAckSeconds.
func minMode(rn string) bool {
	n, err := strconv.ParseInt(rn, 10, 64)
	return err != nil || n == 0 || n >= minAckSeconds
}

// runCooldown is how long after a requested run the next request is refused.
const runCooldown = 5 * time.Minute

// doRequestRun asks the runner host for a run now; one request waits at most, and not
// within runCooldown of the last requested run (each one opens ssh to the whole fleet).
func (s *server) doRequestRun(by string) (state.RunRequest, bool, error) {
	st, release, err := s.writable()
	if err != nil {
		return state.RunRequest{}, false, err
	}
	defer release()
	if lr, ok, err := st.GetLastRun(); err == nil && ok && lr.RequestedBy != "" && s.now().Unix()-lr.At < int64(runCooldown/time.Second) {
		if _, waiting, _ := st.GetRunRequest(); !waiting {
			return state.RunRequest{}, false, errTooSoon
		}
	}
	rr, created, err := st.RequestRun(by, s.now().Unix())
	if err == nil && created {
		s.app.log("run requested by %s", by)
	}
	return rr, created, err
}

// runRequest reads the waiting request for the pages (nil = none).
func (s *server) runRequest() *state.RunRequest {
	st, release, err := s.store()
	if err != nil {
		return nil
	}
	defer release()
	if rr, ok, err := st.GetRunRequest(); err == nil && ok {
		return &rr
	}
	return nil
}

// fromFile says whether an ack is the file's (for the pages).
func fromFile(a state.Ack) bool { return a.Created == vfile.Name }
