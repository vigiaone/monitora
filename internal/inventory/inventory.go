// Package inventory is the hosts monitora watches, as monitora.yaml's hosts list them (3.0 dropped
// hosts.list). The alias is "local" (the runner), an ssh alias, lxc:<node>:<vmid> or
// vm:<node>:<vmid>.
package inventory

import (
	"os"
	"strings"
)

// Host is one inventory entry.
type Host struct {
	Alias   string
	Label   string // as alerts name it (the alias when absent)
	Profile string // "" = default
	Line    int    // its position in monitora.yaml's hosts, from 1
}

// ShortHostname is `hostname -s`.
func ShortHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "local"
	}
	short, _, _ := strings.Cut(h, ".")
	return short
}
