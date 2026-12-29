package checks

import (
	"context"
	"strings"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
)

// Reboot: is the host waiting for a restart? Either the distribution asks for one
// (/run/reboot-required) or a newer kernel than the running one is in /boot. A container runs
// its host's kernel: lxc: targets and containers reached over ssh are skipped, as in files.
type Reboot struct{}

func (Reboot) Name() string { return "reboot" }

// sort -V puts 7.3.10 after 7.3.9. The running kernel is in the list too, so an older one left
// in /boot, or an empty /boot, asks for nothing.
const rebootCmd = `run=$(uname -r) || exit 1
echo "running $run"
[ -s /run/systemd/container ] && echo container
[ -e /run/reboot-required ] && echo required
new=$({ echo "$run"; ls /boot 2>/dev/null | sed -n 's/^vmlinuz-\([0-9].*\)$/\1/p' | grep -v '\.old$'; } | sort -V | tail -n 1) || exit 1
echo "newest $new"`

func init() {
	Register(Info{Check: Reboot{}, Order: 60,
		What: [2]string{
			"Is a restart pending: the system asks for it (/run/reboot-required) or a newer kernel than the running one is installed; containers are skipped.",
			"Há reinício pendente: o sistema pede (/run/reboot-required) ou há um kernel instalado mais novo que o em uso; containers ficam de fora.",
		},
		Alert: [2]string{
			"When it has been pending for {REBOOT_DAYS} days (0 turns it off).",
			"Quando está pendente há {REBOOT_DAYS} dias (0 desliga).",
		},
		Thresholds: []string{"REBOOT_DAYS"},
		Declare:    []config.Threshold{{Var: "REBOOT_DAYS", Key: "reboot_days", Default: "7", Kind: config.Count}},
		Texts: map[string][2]string{
			"reboot.ok":       {"no restart pending, kernel %s", "sem reinício pendente, kernel %s"},
			"reboot.kernel":   {"restart pending: kernel %s installed, %s running", "reinício pendente: kernel %s instalado, %s em uso"},
			"reboot.required": {"restart pending: the system asks for it, kernel %s", "reinício pendente: o sistema pede, kernel %s"},
			"warn.reboot":     {"warn: the kernel check failed on %s", "aviso: a checagem do kernel falhou em %s"},
		},
	})
}

// ParseReboot reads rebootCmd's output; ok is false when it is not whole.
func ParseReboot(out string) (running, newest string, required, container, ok bool) {
	for _, l := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(l), " ")
		switch k {
		case "running":
			running = v
		case "newest":
			newest = v
		case "required":
			required = true
		case "container":
			container = true
		}
	}
	return running, newest, required, container, running != "" && newest != ""
}

func (Reboot) Run(ctx context.Context, h *Host) {
	days := int64(h.Tun.Int("REBOOT_DAYS"))
	if h.Skip || days == 0 || h.T.Kind() == "lxc" {
		return
	}
	r := h.T.Run(ctx, rebootCmd)
	running, newest, required, container, ok := ParseReboot(r.Out)
	if r.RC != 0 || !ok {
		h.Warn("reboot", "%s", h.Lang.T("warn.reboot", h.Label))
		return
	}
	if container {
		return
	}
	o := Obs{Check: "reboot", Subject: "kernel", MinDur: days * day}
	switch {
	case newest != running:
		o.Bad, o.Msg = true, h.Lang.T("reboot.kernel", newest, running)
	case required:
		o.Bad, o.Msg = true, h.Lang.T("reboot.required", running)
	default:
		o.Msg = h.Lang.T("reboot.ok", running)
	}
	h.Report(o)
}
