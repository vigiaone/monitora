package inventory

import (
	"strings"
	"testing"
)

func TestShortHostname(t *testing.T) {
	if h := ShortHostname(); h == "" || strings.Contains(h, ".") {
		t.Errorf("ShortHostname() = %q", h)
	}
}
