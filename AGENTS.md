# AGENTS.md — monitora

Notes for coding agents (and people) changing monitora. The [README](README.md) says what it checks
and how to deploy it; this file says how to change it without making it noisy or unsafe.

Before a merge request, run `scripts/pre-pr.sh` (the pipeline's gates, locally, in Docker) and follow
[CONTRIBUTING.md](CONTRIBUTING.md).

## What it is

A Go fleet watcher run from a timer (every ~20 min) on a runner host. It reads its inventory
and every setting from `monitora.yaml` (secrets from `worker.env`), runs the built-in checks and the ones declared there against each host
(`local`, ssh, `lxc:<node>:<vmid>` through `pct exec`, `vm:<node>:<vmid>` through
`qm guest exec`), keeps a state per host+check+subject in PostgreSQL or SQLite, and notifies (Mastodon DM,
Mattermost, ntfy) only when a state changes, plus periodic reminders.

`monitora serve` (2.1) is the API under `/api/v1` (goweb's API standard): it reads the state
`run` stored and never measures or sends. With `panel.base_url` (2.4) it adds the panel behind
goweb's sign-in and three writes (ack, unack, run now; decision 0006). The Bash version (`watch.sh`,
`lib/common.sh`, `checks.d/`) stays one more release as the oracle for the state-machine test.
Still not built, on purpose: a `worker` on goweb `jobs` (decision 0009: `run` needs the
operator's ssh keys, so it stays a host timer; `sweep.Collect` and `sweep.Apply` are the seams
it will call).

## Commands

```sh
gofmt -l .                      # must print nothing
go vet ./...
go test -p 1 ./...              # what CI runs
CGO_ENABLED=1 go test -p 1 -race -shuffle=on ./...   # what CI's go:race job runs (ci-templates go-test.yml)
MONITORA_BASH_COMMON=$PWD/lib/common.sh go test ./internal/sweep/   # + the live bash oracle (bash >= 4)
go install golang.org/x/vuln/cmd/govulncheck@v1.11.0 && "$(go env GOPATH)/bin/govulncheck" ./...
scripts/pre-pr.sh           # every CI gate, locally (Docker only); --quick while iterating
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o monitora .
monitora report --dir DIR          # read-only table: no state, no lock, no messages
monitora run --dry-run --dir COPY  # full run without sending (it does update COPY/state.db)
```

## Map

| Path | What it holds |
|---|---|
| `main.go` | the CLI: run/report/ack/unack/acks/import/config/serve/token/user (`localAccounts`: the providers file's local provider), lock, quiet window, logging, heartbeat, the last run for the API; the optional parts' hooks (`quietRuns`, `runEnds`) |
| `report.go` | reporting to vigia, the central platform (goweb/report): the state after each run, queued once per run in the database and sent by the run (decision 0008), plugged in from its `init` (rule 17); its settings are `internal/config/report.go` and `internal/vfile/report.go`, its queue table `internal/state/report.go` |
| `serve.go` | `monitora serve`: the API's reads on goweb's `api.Router` behind goweb's bearer guard (`Auth.RequireBearer` with the panel, so a local account's tokens end with it; `auth.RequireBearer` without), headers, the server; `newServer` turns the panel on |
| `metrics_test.go` | `/metrics` (goweb `metrics`, its decision 0018): only on the `panel.metrics.listen` listener, never on the app's port; labels are route patterns and check names, never a path. `newMetrics` and `health` are beside the health route; `logkit.Init` in the server modes makes the log JSON |
| `panel.go`, `panel_i18n.go`, `templates/`, `assets/` | the panel: pages, language, every page text in pt and en; `assets/style.css`, `assets/fonts/` and `VISUAL.md` are open/base/ui's copies (never edited here), `assets/monitora.css` is ours |
| `actions.go`, `api_write.go` | the three writes (ack, unack, run request), shared by the panel and the API (`acks:write`, `runs:write`) |
| `internal/relnotes` | copy of open/gcn/relnotes (its `sync.sh`, never by hand): `/release-notes` |
| `openapi.yaml` | the API's contract (OpenAPI 3.1), embedded and served at `/api/v1/openapi.json`; `TestAPIContract` holds it against the routes: change both together |
| `Dockerfile` | the image, `serve` only (`run` needs the operator's ssh keys and stays on the host) |
| `docker-compose.yml`, `.env.example`, `contrib/initdb/` | the install the README walks through: `serve` + PostgreSQL (database and role made on first boot); `run` stays in the host's crontab |
| `deploy/k8s.yaml` | the example for Kubernetes, to copy into the repository that deploys; change it with the README |
| `internal/config` | secrets (environment < `worker.env`, parsed without a shell) + `monitora.yaml`'s overlay (decision 0010); `Moved`: every former setting variable and its key, refused in the environment and `worker.env`; `LoadForAlert` (rule 13 only); `report.go`: the central platform's settings (`Reporting`, `Central`, through `loads`) |
| `internal/vfile` | `monitora.yaml` (decisions 0005, 0010): keys → the variable names monitora uses inside, `panel:`, validation, the last good copy, `Channels` (rule 13); `report.go`: `settings.vigia_central` and `settings.instance` (`ReportSettings`, through `settingVars`) |
| `internal/inventory` | the `Host` type (monitora.yaml's hosts) and `ShortHostname` |
| `internal/remote` | ssh_config subset, the SSH pool (one connection per alias, known_hosts enforced), targets, the PVE guard |
| `internal/checks` | the `Check` interface, the registry (`registry.go`, decision 0011: each built-in registers itself from its file's `init`), built-ins (reach, disk+inode, mem, load in `checks.go`; files in `files.go`, packages in `packages.go`, reboot in `reboot.go`), declared checks (`Spec`, monitora.yaml's `checks:`) |
| `internal/state` | the state machine (`Step`), the bash-compatible `Key`, the store (PostgreSQL or SQLite, decision 0004), acks, imports, GC; `report.go`: the report queue's table, appended to `schema` and `pgMigrations`; `measured.go`: each key's last message, for the panel and the API only |
| `storedown.go` | alerts about monitora itself (state database down, `monitora.yaml` refused), deduplicated by marker files in DIR |
| `internal/testdb` | each test's database: SQLite, or PostgreSQL with `GOWEB_TEST_BACKEND=postgres` |
| `internal/sweep` | parallel collection in inventory order, `Apply` (state machine over observations), the report table |
| `internal/alert` | digest, Mastodon thread split, ntfy mapping, Kuma push, the `Sender` (channels are goweb `notify`) |
| `internal/i18n` | every text in en and pt (pt = bolha-watch's texts byte for byte) |
| `config.example.yaml`, `auth.example.yaml`, `worker.env.example`, `panel.env.example` | templates for the local files, under go-app-template decision 0004's names (`TestExampleParses`, `TestEnvExamples`); `hosts.list.example` and `profiles.d/` are the bash oracle's |
| `identity_test.go` | `TestProductionIdentity`: what accounts, sessions, tokens and the state depend on, pinned as literals (decision 0012); never edit it to make a rename pass |
| `docs/decisions/` | decisions that are expensive to change |

## Rules a change must keep

1. **Notify on transitions only.** Dedup, reminders, recoveries, holds and acks live in
   `state.Step` and `sweep.Apply`. A check only measures and calls `h.Report(Obs{...})`.
   `TestStateMachineMatchesBash` must keep passing: change `oracle.golden` only together with a
   deliberate behaviour change, written in the CHANGELOG.
2. **`report` is read-only**: no state write, no lock, no message (it runs from laptops while the
   timer runs elsewhere). `--dry-run` never sends.
3. **Checks respect `h.Skip`** (the host did not answer `reach`); when their own command fails
   they call `h.Warn` (log + keep the keys alive) instead of reporting BAD, unless the bash
   check reported BAD in that case.
4. **Output does not depend on timing**: hosts are measured in parallel, observations are applied
   and printed in inventory × check order.
5. **Proxmox guests**: never hold the node lock longer than one command; guests of one node run
   one at a time; the guard string (`remote.GuardCommand`, pinned by a test) is shared with the
   bash version, so both must agree while both exist.
6. **known_hosts is enforced and never written.**
7. **Secrets only in `worker.env` or the environment** (chmod 600, gitignored), never in logs or
   errors (URLs are reduced to scheme://host), and **only secrets there** (decision 0010): with
   where things are (`MONITORA_DB`, `MONITORA_AUTH_DB`, `MONITORA_CONFIG`, `MONITORA_DIR`, `MONITORA_LOG`, `MONITORA_LISTEN`), nothing
   else; a former setting there refuses the start naming its key, never the value
   (`TestFormerSettingsRefused`, `TestFormerSettingRefusesTheStart`), and so does a 3.x name
   (`config.Renamed`, `watch.env`, `vigia.yaml`: decision 0012, `TestRenamedRefused`,
   `TestThreeXLayoutRefused`). monitora's own variables start with `MONITORA_`; the one shared
   name is `VIGIA_CENTRAL_TOKEN`. The panel's secrets are `panel.env`'s, never `worker.env`'s.
   The bash oracle (`lib/common.sh`) is frozen and keeps its own names. No host name, URL or IP of a
   real fleet in the repository: `monitora.yaml`, `auth.yaml`, `state.db` are gitignored; examples
   use placeholders.
8. **Both languages**: every text in `internal/i18n` in en and pt (`TestTextsInBothLanguages`).
   Changing a pt text changes what people already receive: don't, unless that is the point.
9. **New settings** get a key in `monitora.yaml` (the `Settings`/`Thresholds`/`Panel` structs and
   their `vars`), an entry in `config.Moved` if the variable ever existed, validation in
   `config.load` (errors name the key), the README tables, `config.example.yaml` and a test. A new
   secret is `MONITORA_<NAME>` and goes into `worker.env.example` (or `panel.env.example`) and the
   README's variable table, never the file. A new
   per-host threshold also goes into `TunableNames`, unless a check brings it (`Info.Declare`,
   decision 0011): then the registry does all of that.
10. **Measured text is untrusted.** `Host.Report` strips control characters; the `Sender`
    defangs "@" and escapes Mattermost markup; URLs shown in messages go through `RedactURL`.
    Keep those three where they are (`TestNoMentionInjection`, `TestControlCharsStripped`,
    `TestHTTPSecretsStayOut`).
11. **serve reads, and writes only three things** (decision 0006), plus people's own read
    tokens on `/api-docs` (decision 0007: goweb `apidocs`, `pageAPIDocs` in `panel.go`). Reads use the read-only
    store (per request on SQLite, one read-only pool on PostgreSQL) and never delete an expired
    ack (`Active`, never `ActiveAck`). The only writes are `actions.go`'s: ack a key the state
    has, remove a database ack, store a run request; the panel and the API call the same
    functions. serve never takes the lock, measures or sends, holds no channel token or ssh key
    and needs no `worker.env` (its own secrets come from `panel.env`). Every `/api/` route needs a token (`TestAPIContract`,
    `TestAPIContractWithPanel`); a write needs its scope, never a session
    (`TestAPIWritesNeedScope`); every page needs a session (`TestPanelNeedsSignIn`), every POST
    goweb's CSRF, and editor level. URLs go through `RedactURL`.
12. **SQL is written once for both databases** (decision 0004): `?` placeholders through
    `s.q`, nothing SQLite-only, lists sorted in Go (the two collate differently), a new
    PostgreSQL table or column is a new migration in `pgMigrations`. Run the tests on both:
    `GOWEB_TEST_BACKEND=postgres GOWEB_TEST_POSTGRES=postgres://... go test -p 1 ./...`.
13. **A broken state database or config file still alerts** (`TestStoreDownStillAlerts`,
    `TestConfigRefusedStillAlerts`, `TestFormerSettingRefusesTheStart`): never let either end a
    run silently; with nothing usable the alert takes its channels from `vfile.Channels` and
    `config.LoadForAlert`. Only `run` writes
    `.monitora.yaml.lastgood`, after the whole configuration passed.
14. **The file wins and is read-only** (decision 0005): its acks are never deleted by a
    recovery, `unack` or the API (`TestRunFromYAML`).
15. **The panel is the family's look** (VISUAL.md, open/base/ui's `check.sh` passes): pt and en
    for every text (`TestPanelTextsInBothLanguages`), nothing inline, strict CSP
    (`TestPanelPages`), what the file holds shown locked.
16. Code, comments, commits and the README in English.
17. **Reporting to vigia stays in the `report.go` files** (the go-app-template's rule 12;
    decision 0008): `report.go`, `internal/config/report.go`, `internal/state/report.go` and
    `internal/vfile/report.go`, each plugged in from its `init` through the hooks in
    `main.go` (`quietRuns`, `runEnds`), `internal/config` (`loads`), `internal/state` (`schema`,
    `pgMigrations`) and `internal/vfile` (`settingVars`); nothing else calls them. Off without
    `settings.vigia_central.url`; reporting never fails a run. **To remove it**: delete those four files
    and `report_test.go` (not `internal/sweep/report.go`, the terminal table), the lines marked
    `remove this line with report.go` (`TestBuildsWithoutReport` does exactly that, then vets,
    builds and runs the app without goweb/report) and the commented keys in
    `config.example.yaml` and `worker.env.example`.
18. **A built-in check is one file** (decision 0011): its `init` calls `checks.Register` with
    what it measures, when it alerts, its thresholds and texts (en and pt), and a `_test.go`
    runs it (`TestRegisteredContract`). Don't add a check anywhere else, and keep a new one's
    default quiet on a healthy fleet: every host gets it on the next deploy. [docs/adding-a-check.md](docs/adding-a-check.md) has a complete example
    and the three ways (declared, built-in, a new declared type).
19. **The panel can run several replicas** (decision 0013). Accounts, tokens and ended sessions go
    through `signInDB`, in `serve` and in the `user` and `token` commands; nothing two replicas
    would disagree on stays in memory (`TestReplicas`). `run` stays on one host and never gets
    `MONITORA_AUTH_DB`.

## Releasing

`VERSION` holds `X.Y.Z`; CI adds the build number (`X.Y.Z-BUILD`) and keeps a linux/amd64 binary
as an artifact. Fix = patch, new check type or option = minor, a changed `monitora.yaml` or
`worker.env` format = major. Every version needs its `## X.Y.Z — YYYY-MM-DD` entry in
`CHANGELOG.md` (`TestChangelogHasVersion`). Docs, CI or tests alone need no bump.

## Security checks

CI runs the shared security stage from `open/base/ci-templates` (betterleaks, govulncheck and trivy
block; gosec, semgrep, hadolint, yamllint, shellcheck and poutine inform), then vet, gofmt, the tests and
govulncheck. For a gosec false positive use a narrow `#nosec G### -- reason`. Commands sent to
hosts are built only from validated config (`checks:` values are checked against narrow
patterns before they reach a shell).
