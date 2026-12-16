package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestChangelogHasVersion: every VERSION needs its "## X.Y.Z" entry in CHANGELOG.md.
func TestChangelogHasVersion(t *testing.T) {
	v := strings.TrimSpace(versionFile)
	b, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^## \[?v?` + regexp.QuoteMeta(v) + `([^0-9A-Za-z.]|$)`).Match(b) {
		t.Errorf("CHANGELOG.md has no '## %s' entry", v)
	}
}

func cli(t *testing.T, dir string, args ...string) (string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	t.Setenv("VIGIA_LANG", "pt")
	code := run(append(args[:1:1], append([]string{"--dir", dir}, args[1:]...)...), &out, &errb)
	return out.String() + errb.String(), code
}

// TestAckCommands follows watch.sh ack/unack/acks.
func TestAckCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if out, code := cli(t, dir, "acks"); code != 0 || out != "(nenhum ack ativo)\n" {
		t.Fatalf("empty acks: %q %d", out, code)
	}
	if out, code := cli(t, dir, "ack", "web-1", "disk", "/opt"); code != 0 || out != "ack: web-1 disk /opt  modo=mute\n" {
		t.Errorf("ack: %q", out)
	}
	if out, _ := cli(t, dir, "ack", "web-1", "load", "load15", "daily", "2h"); !strings.HasPrefix(out, "ack: web-1 load load15  modo=daily  até ") {
		t.Errorf("ack daily: %q", out)
	}
	if out, code := cli(t, dir, "ack", "web-1", "load", "load15", "often"); code != 2 || !strings.Contains(out, "modo inválido: often") {
		t.Errorf("bad mode: %q %d", out, code)
	}
	out, _ := cli(t, dir, "acks")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || lines[0] != "web-1            disk   /opt               modo=mute     sem expiração" ||
		!strings.HasPrefix(lines[1], "web-1            load   load15             modo=86400    até ") {
		t.Errorf("acks:\n%s", out)
	}
	if out, _ := cli(t, dir, "unack", "web-1", "disk", "/opt"); out != "ack removido: web-1 disk /opt\n" {
		t.Errorf("unack: %q", out)
	}
	if out, _ := cli(t, dir, "unack", "web-1", "disk", "/opt"); out != "sem ack pra: web-1 disk /opt\n" {
		t.Errorf("unack again: %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); err != nil {
		t.Error("state.db not created")
	}
}

// TestRunLocal sweeps a "local" inventory with a dry run and a report (Linux only: the
// checks read /proc).
func TestRunLocal(t *testing.T) {
	if _, err := os.Stat("/proc/meminfo"); err != nil {
		t.Skip("needs Linux /proc")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	_ = os.WriteFile(filepath.Join(dir, "hosts.list"), []byte("local runner\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "watch.env"), []byte("VIGIA_LOG=-\n"), 0o600)
	if out, code := cli(t, dir, "run", "--dry-run", "--claude-fmt"); code != 0 || !strings.Contains(out, "STATE|runner|reach|ssh|OK") || !strings.Contains(out, "SUMMARY|hosts=1|checks=4|") {
		t.Errorf("run: %d\n%s", code, out)
	}
	if out, code := cli(t, dir, "report"); code != 0 || !strings.Contains(out, "runner  reach") {
		t.Errorf("report: %d\n%s", code, out)
	}
}
