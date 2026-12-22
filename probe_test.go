package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// /readyz follows the database, /livez doesn't; both are open to anyone.
func TestProbes(t *testing.T) {
	_, s, _ := apiWorld(t)
	h := s.handler()
	want := func(path string, code int) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != code {
			t.Errorf("%s: %d, want %d", path, rec.Code, code)
		}
	}
	want("/livez", 200)
	want("/readyz", 200)
	want("/healthz", 200)
	s.app.cfg.DB = t.TempDir() // SQLite is opened per request: a directory does not open
	if s.pg != nil {
		_ = s.pg.DB.Close()
	}
	time.Sleep(1100 * time.Millisecond) // /readyz repeats an answer for a second
	want("/readyz", 503)
	want("/livez", 200)
	want("/healthz", 200)
}
