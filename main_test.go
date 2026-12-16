package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"gitlab.gutocarvalho.net/open/gcn/vigia/internal/state"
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
	// a directory without hosts.list is refused (the ack would land where the timer never looks)
	if out, code := cli(t, dir, "ack", "web-1", "disk", "/opt"); code != 2 || !strings.Contains(out, "hosts.list not found") {
		t.Fatalf("ack outside vigia's directory: %q %d", out, code)
	}
	_ = os.WriteFile(filepath.Join(dir, "hosts.list"), []byte("web-1\n"), 0o600)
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

// TestRunSendsEndToEnd: a real `run` with a failing declared check reaches Mastodon and the
// Kuma push (fake listeners; ntfy and Mattermost insist on https and are covered in alert), then the next run is quiet and a third run with the check
// fixed sends the recovery.
func TestRunSendsEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var masto, kuma []string
	healthy := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/api/v1/statuses":
			masto = append(masto, string(b))
			fmt.Fprint(w, `{"id":"1"}`)
		case r.URL.Path == "/push":
			kuma = append(kuma, r.URL.Query().Get("status"))
		case r.URL.Path == "/health":
			if !healthy {
				w.WriteHeader(503)
			}
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	_ = os.WriteFile(filepath.Join(dir, "hosts.list"), []byte("local runner\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "checks.toml"), []byte(`[[check]]
name = "web"
type = "http"
hosts = ["local"]
url = "`+srv.URL+`/health"
status = 200
`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "watch.env"), []byte(`VIGIA_LOG=-
WATCH_LABEL=test-watch
MASTODON_URL=`+srv.URL+`
MASTODON_TOKEN=tok
MASTODON_TARGET=someone
VIGIA_KUMA_PUSH_URL=`+srv.URL+`/push
DISK_PCT=100
DISK_INODE_PCT=100
MEM_PCT=100
LOAD_FACTOR=10000
`), 0o600)
	if out, code := cli(t, dir, "run"); code != 0 {
		t.Fatalf("run 1: %d\n%s", code, out)
	}
	if len(masto) != 1 || !strings.Contains(masto[0], "@someone 🚨 test-watch") || !strings.Contains(masto[0], "🔴 runner [web/http]") {
		t.Errorf("mastodon: %q", masto)
	}
	cli(t, dir, "run") // still bad, inside RENOTIFY: nothing
	healthy = true
	cli(t, dir, "run")
	if len(masto) != 2 || !strings.Contains(masto[1], "✅ (ok) runner [web/http]") {
		t.Errorf("recovery: masto=%q", masto)
	}
	if strings.Join(kuma, ",") != "up,up,up" {
		t.Errorf("kuma pushes: %v", kuma)
	}
	// each run leaves what it did for the API's health
	st, err := state.Open(filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if lr, ok, err := st.GetLastRun(); err != nil || !ok || lr.Status != "ok" || lr.Run != 3 || lr.Hosts != 1 || lr.Checks != 5 || lr.Events != 1 || lr.At == 0 {
		t.Errorf("last run: %+v %v %v", lr, ok, err)
	}
}
