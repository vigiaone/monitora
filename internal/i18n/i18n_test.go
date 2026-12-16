package i18n

import (
	"regexp"
	"slices"
	"testing"
)

var verbs = regexp.MustCompile(`%[-0-9]*[sdvq%]|\{[a-z]+\}`)

// TestTextsInBothLanguages: every text exists in en and pt with the same verbs and
// placeholders, in the same order (a swapped %s would put a number where a word goes).
func TestTextsInBothLanguages(t *testing.T) {
	for _, k := range Keys() {
		en, pt := Pair(k)
		if en == "" || pt == "" {
			t.Errorf("%s: missing a language", k)
		}
		if a, b := verbs.FindAllString(en, -1), verbs.FindAllString(pt, -1); !slices.Equal(a, b) {
			t.Errorf("%s: verbs differ: en %v, pt %v", k, a, b)
		}
	}
}

func TestFill(t *testing.T) {
	if got := Fill("{unit}.service {state} {unit}", map[string]string{"unit": "ircd", "state": "{unit}"}); got != "ircd.service {unit} ircd" {
		t.Errorf("got %q", got)
	}
}
