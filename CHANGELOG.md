# Changelog

All notable changes to monitora (formerly vigia; the `watch` fleet watcher). Versions follow
[SemVer](https://semver.org/).

## 4.9.3 — 2026-12-31

### Changed
- "Report a problem" is quieter: a line of text with two links above the footer, no longer a box, and a plain button at
  the top. ui 0.9.0.

## 4.9.2 — 2026-12-30

### Added
- The sign-in page says where to report a problem too, for whoever cannot get in. `panel.feedback` rules it, as on the
  other pages.
- `panel.feedback.help` adds a line for problems with a person's account, with the address of your help desk.

### Changed
- goweb 0.56.0.

## 4.9.1 — 2026-12-30

### Security
- The example of `deploy/monitora-gate` left the SSH tunnels open, and a tunnel does not go through the gate. It now uses
  `restrict`, and the README says what a jump host needs. Who copied the example of 4.9.0: add `restrict` to that line.

## 4.9.0 — 2026-12-30

### Added
- monitora's SSH key can be limited to the commands monitora sends: `monitora commands` lists them for each host, with
  their SHA-256, and `deploy/monitora-gate`, on the host, refuses any other (README, "The hosts"). It has a mode that only
  writes down what it would refuse, to begin with.

## 4.8.1 — 2026-12-30

### Changed
- The menu is in two lines, as in the central panel: API, release notes, account and language at the top; the sections
  on a line of their own below, which stays in sight while the page scrolls. "Report a problem" is at its end.

### Fixed
- With a long account name the menu's buttons broke their words into two lines.

## 4.8.0 — 2026-12-30

### Added
- "Report a problem" in the header, and a block above the footer to report a problem or ask for a feature on
  [Relata](https://relata.gutocarvalho.net), where an e-mail address is enough. They are links with the app's name and
  version; `panel.feedback.show: false` takes them off.

### Fixed
- On a phone the whole page slid sideways: the hidden labels of a wide table stuck out of it.

## 4.7.0 — 2026-12-29

### Added
- `packages`: the Debian and Ubuntu packages waiting on each host, from the lists it already has. It alerts when
  a security fix waits for 3 days (`thresholds.packages_security_days`) or the lists are over 7 days old
  (`thresholds.packages_lists_days`); the count of everything waiting never alerts.
- `reboot`: a restart pending for 7 days (`thresholds.reboot_days`), because the system asks for it or a newer
  kernel is installed. `0` turns each of the three off.
- What each check measured last, in words: `message` in the API's states and problems, and under the subject in
  the panel. It is kept in a new table, `measured`, made by the first run.

## 4.6.2 — 2026-12-27

### Changed
- The small label above the titles reads "vigia · monitora", as in every module of the family; it named the
  site that runs monitora for its authors.

## 4.6.1 — 2026-12-27

### Changed
- The running version sits under the name at the top, aligned to its right end (open/base/ui 0.6.2).

## 4.6.0 — 2026-12-27

### Added
- The running version beside the name at the top of every page, and in the footer where monitora runs
  (Kubernetes, Docker, Podman or directly on the machine).
- Administrators see a notice at the top when a new version is out. The panel looks it up once a day
  in the public repository and registry, and sends nothing about the installation;
  `panel.updates.check: false` turns it off (goweb 0.41, its decision 0022).

## 4.5.0 — 2026-12-27

### Added
- With `vigia_central`, each report says where the watcher runs, which it finds out by itself
  (goweb 0.40). `monitora run` stays on the host, so the platform shows it directly on the machine.

### Changed
- The README says it: the panel is made and tested for containers, and running it directly on a
  machine is not recommended. Only `monitora run` belongs on the host.

## 4.4.1 — 2026-12-25

### Added
- The panel's overview says what the module uses to do its work, with links: OpenSSH, systemd,
  dig, OpenSSL and Proxmox VE.

## 4.4.0 — 2026-12-23

### Added
- The panel can run more than one replica: with `MONITORA_AUTH_DB` its accounts, API tokens, ended
  sessions and failed sign-ins are in a database instead of files. What the files hold is taken in
  at the first start. Without the variable nothing changes, and `run` stays on one host.

## 4.3.0 — 2026-12-22

### Added
- `/livez` and `/readyz`, for Kubernetes: the first says the process answers, the second that it
  can take requests (its database answers and it is not stopping). `/healthz` stays as it was.

### Fixed
- Stopping or updating the app no longer cuts the requests it was still answering.

## 4.2.0 — 2026-12-22

### Added
- **`/metrics` for Prometheus**, on a port of its own: `panel.metrics.listen` in `monitora.yaml` (e.g. `":9090"`), off
  when left out. It has the requests by route and the checks of `/api/v1/health`
  (`app_health_status`: 0 ok, 1 degraded, 2 down). It asks for no token, so publish it on
  127.0.0.1 only; the app's own port never has it.

### Changed
- The server logs one JSON object per line (`time`, `level`, `msg`, `app`, `version`) when the
  output is not a terminal; a panic and a failed start are level ERROR. The commands keep plain text.
- Only `serve` changes: `run` and the other commands keep their text log and `watch.log`.
- goweb 0.32.1 (its decision 0018), Go 1.27.

## 4.1.0 — 2026-12-22

### Added
- The status sent to vigia says what monitora watches (goweb 0.30.0's `watches` and
  `declared`): each built-in check from the registry with what it measures and when it alerts
  at the base profile's limits, in en and pt, and how many checks of each declared type. Never
  the declared checks' names or targets. vigia's Monitora page (centraliza 1.1.0) shows it; an
  older platform that decodes strictly refuses the status, so update centraliza first.

## 4.0.0 — 2026-12-22

monitora's own names: `MONITORA_*` variables, `monitora.yaml`, `worker.env` and the host layout of
the go-app-template's decision 0004 ([decision 0012](docs/decisions/0012-monitora-names.md)).
Nothing else changes: the same checks, alerts, state, accounts, sessions and tokens
(`TestProductionIdentity` pins them).

### Breaking
- **Variables renamed** (the same values): `VIGIA_DB` → `MONITORA_DB`, `VIGIA_CONFIG` →
  `MONITORA_CONFIG`, `VIGIA_DIR` → `MONITORA_DIR`, `VIGIA_LOG` → `MONITORA_LOG`, `VIGIA_LISTEN` →
  `MONITORA_LISTEN`, `VIGIA_SECRET` → `MONITORA_SECRET`, `VIGIA_AUTH_KEY` → `MONITORA_AUTH_KEY`,
  `VIGIA_KUMA_PUSH_URL` → `MONITORA_KUMA_PUSH_URL`, `VIGIA_LOGIN_CLIENT_ID`/`_SECRET` →
  `MONITORA_LOGIN_CLIENT_ID`/`_SECRET`, and the channel secrets `MASTODON_TOKEN`,
  `MATTERMOST_WEBHOOK`, `NTFY_TOPIC`, `NTFY_TOKEN` → `MONITORA_MASTODON_TOKEN`,
  `MONITORA_MATTERMOST_WEBHOOK`, `MONITORA_NTFY_TOPIC`, `MONITORA_NTFY_TOKEN`.
  `VIGIA_CENTRAL_TOKEN` keeps its name (the central platform's, the same in every app). An old
  name stops `run`, `serve` and every command: `VIGIA_DB is no longer read: rename it to
  MONITORA_DB` (a `VIGIA_*` one wherever it is set; an unprefixed one in `worker.env` only, as
  in a shell it may be another tool's). Never the value. An unprefixed one passed in the process
  environment (`-e MASTODON_TOKEN`, a systemd unit) is neither read nor refused: that channel is
  simply off, so check the `channels:` line of `monitora config` after the upgrade.
- **`watch.env` is now `worker.env`** (the runner's secrets, in DIR). A `watch.env` still in DIR
  refuses the start (alone: rename it; beside `worker.env`: delete it).
- **`vigia.yaml` is now `monitora.yaml`**, and the runner looks for `DIR/config/monitora.yaml`
  first, then `DIR/monitora.yaml` (`MONITORA_CONFIG` still names any path). A file named
  `vigia.yaml` is refused; a DIR with only `vigia.yaml` or `conf/vigia.yaml` says where to move
  it. Its last good copy is `.monitora.yaml.lastgood`, beside it.
- **The providers file** may no longer name a `VIGIA_*` variable in `client_id_env` or
  `client_secret_env` (`VIGIA_CENTRAL_*` aside): name `MONITORA_*` ones.
- The API's `created` for an ack kept in the file is `monitora.yaml` (was `vigia.yaml`); its
  texts (panel, alerts about a refused file) say `monitora.yaml` and `worker.env`.
- The repository's examples follow 0004: `config.example.yaml` (was `vigia.yaml.example`),
  `auth.example.yaml` (was `auth.yaml.example`), `worker.env.example` (was `watch.env.example`)
  and the new `panel.env.example`; `.env.example` is compose's only (database passwords, image,
  ports). Compose mounts `./config:/config:ro` with `MONITORA_CONFIG=/config/monitora.yaml`,
  reads the panel's secrets from `panel.env`, and names the container and network `monitora`.
- The image sets `MONITORA_DIR=/data` and `MONITORA_LOG=-`.

### Kept
- The API token prefix `vigia_`, the cookies `__Host-vigia*` and `vigia_lang`, `users.json`,
  `tokens.json`, `sessions.json`, the TOTP sealing key, the provider ids, the database (tables,
  keys, migration `vigia-1`), `.lock`, `watch.log`, the marker files and the PVE guard's
  `/run/bolha-watch/pve.lock`. Threshold names (`DISK_PCT`, `FILES_PCT`...) and the bash oracle's
  own variables (`lib/common.sh` is frozen; its test pointer is now `MONITORA_BASH_COMMON`).

### Upgrading
With the timers off (comment both cron lines: the run and `--if-requested`), on the runner, in
its DIR (`~/monitora` below; `mv ~/<old-dir> ~/monitora` first if it had another name):
1. `mv watch.env worker.env`, then rename the variables in place (the values stay; never make a
   new auth key):
   `sed -i -e 's/^VIGIA_\(DB\|LOG\|LISTEN\|KUMA_PUSH_URL\)=/MONITORA_\1=/' -e 's/^\(MASTODON_TOKEN\|MATTERMOST_WEBHOOK\|NTFY_TOPIC\|NTFY_TOKEN\)=/MONITORA_\1=/' -e '/^VIGIA_CONFIG=/d' worker.env`
   (drop `VIGIA_CONFIG` when the file goes to `config/monitora.yaml`, step 2; else rename it).
2. `mkdir -p config && mv <path of vigia.yaml> config/monitora.yaml`, and its
   `.vigia.yaml.lastgood` to `config/.monitora.yaml.lastgood` (so a refused file still has a
   fallback). A container that reads the providers file: move `auth.yaml` to `config/auth.yaml`,
   set `panel.sign_in.providers_file: /config/auth.yaml` in `monitora.yaml`, and rename any
   `client_id_env`/`client_secret_env` that says `VIGIA_LOGIN_...` to `MONITORA_LOGIN_...`.
3. The panel's env file (`panel.env`): `sed -i 's/^VIGIA_\(SECRET\|AUTH_KEY\|LOGIN_CLIENT_ID\|LOGIN_CLIENT_SECRET\)=/MONITORA_\1=/' panel.env`;
   its DSN file (`db.env`): `sed -i 's/^VIGIA_DB=/MONITORA_DB=/' db.env`.
4. Install the 4.0.0 binary; `monitora config --dir ~/monitora` must print `ok` and the same
   `channels:` as before (read-only; every old name left in `worker.env`, a `watch.env` or a
   `vigia.yaml` says what to rename), and `monitora report --dir ~/monitora` shows the fleet
   (read-only). It reads only the runner's files: `panel.env`, `db.env` and the providers file
   are checked when the container starts (step 5).
5. The container: the 4.0.0-BUILD image, `-v ~/monitora/config:/config:ro -e
   MONITORA_CONFIG=/config/monitora.yaml --env-file ~/monitora/db.env --env-file
   ~/monitora/panel.env`, the data mount as before. With compose: `cp panel.env.example
   panel.env` and move the panel's secrets from `.env` into it (renamed), `mkdir config`, move
   `vigia.yaml` and `auth.yaml` into it (`monitora.yaml`, `auth.yaml`, `providers_file:
   /config/auth.yaml`), then `docker compose up -d`. Either way the container's log must say
   "serving the panel and the API"; an old name left in `panel.env`, `db.env` or the providers
   file stops it with what to rename (`docker logs`).
6. Turn the timers back on with the new `--dir` (the first run sends nothing new: the state and
   the acks are the same rows).

## 3.1.0 — 2026-12-21

Built-in checks register themselves, and the panel says what monitora watches
([decision 0011](docs/decisions/0011-checks-register-themselves.md)).

### Added
- A new built-in check is one file in `internal/checks`: its `init` calls `checks.Register` with
  what it measures, when it alerts, the thresholds it brings and its texts in en and pt. Its
  thresholds become keys of `thresholds:` and `profiles:`; `TestRegisteredContract` holds every
  check to that. README: "Adding a built-in check".
- `files`, the first check made this way: open file handles against the kernel's limit
  (`/proc/sys/fs/file-nr`), alerting at `thresholds.files_pct` (80%; `0` turns it off).
  Containers are skipped: they see their host's counter, which is measured on the host.
- The overview's "what monitora watches" box: every built-in with what it measures and its
  limits as configured, the declared types with how many there are, how it notifies, what is
  left to Uptime Kuma and what is not measured yet. The checks page says what each built-in
  measures.

### Fixed
- `TestAPIFailuresCountPerClient` waits for its own server's token writes, so the temporary
  directory is no longer removed while they run (it failed on Linux now and then).

## 3.0.0 — 2026-12-21

Every setting now lives in `vigia.yaml`; the environment and `watch.env` hold only secrets
([decision 0010](docs/decisions/0010-settings-only-in-vigia-yaml.md)).

### Changed (breaking)
- **Settings only in `vigia.yaml`.** Before, the file was read "over `watch.env`" and a variable
  still worked as a fallback. Now the environment and `watch.env` hold only secrets
  (`MASTODON_TOKEN`, `MATTERMOST_WEBHOOK`, `NTFY_TOPIC`, `NTFY_TOKEN`, `VIGIA_KUMA_PUSH_URL`,
  the token `settings.vigia_central.token_env` names, `VIGIA_SECRET`, `VIGIA_AUTH_KEY`, and the
  client id and secret under the names the providers file gives) and where things are
  (`VIGIA_DB`, `VIGIA_CONFIG`, `VIGIA_DIR`, `VIGIA_LOG`, `VIGIA_LISTEN`). A variable that used
  to be a setting (`VIGIA_LANG`, `MASTODON_URL`, `VIGIA_BASE_URL`, `DISK_PCT`...) stops `run`,
  `serve` and every other command. The message names the variable, where it was set and its
  key, never the value. A real `run` still sends its alert.
- **New keys** for what used to be variables only: `settings.mastodon.url` and `.target`,
  `settings.ntfy.url`, `settings.ssh.config` and `.known_hosts`, and `serve`'s own section
  `panel:` with `base_url`, `tokens_file`, `trusted_proxies`, `sign_in.providers_file` and
  `sign_in.sessions_file`. Relative paths are under DIR, so the host and the container share one
  file.
- **The panel's sign-in is goweb's providers file** (`panel.sign_in.providers_file`, required
  with `panel.base_url`; never inlined, its provider ids unchanged). `VIGIA_AUTH`, `VIGIA_ROLES`,
  `VIGIA_OIDC_*`, `VIGIA_USERS_FILE`, `VIGIA_TOTP_LEVEL`, `VIGIA_SESSION_TTL` and
  `VIGIA_GLOBAL_ADMINS` are gone: their places are in that file. `monitora user` manages the
  file's local provider.
- **The old files are gone:** `hosts.list`, `profiles.d/`, `checks.toml` (with
  `checks.toml.example`), `WATCH_HOSTS`, `VIGIA_CHECKS` and `monitora config import`. A
  directory without `vigia.yaml` is refused. Still on the old files? Run 2.9's
  `config import` first.
- `GET /api/v1/config`'s `source` is always `file`. The panel no longer has its old-files texts.
- Settings errors name the file's key (`settings.lang must be en or pt`), and reporting's errors
  start with `settings.vigia_central`.

### Kept
- A refused `vigia.yaml` with no good copy still alerts (rule 13). The channels' addresses are
  read leniently from the last good copy or from the refused file, and only complete channels
  are used.

### Upgrading
Before installing the new binary and image, in one go:
1. In `vigia.yaml`, add the keys for every non-secret variable you set (`MASTODON_URL` →
   `settings.mastodon.url`, `MASTODON_TARGET` → `settings.mastodon.target`, `NTFY_URL` →
   `settings.ntfy.url`, `VIGIA_BASE_URL` → `panel.base_url`, `VIGIA_AUTH_CONFIG` →
   `panel.sign_in.providers_file`, `VIGIA_TOKENS` → `panel.tokens_file`...). `monitora config`
   on 3.0 lists anything you missed.
2. Remove those variables from `watch.env` and from the container's environment.
3. Signed in with `VIGIA_AUTH=local|oidc|mastodon`? Write a providers file
   (`auth.yaml.example`) and name it in `panel.sign_in.providers_file`.

## 2.9.3 — 2026-12-21

### Changed
- Reporting to vigia plugs in from the `init` of its `report.go` files, as the go-app-template's
  rule 12 says (decision 0008 updated): `report.go` through `run`'s hooks, the settings in
  `internal/config/report.go` and `internal/vfile/report.go`, the queue table in
  `internal/state/report.go`. Deleting the four files, `report_test.go` and the two marked
  lines leaves an app that vets, builds and runs without goweb/report
  (`TestBuildsWithoutReport`). What is queued and sent, when, the settings and their errors are
  unchanged.

## 2.9.2 — 2026-12-21

### Fixed
- **The container healthcheck follows `VIGIA_LISTEN` in every form.** It always asked
  127.0.0.1 on the listen port, so a listen address like `[::1]:8080` or one specific IP
  made a healthy container show as unhealthy. Now it asks the address `serve` listens on
  (an empty or wildcard host still means 127.0.0.1).
- **A server error shows a proper page.** A crash inside one request answered plain text;
  now the panel shows its translated error page and the API its usual `internal` error.
  Neither ever shows the internal detail.

### Security
- **Limits on what a request may carry.** Request headers are capped at 16 KiB and the
  panel's forms (ack, unack, run now, the API page's tokens) at 64 KiB. `POST /api/v1/acks`
  still takes up to 4096 bytes, but a bigger body now answers `413 too_large` instead of a
  confusing `400` on the cut JSON.

### Changed
- goweb 0.28.0 (the module moved to `open/base/goweb`; no change in behaviour).

## 2.9.1 — 2026-12-21

### Changed
- The repository moved to `open/vigia/monitora` (the vigia family's group); the Go module path
  follows. No change in behaviour. The old address redirects.
## 2.9.0 — 2026-12-21

### Added
- The panel can take local accounts and the vigia sign-in together (`VIGIA_AUTH_CONFIG`, see
  the README): with goweb 0.27.1, an OIDC provider reads Zitadel's project roles from one
  organization only (`roles_org`), so a role in another organization opens nothing.

## 2.8.3 — 2026-12-20

### Security
goweb 0.26.0: notification webhooks no longer follow a redirect to another host; a demoted
local account's API tokens end.
- **The API's reads now check who made a token.** With the panel on, `GET /api/v1/...` uses
  goweb's `Auth.RequireBearer`, so a token a local account made on the API page stops reading
  as soon as that account is deleted, disabled, demoted below the level it had when it made
  the token, or made again under the same name, even when nothing revoked the token. Before,
  the read routes used a guard that could not see the accounts. An unreadable accounts file
  answers 503. The log lines are the same. Without the panel nothing changes.
- **Demoting a local account revokes its tokens**, on `/admin/users` or with
  `monitora user level`, not only deleting or disabling it.
- Mattermost, ntfy and the other HTTP channels follow a redirect only on the channel's own
  host, and never from https to http.
- Tokens made before this version don't record their owner's level: a demotion done before
  the upgrade leaves them reading until they expire. Revoke them with `monitora token revoke`
  or make them again.

## 2.8.2 — 2026-12-20

### Security
- **Signing out of the panel now ends the session on the server.** Before, sign-out only
  cleared the cookie in your browser, and a copy of it kept working until it expired. The
  ended sessions are kept in `sessions.json` beside the API's tokens file (`VIGIA_TOKENS`;
  `VIGIA_SESSIONS_FILE` to move it), so they stay ended after a restart. In the container that
  is `/data/db/sessions.json`, on the mount `serve` already writes.
- **A local account's API tokens end with it.** Deleting or disabling an account, on
  `/admin/users` or with `monitora user ...`, revokes the tokens it made on the API page, and
  a new account under an old name starts with none.
- goweb 0.25.0: `monitora token add` without `--days` now warns on stderr that the token never
  ends; the token alone still goes to stdout.

## 2.8.1 — 2026-12-20

### Changed
- The API page's look: the routes legend in its own card (it now explains "public" too),
  scopes and errors in color, and the examples colored like an editor. Copy still copies the
  plain text.

## 2.8.0 — 2026-12-20

### Added
- **API in the panel's menu.** The page documents every route (how to call, the scope each
  needs, scopes and errors, examples you copy, parameters), the same page as the other apps of
  the family, for everyone. Signed in, you make your own read token there (1, 7 or 30 days,
  shown once), see when each was last used and revoke it. Write scopes stay on the command
  line (decision 0007).

## 2.7.1 — 2026-12-20

- Fix: the vigia token named by `vigia_central.token_env` is read from `watch.env` too, not only
  from the process environment. The timer exports nothing, so 2.7.0 logged "variable ... is not
  set" and never reported.

## 2.7.0 — 2026-12-19

### Added
- **Reporting to vigia**, the family's central dashboard (goweb `report`, kind
  `KindMonitoraStatus`). After every run monitora sends its state: the counts and the keys
  that are not OK, with host, check, subject, state, since, ack mode and the short message;
  never the detail. A run in the quiet window sends the stored state, so vigia hears from
  monitora every run. Settings: `vigia_central` (`url`, `token_env`) and `instance` in
  vigia.yaml, or `VIGIA_CENTRAL_URL`, `VIGIA_CENTRAL_TOKEN_ENV` and `VIGIA_INSTANCE_NAME`. The
  queue is a table in monitora's database (created by the next run); errors are only logged.

### Changed
- goweb 0.11.0 → 0.20.1.

## 2.6.0 — 2026-12-19

### Changed
- **The project is now called monitora** (formerly vigia): "vigia" is the name of the family and
  of its central dashboard. The binary is `monitora`, the image
  `registry.gutocarvalho.net/images/monitora`, and the panel, the CLI and the alerts say
  monitora (the self-alert is `[<label>/state]` with check `monitora`; `WATCH_LABEL` defaults
  to `monitora`).
- Kept so an existing install keeps working: the `VIGIA_*` variables, `vigia.yaml`, the API
  tokens (`vigia_...`), the database and its migrations, the session and language cookies.
  An install only changes the binary's path (and the image) and, to keep the old label in its
  alerts, sets `WATCH_LABEL=vigia`.

## 2.5.0 — 2026-12-18

### Added
- The panel's configuration page and `GET /api/v1/config` show, read only, where runs notify:
  Mastodon (DM), Mattermost, ntfy and the Kuma heartbeat, on or off, with the server only, plus
  the quiet window. Each `run` records them with its last run; tokens, webhook paths and topics
  are never stored or shown.

## 2.4.1 — 2026-12-18

### Security
- The read API's failure limit now counts per client behind the proxy (`VIGIA_TRUSTED_PROXIES`):
  before, five bad tokens from anyone made every caller, good tokens included, get 429 for
  15 minutes, because they all arrived from the gateway's address.
- An ack set from the panel or the API asks for at least an hour between reminders (`mode` in
  seconds below 3600 is refused): a shorter one plus "run now" could resend every alert each minute.
- A run request is refused (429 `too_soon`) for 5 minutes after a requested run finished; the
  timer's runs do not count.
- The panel's return address after a POST refuses every control character, not only CR and LF.
- Declared checks refuse a value that starts with `-` or `+` (it would read as an option to
  `systemctl` or `dig`) and a `..` in a certificate path.

### Changed
- The panel's header is the family's: release notes, the account, accounts (admins) and
  sign-out at the top, as in rastreia; the footer keeps the version, the source and the site.

## 2.4.0 — 2026-12-18

### Added
- **The panel** (`vigia serve` with `VIGIA_BASE_URL`): the fleet now, hosts, states with
  filters, acks, checks and the configuration's source, in pt and en, in the look of the
  family. Sign-in is the family's (local accounts with `vigia user`, or OIDC/Mastodon).
- **Ack, remove an ack and "Run now"** from the panel (editors) and from the API with scoped
  tokens: `POST /api/v1/acks`, `DELETE /api/v1/acks/{key}` (`acks:write`), `POST /api/v1/runs`
  (`runs:write`). What vigia.yaml holds stays read-only. Who acted is kept and logged.
- `vigia run --if-requested`, for a minute timer: runs only when a run was asked for, silent
  otherwise. A requested run ignores the quiet window; the last run says who asked.
- Release notes at `/release-notes`.
- The image carries the panel's templates, assets and release notes.

## 2.3.0 — 2026-12-18

### Added
- **`vigia.yaml`**: settings, thresholds, profiles, hosts, checks and permanent acks in one file
  a pipeline can write (decision 0005). Secrets, paths and the notification channels stay in
  `watch.env`; an unknown key is refused. Without it, the old files are read as before (deprecated).
- `vigia config import` prints the `vigia.yaml` equivalent to what you have, without renaming
  any label (so no state starts over); `vigia config` says which source is in use.
- **A broken `vigia.yaml` does not stop the watch**: the run goes on with the last file it
  accepted and alerts "vigia.yaml refused" every 6 hours until it is fixed, then a recovery.
  With no good copy it alerts and the heartbeat goes down.
- Permanent acks in the file: a recovery does not clear them; `ack`/`unack` refuse them.
- API: `GET /api/v1/config` (the configuration's source, digest, last good copy); acks carry
  `read_only`. `serve` re-reads `vigia.yaml` on each request.

## 2.2.0 — 2026-12-18

### Added
- **PostgreSQL**: `VIGIA_DB` takes a `postgres://` DSN (SQLite files still work). `vigia
  import-sqlite <state.db>` copies an existing state into an empty PostgreSQL database, under
  the run lock, and checks the counts.
- **When the state database does not answer, vigia still alerts**: "state database
  unreachable", with how many problems it measured but could not judge, every 6 hours while it
  lasts, then a recovery; the heartbeat goes down.

### Changed
- open/gcn/goweb 0.10.0 → 0.11.0. `serve` shares one read-only pool on PostgreSQL.
- `vigia import` no longer prints the database's credentials (it names `postgres://host/db`).

## 2.1.0 — 2026-12-16

### Added
- **`vigia serve`, a read-only API** in the family's standard (open/gcn/goweb), documented in
  `openapi.yaml` (OpenAPI 3.1, served at `/api/v1/openapi.json`): `GET /api/v1/hosts`,
  `/problems`, `/states` (filters and paging), `/checks`, `/acks` and `/health`. Tokens only
  (`vigia token add|list|revoke`); it never measures, writes or sends, and holds no secret.
- An image, `registry.gutocarvalho.net/images/vigia`, that runs `serve`.
- `run` records what it did (time, status, hosts, checks, events) for the API's health.
- Settings `VIGIA_LISTEN`, `VIGIA_TOKENS`, `VIGIA_LATE_MINUTES`.

### Changed
- open/gcn/goweb 0.9.0 → 0.10.0. The Bash version goes in 2.2.

### Fixed
- `internal/state` was missing from the repository since 2.0.0: `.gitignore`'s `state/` (the Bash
  version's directory) matched it too. The rules are now anchored to the root, and CI builds
  again.

## 2.0.0 — 2026-12-15

vigia is now a Go program (the Bash script stays in the repository until the switch). It reads
the same `hosts.list`, `profiles.d/` and `watch.env` and sends the same messages; what changes:

- **One binary**, `vigia run | report | ack | unack | acks | import | config | version`, with
  `--dir` pointing at the directory that held `watch.sh`'s files.
- **State in SQLite** (`state.db`) instead of one file per key; `vigia import` reads the old
  `state/` and `acks/`. Keys that stop being measured (a removed mount or host) are forgotten
  after `VIGIA_GC_RUNS` runs (72); a host that is down keeps its keys.
- **Site checks are configuration**: `checks.toml` declares unit, port, http, dig and cert
  checks with their own messages, instead of `checks.d/*.sh` files.
- **Native SSH**: one connection per host for the whole run, jump hosts shared, and
  `known_hosts` enforced (never learned). Hosts are measured in parallel (`VIGIA_PARALLEL`, 8),
  the guests of a Proxmox node one at a time, with the same `flock` + `/etc/pve` guard on the
  node. A full sweep of 53 targets takes about a minute instead of 3.5.
- **Notifications**: a long digest becomes a Mastodon thread instead of being cut at 490
  characters; every request checks the status, verifies TLS and retries. ntfy keeps one
  message per event with the same priorities, and takes an optional `NTFY_TOKEN`.
- **Heartbeat**: optional Uptime Kuma push after every run (`VIGIA_KUMA_PUSH_URL`), `down` when a
  notification failed.
- **Both languages**: `VIGIA_LANG=en` (default) or `pt`, which keeps bolha-watch's texts byte
  for byte; `WATCH_LABEL` names the digest.
- `watch.env` is read without a shell: plain `KEY=value` only.
- Channels come from goweb `notify` 0.9.0 (Mastodon, Mattermost, ntfy). ntfy now uses its JSON
  API (the topic never appears in a URL or an error) and needs an https `NTFY_URL`;
  `MATTERMOST_WEBHOOK` must be https too.
- Measured text cannot hurt the reader: an "@" in a measured value (mount name, HTTP body,
  command output) is defanged with a zero-width space so it mentions nobody (only
  `MASTODON_TARGET` is a real mention); Mattermost text has `<`, `>` and `&` escaped; control
  characters are dropped from every measured field; an HTTP check never shows the URL's
  userinfo or query string, not even in an error.
- `ack`, `unack`, `acks` and `import` refuse a directory without `hosts.list`, so an ack never
  lands in a `state.db` the timer does not read.
- It also carries what the deployed Bash copy had grown beyond 1.0.0: `vm:` targets through
  `qm guest exec`, the guard against a stuck `/etc/pve`, ntfy, and the per-site checks.
- The old `checks.d/40-xmpp.sh` is not ported: its host left the inventory long ago.
- The Bash script passes shellcheck (clean-up only).

## 1.0.0 — 2026-11-09

First versioned release; what vigia does today:

- One Bash script (`watch.sh`) that sweeps an inventory of hosts over SSH, locally, or inside
  Proxmox LXC containers (`pct exec`), with nothing installed on the hosts.
- Checks: SSH reachability, disk and inode usage per mount, sustained memory pressure, and 15-minute
  load against the CPU count. New checks are drop-in files in `checks.d/`.
- Alerts only on the OK→ALERT transition, a reminder every 6 hours while it lasts, and a recovery
  message, sent as a Mastodon DM and/or a Mattermost message.
- Per-host thresholds through profiles, acks to silence a known alert (with an optional expiry),
  and a quiet window during which the cron run does nothing.
- `--dry-run` (sends nothing) and `--no-notify` (a read-only table of the whole fleet).
