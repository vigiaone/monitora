package checks

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/i18n"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/inventory"
	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
)

// fake answers commands by substring.
type fake struct {
	kind string
	out  map[string]remote.Result
	ran  []string
}

func (f *fake) Kind() string { return f.kind }
func (f *fake) Run(_ context.Context, cmd string) remote.Result {
	f.ran = append(f.ran, cmd)
	for k, v := range f.out {
		if strings.Contains(cmd, k) {
			return v
		}
	}
	return remote.Result{RC: 1}
}

func tun(t *testing.T) config.Tunables {
	t.Helper()
	tu, err := config.ParseTunables(map[string]string{"DISK_PCT": "85", "DISK_INODE_PCT": "85", "MEM_PCT": "90",
		"MEM_MIN_DURATION": "900", "LOAD_FACTOR": "1.0", "REACH_MIN_DURATION": "0", "RENOTIFY": "21600"})
	if err != nil {
		t.Fatal(err)
	}
	return tu
}

func host(t *testing.T, f *fake) *Host {
	return &Host{Host: inventory.Host{Alias: "web", Label: "web-1"}, T: f, Tun: tun(t), Lang: "pt", SSHTimeout: 10, Log: func(string, ...any) {}}
}

const dfOut = `Filesystem     Type     1024-blocks      Used Available Capacity Mounted on
udev           devtmpfs     4000000         0   4000000       0% /dev
/dev/sda1      ext4        41152736  36000000   3054336      93% /
tmpfs          tmpfs         800000      1000    799000       1% /run
/dev/sdb1      xfs        104857600  10485760  94371840      10% /mnt/my disk
overlay        overlay     41152736  36000000   3054336      93% /var/lib/docker/overlay2/x/merged
nfs:/x         nfs4             -          -          -        - /mnt/nfs
==INODES==
Filesystem     Type      Inodes   IUsed    IFree IUse% Mounted on
/dev/sda1      ext4     2621440 2500000   121440   96% /
/dev/sdb1      xfs     52428800     100 52428700    1% /mnt/my disk
`

func TestParseDF(t *testing.T) {
	b, in := ParseDF(dfOut)
	if len(b) != 2 || b[0].Mount != "/" || b[1].Mount != "/mnt/my disk" || b[0].Avail != "3054336" {
		t.Fatalf("bytes = %+v", b)
	}
	if len(in) != 2 || in[0].Cap != "96%" || in[1].Avail != "52428700" {
		t.Fatalf("inodes = %+v", in)
	}
}

