// Package inventory reads hosts.list: one host per line, "alias [label] [profile]".
// '#' at the start of a line comments it out; blank lines are skipped. The alias is "local"
// (the runner), an ssh alias, lxc:<node>:<vmid> or vm:<node>:<vmid>.
package inventory

import (
	"bufio"
	"os"
	"strings"
)

// Host is one inventory line.
type Host struct {
	Alias   string
	Label   string // as alerts name it (the alias when absent)
	Profile string // "" = default
	Line    int
}

// Parse reads the file. Fields split like bash's `read -r alias label profile _rest`, so a
// trailing comment lands in the label/profile columns exactly as it did there (a profile
// named "#" has no file and means the defaults).
func Parse(file, localName string) ([]Host, error) {
	f, err := os.Open(file) // #nosec G304 -- the operator's inventory
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var hosts []Host
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		fs := strings.Fields(sc.Text())
		if len(fs) == 0 || strings.HasPrefix(fs[0], "#") {
			continue
		}
		h := Host{Alias: fs[0], Label: fs[0], Line: n}
		if len(fs) > 1 {
			h.Label = fs[1]
		}
		if len(fs) > 2 {
			h.Profile = fs[2]
		}
		if h.Alias == "local" && h.Label == "local" && localName != "" {
			h.Label = localName
		}
		hosts = append(hosts, h)
	}
	return hosts, sc.Err()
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
