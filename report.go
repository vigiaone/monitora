package main

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gitlab.gutocarvalho.net/open/base/goweb/report"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
)

// Reporting to the central platform (vigia; goweb/report, its decision 0013). After each real
// run monitora queues its state (report.MonitoraStatus, one key, each run replacing the one
// before) in its own database and sends the queue. monitora runs from a timer, not as a
// daemon, so each run sends what is queued; what the platform did not take waits for the next
// run. A run in the quiet window measures nothing but still sends the stored state (without
// messages), so the platform hears from monitora every run, day and night. Settings:
// MONITORA_CENTRAL_URL and MONITORA_CENTRAL_TOKEN_ENV (the name of the variable with the token), in
// worker.env or as vigia_central in monitora.yaml. Reporting never fails a run:
// errors are logged.
//
// What goes: the counts, and for each key that is not OK its host, check, subject, state,
// since, ack mode and the short message. Never the detail (command output, HTTP bodies).
//
// It plugs in through init below (the hooks above sweep in main.go); nothing else calls it.
// Its settings are internal/config/report.go and internal/vfile/report.go, its queue table
// internal/state/report.go, each plugged in the same way. To remove reporting: delete those
// four report.go files (not internal/sweep's) and report_test.go, the lines marked "remove this
// line with report.go" (TestBuildsWithoutReport does exactly that) and the commented keys in
// monitora.yaml.example and worker.env.example.

func init() {
	quietRuns = append(quietRuns, (*app).reportQuiet)
	runEnds = append(runEnds, (*app).reportCentral)
}

const centralWhere = "settings.vigia_central"

// The platform's limits (vigia checks them again): over them, lines are cut, not refused.
const (
	maxCentralProblems = 300
	maxCentralText     = 200
	maxCentralWatch    = 400 // what a check measures, when it alerts
	centralTimeout     = 30 * time.Second
)

// centralStatus is the state after a run, fitted to the platform's limits. rows and acks are
// the database after the run; measured carries this run's messages; now decides which acks
// are still active.
func centralStatus(at time.Time, hosts, checksN int, rows []state.Row, acks map[string]state.Ack, measured []*checks.Host, now int64, w centralWatch) report.MonitoraStatus {
	info := map[string]string{}
	for _, h := range measured {
		for _, o := range h.Obs {
			if o.Bad {
				info[state.Key(h.Label, o.Check, o.Subject)] = o.Msg
			}
		}
	}
	s := report.MonitoraStatus{At: at, Hosts: hosts, Checks: checksN, Keys: len(rows), Watches: w.Watches, Declared: w.Declared}
	type bad struct {
		p     report.MonitoraProblem
		since int64
	}
	var list []bad
	for _, r := range rows {
		if r.State == state.OK {
			continue
		}
		if r.State == state.Alerting {
			s.Alerting++
		} else {
			s.Pending++
		}
		p := report.MonitoraProblem{Host: cut(r.Label, maxCentralText), Check: cut(r.Check, maxCentralText),
			Subject: cut(r.Subject, maxCentralText), State: r.State, Since: time.Unix(r.Since, 0),
			Info: cut(info[r.Key], maxCentralText)}
		if p.Host == "" {
			p.Host = cut(r.Key, maxCentralText) // a key imported from bash, not measured since
		}
		if p.Check == "" {
			p.Check = "?"
		}
		if r.Since <= 0 {
			p.Since = at
		}
		if a, ok := acks[r.Key]; ok && (a.Until == 0 || a.Until > now) {
			s.Acked++
			p.Ack = "renotify"
			if a.Renotify == state.Mute {
				p.Ack = "mute"
			}
		}
		list = append(list, bad{p, r.Since})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if (list[i].p.State == state.Alerting) != (list[j].p.State == state.Alerting) {
			return list[i].p.State == state.Alerting
		}
		return list[i].since < list[j].since
	})
	for _, b := range list {
		if len(s.Problems) == maxCentralProblems {
			break
		}
		s.Problems = append(s.Problems, b.p)
	}
	// one item has its limit: drop lines from the end until it fits
	for len(s.Problems) > 0 {
		if b, _ := json.Marshal(s); len(b) <= report.MaxItemData {
			break
		}
		s.Problems = s.Problems[:len(s.Problems)-1]
	}
	return s
}