func TestDiskMessages(t *testing.T) {
	f := &fake{kind: "ssh", out: map[string]remote.Result{"df -P": {Out: dfOut}}}
	h := host(t, f)
	Disk{}.Run(context.Background(), h)
	var got []string
	for _, o := range h.Obs {
		got = append(got, Line(h.Label, o, true))
	}
	want := []string{
		"web-1 [disk//] 93% usado (limite 85%) — livre 2.9GiB",
		"web-1 [disk//mnt/my disk] 10% usado",
		"web-1 [inode//] inode 96% usado (limite 85%) — livre 121440",
		"web-1 [inode//mnt/my disk] inode 1% usado",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
	// df failing: a warning, nothing reported, both checks kept alive
	f.out = map[string]remote.Result{"df -P": {RC: 1}}
	h = host(t, f)
	Disk{}.Run(context.Background(), h)
	if len(h.Obs) != 0 || strings.Join(h.Unmeasured, ",") != "disk,inode" {
		t.Errorf("df failure: obs=%v unmeasured=%v", h.Obs, h.Unmeasured)
	}
}

func TestMemAndLoad(t *testing.T) {
	cases := []struct {
		out  string
		want string
		ok   bool
	}{
		{"8000000 400000\n", "web-1 [mem/ram] 95% usada (limite 90% por 900s) — 0.4GiB livre", true},
		{"8000000 4000000\n", "web-1 [mem/ram] 50% usada", true},
		{" \n", "", false},
		{"abc 1\n", "", false},
		{"8000000\n", "web-1 [mem/ram] 100% usada (limite 90% por 900s) — 0.0GiB livre", true},
	}
	for _, c := range cases {
		h := host(t, &fake{kind: "ssh", out: map[string]remote.Result{"meminfo": {Out: c.out}}})
		Mem{}.Run(context.Background(), h)
		if !c.ok {
			if len(h.Obs) != 0 || len(h.Unmeasured) != 1 {
				t.Errorf("%q: want a warning, got %v", c.out, h.Obs)
			}
			continue
		}
		if len(h.Obs) != 1 || Line(h.Label, h.Obs[0], true) != c.want || h.Obs[0].MinDur != 900 {
			t.Errorf("%q: got %+v", c.out, h.Obs)
		}
	}
	for out, want := range map[string]string{
		"4.52\n4\n": "web-1 [load/load15] load15 4.52 > 4 cpus",
		"3.99\n4\n": "web-1 [load/load15] load15 3.99 (4 cpus)",
		"4.00\n4\n": "web-1 [load/load15] load15 4.00 (4 cpus)",
	} {
		h := host(t, &fake{kind: "ssh", out: map[string]remote.Result{"loadavg": {Out: out}}})
		Load{}.Run(context.Background(), h)
		if len(h.Obs) != 1 || Line(h.Label, h.Obs[0], true) != want {
			t.Errorf("%q: got %+v", out, h.Obs)
		}
	}
	if _, _, ok := ParseLoad("0.5\n"); ok {
		t.Error("missing nproc must not parse")
	}
	// the factor comes from the profile
	h := host(t, &fake{kind: "ssh", out: map[string]remote.Result{"loadavg": {Out: "30\n1\n"}}})
	h.Tun.LoadFactor = 40
	Load{}.Run(context.Background(), h)
	if h.Obs[0].Bad {
		t.Error("LOAD_FACTOR=40 should accept load 30 on 1 cpu")
	}
}

func TestReach(t *testing.T) {
	for rc, want := range map[int]string{
		0:   "OK ssh ok",
		255: "BAD SSH não respondeu (10s)",
		75:  "BAD /etc/pve do nó travado (pmxcfs) — guest não testado",
	} {
		h := host(t, &fake{kind: "lxc", out: map[string]remote.Result{"true": {RC: rc}}})
		Reach{}.Run(context.Background(), h)
		st := "OK"
		if h.Obs[0].Bad {
			st = "BAD"
		}
		if got := st + " " + h.Obs[0].Msg; got != want || h.Skip != (rc != 0) {
			t.Errorf("rc %d: got %q skip=%v", rc, got, h.Skip)
		}
	}
	h := host(t, &fake{kind: "local"})
	Reach{}.Run(context.Background(), h)
	if h.Obs[0].Msg != "local" || h.Obs[0].Bad {
		t.Errorf("local reach: %+v", h.Obs)
	}
	// skipped hosts get nothing else
	h.Skip = true
	Disk{}.Run(context.Background(), h)
	if len(h.Obs) != 1 {
		t.Error("disk ran on a skipped host")
	}
}

// specsFromTOML reads fixtures written in the old checks.toml form (tests only: since 3.0 the
// checks live in monitora.yaml, whose unknown keys confkit refuses).
func specsFromTOML(body string) ([]Check, error) {
	var raw struct {
		Check []map[string]any `toml:"check"`
	}
	if _, err := toml.Decode(body, &raw); err != nil {
		return nil, err
	}
	y, err := yaml.Marshal(raw.Check)
	if err != nil {
		return nil, err
	}
	var specs []Spec
	dec := yaml.NewDecoder(bytes.NewReader(y))
	dec.KnownFields(true)
	if err := dec.Decode(&specs); err != nil {
		return nil, err
	}
	return FromSpecs("checks", specs)
}

func loadSpecs(t *testing.T, toml string) []Check {
	t.Helper()
	cs, err := specsFromTOML(toml)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestDeclaredChecks(t *testing.T) {
	cs := loadSpecs(t, `
[[check]]
name = "svc"
type = "unit"
hosts = ["web-1"]
units = ["ollama", "app"]

[[check]]
name = "svc"
type = "port"
hosts = ["web"]
port = 6697
label = "ircd TLS"

[[check]]
name = "dns"
type = "dig"
hosts = ["*"]
port = 5335
query = "isc.org"
min_duration = "20m"
ok = "unbound (5335) resolvendo com DNSSEC"
bad = "unbound (5335) NAO resolve/valida: {out}"

[[check]]
name = "svc"
type = "cert"
hosts = ["web-1"]
file = "/etc/ircd/tls/fullchain.pem"
bad = "cert vence em {days} dias (renove)"

[[check]]
name = "other"
type = "unit"
hosts = ["db-1"]
units = ["x"]
`)
	f := &fake{kind: "ssh", out: map[string]remote.Result{
		"is-active ollama": {Out: "active\n"},
		"is-active app":    {Out: "failed\n"},
		"ss -ltn":          {Out: "0.0.0.0:22\n[::]:6697\n"},
		"dig ":             {Out: ";; ->>HEADER<<- opcode: QUERY, status: SERVFAIL, id: 1 ;; flags: qr rd ra; QUERY: 1 "},
		"openssl":          {Out: "9\n"},
	}}
	h := host(t, f)
	for _, c := range cs {
		c.Run(context.Background(), h)
	}
	var got []string
	for _, o := range h.Obs {
		st := "OK "
		if o.Bad {
			st = "BAD"
		}
		got = append(got, st+" "+Line(h.Label, o, true))
	}
	want := []string{
		"OK  web-1 [svc/unit_ollama] ollama.service ativo",
		"BAD web-1 [svc/unit_app] app.service failed",
		"OK  web-1 [svc/port_6697] ircd TLS (6697) escutando",
		"BAD web-1 [dns/resolve] unbound (5335) NAO resolve/valida: ;; ->>HEADER<<- opcode: QUERY, status: SERVFAIL, id: 1 ;; flags: qr rd ra; QUERY: 1 ",
		"BAD web-1 [svc/cert] cert vence em 9 dias (renove)",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
	if h.Obs[3].MinDur != 1200 {
		t.Errorf("min_duration = %d", h.Obs[3].MinDur)
	}
	for _, cmd := range f.ran {
		if strings.Contains(cmd, "dig ") && cmd != `dig +time=3 +tries=2 +dnssec @127.0.0.1 -p 5335 isc.org A 2>&1 | grep -E "status:|flags:" | head -2 | tr "\n" " "` {
			t.Errorf("dig command = %s", cmd)
		}
	}
}

func TestDigOK(t *testing.T) {
	if !DigOK(";; ->>HEADER<<- opcode: QUERY, status: NOERROR, id: 5 ;; flags: qr rd ra ad; QUERY: 1, ANSWER: 2 ") {
		t.Error("NOERROR + ad should pass")
	}
	if DigOK(";; ->>HEADER<<- opcode: QUERY, status: NOERROR, id: 5 ;; flags: qr rd ra; QUERY: 1, ADDITIONAL: 1 ") {
		t.Error("no ad flag should fail")
	}
}

func TestSpecValidation(t *testing.T) {
	for _, bad := range []string{
		`[[check]]
name = "x"
type = "unit"
hosts = ["a"]
units = ["x; rm -rf /"]`,
		`[[check]]
name = "x"
type = "nope"
hosts = ["a"]`,
		`[[check]]
name = "x"
type = "port"
port = 22`,
		`[[check]]
name = "x"
type = "cert"
hosts = ["a"]
file = "/etc/x pem"`,
		`[[check]]
name = "x"
type = "unit"
hosts = ["a"]
units = ["--now"]`, // a leading - would read as an option
		`[[check]]
name = "x"
type = "cert"
hosts = ["a"]
file = "/etc/../root/key.pem"`,
		`[[check]]
name = "x"
type = "unit"
hosts = ["a"]
units = ["a"]
typo = 1`,
	} {
		if _, err := specsFromTOML(bad); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestSqueeze(t *testing.T) {
	if got := Squeeze("{\n  \"a\":\t1 }\n\n"); got != `{ "a": 1 }` {
		t.Errorf("got %q", got)
	}
}

var _ = i18n.Lang("pt")

func hostLocal() inventory.Host { return inventory.Host{Alias: "local", Label: "status"} }
