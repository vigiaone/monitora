package config

import (
	"fmt"
	"regexp"
	"strconv"
)

// ThresholdKind says how a registered threshold's value is read and checked.
type ThresholdKind int

const (
	// Count is a whole number >= 0 (a percentage, a number of items). 0 may mean "off": the
	// check that owns it says so.
	Count ThresholdKind = iota
	// Seconds is a duration in whole seconds >= 0.
	Seconds
	// Factor is a number > 0 (LOAD_FACTOR's kind).
	Factor
)

// Threshold is a per-host threshold a check brings with it (decision 0011): the variable
// monitora uses inside, its key under monitora.yaml's thresholds (and profiles), its default.
type Threshold struct {
	Var, Key, Default string
	Kind              ThresholdKind
}

var (
	reVar = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	reKey = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

	extraThresholds []Threshold
	thresholdKeys   = map[string]string{} // key under thresholds -> variable
)

func init() {
	for _, m := range Moved {
		if len(m.Key) > len("thresholds.") && m.Key[:len("thresholds.")] == "thresholds." {
			thresholdKeys[m.Key[len("thresholds."):]] = m.Var
		}
	}
}

// RegisterThreshold adds a threshold to the ones a profile and monitora.yaml can set. It is
// called from a check's init (checks.Register); a name or key already taken, or a default
// its kind refuses, is a programming error and panics at start.
func RegisterThreshold(t Threshold) {
	if !reVar.MatchString(t.Var) || !reKey.MatchString(t.Key) {
		panic(fmt.Sprintf("config: threshold %q/%q: bad variable or key name", t.Var, t.Key))
	}
	if _, ok := tunableDefaults[t.Var]; ok {
		panic("config: threshold " + t.Var + " registered twice")
	}
	if _, ok := thresholdKeys[t.Key]; ok {
		panic("config: threshold key thresholds." + t.Key + " registered twice")
	}
	if err := t.check(t.Default); err != nil {
		panic(fmt.Sprintf("config: threshold %s: default %v", t.Var, err))
	}
	extraThresholds = append(extraThresholds, t)
	TunableNames = append(TunableNames, t.Var)
	tunableDefaults[t.Var] = t.Default
	thresholdKeys[t.Key] = t.Var
}

// ThresholdVar returns the variable of a key under thresholds (built in or registered).
func ThresholdVar(key string) (string, bool) {
	v, ok := thresholdKeys[key]
	return v, ok
}

// ThresholdKey returns the key under thresholds of a variable.
func ThresholdKey(v string) string {
	for k, x := range thresholdKeys {
		if x == v {
			return k
		}
	}
	return ""
}

// ThresholdDefault is the default value of a threshold variable ("" when unknown).
func ThresholdDefault(v string) string { return tunableDefaults[v] }

func (t Threshold) check(s string) error {
	switch t.Kind {
	case Factor:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || f <= 0 {
			return fmt.Errorf("%q is not a number above 0", s)
		}
	default:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("%q is not a whole number >= 0", s)
		}
	}
	return nil
}

// Int is a registered Count or Seconds threshold of these tunables (validated when they were
// parsed, so a value that reached here reads).
func (t Tunables) Int(v string) int64 {
	n, _ := strconv.ParseInt(t.Raw[v], 10, 64)
	return n
}

// Float is a registered Factor threshold of these tunables.
func (t Tunables) Float(v string) float64 {
	f, _ := strconv.ParseFloat(t.Raw[v], 64)
	return f
}
