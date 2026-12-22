package main

import (
	"encoding/json"
	"errors"
	"net/http"

	"gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/base/goweb/auth"
)

// The API's writes (decision 0006): the same functions as the panel, behind scoped tokens
// (`monitora token add NAME --scope acks:write --scope runs:write`). A read token (no scope, or
// "read") never writes.
const (
	scopeAcks = "acks:write"
	scopeRuns = "runs:write"
)

// maxAPIBody caps a write's JSON body: an ack is a key, a mode and a duration.
const maxAPIBody = 4096

// codeTooLarge is the error code of a 413: the body passed maxAPIBody.
const codeTooLarge = "too_large"

func tooLarge(err error) bool {
	var mb *http.MaxBytesError
	return errors.As(err, &mb)
}

func tokenName(r *http.Request) string {
	if t, ok := auth.TokenFrom(r); ok {
		return "token:" + t.Name
	}
	return "token"
}

func (s *server) writeFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errBadInput):
		api.Error(w, http.StatusBadRequest, api.CodeInvalid, "")
	case errors.Is(err, errNotFound):
		api.Error(w, http.StatusNotFound, api.CodeNotFound, "")
	case errors.Is(err, errTooSoon):
		api.Error(w, http.StatusTooManyRequests, "too_soon", "a requested run finished less than 5 minutes ago")
	case errors.Is(err, errFromFile):
		api.Error(w, http.StatusConflict, "read_only", "the ack is in monitora.yaml: change the file")
	default:
		s.fail(w, "write", err)
	}
}

// POST /api/v1/acks {"key", "mode", "for"}: ack a stored key.
func (s *server) apiAckCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key  string `json:"key"`
		Mode string `json:"mode"`
		For  string `json:"for"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAPIBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		if tooLarge(err) {
			api.Error(w, http.StatusRequestEntityTooLarge, codeTooLarge, "the body is limited to 4096 bytes")
			return
		}
		api.Error(w, http.StatusBadRequest, api.CodeInvalid, "a JSON object with key, mode and for")
		return
	}
	if in.Mode == "" {
		in.Mode = "mute"
	}
	a, err := s.doAck(in.Key, in.Mode, in.For, tokenName(r))
	if err != nil {
		s.writeFail(w, err)
		return
	}
	api.JSON(w, http.StatusCreated, apiAckItem{Key: a.Key, Host: a.Label, Check: a.Check, Subject: a.Subject, Mode: a.Renotify,
		Until: unixTime(a.Until), Created: a.Created})
}

// DELETE /api/v1/acks/{key}: remove a database ack.
func (s *server) apiAckDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.doUnack(r.PathValue("key"), tokenName(r)); err != nil {
		s.writeFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/v1/runs: ask for a run now (one waits at most; asking again returns it).
func (s *server) apiRunCreate(w http.ResponseWriter, r *http.Request) {
	rr, created, err := s.doRequestRun(tokenName(r))
	if err != nil {
		s.writeFail(w, err)
		return
	}
	api.JSON(w, http.StatusAccepted, struct {
		RequestedAt *string `json:"requested_at"`
		By          string  `json:"by"`
		Created     bool    `json:"created"`
	}{unixTime(rr.At), rr.By, created})
}
