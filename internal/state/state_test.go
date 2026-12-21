package state

import (
	"os"
	"path/filepath"
	"testing"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/testdb"
)

func TestKeyMatchesBashFileNames(t *testing.T) {
	for _, c := range []struct{ label, check, subject, want string }{
		{"app.example", "disk", "/", "app.example___disk_____"},
		{"vault.example.org", "inode", "/var/lib/docker", "vault.example.org___inode____var_lib_docker_"},
		{"app.example", "reach", "ssh", "app.example___reach___ssh_"},
		{"pve-1", "disk", "/mnt/backup", "pve-1___disk____mnt_backup_"},
		{"web", "disk", "/mnt/my disk", "web___disk____mnt_my_disk_"},
	} {
		if got := Key(c.label, c.check, c.subject); got != c.want {
			t.Errorf("Key(%q,%q,%q) = %q, want %q", c.label, c.check, c.subject, got, c.want)
		}
	}
}

func TestStepBasics(t *testing.T) {
	// BAD with no hold alerts at once; a second BAD inside RENOTIFY stays quiet
	o := Step(Entry{}, true, 0, 100, nil, 21600)
	if o.Next != (Entry{Alerting, 100, 100}) || o.Event != EvNew {
		t.Fatalf("first bad: %+v", o)
	}
	o = Step(o.Next, true, 0, 200, nil, 21600)
	if o.Event != EvNone {
		t.Errorf("second bad: %+v", o)
	}
	// PENDING that clears is silent and keeps the ack
	o = Step(Entry{Pending, 100, 0}, false, 900, 200, &Ack{Renotify: Mute}, 21600)
	if o.Event != EvNone || o.ClearAck || o.Next.State != OK {
		t.Errorf("pending reset: %+v", o)
	}
	// recovery under mute: no message, ack cleared
	o = Step(Entry{Alerting, 100, 100}, false, 0, 200, &Ack{Renotify: Mute}, 21600)
	if o.Event != EvNone || !o.ClearAck {
		t.Errorf("muted recovery: %+v", o)
	}
}

func openTemp(t *testing.T, ro bool) (*Store, string) {
	t.Helper()
	p := testdb.Target(t, t.TempDir())
	s, err := Open(p, false)
	if err != nil {
		t.Fatal(err)
	}
	if ro {
		s.Close()
		if s, err = Open(p, true); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { s.Close() })
	return s, p
}

func TestAckExpiry(t *testing.T) {
	s, p := openTemp(t, false)
	if err := s.PutAck(Ack{Key: "k", Renotify: Mute, Until: 1000, Label: "a", Check: "disk", Subject: "/", Created: "x"}); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.ActiveAck("k", 999); a == nil {
		t.Fatal("ack should be active before its expiry")
	}
	if a, _ := s.ActiveAck("k", 1000); a == nil {
		t.Fatal("expiry is 'now > until'")
	}
	// report mode (read-only) sees it expired but does not delete it
	ro, err := Open(p, true)
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := ro.ActiveAck("k", 2000); a != nil {
		t.Error("expired ack active")
	}
	ro.Close()
	if a, _ := s.Ack("k"); a == nil {
		t.Error("read-only store deleted the ack")
	}
	// a run deletes it
	_, _ = s.ActiveAck("k", 2000)
	if a, _ := s.Ack("k"); a != nil {
		t.Error("run did not delete the expired ack")
	}
}

// A read-only store before any run: a missing SQLite file, or a PostgreSQL database without
// the tables yet. Both read as empty and nothing is created.
func TestReadOnlyMissingFile(t *testing.T) {
	target := filepath.Join(t.TempDir(), "none.db")
	if testdb.Postgres() {
		target = testdb.Target(t, "")
	}
	s, err := Open(target, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if l, err := s.Acks(); err != nil || len(l) != 0 {
		t.Errorf("acks = %v %v", l, err)
	}
	if r, err := s.Rows(); err != nil || len(r) != 0 {
		t.Errorf("rows = %v %v", r, err)
	}
	if e, err := s.Get("k"); err != nil || e.State != "" {
		t.Errorf("get = %v %v", e, err)
	}
	if a, err := s.Ack("k"); err != nil || a != nil {
		t.Errorf("ack = %v %v", a, err)
	}
	if _, ok, err := s.GetLastRun(); err != nil || ok {
		t.Errorf("last run = %v %v", ok, err)
	}
	if n, err := s.CurrentRun(); err != nil || n != 0 {
		t.Errorf("current run = %v %v", n, err)
	}
}

func TestImport(t *testing.T) {
	dir := t.TempDir()
	sd, ad := filepath.Join(dir, "state"), filepath.Join(dir, "acks")
	_ = os.MkdirAll(filepath.Join(sd, ".orphans-20260926"), 0o700)
	_ = os.MkdirAll(ad, 0o700)
	_ = os.WriteFile(filepath.Join(sd, "app.example___disk_____"), []byte("ALERTING|100|200\n"), 0o600)
	_ = os.WriteFile(filepath.Join(sd, "app.example___mem___ram_"), []byte("PENDING|300|0\n"), 0o600)
	_ = os.WriteFile(filepath.Join(sd, "junk"), []byte("garbage\n"), 0o600)
	_ = os.WriteFile(filepath.Join(sd, ".orphans-20260926", "x"), []byte("OK|0|0\n"), 0o600)
	_ = os.WriteFile(filepath.Join(ad, "pve-1___disk____mnt_backup_"), []byte("mute|0|pve-1|disk|/mnt/backup|2026-12-15 16:29:45\n"), 0o600)
	s, _ := openTemp(t, false)
	res, err := s.Import(sd, ad, 7)
	if err != nil {
		t.Fatal(err)
	}
	if res != (ImportResult{States: 2, Acks: 1, Skipped: 1}) {
		t.Errorf("import = %+v", res)
	}
	if e, _ := s.Get(Key("app.example", "disk", "/")); e != (Entry{Alerting, 100, 200}) {
		t.Errorf("state = %+v", e)
	}
	a, _ := s.Ack(Key("pve-1", "disk", "/mnt/backup"))
	if a == nil || a.Renotify != Mute || a.Subject != "/mnt/backup" || a.Created != "2026-12-15 16:29:45" {
		t.Errorf("ack = %+v", a)
	}
	// imported rows have no label yet: Touch finds them by key prefix
	if err := s.Touch("app.example", "", 50); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.GC(60, 20); n != 0 {
		t.Errorf("touched rows were collected (%d)", n)
	}
	if n, _ := s.GC(100, 20); n != 2 {
		t.Errorf("GC removed %d, want 2", n)
	}
}
