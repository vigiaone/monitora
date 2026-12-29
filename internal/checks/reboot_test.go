package checks

import (
	"context"
	"testing"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
)

func TestReboot(t *testing.T) {
	run := func(kind, out string, rc int, days string) *Host {
		h := host(t, &fake{kind: kind, out: map[string]remote.Result{"uname": {Out: out, RC: rc}}})
		h.Tun.Raw["REBOOT_DAYS"] = days
		Reboot{}.Run(context.Background(), h)
		return h
	}
	for _, c := range []struct {
		out, msg string
		bad      bool
	}{
		{"running 7.3.11\nnewest 7.3.11\n", "sem reinício pendente, kernel 7.3.11", false},
		{"running 7.3.9\nnewest 7.3.11\n", "reinício pendente: kernel 7.3.11 instalado, 7.3.9 em uso", true},
		{"running 7.3.9\nrequired\nnewest 7.3.11\n", "reinício pendente: kernel 7.3.11 instalado, 7.3.9 em uso", true},
		{"running 7.3.11\nrequired\nnewest 7.3.11\n", "reinício pendente: o sistema pede, kernel 7.3.11", true},
	} {
		h := run("vm", c.out, 0, "7")
		if len(h.Obs) != 1 || h.Obs[0].Bad != c.bad || h.Obs[0].Msg != c.msg || h.Obs[0].MinDur != 7*day {
			t.Errorf("%q: %+v", c.out, h.Obs)
		}
	}
	pending := "running 7.3.9\nnewest 7.3.11\n"
	if h := run("lxc", pending, 0, "7"); len(h.Obs) != 0 {
		t.Fatalf("an lxc: guest runs its host's kernel: %+v", h.Obs)
	}
	if h := run("ssh", "container\n"+pending, 0, "7"); len(h.Obs) != 0 {
		t.Fatalf("a container over ssh is skipped: %+v", h.Obs)
	}
	if h := run("ssh", pending, 0, "0"); len(h.Obs) != 0 {
		t.Fatalf("REBOOT_DAYS=0 is off: %+v", h.Obs)
	}
	for _, out := range []string{"", "running 7.3.9\n"} {
		if h := run("ssh", out, 1, "7"); len(h.Obs) != 0 || len(h.Unmeasured) != 1 {
			t.Fatalf("a failed read warns: %+v %v", h.Obs, h.Unmeasured)
		}
	}
	f := &fake{kind: "ssh"}
	h := host(t, f)
	h.Skip = true
	Reboot{}.Run(context.Background(), h)
	if len(f.ran) != 0 {
		t.Fatal("an unreachable host is skipped")
	}
}
