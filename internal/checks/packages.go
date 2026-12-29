package checks

import (
	"context"
	"strconv"
	"strings"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
)

// Packages: the Debian or Ubuntu packages waiting for an update, from the lists the host has
// already downloaded (nothing is fetched or installed). Three subjects: `lists` (are they
// recent?), `security` (is a security fix waiting?) and `upgrades`, which never alerts: its
// message begins with how many packages wait. A host without apt reports nothing.
//
// Old lists know of no update, so they never make `security` OK: the key stays as it was.
type Packages struct{}

func (Packages) Name() string { return "packages" }

// --with-new-pkgs counts what a plain `upgrade` holds back: a new kernel is a new package.
// The lists' age is the newest of what `apt-get update` touches, whoever ran it.
const packagesCmd = `command -v apt-get >/dev/null 2>&1 || { echo noapt; exit 0; }
export LC_ALL=C
new=0
for f in /var/lib/apt/lists /var/lib/apt/lists/partial /var/lib/apt/periodic/update-stamp /var/lib/apt/periodic/update-success-stamp; do
  t=$(stat -c %Y "$f" 2>/dev/null) && [ "$t" -gt "$new" ] && new=$t
done
echo "age $(( $(date +%s) - new ))"
apt-get -s -o Debug::NoLocking=1 --with-new-pkgs upgrade 2>/dev/null || exit 1
echo done`

const day = 86400

func init() {
	Register(Info{Check: Packages{}, Order: 50,
		What: [2]string{
			"Debian and Ubuntu packages waiting for an update, from the lists the host already has (apt-get -s upgrade); nothing is fetched or installed.",
			"Pacotes Debian e Ubuntu com atualização à espera, pelas listas que o host já tem (apt-get -s upgrade); nada é baixado nem instalado.",
		},
		Alert: [2]string{
			"When a security fix waits for {PACKAGES_SECURITY_DAYS} days, or the lists are older than {PACKAGES_LISTS_DAYS} days (0 turns either off). Other updates never alert.",
			"Quando uma correção de segurança espera há {PACKAGES_SECURITY_DAYS} dias, ou as listas têm mais de {PACKAGES_LISTS_DAYS} dias (0 desliga cada um). As outras atualizações nunca alertam.",
		},
		Thresholds: []string{"PACKAGES_SECURITY_DAYS", "PACKAGES_LISTS_DAYS"},
		Declare: []config.Threshold{
			{Var: "PACKAGES_SECURITY_DAYS", Key: "packages_security_days", Default: "3", Kind: config.Count},
			{Var: "PACKAGES_LISTS_DAYS", Key: "packages_lists_days", Default: "7", Kind: config.Count},
		},
		Texts: map[string][2]string{
			"packages.upgrades":     {"%d to update, %d security", "%d para atualizar, %d de segurança"},
			"packages.security.ok":  {"no security fix waiting", "nenhuma correção de segurança à espera"},
			"packages.security.bad": {"security fixes waiting: %d", "correções de segurança à espera: %d"},
			"packages.lists.ok":     {"age of the package lists, in days: %d", "idade das listas de pacotes, em dias: %d"},
			"packages.lists.bad":    {"age of the package lists, in days: %d (limit %d); updates may be missing", "idade das listas de pacotes, em dias: %d (limite %d); pode faltar atualização"},
			"warn.packages":         {"warn: apt-get -s failed on %s", "aviso: apt-get -s falhou em %s"},
		},
	})
}

// AptState is what packagesCmd says about a host.
type AptState struct {
	Age                int64    // seconds since the lists were refreshed
	Names              []string // the packages waiting, security first
	Upgrades, Security int
}

// ParseApt reads packagesCmd's output: "age N", apt's simulation, "done". apt is false on a
// host without it; ok is false when the output is not whole.
func ParseApt(out string) (s AptState, apt, ok bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if lines[0] == "noapt" {
		return s, false, true
	}
	v, found := strings.CutPrefix(lines[0], "age ")
	age, err := strconv.ParseInt(v, 10, 64)
	if !found || err != nil || lines[len(lines)-1] != "done" {
		return s, true, false
	}
	s.Age = max(age, 0) // a clock that went back
	var others []string
	for _, l := range lines {
		// Inst openssl [3.5.1-1] (3.5.1-1+deb13u1 Debian-Security:13/stable-security [amd64])
		f := strings.Fields(l)
		if len(f) < 3 || f[0] != "Inst" {
			continue
		}
		s.Upgrades++
		_, from, _ := strings.Cut(l, "(")
		if strings.Contains(strings.ToLower(from), "security") {
			s.Security++
			s.Names = append(s.Names, f[1])
		} else {
			others = append(others, f[1])
		}
	}
	s.Names = append(s.Names, others...)
	return s, true, true
}

// packagesShown is how many names a message carries.
const packagesShown = 10

func shownNames(names []string) string {
	if len(names) <= packagesShown {
		return strings.Join(names, " ")
	}
	return strings.Join(names[:packagesShown], " ") + " +" + strconv.Itoa(len(names)-packagesShown)
}

func (Packages) Run(ctx context.Context, h *Host) {
	secDays, listDays := int64(h.Tun.Int("PACKAGES_SECURITY_DAYS")), int64(h.Tun.Int("PACKAGES_LISTS_DAYS"))
	if h.Skip || secDays == 0 && listDays == 0 {
		return
	}
	r := h.T.Run(ctx, packagesCmd)
	s, apt, ok := ParseApt(r.Out)
	if r.RC != 0 || !ok {
		h.Warn("packages", "%s", h.Lang.T("warn.packages", h.Label))
		return
	}
	if !apt {
		return
	}
	old := listDays > 0 && s.Age > listDays*day
	if listDays > 0 {
		o := Obs{Check: "packages", Subject: "lists", Msg: h.Lang.T("packages.lists.ok", s.Age/day)}
		if old {
			o.Bad, o.Msg = true, h.Lang.T("packages.lists.bad", s.Age/day, listDays)
		}
		h.Report(o)
	}
	h.Report(Obs{Check: "packages", Subject: "upgrades",
		Msg: h.Lang.T("packages.upgrades", s.Upgrades, s.Security), Detail: shownNames(s.Names)})
	switch {
	case secDays == 0:
	case s.Security > 0:
		h.Report(Obs{Check: "packages", Subject: "security", Bad: true, MinDur: secDays * day,
			Msg: h.Lang.T("packages.security.bad", s.Security), Detail: shownNames(s.Names[:s.Security])})
	case old:
		h.Unmeasured = append(h.Unmeasured, "packages") // old lists cannot say there is none
	default:
		h.Report(Obs{Check: "packages", Subject: "security", Msg: h.Lang.T("packages.security.ok")})
	}
}