// cut keeps at most n bytes, on a rune boundary, without control characters.
func cut(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// reportQuiet is reportCentral for a run in the quiet window: the stored state, no messages.
func (a *app) reportQuiet() {
	if !a.cfg.Central().Enabled() {
		return
	}
	hosts, err := a.hosts()
	var cks []checks.Check
	if err == nil {
		cks, err = a.loadChecks()
	}
	if err != nil {
		a.log("vigia central: %v", err)
		return
	}
	st, err := a.open(false)
	if err != nil {
		a.log("vigia central: %v", err)
		return
	}
	defer st.Close()
	a.reportCentral(st, nil, len(hosts), len(cks), time.Now())
}

// centralWatch is what monitora watches, as the overview's box says it (decision 0011): each
// built-in check from the registry with the base profile's limits filled in, and how many
// checks of each declared type the file holds. It describes the configuration, so it goes
// with every status; the platform shows it on its Monitora page.
type centralWatch struct {
	Watches  []report.MonitoraWatch
	Declared []report.MonitoraDeclared
}

func (a *app) centralWatch() centralWatch {
	var w centralWatch
	base := a.cfg.Base.Raw
	fill := func(s string, vars []string) string {
		for _, v := range vars {
			s = strings.ReplaceAll(s, "{"+v+"}", base[v])
		}
		return cut(s, maxCentralWatch)
	}
	for _, i := range checks.Registered() {
		w.Watches = append(w.Watches, report.MonitoraWatch{Check: cut(strings.Join(i.Reports, " · "), maxCentralText),
			What:  report.MonitoraText{En: cut(i.What[0], maxCentralWatch), Pt: cut(i.What[1], maxCentralWatch)},
			Alert: report.MonitoraText{En: fill(i.Alert[0], i.Thresholds), Pt: fill(i.Alert[1], i.Thresholds)}})
	}
	cks, err := a.loadChecks()
	if err != nil {
		return w // the built-ins still go
	}
	count := map[string]int{}
	for _, c := range cks {
		if sp, ok := c.(*checks.Spec); ok {
			count[sp.Type]++
		}
	}
	for _, ty := range declaredTypes {
		w.Declared = append(w.Declared, report.MonitoraDeclared{Type: ty, Count: count[ty]})
	}
	return w
}

// reportCentral queues this run's state and sends the queue, when reporting is on. The token is
// read here, the only place that uses it.
func (a *app) reportCentral(st *state.Store, measured []*checks.Host, hosts, checksN int, at time.Time) {
	c := a.cfg.Central()
	if !c.Enabled() {
		return
	}
	// a.cfg.Get is the environment with worker.env over it: the token lives in worker.env (rule 7),
	// which the timer does not export.
	token, err := c.Token(centralWhere, a.cfg.Get)
	if err != nil {
		a.log("vigia central: %v", err)
		return
	}
	rows, err := st.Rows()
	var stored []state.Ack
	if err == nil {
		stored, err = st.Acks()
	}
	if err != nil {
		a.log("vigia central: %v", err)
		return
	}
	acks := map[string]state.Ack{}
	for _, k := range stored {
		acks[k.Key] = k
	}
	for k, v := range st.FileAcks {
		acks[k] = v
	}
	data, err := json.Marshal(centralStatus(at, hosts, checksN, rows, acks, measured, time.Now().Unix(), a.centralWatch()))
	if err != nil {
		a.log("vigia central: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), centralTimeout)
	defer cancel()
	q := &report.Store{DB: st.DB}
	if err := q.Enqueue(ctx, st.DB, report.Item{Kind: report.KindMonitoraStatus, Key: report.MonitoraStatusKey, At: at, Data: data}); err != nil {
		a.log("vigia central: not queued: %v", err)
		return
	}
	name := a.cfg.Instance
	if name == "" {
		name, _ = os.Hostname()
	}
	r := &report.Reporter{Store: q, URL: c.URL, Token: token, Component: "monitora", AppVersion: version,
		Instance: name, Log: func(m string) { a.log("%s", m) }}
	// everything queued, as Reporter.Run does: a batch left over from a run when the platform
	// was away goes first, then this run's state
	for range 10 {
		n, err := r.SendOnce(ctx)
		if err != nil {
			a.log("vigia central: not sent (queued for the next run): %v", err)
			return
		}
		if n == 0 {
			return
		}
	}
}
