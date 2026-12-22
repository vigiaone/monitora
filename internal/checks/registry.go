package checks

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"sync"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
)

// Info is a built-in check as it registers itself (decision 0011): one file in this package
// with an init that calls Register is the whole of a new check. The panel's "what monitora
// watches" box and the checks page are built from it, so a new check is explained where it
// appears.
type Info struct {
	Check Check // Name() is the check's name (the CHECK column and the state key's check)
	Order int   // run order among the built-ins (reach is 0 and must stay first)

	// Reports lists the check names its observations carry when they are more than Name
	// (disk reports disk and inode). Empty means just Name.
	Reports []string

	// What it measures and how, one sentence each language: {en, pt}.
	What [2]string
	// When it alerts, one sentence each language, with {VAR} for a threshold's value (the
	// panel fills in the base value; a profile may change it per host).
	Alert [2]string

	// Thresholds are the variables it reads, built in (DISK_PCT ...) or declared below.
	Thresholds []string
	// Declare are the thresholds it brings (monitora.yaml thresholds.<key>, profiles too).
	Declare []config.Threshold
	// Texts are its message texts, {en, pt} per key (fmt verbs, as in internal/i18n).
	Texts map[string][2]string
}

var (
	regMu    sync.Mutex
	registry []Info
	reName   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Register adds a built-in check. It runs from an init: anything wrong in the Info (no
// name, a name or text key already taken, a language missing, a threshold nobody declared)
// is a programming error and panics at start, and TestRegisteredContract fails in CI first.
func Register(i Info) {
	regMu.Lock()
	defer regMu.Unlock()
	if i.Check == nil || !reName.MatchString(i.Check.Name()) {
		panic(fmt.Sprintf("checks: Register: bad check %#v", i.Check))
	}
	name := i.Check.Name()
	if len(i.Reports) == 0 {
		i.Reports = []string{name}
	}
	for _, r := range registry {
		for _, n := range i.Reports {
			if slices.Contains(r.Reports, n) {
				panic("checks: Register: check " + n + " registered twice")
			}
		}
	}
	if i.What[0] == "" || i.What[1] == "" || i.Alert[0] == "" || i.Alert[1] == "" {
		panic("checks: Register: " + name + " needs What and Alert in en and pt")
	}
	for _, t := range i.Declare {
		config.RegisterThreshold(t)
	}
	for _, v := range i.Thresholds {
		if config.ThresholdDefault(v) == "" {
			panic("checks: Register: " + name + " reads " + v + ", which is not a threshold")
		}
	}
	i18n.Add(i.Texts)
	registry = append(registry, i)
}

// Registered returns the built-in checks in run order (Order, then name).
func Registered() []Info {
	regMu.Lock()
	defer regMu.Unlock()
	out := slices.Clone(registry)
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Order != out[b].Order {
			return out[a].Order < out[b].Order
		}
		return out[a].Check.Name() < out[b].Check.Name()
	})
	return out
}

// Builtins are the checks every host gets, in run order.
func Builtins() []Check {
	var out []Check
	for _, i := range Registered() {
		out = append(out, i.Check)
	}
	return out
}
