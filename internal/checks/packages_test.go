package checks

import (
	"context"
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
)

const aptOut = `age 7200
Reading package lists...
The following NEW packages will be installed:
  linux-image-7.3.12
Inst openssl [3.5.1-1] (3.5.1-1+deb13u1 Debian-Security:13/stable-security [amd64])
Inst linux-image-7.3.12 (7.3.12-1 Example:stable [amd64])
Inst libsecurity-tools [1.0] (1.1 Debian:13.3/stable [all])
Conf openssl (3.5.1-1+deb13u1 Debian-Security:13/stable-security [amd64])
done
`

func TestParseApt(t *testing.T) {
	s, apt, ok := ParseApt(aptOut)
	if !apt || !ok || s.Age != 7200 || s.Upgrades != 3 || s.Security != 1 || strings.Join(s.Names, " ") != "openssl linux-image-7.3.12 libsecurity-tools" {
		t.Fatalf("%+v %v %v", s, apt, ok)
	}
	if _, apt, ok := ParseApt("noapt\n"); apt || !ok {
		t.Fatal("a host without apt")
	}
	if s, _, ok := ParseApt("age -5\ndone\n"); !ok || s.Age != 0 {
		t.Fatal("a clock that went back")
	}
	for _, bad := range []string{"", "done", "age x\ndone", "age 10\nInst a [1] (2 b)", "age 10"} {
		if _, _, ok := ParseApt(bad); ok {
			t.Errorf("%q: accepted", bad)
		}
	}
	if got := shownNames(strings.Fields("a b c d e f g h i j k l")); got != "a b c d e f g h i j +2" {
		t.Fatal(got)
	}
}

func TestPackages(t *testing.T) {
	run := func(out string, rc int, sec, lists string) *Host {
		h := host(t, &fake{kind: "lxc", out: map[string]remote.Result{"apt-get": {Out: out, RC: rc}}})
		h.Tun.Raw["PACKAGES_SECURITY_DAYS"], h.Tun.Raw["PACKAGES_LISTS_DAYS"] = sec, lists
		Packages{}.Run(context.Background(), h)
		return h
	}
	by := func(h *Host) map[string]Obs {
		m := map[string]Obs{}
		for _, o := range h.Obs {
			m[o.Subject] = o
		}
		return m
	}
	m := by(run(aptOut, 0, "3", "7"))
	if len(m) != 3 || m["lists"].Bad || m["upgrades"].Bad ||
		m["upgrades"].Msg != "3 pacotes para atualizar, 1 deles de segurança" ||
		!m["security"].Bad || m["security"].MinDur != 3*day || m["security"].Detail != "openssl" {
		t.Fatalf("waiting: %+v", m)
	}
	if m := by(run("age 60\ndone\n", 0, "3", "7")); len(m) != 3 || m["security"].Bad || m["lists"].Bad ||
		!strings.HasPrefix(m["upgrades"].Msg, "0 ") {
		t.Fatalf("up to date: %+v", m)
	}
	// 8 days old and nothing waiting: that is not "no security fix"
	h := run("age 691200\ndone\n", 0, "3", "7")
	if m := by(h); !m["lists"].Bad || len(m) != 2 || len(h.Unmeasured) != 1 {
		t.Fatalf("old lists: %+v %v", m, h.Unmeasured)
	}
	if m := by(run(strings.Replace(aptOut, "7200", "691200", 1), 0, "3", "7")); !m["lists"].Bad || !m["security"].Bad {
		t.Fatalf("old lists that know of a fix: %+v", m)
	}
	if m := by(run(aptOut, 0, "0", "7")); len(m) != 2 {
		t.Fatalf("security off: %+v", m)
	}
	if m := by(run("age 691200\ndone\n", 0, "3", "0")); len(m) != 2 || m["security"].Bad {
		t.Fatalf("lists off: %+v", m)
	}
	if h := run(aptOut, 0, "0", "0"); len(h.Obs) != 0 {
		t.Fatalf("both off: %+v", h.Obs)
	}
	if h := run("noapt\n", 0, "3", "7"); len(h.Obs) != 0 || len(h.Unmeasured) != 0 {
		t.Fatalf("no apt: %+v", h.Obs)
	}
	if h := run("age 60\n", 1, "3", "7"); len(h.Obs) != 0 || len(h.Unmeasured) != 1 {
		t.Fatalf("a failed read warns: %+v %v", h.Obs, h.Unmeasured)
	}
	f := &fake{kind: "ssh"}
	h = host(t, f)
	h.Skip = true
	Packages{}.Run(context.Background(), h)
	if len(f.ran) != 0 {
		t.Fatal("an unreachable host is skipped")
	}
}
