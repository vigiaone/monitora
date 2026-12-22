package checks

import (
	"context"
	"strconv"
	"strings"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
)

// Files: open file handles of the whole kernel against its limit (/proc/sys/fs/file-nr:
// allocated, unused, max). The first check that registers itself (decision 0011): this file
// and files_test.go are all of it.
//
// A container sees its host's counter, so it would raise the host's alert once per guest:
// lxc: targets and containers reached over ssh (/run/systemd/container) are skipped, the
// host itself is the one measured. FILES_PCT=0 turns the check off.
type Files struct{}

func (Files) Name() string { return "files" }

const filesCmd = `cat /proc/sys/fs/file-nr; cat /run/systemd/container 2>/dev/null || true`

func init() {
	Register(Info{Check: Files{}, Order: 40,
		What: [2]string{
			"Open file handles of the whole kernel against its limit (/proc/sys/fs/file-nr); containers are skipped, their host is measured.",
			"Arquivos abertos do kernel inteiro contra o limite dele (/proc/sys/fs/file-nr); containers ficam de fora, o host deles é medido.",
		},
		Alert: [2]string{
			"Above {FILES_PCT}% of the limit, right away (0 turns it off).",
			"Acima de {FILES_PCT}% do limite, na hora (0 desliga).",
		},
		Thresholds: []string{"FILES_PCT"},
		Declare:    []config.Threshold{{Var: "FILES_PCT", Key: "files_pct", Default: "80", Kind: config.Count}},
		Texts: map[string][2]string{
			"files.ok":   {"%d%% of the open files limit", "%d%% do limite de arquivos abertos"},
			"files.bad":  {"%d%% of the open files limit (limit %s%%)", "%d%% do limite de arquivos abertos (limite %s%%)"},
			"files.used": {"%s of %s open", "%s de %s abertos"},
			"warn.files": {"warn: file-nr failed on %s", "aviso: file-nr falhou em %s"},
		},
	})
}

// ParseFileNr reads file-nr's "allocated unused max" and the container line after it.
// ok is false when the numbers are not there.
func ParseFileNr(out string) (used, max int64, container, ok bool) {
	lines := strings.SplitN(out, "\n", 2)
	f := strings.Fields(lines[0])
	if len(f) != 3 {
		return 0, 0, false, false
	}
	n := make([]int64, 3)
	for i, s := range f {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil || v < 0 || strings.ContainsAny(s, "+-") {
			return 0, 0, false, false
		}
		n[i] = v
	}
	if n[2] == 0 || n[1] > n[0] {
		return 0, 0, false, false
	}
	if len(lines) > 1 && strings.TrimSpace(lines[1]) != "" {
		container = true
	}
	return n[0] - n[1], n[2], container, true
}

func (Files) Run(ctx context.Context, h *Host) {
	limit := h.Tun.Int("FILES_PCT")
	if h.Skip || limit == 0 || h.T.Kind() == "lxc" {
		return
	}
	r := h.T.Run(ctx, filesCmd)
	used, max, container, ok := ParseFileNr(r.Out)
	if !ok {
		h.Warn("files", "%s", h.Lang.T("warn.files", h.Label))
		return
	}
	if container {
		return
	}
	p := used * 100 / max
	detail := h.Lang.T("files.used", strconv.FormatInt(used, 10), strconv.FormatInt(max, 10))
	if p >= limit {
		h.Report(Obs{Check: "files", Subject: "file-nr", Bad: true, Detail: detail,
			Msg: h.Lang.T("files.bad", p, h.Tun.Raw["FILES_PCT"])})
	} else {
		h.Report(Obs{Check: "files", Subject: "file-nr", Detail: detail, Msg: h.Lang.T("files.ok", p)})
	}
}
