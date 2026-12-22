// Package sweep runs the checks over the inventory and feeds the observations to the state
// machine. Hosts are measured in parallel (bounded), but observations are applied and
// printed in inventory × check order, so the output does not depend on timing.
package sweep

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/alert"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
)

// Sweep is one pass over the inventory.
type Sweep struct {
	Cfg      *config.Config
	Lang     i18n.Lang
	Hosts    []inventory.Host
	Checks   []checks.Check
	Runner   *remote.Runner
	Log      func(format string, a ...any)
	Progress io.Writer // report mode on a terminal: "sweeping [i/n] host"; nil = quiet
}

// Collect measures every host, at most Cfg.Parallel at a time. The result is in inventory
// order.
func (s *Sweep) Collect(ctx context.Context) ([]*checks.Host, error) {
	out := make([]*checks.Host, len(s.Hosts))
	for i, inv := range s.Hosts {
		tun, err := s.Cfg.Profile(inv.Profile)
		if err != nil {
			return nil, err
		}
		t, err := s.Runner.Target(inv.Alias)
		if err != nil {
			return nil, fmt.Errorf("monitora.yaml hosts[%d]: %v", inv.Line-1, err)
		}
		out[i] = &checks.Host{Host: inv, T: t, Tun: tun, Lang: s.Lang, SSHTimeout: s.Cfg.SSHTimeout, Log: s.Log}
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, s.Cfg.Parallel)
	var mu sync.Mutex
	done := 0
	for _, h := range out {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			for _, c := range s.Checks {
				if ctx.Err() != nil {
					return
				}
				c.Run(ctx, h)
			}
			if s.Progress != nil {
				mu.Lock()
				done++
				fmt.Fprintf(s.Progress, "\r\033[K%s", s.Lang.T("report.sweep", done, len(out), h.Label))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if s.Progress != nil {
		fmt.Fprint(s.Progress, "\r\033[K")
	}
	return out, ctx.Err()
}

// Result is what Apply did.
type Result struct {
	Events []alert.Event
	State  []string // --claude-fmt STATE lines
	Run    int64
	GCed   int64
}

// Apply runs the state machine over the observations (the bash report()), in order, and
// then garbage-collects keys not seen for Cfg.GCRuns runs. now is called per observation.
func Apply(st *state.Store, hosts []*checks.Host, now func() int64, gcRuns int) (Result, error) {
	var res Result
	run, err := st.NextRun()
	if err != nil {
		return res, err
	}
	res.Run = run
	for _, h := range hosts {
		for _, o := range h.Obs {
			t := now()
			key := state.Key(h.Label, o.Check, o.Subject)
			prev, err := st.Get(key)
			if err != nil {
				return res, err
			}
			var ack *state.Ack
			if o.Bad || prev.State == state.Alerting {
				if ack, err = st.ActiveAck(key, t); err != nil {
					return res, err
				}
			}
			out := state.Step(prev, o.Bad, o.MinDur, t, ack, h.Tun.Renotify)
			if out.ClearAck {
				if err := st.DeleteAck(key); err != nil {
					return res, err
				}
			}
			if err := st.Put(key, h.Label, o.Check, o.Subject, out.Next, run); err != nil {
				return res, err
			}
			ev := alert.Event{Label: h.Label, Check: o.Check, Subject: o.Subject, Msg: o.Msg}
			switch out.Event {
			case state.EvNew, state.EvRenotify:
				if o.Detail != "" {
					ev.Msg += " — " + o.Detail
				}
				ev.Kind = alert.New
				if out.Event == state.EvRenotify {
					ev.Kind = alert.Renotify
				}
				res.Events = append(res.Events, ev)
			case state.EvRecovery:
				ev.Kind = alert.Recovery
				res.Events = append(res.Events, ev)
			}
			line := fmt.Sprintf("STATE|%s|%s|%s|%s", h.Label, o.Check, o.Subject, out.Next.State)
			if o.Bad && out.Acked {
				line += "|ACK"
			}
			res.State = append(res.State, line)
		}
		// keys this run could not measure stay alive
		if h.Skip {
			if err := st.Touch(h.Label, "", run); err != nil {
				return res, err
			}
		}
		for _, c := range h.Unmeasured {
			if err := st.Touch(h.Label, c, run); err != nil {
				return res, err
			}
		}
	}
	res.GCed, err = st.GC(run, gcRuns)
	return res, err
}

// Row is one line of the report table.
type Row struct {
	Host, Check, Subject string
	Bad                  bool
	Ack                  string // "ACK:<mode>[→MM-DD HH:MM]"
	Info                 string
}

// Rows builds the report table from the observations; acks come from a read-only store.
func Rows(st *state.Store, hosts []*checks.Host, now int64) ([]Row, error) {
	var rows []Row
	for _, h := range hosts {
		for _, o := range h.Obs {
			info := o.Msg
			if o.Detail != "" {
				info += " — " + o.Detail
			}
			r := Row{Host: h.Label, Check: o.Check, Subject: o.Subject, Bad: o.Bad, Info: info}
			a, err := st.ActiveAck(state.Key(h.Label, o.Check, o.Subject), now)
			if err != nil {
				return nil, err
			}
			if a != nil {
				r.Ack = "ACK:" + a.Renotify
				if a.Until > 0 {
					r.Ack += "→" + ShortDate(a.Until)
				}
			}
			rows = append(rows, r)
		}
	}
	return rows, nil
}

// ShortDate is "MM-DD HH:MM" in local time (fmt_date).
func ShortDate(unix int64) string { return time.Unix(unix, 0).Format("01-02 15:04") }
