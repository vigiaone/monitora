# Adding a check

There are three ways to make monitora watch something new. Pick the first one that fits: each
one after it costs more.

| You want to watch | Way | Code? | Takes effect |
|---|---|---|---|
| a service, a port, a URL, a DNS answer or a certificate on some hosts | [1. declare a check](#1-declare-a-check-configuration-only) | no | the next run |
| something new on **every** host (swap, NTP, a pending reboot...) | [2. a built-in check](#2-a-built-in-check-one-file) | one file + its test | the next deploy |
| something new on **some** hosts, configured per check (a process, a Docker container...) | [3. a new declared type](#3-a-new-declared-type) | a few places in `declared.go` | the next deploy |

Whatever the way, a check only **measures**. Alerting on a change of state only, holds
(`min_duration`), reminders, acks, the quiet window, the channels and the report to vigia are
already done for it, by the state machine (`state.Step`, `sweep.Apply`) and the sender.

## 1. Declare a check (configuration only)

Add an entry to `checks:` in `monitora.yaml`:

```yaml
checks:
  - {name: site, type: http, hosts: [web-1], url: "https://site.example/health", status: 200}
  - {name: services, type: unit, hosts: ["*"], units: [ssh, cron]}
```

The types, their fields and placeholders are in the README's
[Declared checks](../README.md#declared-checks) and in
[`config.example.yaml`](../config.example.yaml). `monitora config --dir DIR` validates the file;
the next run uses it. Nothing is built or deployed, and the panel's overview and vigia's
Monitora page count the new check by themselves.

## 2. A built-in check (one file)

A built-in check runs on every host. Since 3.1.0 it is **one file in `internal/checks` and its
test**, nothing else ([decision 0011](decisions/0011-checks-register-themselves.md)):
`internal/checks/files.go` is the one in the tree. Below is a complete second example, a swap
check: these two files compile and pass `go test ./...` as they are (they are not in the tree,
to keep every host's checks to what we decided to run).

`internal/checks/swap.go`:

```go
package checks

import (
	"context"
	"strconv"
	"strings"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/config"
)

// Swap: how much of the swap space is in use (/proc/meminfo). A host without swap reports
// nothing. SWAP_PCT=0 turns the check off.
type Swap struct{}

func (Swap) Name() string { return "swap" }

func init() {
	Register(Info{Check: Swap{}, Order: 50,
		What: [2]string{
			"Swap space in use (/proc/meminfo); a host without swap is left out.",
			"Swap em uso (/proc/meminfo); host sem swap fica de fora.",
		},
		Alert: [2]string{
			"Above {SWAP_PCT}% of the swap, right away (0 turns it off).",
			"Acima de {SWAP_PCT}% do swap, na hora (0 desliga).",
		},
		Thresholds: []string{"SWAP_PCT"},
		Declare:    []config.Threshold{{Var: "SWAP_PCT", Key: "swap_pct", Default: "50", Kind: config.Count}},
		Texts: map[string][2]string{
			"swap.ok":   {"%d%% of the swap in use", "%d%% do swap em uso"},
			"swap.bad":  {"%d%% of the swap in use (limit %s%%)", "%d%% do swap em uso (limite %s%%)"},
			"warn.swap": {"warn: meminfo failed on %s", "aviso: meminfo falhou em %s"},
		},
	})
}

// ParseSwap reads SwapTotal and SwapFree (kB) from /proc/meminfo.
func ParseSwap(out string) (total, free int64, ok bool) {
	seen := 0
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil || v < 0 {
			continue
		}
		switch f[0] {
		case "SwapTotal:":
			total, seen = v, seen+1
		case "SwapFree:":
			free, seen = v, seen+1
		}
	}
	return total, free, seen == 2 && free <= total
}

func (Swap) Run(ctx context.Context, h *Host) {
	limit := h.Tun.Int("SWAP_PCT")
	if h.Skip || limit == 0 {
		return
	}
	r := h.T.Run(ctx, "cat /proc/meminfo")
	total, free, ok := ParseSwap(r.Out)
	if r.RC != 0 || !ok {
		h.Warn("swap", "%s", h.Lang.T("warn.swap", h.Label))
		return
	}
	if total == 0 {
		return // no swap: nothing to measure
	}
	p := (total - free) * 100 / total
	if p >= limit {
		h.Report(Obs{Check: "swap", Subject: "swap", Bad: true, Msg: h.Lang.T("swap.bad", p, h.Tun.Raw["SWAP_PCT"])})
	} else {
		h.Report(Obs{Check: "swap", Subject: "swap", Msg: h.Lang.T("swap.ok", p)})
	}
}
```

What each part does:

- **`Name()`** is the CHECK column and the state key; `Obs.Check` uses the same name.
- **`Run`** returns at once when `h.Skip` is set (the host did not answer `reach`), runs **one**
  command through `h.T.Run` (ssh, `pct exec`, `qm guest exec` or local: the target decides),
  calls `h.Warn` when it cannot measure (it logs and keeps the keys alive: never report BAD
  for "I could not read it") and `h.Report` exactly one result per subject, BAD or OK.
- **`Register`** in `init` is what makes it count:
  - `Order` sets when it runs (reach 0, disk 10, mem 20, load 30, files 40);
  - `What` and `Alert` (en, pt) are what the panel's overview and vigia's Monitora page show;
    `{SWAP_PCT}` is replaced by the value in use;
  - `Thresholds` lists what it reads, and `Declare` brings a new one: its variable, its key
    under `thresholds:` (and in every profile), its default and its kind (`Count` for an
    integer, `Seconds`, `Factor` for a decimal);
  - `Texts` are its messages, in en and pt with the same `%` verbs.

`internal/checks/swap_test.go`:

```go
package checks

import (
	"context"
	"testing"

	"gitlab.gutocarvalho.net/open/vigia/monitora/internal/remote"
)

func TestSwap(t *testing.T) {
	run := func(out string) *Host {
		f := &fake{kind: "ssh", out: map[string]remote.Result{"meminfo": {Out: out}}}
		h := host(t, f) // a fake target: answers commands by substring
		Swap{}.Run(context.Background(), h)
		return h
	}
	if h := run("SwapTotal: 1000 kB\nSwapFree: 200 kB\n"); len(h.Obs) != 1 || !h.Obs[0].Bad {
		t.Fatalf("80%% used must alert: %+v", h.Obs)
	}
	if h := run("SwapTotal: 1000 kB\nSwapFree: 900 kB\n"); len(h.Obs) != 1 || h.Obs[0].Bad {
		t.Fatalf("10%% used is fine: %+v", h.Obs)
	}
	if h := run("SwapTotal: 0 kB\nSwapFree: 0 kB\n"); len(h.Obs) != 0 {
		t.Fatalf("no swap, nothing reported: %+v", h.Obs)
	}
	if h := run("garbage"); len(h.Unmeasured) != 1 {
		t.Fatal("an unreadable meminfo warns")
	}
}
```

`fake` answers a command by a substring of it, and `host(t, f)` gives a `Host` with the default
thresholds (`checks_test.go`). Test the parser's edge cases and every way `Run` returns.

After that, with no other file touched:

- `thresholds: {swap_pct: 70}` and `profiles: {big: {swap_pct: 90}}` are valid in
  `monitora.yaml` (an unknown key or a bad value refuses the file);
- the overview's "what monitora watches" box, the checks page and vigia's Monitora page list
  it;
- the next build runs it on every host.

`TestRegisteredContract` fails the pipeline when something is missing: a name already taken,
a text in one language only, an `Alert` placeholder that is not in `Thresholds`, a threshold
with no default, or no test that calls `Swap{}.Run`. A wrong `Register` also panics at start,
so a bad check never runs.

### Before shipping it

- **Containers** see some of their host's counters (`/proc/sys/fs/file-nr`, the load): skip
  `lxc:` targets and containers reached over ssh, as `files.go` does, or every guest raises
  its host's alert again.
- **A quiet default.** Every host gets the check on the next deploy, so its default must be
  silent on a healthy fleet. Run it on a **copy** of the state first:
  `monitora run --dry-run --dir COPY` writes the state it is given (it never sends), and look
  for BAD lines.
- **Commands are fixed strings.** A built-in check sends no value from the configuration to
  the shell.
- Version: a new check is a minor version, with its CHANGELOG entry and the README's
  [What it checks](../README.md#what-it-checks) table.

It is Go and compiled in, on purpose: no check is loaded at run time (scripts, plugins),
because what runs on the hosts is reviewed code. "It counts" means a build and a deploy.

## 3. A new declared type

A process or a Docker container is something you want on **some** hosts, with a value per
check (which process, which container): that is a declared type, like `unit` or `port`, not a
built-in. Declared types do **not** register themselves yet; a new one is one `Spec` with a
`switch` per type, so it touches a few places:

1. `internal/checks/declared.go`: the type's fields in `Spec` (with their `yaml` names), its
   case in `validate()` (every value checked against a narrow pattern before it reaches a
   shell: AGENTS.md, Security checks), its case in `Run` (one command per subject, then
   `s.report`), and its default messages in `def`;
2. `panel_watch.go`: the type in `declaredTypes`, and its `decl_<type>` text in pt and en in
   `panel_i18n.go`, so the overview and vigia count it;
3. tests in `internal/checks` (validation refusals included) and the README's
   [Declared checks](../README.md#declared-checks) table, `config.example.yaml`.

What a process or a container check could look like, once written:

```yaml
checks:
  - {name: workers, type: process, hosts: [web-1], process: [sidekiq, puma]}     # pgrep -x
  - {name: apps, type: container, hosts: [kuma], container: [monitora, centraliza]} # docker inspect: running and healthy
```

If declared types become common, the next step is to give them the same registry as the
built-ins (one file per type); until then, this way is the honest cost.
