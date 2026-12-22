package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/alert"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
)

// When the state database does not answer, monitora must still say so (decision 0004): the
// database may be the very thing that broke. Without state there is no dedup, so the run sends
// one alert about the database, with how many problems it measured but could not judge, and
// repeats it every storeRenotify. The dedup lives in a marker file next to the inventory
// (the one place that still works); the first run that reaches the database again sends the
// recovery and removes the marker.

const (
	storeMarker   = ".store-down"
	configMarker  = ".config-refused"
	storeRenotify = 6 * time.Hour
	storeCheck    = "monitora"
	storeSubject  = "state"
	configSubject = "config"
)

func (a *app) markerPath(name string) string { return filepath.Join(a.cfg.Dir, name) }

// readMarker returns when a self-alert started and when it was last announced (0, 0 = none).
func (a *app) readMarker(name string) (first, last int64) {
	b, err := os.ReadFile(a.markerPath(name)) // #nosec G304 -- a fixed name in monitora's directory
	if err != nil {
		return 0, 0
	}
	f, l, _ := strings.Cut(strings.TrimSpace(string(b)), "|")
	first, _ = strconv.ParseInt(f, 10, 64)
	last, _ = strconv.ParseInt(l, 10, 64)
	return first, last
}

// selfAlert is an alert about monitora itself (its database, its config file) that cannot live in
// the state machine: announced once, repeated every storeRenotify, deduplicated by a marker
// file in monitora's directory.
func (a *app) selfAlert(ctx context.Context, marker, subject, msg string) {
	now := time.Now().Unix()
	first, last := a.readMarker(marker)
	kind := alert.New
	switch {
	case first == 0:
		first = now
	case now-last < int64(storeRenotify/time.Second):
		kind = 0 // announced recently: stay quiet
	default:
		kind = alert.Renotify
	}
	if kind != 0 {
		ev := alert.Event{Kind: kind, Label: a.cfg.Label, Check: storeCheck, Subject: subject, Msg: msg}
		if err := a.send(ctx, []alert.Event{ev}); err != nil {
			a.log("send: %v", err)
		} else {
			last = now
		}
	}
	if err := os.WriteFile(a.markerPath(marker), []byte(fmt.Sprintf("%d|%d\n", first, last)), 0o600); err != nil {
		a.log("%s: %v", marker, err)
	}
}

// selfClear ends a self-alert: the recovery (when it was announced) and the marker goes.
func (a *app) selfClear(ctx context.Context, marker, subject, msgKey string) {
	first, last := a.readMarker(marker)
	if first == 0 {
		return
	}
	if last != 0 {
		ev := alert.Event{Kind: alert.Recovery, Label: a.cfg.Label, Check: storeCheck, Subject: subject,
			Msg: a.lang.T(msgKey, time.Since(time.Unix(first, 0)).Round(time.Minute).String())}
		if err := a.send(ctx, []alert.Event{ev}); err != nil {
			a.log("send: %v", err) // keep the marker: try again next run
			return
		}
	}
	if err := os.Remove(a.markerPath(marker)); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log("%s: %v", marker, err)
	}
}

// storeDown handles a run whose state database failed: log, alert (deduplicated), heartbeat
// down. It returns the run's exit code.
func (a *app) storeDown(ctx context.Context, hosts []*checks.Host, cause error, dry bool, start time.Time) int {
	a.log("state database: %v", cause)
	bad := 0
	for _, h := range hosts {
		for _, o := range h.Obs {
			if o.Bad {
				bad++
			}
		}
	}
	if dry {
		a.log("%s", a.lang.T("log.dry"))
		return 1
	}
	a.selfAlert(ctx, storeMarker, storeSubject, a.lang.T("store.down", bad))
	a.heartbeat("down", "state database unreachable", start)
	return 1
}

// storeBack runs after a run that used the database: if an outage was announced, it sends the
// recovery and removes the marker.
func (a *app) storeBack(ctx context.Context, dry bool) {
	if !dry {
		a.selfClear(ctx, storeMarker, storeSubject, "store.up")
	}
}

// configState alerts while monitora.yaml is refused (the run goes on with the last good copy) and
// clears when it is accepted again. The reason is in the log, not in the message.
func (a *app) configState(ctx context.Context, dry bool) {
	f := a.file.Load()
	if dry {
		return
	}
	if f != nil && f.Err != nil {
		a.selfAlert(ctx, configMarker, configSubject, a.lang.T("config.refused"))
		return
	}
	a.selfClear(ctx, configMarker, configSubject, "config.ok")
}
