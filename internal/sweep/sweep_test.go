package sweep

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/alert"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/state"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/testdb"
)

func memStore(t *testing.T) *state.Store {
	t.Helper()
	st, err := state.Open(testdb.Target(t, t.TempDir()), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// runOracle plays testdata/oracle.txt through Apply and prints in the format of oracle.sh.
func runOracle(t *testing.T) string {
	st := memStore(t)
	var out bytes.Buffer
	label, n := "web-1", 0
	key := func() string { return state.Key(label, "disk", "/var/lib") }
	f, err := os.Open("testdata/oracle.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		w := strings.Fields(sc.Text())
		switch w[0] {
		case "R":
			n++
			label = fmt.Sprintf("web-%d", n)
			fmt.Fprintln(&out, "reset")
		case "A":
			until, _ := strconv.ParseInt(w[2], 10, 64)
			if err := st.PutAck(state.Ack{Key: key(), Renotify: w[1], Until: until, Label: label, Check: "disk", Subject: "/var/lib", Created: "x"}); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&out, "ack %s %s\n", w[1], w[2])
		case "U":
			_ = st.DeleteAck(key())
			fmt.Fprintln(&out, "unack")
		case "T":
			now, _ := strconv.ParseInt(w[1], 10, 64)
			md, _ := strconv.ParseInt(w[3], 10, 64)
			rn, _ := strconv.ParseInt(w[4], 10, 64)
			h := &checks.Host{Host: inventory.Host{Label: label}, Tun: config.Tunables{Renotify: rn}}
			h.Report(checks.Obs{Check: "disk", Subject: "/var/lib", Bad: w[2] == "BAD", Msg: "91% used", Detail: "free 1.0GiB", MinDur: md})
			res, err := Apply(st, []*checks.Host{h}, func() int64 { return now }, 0)
			if err != nil {
				t.Fatal(err)
			}
			ev := "-"
			for _, e := range res.Events {
				ev = map[int]string{alert.New: "NEW", alert.Renotify: "RENOTIFY", alert.Recovery: "RECOVERY"}[e.Kind] + ":" + e.Line()
			}
			e, _ := st.Get(key())
			a, _ := st.Ack(key())
			ack := 0
			if a != nil {
				ack = 1
			}
			fmt.Fprintf(&out, "t=%s %s -> %s|%d|%d ev=%s ack=%d\n", w[1], w[2], e.State, e.Since, e.LastNotify, ev, ack)
		}
	}
	return out.String()
}

// TestStateMachineMatchesBash compares Apply with the output the bash report() gave for the
// same scenarios (testdata/oracle.golden, made by oracle.sh from the production
// lib/common.sh). With MONITORA_BASH_COMMON=<path to common.sh> it runs bash live too.
func TestStateMachineMatchesBash(t *testing.T) {
	got := runOracle(t)
	want, err := os.ReadFile("testdata/oracle.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("Go state machine differs from bash:\n--- got\n%s\n--- want\n%s", got, want)
	}
	if lib := os.Getenv("MONITORA_BASH_COMMON"); lib != "" {
		in, _ := os.Open("testdata/oracle.txt")
		defer in.Close()
		cmd := exec.Command("bash", "testdata/oracle.sh", lib)
		cmd.Stdin = in
		live, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if got != string(live) {
			t.Errorf("Go differs from live bash:\n%s", live)
		}
	}
}

func TestApplyOrderAndTouch(t *testing.T) {
	st := memStore(t)
	mk := func(label string, obs ...checks.Obs) *checks.Host {
		h := &checks.Host{Host: inventory.Host{Label: label}, Tun: config.Tunables{Renotify: 21600}}
		for _, o := range obs {
			h.Report(o)
		}
		return h
	}
	bad := func(c, s string) checks.Obs { return checks.Obs{Check: c, Subject: s, Bad: true, Msg: c + " bad"} }
	ok := func(c, s string) checks.Obs { return checks.Obs{Check: c, Subject: s, Msg: c + " ok"} }
	now := int64(1000)
	clock := func() int64 { return now }

	// run 1: two hosts, both with alerts; events come out in inventory order
	res, err := Apply(st, []*checks.Host{mk("b", bad("disk", "/")), mk("a", ok("reach", "ssh"), bad("load", "load15"))}, clock, 3)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range res.Events {
		lines = append(lines, e.Line())
	}
	if got := strings.Join(lines, "|"); got != "b [disk//] disk bad|a [load/load15] load bad" {
		t.Errorf("events = %q", got)
	}
	// runs 2-5: host b is down (Skip, nothing measured): its keys are kept alive; host a's
	// load disappeared (not reported, not unmeasured): forgotten after 3 runs
	for i := 0; i < 4; i++ {
		now += 1200
		hb := mk("b", bad("reach", "ssh"))
		hb.Skip = true
		if _, err := Apply(st, []*checks.Host{hb, mk("a", ok("reach", "ssh"))}, clock, 3); err != nil {
			t.Fatal(err)
		}
	}
	if e, _ := st.Get(state.Key("b", "disk", "/")); e.State != state.Alerting {
		t.Errorf("b disk was garbage-collected while b was down: %+v", e)
	}
	if e, _ := st.Get(state.Key("a", "load", "load15")); e.State != "" {
		t.Errorf("a load should be forgotten, got %+v", e)
	}
}

func TestRender(t *testing.T) {
	rows := []Row{
		{Host: "web-1", Check: "reach", Subject: "ssh", Info: "ssh ok"},
		{Host: "web-1", Check: "disk", Subject: "/", Bad: true, Info: "91% usado (limite 85%) — livre 1.0GiB"},
		{Host: "db-1", Check: "disk", Subject: "/var/lib", Bad: true, Ack: "ACK:mute", Info: "88% usado (limite 85%) — livre 9.0GiB"},
		{Host: "db-1", Check: "load", Subject: "load15", Info: "load15 0.10 (4 cpus)"},
	}
	var b bytes.Buffer
	Render(&b, i18n.Lang("pt"), rows, time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC), false)
	golden(t, "testdata/report.golden", b.String())
}

func golden(t *testing.T, file, got string) {
	t.Helper()
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(file, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs:\n--- got\n%s--- want\n%s", file, got, want)
	}
}
