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

	"gitlab.gutocarvalho.net/open/gcn/vigia/internal/alert"
	"gitlab.gutocarvalho.net/open/gcn/vigia/internal/checks"
)

// When the state database does not answer, vigia must still say so (decision 0004): the
// database may be the very thing that broke. Without state there is no dedup, so the run sends
// one alert about the database, with how many problems it measured but could not judge, and
// repeats it every storeRenotify. The dedup lives in a marker file next to the inventory
// (the one place that still works); the first run that reaches the database again sends the
// recovery and removes the marker.

const (
	storeMarker   = ".store-down"
	storeRenotify = 6 * time.Hour
	storeCheck    = "vigia"
	storeSubject  = "state"
)

func (a *app) storeMarkerPath() string { return filepath.Join(a.cfg.Dir, storeMarker) }

// readStoreMarker returns when the outage started and when it was last announced (0, 0 = no
// marker).
func (a *app) readStoreMarker() (first, last int64) {
	b, err := os.ReadFile(a.storeMarkerPath())
	if err != nil {
		return 0, 0
	}
	f, l, _ := strings.Cut(strings.TrimSpace(string(b)), "|")
	first, _ = strconv.ParseInt(f, 10, 64)
	last, _ = strconv.ParseInt(l, 10, 64)
	return first, last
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
	now := time.Now().Unix()
	first, last := a.readStoreMarker()
	kind := alert.New
	switch {
	case first == 0:
		first = now
	case now-last < int64(storeRenotify/time.Second):
		kind = 0 // announced recently: stay quiet
	default:
		kind = alert.Renotify
	}
	if dry {
		a.log("%s", a.lang.T("log.dry"))
		return 1
	}
	code := 1
	if kind != 0 {
		ev := alert.Event{Kind: kind, Label: a.cfg.Label, Check: storeCheck, Subject: storeSubject,
			Msg: a.lang.T("store.down", bad)}
		if err := a.send(ctx, []alert.Event{ev}); err != nil {
			a.log("send: %v", err)
		} else {
			last = now
		}
	}
	if err := os.WriteFile(a.storeMarkerPath(), []byte(fmt.Sprintf("%d|%d\n", first, last)), 0o600); err != nil {
		a.log("%s: %v", storeMarker, err)
	}
	a.heartbeat("down", "state database unreachable", start)
	return code
}

// storeBack runs after a run that used the database: if an outage was announced, it sends the
// recovery and removes the marker.
func (a *app) storeBack(ctx context.Context, dry bool) {
	first, last := a.readStoreMarker()
	if first == 0 || dry {
		return
	}
	if last != 0 { // announced: say it is over
		ev := alert.Event{Kind: alert.Recovery, Label: a.cfg.Label, Check: storeCheck, Subject: storeSubject,
			Msg: a.lang.T("store.up", time.Since(time.Unix(first, 0)).Round(time.Minute).String())}
		if err := a.send(ctx, []alert.Event{ev}); err != nil {
			a.log("send: %v", err) // keep the marker: try again next run
			return
		}
	}
	if err := os.Remove(a.storeMarkerPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log("%s: %v", storeMarker, err)
	}
}
