// Package remote runs the checks' shell commands on a target: the runner itself, a host
// over SSH (native golang.org/x/crypto/ssh, one connection per host for the whole run), or a
// Proxmox guest through `pct exec` / `qm guest exec` on its node, with the same remote guard
// the bash version used.
package remote

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// HostConfig is what monitora uses from an ~/.ssh/config entry. Unset fields are empty.
type HostConfig struct {
	Alias                 string
	HostName              string
	Port                  int
	User                  string
	IdentityFiles         []string
	ProxyJump             string
	HostKeyAlias          string
	StrictHostKeyChecking string
	AddressFamily         string
}

// SSHConfig is a parsed ssh_config: blocks in file order, first value wins (as in OpenSSH).
type SSHConfig struct {
	blocks []block
}

type block struct {
	patterns []string
	opts     [][2]string // lowercased key, value
}

// supported lists the keywords monitora honours; everything else is ignored, except the ones in
// refused, which would change how a connection is made and are rejected instead of being
// silently dropped.
var supported = map[string]bool{
	"hostname": true, "port": true, "user": true, "identityfile": true, "proxyjump": true,
	"hostkeyalias": true, "stricthostkeychecking": true, "addressfamily": true,
}

var refused = map[string]bool{"proxycommand": true, "match": true}

// ParseSSHConfig reads an ssh_config file. A missing file is an empty config.
func ParseSSHConfig(file string) (*SSHConfig, error) {
	c := &SSHConfig{}
	f, err := os.Open(file) // #nosec G304 -- the operator's own ssh config
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// lines before the first Host apply to every host
	cur := block{patterns: []string{"*"}}
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val := splitOption(line)
		key = strings.ToLower(key)
		switch {
		case key == "host":
			c.blocks = append(c.blocks, cur)
			cur = block{patterns: strings.Fields(val)}
		case refused[key]:
			return nil, fmt.Errorf("%s:%d: %s is not supported by monitora", file, n, key)
		case key == "include":
			return nil, fmt.Errorf("%s:%d: Include is not supported by monitora", file, n)
		case supported[key]:
			cur.opts = append(cur.opts, [2]string{key, unquote(val)})
		}
	}
	c.blocks = append(c.blocks, cur)
	return c, sc.Err()
}

func splitOption(line string) (string, string) {
	i := strings.IndexAny(line, " \t=")
	if i < 0 {
		return line, ""
	}
	k, rest := line[:i], strings.TrimLeft(line[i:], " \t")
	rest = strings.TrimPrefix(rest, "=")
	return k, strings.TrimSpace(rest)
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func (b block) matches(alias string) bool {
	ok := false
	for _, p := range b.patterns {
		neg := strings.HasPrefix(p, "!")
		p = strings.TrimPrefix(p, "!")
		m, _ := path.Match(p, alias)
		if m && neg {
			return false
		}
		if m {
			ok = true
		}
	}
	return ok
}

// Lookup resolves an alias the way ssh does for the options monitora supports.
func (c *SSHConfig) Lookup(alias string) HostConfig {
	h := HostConfig{Alias: alias}
	seen := map[string]bool{}
	for _, b := range c.blocks {
		if !b.matches(alias) {
			continue
		}
		for _, o := range b.opts {
			k, v := o[0], o[1]
			if k == "identityfile" { // the only keyword that accumulates
				h.IdentityFiles = append(h.IdentityFiles, expandHome(v))
				continue
			}
			if seen[k] {
				continue
			}
			seen[k] = true
			switch k {
			case "hostname":
				h.HostName = strings.ReplaceAll(v, "%h", alias)
			case "port":
				h.Port, _ = strconv.Atoi(v)
			case "user":
				h.User = v
			case "proxyjump":
				h.ProxyJump = v
			case "hostkeyalias":
				h.HostKeyAlias = v
			case "stricthostkeychecking":
				h.StrictHostKeyChecking = strings.ToLower(v)
			case "addressfamily":
				h.AddressFamily = strings.ToLower(v)
			}
		}
	}
	if h.HostName == "" {
		h.HostName = alias
	}
	if h.Port == 0 {
		h.Port = 22
	}
	return h
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
