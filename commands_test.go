package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/checks"
)

// TestCommands: the list has what every check sends, inside the guests too, and connects nowhere.
func TestCommands(t *testing.T) {
	dir := t.TempDir()
	ssh := filepath.Join(dir, "ssh_config") // not the developer's own
	if err := os.WriteFile(ssh, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeConf(t, dir, "settings:\n  ssh: {config: "+ssh+"}\n"+`
hosts:
  - {alias: local, label: here}
  - {alias: web-1, label: web}
  - {alias: "lxc:pve-1:101", label: ct}
  - {alias: "vm:pve-1:102", label: vm}
checks:
  - {name: svc, type: unit, hosts: [web, vm], units: [nginx, cron]}
  - {name: dns, type: dig, hosts: [web], query: example.org}
  - {name: tls, type: cert, hosts: [web], file: /etc/ssl/x.pem}
  - {name: listen, type: port, hosts: [ct], port: 443}
  - {name: site, type: http, hosts: [web], url: "http://127.0.0.1:1/"}
`, "")
	start := time.Now()
	out, code := cli(t, dir, "commands")
	if code != 0 {
		t.Fatal(out)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s: did something connect?", d)
	}
	n := map[string]int{}
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) != 3 || len(f[1]) != 64 {
			t.Fatalf("bad line %q", l)
		}
		n[f[0]]++
		seen[f[0]+" "+f[1]] = true
	}
	built := len(checks.Builtins())
	// a container has no open files limit nor kernel of its own: two checks less
	if n["web-1"] != built+4 || n["pve-1"] != 2*built-2+3 || len(n) != 2 {
		t.Errorf("got %v with %d built-in checks:\n%s", n, built, out)
	}
	for _, c := range []string{"true", "systemctl is-active cron 2>/dev/null"} {
		if !seen["web-1 "+fmt.Sprintf("%x", sha256.Sum256([]byte(c)))] {
			t.Errorf("%q is not in the list", c)
		}
	}
}

// TestGate: only a command that is in the list, whole, runs.
func TestGate(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum")
	}
	list := filepath.Join(t.TempDir(), "allow")
	good := "echo one\necho 'two  $HOME' | tr a-z A-Z"
	if err := os.WriteFile(list, fmt.Appendf(nil, "%x\n%x\n", sha256.Sum256([]byte(good)), sha256.Sum256([]byte("exit 7"))), 0o600); err != nil {
		t.Fatal(err)
	}
	gate := func(mode, list, cmd string) (string, int) {
		c := exec.Command("sh", "deploy/monitora-gate", mode, list)
		c.Env = append(os.Environ(), "SHELL=/bin/sh", "SSH_ORIGINAL_COMMAND="+cmd)
		b, _ := c.Output()
		return string(b), c.ProcessState.ExitCode()
	}
	if out, rc := gate("enforce", list, good); rc != 0 || out != "one\nTWO  $HOME\n" {
		t.Errorf("a listed command: rc %d, %q", rc, out)
	}
	if _, rc := gate("enforce", list, "exit 7"); rc != 7 {
		t.Errorf("the exit status is the command's: %d", rc)
	}
	for _, c := range []string{"", "id", good + "\n", good + "; id", "echo one", " exit 7", "."} {
		if out, rc := gate("enforce", list, c); rc != 126 || out != "" {
			t.Errorf("%q ran: rc %d, %q", c, rc, out)
		}
	}
	if _, rc := gate("enforce", list+"-none", "exit 7"); rc != 126 {
		t.Errorf("without a list: rc %d", rc)
	}
	if _, rc := gate("typo", list, "exit 3"); rc != 126 {
		t.Errorf("an unknown mode must refuse: rc %d", rc)
	}
	if _, rc := gate("log", list, "exit 3"); rc != 3 {
		t.Errorf("log runs everything: rc %d", rc)
	}
	if _, rc := gate("log", list, ""); rc != 126 {
		t.Errorf("no shell, in log either: rc %d", rc)
	}
}
