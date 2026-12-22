package checks

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
)

var (
	verbs = regexp.MustCompile(`%[-+# 0]*[0-9]*(\.[0-9]+)?[a-zA-Z%]`)
	marks = regexp.MustCompile(`\{[A-Z][A-Z0-9_]*\}`)
)

// TestRegisteredContract holds every built-in check to what a new one must bring (decision
// 0011): a unique name, reach first, What and Alert in both languages naming the same
// thresholds, every threshold it reads known with a default the config accepts, its texts in
// both languages with the same verbs, and a test of its own in this package.
func TestRegisteredContract(t *testing.T) {
	reg := Registered()
	if len(reg) < 4 || reg[0].Check.Name() != "reach" {
		t.Fatalf("reach must run first: %v", Builtins())
	}
	seen := map[string]bool{}
	tests := testSources(t)
	for _, i := range reg {
		n := i.Check.Name()
		for _, r := range i.Reports {
			if seen[r] {
				t.Errorf("%s: check name %s twice", n, r)
			}
			seen[r] = true
		}
		for _, pair := range [][2]string{i.What, i.Alert} {
			if pair[0] == "" || pair[1] == "" {
				t.Errorf("%s: What/Alert needs en and pt", n)
			}
		}
		a, b := marks.FindAllString(i.Alert[0], -1), marks.FindAllString(i.Alert[1], -1)
		if !slices.Equal(a, b) {
			t.Errorf("%s: Alert names %v in en, %v in pt", n, a, b)
		}
		for _, m := range a {
			if !slices.Contains(i.Thresholds, strings.Trim(m, "{}")) {
				t.Errorf("%s: Alert shows %s, which is not in Thresholds", n, m)
			}
		}
		for _, v := range i.Thresholds {
			if config.ThresholdDefault(v) == "" || config.ThresholdKey(v) == "" {
				t.Errorf("%s: threshold %s has no default or no monitora.yaml key", n, v)
			}
		}
		for k := range i.Texts {
			en, pt := i18n.Pair(k)
			if en == "" || pt == "" {
				t.Errorf("%s: text %s needs en and pt", n, k)
			}
			if x, y := verbs.FindAllString(en, -1), verbs.FindAllString(pt, -1); !slices.Equal(x, y) {
				t.Errorf("%s: text %s: verbs differ: en %v, pt %v", n, k, x, y)
			}
		}
		if !strings.Contains(tests, "{}.Run(") || !strings.Contains(tests, typeName(i.Check)+"{}.Run(") {
			t.Errorf("%s: no test runs %s{}.Run in internal/checks", n, typeName(i.Check))
		}
	}
	if _, err := config.ParseTunables(map[string]string{"DISK_PCT": "85", "DISK_INODE_PCT": "85", "MEM_PCT": "90",
		"MEM_MIN_DURATION": "900", "LOAD_FACTOR": "1.0", "REACH_MIN_DURATION": "0", "RENOTIFY": "21600"}); err != nil {
		t.Fatalf("the registered defaults must parse: %v", err)
	}
}

func TestRegisterRefuses(t *testing.T) {
	mustPanic := func(what string, i Info) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s: Register did not refuse", what)
			}
		}()
		Register(i)
	}
	ok := Info{What: [2]string{"a", "b"}, Alert: [2]string{"a", "b"}}
	dup := ok
	dup.Check = Mem{}
	mustPanic("a name already taken", dup)
	inode := ok
	inode.Check, inode.Reports = Files{}, []string{"inode"}
	mustPanic("a reported name already taken", inode)
	noPT := ok
	noPT.Check, noPT.What = probe{"probe_a"}, [2]string{"only en", ""}
	mustPanic("a missing language", noPT)
	unknown := ok
	unknown.Check, unknown.Thresholds = probe{"probe_b"}, []string{"NOPE_PCT"}
	mustPanic("a threshold nobody declared", unknown)
	if slices.ContainsFunc(Registered(), func(i Info) bool { return strings.HasPrefix(i.Check.Name(), "probe_") }) {
		t.Fatal("a refused check must not stay registered")
	}
}

// probe is a check only TestRegisterRefuses tries to register.
type probe struct{ n string }

func (p probe) Name() string                 { return p.n }
func (probe) Run(_ context.Context, _ *Host) {}

func typeName(c Check) string { return strings.TrimPrefix(fmt.Sprintf("%T", c), "checks.") }

func testSources(t *testing.T) string {
	t.Helper()
	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), "_test.go") {
			s, err := os.ReadFile(e.Name())
			if err != nil {
				t.Fatal(err)
			}
			b.Write(s)
		}
	}
	return b.String()
}
