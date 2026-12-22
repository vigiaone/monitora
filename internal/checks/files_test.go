package checks

import (
	"context"
	"testing"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
)

func TestParseFileNr(t *testing.T) {
	for _, c := range []struct {
		out             string
		used, max       int64
		container, okay bool
	}{
		{"8160\t0\t9223372036854775807\n", 8160, 9223372036854775807, false, true},
		{"900 100 1000\n", 800, 1000, false, true},
		{"900 0 1000\nlxc\n", 900, 1000, true, true},
		{"900 0 1000\n\n", 900, 1000, false, true},
		{"", 0, 0, false, false},
		{"900 0\n", 0, 0, false, false},
		{"900 0 0\n", 0, 0, false, false},       // no limit: nothing to measure against
		{"900 1000 1000\n", 0, 0, false, false}, // more unused than allocated
		{"-1 0 1000\n", 0, 0, false, false},
		{"9e2 0 1000\n", 0, 0, false, false},
	} {
		u, m, ct, ok := ParseFileNr(c.out)
		if u != c.used || m != c.max || ct != c.container || ok != c.okay {
			t.Errorf("%q: %d %d %v %v", c.out, u, m, ct, ok)
		}
	}
}

func TestFiles(t *testing.T) {
	run := func(kind, out string, rc int, limit string) *Host {
		f := &fake{kind: kind, out: map[string]remote.Result{"file-nr": {Out: out, RC: rc}}}
		h := host(t, f)
		h.Tun.Raw["FILES_PCT"] = limit
		Files{}.Run(context.Background(), h)
		return h
	}
	h := run("ssh", "850 0 1000\n", 0, "80")
	if len(h.Obs) != 1 || !h.Obs[0].Bad || h.Obs[0].Check != "files" || h.Obs[0].Subject != "file-nr" ||
		h.Obs[0].Msg != "85% do limite de arquivos abertos (limite 80%)" || h.Obs[0].Detail != "850 de 1000 abertos" {
		t.Fatalf("bad: %+v", h.Obs)
	}
	if h := run("ssh", "100 0 1000\n", 0, "80"); len(h.Obs) != 1 || h.Obs[0].Bad || h.Obs[0].Msg != "10% do limite de arquivos abertos" {
		t.Fatalf("ok: %+v", h.Obs)
	}
	if h := run("ssh", "999 0 1000\n", 0, "0"); len(h.Obs) != 0 {
		t.Fatalf("FILES_PCT=0 is off: %+v", h.Obs)
	}
	if h := run("lxc", "999 0 1000\n", 0, "80"); len(h.Obs) != 0 {
		t.Fatalf("an lxc: guest sees its host's counter: %+v", h.Obs)
	}
	if h := run("ssh", "999 0 1000\nlxc\n", 0, "80"); len(h.Obs) != 0 {
		t.Fatalf("a container over ssh is skipped: %+v", h.Obs)
	}
	if h := run("ssh", "", 1, "80"); len(h.Obs) != 0 || len(h.Unmeasured) != 1 || h.Unmeasured[0] != "files" {
		t.Fatalf("a failed read warns and keeps the key: %+v %v", h.Obs, h.Unmeasured)
	}
	f := &fake{kind: "ssh"}
	h = host(t, f)
	h.Skip = true
	Files{}.Run(context.Background(), h)
	if len(f.ran) != 0 || len(h.Obs) != 0 {
		t.Fatal("an unreachable host is skipped")
	}
}
