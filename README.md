# monitora

A **minimalist** proactive fleet watcher. One static binary that, on a timer (every ~20 min),
sweeps an inventory of hosts and **only nudges you when something crosses a threshold**: a full
disk, saturated memory, high load, a dead service, an expiring certificate. No Grafana, no
Prometheus, no Alertmanager: the alert arrives as a **Mastodon DM**, a **Mattermost** message
and/or an **ntfy** push. You see it, you fix it.

> Philosophy: objective and pragmatic. A solo operator doesn't need an observability stack;
> they need a reliable nudge when (and **only** when) something is worth a look.

**Formerly vigia.** Since 2.6.0 the project is called monitora, like its siblings
[atualiza](https://gitlab.gutocarvalho.net/open/bolha/atualiza),
[rastreia](https://gitlab.gutocarvalho.net/open/gcn/rastreia) and
[registra](https://gitlab.gutocarvalho.net/open/bolha/registra); "vigia" is now the name of the
family and of its central dashboard. The binary and the image are `monitora`; the settings keep
their names (`VIGIA_*` variables, `vigia.yaml`), so an existing install only changes the binary's
path and the image.

Works on any infrastructure you can reach over SSH, plus local checks and Proxmox guests (LXC
through `pct exec`, VMs through `qm guest exec`). Nothing to install on the hosts.

monitora 2.x is the Go port of the original Bash script (1.x). It reads the same `hosts.list`,
`profiles.d/` and `watch.env`, keeps the same state machine, and sends the same messages. The
Bash files stay in the repository for one release, as the rollback path and as the oracle the
state-machine tests run against; they go in 2.2.

## Contents

- [What it checks](#what-it-checks)
- [Anti-noise](#anti-noise)
- [Commands](#commands)
- [ACK / silence](#ack--silence)
- [Inventory and profiles](#inventory-and-profiles)
- [Declared checks (`checks.toml`)](#declared-checks-checkstoml)
- [Remote execution](#remote-execution)
- [Notifications](#notifications)
- [API (`monitora serve`)](#api-monitora-serve)
- [Configuration (`watch.env`)](#configuration-watchenv)
- [Deploy](#deploy)
- [Moving from the bash version](#moving-from-the-bash-version)
- [Architecture](#architecture)
- [Testing and security](#testing-and-security)
- [License](#license)

## What it checks

Built in, on every host:

| Check | Alerts when | Detail |
|-------|-------------|--------|
| `reach` | host doesn't answer | runs first; when it fails, the other checks skip the host |
| `disk`  | usage ≥ `DISK_PCT` (85%) on a real mount | per mount; ignores tmpfs, overlay and other pseudo filesystems |
| `inode` | inode usage ≥ `DISK_INODE_PCT` (85%) | a "full" disk is sometimes inodes |
| `mem`   | usage ≥ `MEM_PCT` (90%) **for** `MEM_MIN_DURATION` (15 min) | (MemTotal − MemAvailable) / MemTotal |
| `load`  | `load15` > `nproc` × `LOAD_FACTOR` | the 15-min average is "sustained" already |

Declared per site in `checks.toml` (see below): systemd units, listening ports, HTTP endpoints,
validating resolvers (dig) and certificate expiry.

## Anti-noise

A state machine per `host + check + subject` (OK → PENDING → ALERTING):

- **Notifies only on the transition** to ALERTING, not on every run.
- **Holds** (`min_duration`): PENDING until the condition lasted long enough; if it clears
  first, nothing is sent.
- **Reminds** of a still-active alert every `RENOTIFY` (6 h).
- **Sends a recovery** (✅) when it is back to normal.
- **Forgets** state keys that stopped being measured (a removed mount, a removed host) after
  `VIGIA_GC_RUNS` runs (72 ≈ one day at 20 min). Keys of a host that is down, or of a check that
  could not run, are kept.

## Commands

```sh
monitora run                  # one sweep: state machine + notifications (the timer runs this)
monitora run --dry-run        # the same, but prints the digest instead of sending it
monitora report               # read-only table of the whole fleet: no state, no lock, no messages
monitora ack <label> <check> <subject> [mute|daily|weekly|hourly|<sec>] [<Nd|Nh|Nm|Ns>]
monitora unack <label> <check> <subject>
monitora acks                 # list the acks
monitora import               # import the bash version's state/ and acks/
monitora config               # validate every input file (prints no secret)
monitora version
```

Every command takes `--dir DIR` (default `$VIGIA_DIR`, else the current directory): the directory
with `hosts.list`, `profiles.d/`, `checks.toml`, `watch.env` and `state.db`.

`ack`, `unack`, `acks` and `import` refuse a directory without `hosts.list`. `run` takes a single-instance lock (`DIR/.lock`, the same file the bash version used) and does
nothing inside the quiet window (`QUIET_START`–`QUIET_END`). `--dry-run` still updates
`state.db`, as the bash `--dry-run` did: run it against a copy when comparing. `report` is
read-only: run it from anywhere, any time.

```
$ monitora report
HOST    CHECK  SUBJECT  STATUS  ACK       INFO
-----------------------------------------------
db-1    disk   /opt     ALERT   ACK:mute  88% used (limit 85%) — free 9.0GiB

web-1   reach  ssh      OK                ssh ok
web-1   disk   /        OK                31% used
...
40 lines — 39 OK, 1 ALERT (1 in ACK)  (2026-12-15 10:00:00)
```

## ACK / silence

When you **already know** about an alert, silence it without taking it off the radar. An ack only
mutes the channels: the alert stays in `report`, tagged `ACK:...`.

```sh
monitora ack proxmox-1 disk /var/lib/vz mute        # full silence
monitora ack proxmox-1 disk /var/lib/vz daily       # remind once a day instead of every 6 h
monitora ack proxmox-1 disk /var/lib/vz daily 30d   # ...and the ack expires in 30 days
monitora unack proxmox-1 disk /var/lib/vz
monitora acks
```

An acked alert does not send its first message; `mute` also swallows the recovery. The ack
**clears itself** when the alert recovers (the next break is news again) or when it expires.

## Configuration file (`vigia.yaml`)

Since 2.3, one file holds the settings, thresholds, profiles, hosts, checks and permanent acks
([decision 0005](docs/decisions/0005-vigia-yaml.md)); a pipeline can write it. Copy
[`vigia.yaml.example`](vigia.yaml.example) to `vigia.yaml` (gitignored), or convert what you
have:

```sh
monitora config import --dir DIR > /tmp/vigia.yaml   # prints; writes nothing
# review it, move it to DIR/vigia.yaml, remove the variables it lists from watch.env
monitora config --dir DIR                             # says which source is in use
```

- Precedence: defaults < environment < `watch.env` < `vigia.yaml` < profile. Secrets, file
  paths, `VIGIA_DB`, `VIGIA_LISTEN` and the notification channels (URLs, targets, tokens) stay
  in `watch.env`, so a broken file can still alert; any other key is refused.
- Acks in the file are permanent and read-only: a recovery does not clear them and
  `ack`/`unack` refuse them (`monitora acks` marks them `(vigia.yaml)`). Acks from the CLI stay in
  the database, editable.
- A broken file does not stop the watch: `run` goes on with the last file it accepted
  (`DIR/.vigia.yaml.lastgood`) and alerts "vigia.yaml refused", every 6 hours until it is fixed;
  the reason is in the log. With no good copy the run does not happen, but it alerts and the
  heartbeat goes down.
- `serve` re-reads the file on each request; `GET /api/v1/config` says which source it uses.

Without `vigia.yaml` the files below are read as before (deprecated; removed in a later major
version).

## Inventory and profiles

`hosts.list`: one host per line, `alias [label] [profile]`; `#` comments.

- `local`: the runner itself (its label is `hostname -s` unless given).
- `<ssh-alias>`: resolved from `~/.ssh/config` (direct, or through a `ProxyJump`).
- `lxc:<node>:<vmid>`: an LXC container, through `pct exec` on the Proxmox node (no sshd or key
  inside the container).
- `vm:<node>:<vmid>`: a VM, through `qm guest exec` (needs the qemu guest agent).

Column 3 names a profile, `profiles.d/<name>.conf`, which overrides thresholds for that host.
Precedence: defaults < environment < `watch.env` < profile. A profile may only set the
thresholds: `DISK_PCT DISK_INODE_PCT MEM_PCT MEM_MIN_DURATION LOAD_FACTOR REACH_MIN_DURATION RENOTIFY`.

```sh
# hosts.list
db-1           db-1                       # no column 3 = default
lxc:pve1:166   chat        lxc-host-load  # LXC without lxcfs loadavg: sees the node's load
```
```sh
# profiles.d/lxc-host-load.conf
LOAD_FACTOR=40
```

## Declared checks (`checks.toml`)

Site-specific checks are configuration, not code. Copy
[`checks.toml.example`](checks.toml.example) to `checks.toml` (gitignored: it names your hosts
and URLs). Each `[[check]]` has a `name` (the CHECK column), a `type`, the `hosts` it runs on
(label or alias, `local`, `*`) and optional `ok`/`bad` message templates:

| type | measures | on |
|------|----------|----|
| `unit` | `systemctl is-active` per unit | the host |
| `port` | a TCP port in `ss -ltn` | the host |
| `cert` | days until a PEM file expires (`file`), or a TLS endpoint's (`connect`) | the host / the runner |
| `dig` | NOERROR **and** the AD flag from a resolver (`server`, `port`, `query`) | the host |
| `http` | status and/or body text of a URL (TLS verified, no redirects) | the runner |

Checks run after the built-ins, in file order.

## Remote execution

- **Native SSH** (`golang.org/x/crypto/ssh`): one connection per host for the whole run, reused
  by all its checks; a jump host is dialled once and shared. From `~/.ssh/config` it reads
  `HostName`, `Port`, `User`, `IdentityFile`, `ProxyJump` (one hop), `HostKeyAlias` and
  `AddressFamily`; `ProxyCommand`, `Match` and `Include` are refused rather than ignored.
  `SSH_TIMEOUT` is the connect timeout for every host, `RUN_TIMEOUT` the ceiling per command.
- **Host keys are enforced**: `~/.ssh/known_hosts` is read, never written. An unknown or changed
  key fails the connection (monitora does not do `accept-new`; connect once with `ssh` to add a
  host). Entries with key types x/crypto cannot read (for instance `ssh-mldsa44-ed25519`) are
  skipped; a host known *only* by such a key cannot be verified.
- **Proxmox guests** keep the bash guard on the node: one `flock` per command on
  `/run/bolha-watch/pve.lock`, a short probe of the guest's config in `/etc/pve`, and a
  `timeout` on `pct`/`qm`. When the guard reports the node stuck (exit 75) or a command times
  out, the node is marked for the rest of the run: its other guests are not tried, and their
  `reach` says the node's `/etc/pve` is stuck.
- **Parallelism**: `VIGIA_PARALLEL` hosts at a time (8); the guests of one node always run one
  at a time (so the run never waits on its own lock). Output order never depends on timing.

## Notifications

- **Digest** to Mattermost (one message) and Mastodon (a DM to `MASTODON_TARGET`; a long digest
  becomes a thread of posts of at most `MASTODON_MAX_CHARS`, never truncated).
- **ntfy**: one message per event; urgent for a host down, a service or port, or a disk/inode at
  95% or more; high for load, memory and disks below 95%; recoveries at default priority.
- The channels are goweb `notify`'s: every request checks the HTTP status, verifies TLS and
  retries (the Kuma push once). ntfy and Mattermost need https. A channel that fails does not
  stop the others, and `run` exits 1.
- Measured text is made harmless before it is sent: "@" gets a zero-width space (no mention
  but `MASTODON_TARGET`), Mattermost text has `<`, `>`, `&` escaped, control characters are
  dropped, and HTTP checks never show a URL's userinfo or query string.
- **Heartbeat**: with `VIGIA_KUMA_PUSH_URL`, every run (and every skipped run in the quiet window)
  pings an Uptime Kuma push monitor, `down` when a notification failed. Set the monitor's
  interval above the timer's period.

## Central platform (vigia)

monitora can also report to [vigia](https://gitlab.gutocarvalho.net/open/gcn/vigia), the
family's dashboard that shows each organization's apps in one place. After every run (in the
quiet window too, with the state as stored) it sends its state: the counts (hosts, checks,
keys, alerting, pending, acked) and each key that is not OK, with its host, check, subject,
state, since, ack mode and the short message. Never the detail (command output, HTTP bodies),
and nothing of the hosts' credentials. The connection goes out from monitora; vigia never
reaches into the network.

```yaml
settings:
  vigia_central:
    url: https://vigia.example
    token_env: VIGIA_CENTRAL_TOKEN   # the variable with the installation's token, in watch.env
  instance: monitora (main)          # how vigia names this installation (default: the host name)
```

or, in watch.env, `VIGIA_CENTRAL_URL`, `VIGIA_CENTRAL_TOKEN_ENV` and `VIGIA_INSTANCE_NAME`. The
token comes from vigia (an installation of the `monitora` component). It is read only from the
variable named, which must start with `VIGIA_CENTRAL_`, and it is sent only to that URL. The
queue lives in monitora's database: what vigia did not take (vigia down, a network failure) goes
with the next run. Errors are logged and never fail a run.

## API (`monitora serve`)

`monitora serve` is a read-only JSON API over what `run` stored, so other apps can ask what is
wrong in the fleet. It follows the family's API standard (open/gcn/goweb,
`docs/api-standard.md`) like cve-watch, atualiza and updates. **The contract is
[`openapi.yaml`](openapi.yaml)** (OpenAPI 3.1), also served at `GET /api/v1/openapi.json`; a test
fails when a route and the document differ ([decision 0003](docs/decisions/0003-read-only-api.md)).

| Route | Returns |
|---|---|
| `GET /api/v1/hosts` | the inventory, each host with the worst state of its keys |
| `GET /api/v1/problems` | what is not OK now: ALERTING first, then PENDING, with any ack |
| `GET /api/v1/states?host=&check=&state=&limit=&offset=` | every stored key, with `total` |
| `GET /api/v1/checks` | the built-ins and the declared checks (URLs without user, password or query) |
| `GET /api/v1/acks` | the acks active now |
| `GET /api/v1/health` | `database` and `last_run` (degraded after `VIGIA_LATE_MINUTES`, or when notifications failed) |

Every route needs a token. One token per consumer, named after it:

```sh
monitora token add cve-watch --days 365 --dir DIR   # prints it once: put it straight in the vault
monitora token list --dir DIR
monitora token revoke <id> --dir DIR
curl -sS -H "Authorization: Bearer $VIGIA_API_TOKEN" http://monitora-api:8080/api/v1/problems
```

`serve` never takes the lock, measures or sends, and needs no `watch.env`. Without the panel
it holds no secret and only reads (a SQLite file per request; one read-only pool on
PostgreSQL). The image
(`registry.gutocarvalho.net/images/monitora:X.Y.Z-BUILD`) runs only `serve`:

```sh
# the database in its own directory (VIGIA_DB=$HOME/monitora/db/state.db in watch.env), so the
# container gets it read-write (SQLite's WAL needs the -shm file) and nothing else of DIR
docker run -d --name monitora-api --restart unless-stopped --read-only --cap-drop ALL \
  --security-opt no-new-privileges --user "$(id -u):$(id -g)" \
  -v "$HOME/monitora/db:/data/db" -v "$HOME/monitora/vigia.yaml:/data/vigia.yaml:ro" \
  -e VIGIA_DB=/data/db/state.db -e VIGIA_TOKENS=/data/db/tokens.json \
  --network apps -p 127.0.0.1:8096:8080 registry.gutocarvalho.net/images/monitora:X.Y.Z-BUILD
docker exec monitora-api /monitora token add cve-watch
```

(With the older files, mount `hosts.list` and `checks.toml` read-only instead of `vigia.yaml`.)
For the panel add its variables (secrets from a file only root reads) and keep the accounts on
the writable mount:

```sh
  --env-file "$HOME/monitora/panel.env" \      # VIGIA_BASE_URL, VIGIA_AUTH, VIGIA_SECRET, VIGIA_AUTH_KEY...
  -e VIGIA_USERS_FILE=/data/db/users.json \
docker exec -i monitora-api /monitora user add ana editor --password-stdin < pw.txt
```

Plain HTTP on a private network: other apps reach it by container name; anything that crosses
hosts goes through your edge with TLS.

### The panel, and the writes

With `VIGIA_BASE_URL` set, `serve` also has a panel ([decision 0006](docs/decisions/0006-panel-and-writes.md)),
in pt and en, in the look of the family (open/gcn/ui): the overview (tiles, the last run, the
problems), hosts, states with filters, acks, checks, where the configuration comes from and,
read only, where runs notify (each `run` records its channels on or off and their server, never a
token, a webhook path or a topic: `serve` has no `watch.env` to read them from).
Sign-in is goweb's, with the family's variables (`VIGIA_AUTH=local`, `VIGIA_SECRET`,
`VIGIA_AUTH_KEY`, 32+ characters each; `VIGIA_AUTH=oidc` or `mastodon` work too):

```sh
monitora user add ana editor --dir DIR     # viewer reads; editor acks and asks for runs; admin manages accounts
```

Editors ack a problem (mode and how long), remove a database ack and press **Run now**. What
`vigia.yaml` holds is shown locked. The API writes the same, with scoped tokens:

| Route | Scope | Does |
|---|---|---|
| `POST /api/v1/acks` `{"key","mode","for"}` | `acks:write` | ack a stored key (404 unknown, 409 in vigia.yaml) |
| `DELETE /api/v1/acks/{key}` | `acks:write` | remove a database ack |
| `POST /api/v1/runs` | `runs:write` | ask for a run now (one waits at most; 429 within 5 minutes of a requested run) |

```sh
monitora token add claude --scope acks:write --scope runs:write --dir DIR
```

With the panel on, **API** in its menu (`/api-docs`) documents every route and, signed in,
makes your own read token (1, 7 or 30 days, shown once; listed and revoked there; decision 0007).

"Run now" is a request in the database; the runner host answers it with a second timer:

```sh
* * * * *    monitora run --if-requested --dir DIR    # silent unless a run was asked for
*/20 * * * * monitora run --dir DIR
```

A requested run ignores the quiet window; the regular timer keeps it. With PostgreSQL both
sides share the request; with SQLite, the container needs the database file read-write.

## Configuration (`watch.env`)

The settings below marked in [`vigia.yaml.example`](vigia.yaml.example) may also go in
`vigia.yaml` (which wins); secrets and paths only here. Plain `KEY=value` lines (read without a shell; anything that needs expansion is refused). See
[`watch.env.example`](watch.env.example).

| Var | Default | Description |
|-----|---------|-------------|
| `MASTODON_URL`, `MASTODON_TOKEN`, `MASTODON_TARGET` | — | Mastodon DM channel (off when the token is empty) |
| `MASTODON_MAX_CHARS` | `500` | post size for the thread |
| `MATTERMOST_WEBHOOK` | — | incoming webhook, https (off when empty) |
| `NTFY_URL`, `NTFY_TOPIC`, `NTFY_TOKEN` | — | ntfy channel, https (off when the topic is empty) |
| `DISK_PCT` / `DISK_INODE_PCT` | `85` | disk / inode threshold |
| `MEM_PCT` / `MEM_MIN_DURATION` | `90` / `900` | memory threshold / hold (s) |
| `LOAD_FACTOR` | `1.0` | factor over `nproc` |
| `REACH_MIN_DURATION` | `0` | hold before a host down alerts (s) |
| `RENOTIFY` | `21600` | reminder interval (s) |
| `QUIET_START` / `QUIET_END` | — | `HH:MM` window in which `run` does nothing |
| `SSH_TIMEOUT` / `RUN_TIMEOUT` | `10` / `90` | connect timeout / per-command ceiling (s) |
| `PVE_PROBE_TIMEOUT` / `PVE_EXEC_TIMEOUT` / `PVE_LOCK_WAIT` | `5` / `60` / `20` | Proxmox guard (s) |
| `VIGIA_LANG` | `en` | `en` or `pt`, for alerts, report and log |
| `WATCH_LABEL` | `monitora` | name in the digest header |
| `VIGIA_PARALLEL` | `8` | hosts measured at once |
| `VIGIA_GC_RUNS` | `72` | forget keys not seen for N runs (`0` = never) |
| `VIGIA_KUMA_PUSH_URL` | — | heartbeat after each run |
| `VIGIA_CENTRAL_URL`, `VIGIA_CENTRAL_TOKEN_ENV` | — | report to vigia ([Central platform](#central-platform-vigia)); the token in the variable named, `VIGIA_CENTRAL_*` |
| `VIGIA_INSTANCE_NAME` | the host name | how vigia names this installation |
| `VIGIA_LISTEN` | `:8080` | `serve`'s address |
| `VIGIA_TOKENS` | `DIR/tokens.json` | the API's tokens |
| `VIGIA_LATE_MINUTES` | `45` | `serve`'s health degrades when the last run is older |
| `VIGIA_BASE_URL` | empty | the panel's public URL; empty = no panel and no writes |
| `VIGIA_AUTH` | `mastodon` | the panel's sign-in: `local`, `oidc` or `mastodon` (goweb's variables: `VIGIA_INSTANCE`, `VIGIA_OIDC_ISSUER`, `VIGIA_CLIENT_ID`, `VIGIA_CLIENT_SECRET`, `VIGIA_ROLES`) |
| `VIGIA_SECRET`, `VIGIA_AUTH_KEY` | — | 32+ characters each: cookies, and (local) TOTP secrets. Secrets |
| `VIGIA_USERS_FILE` | `DIR/users.json` | local accounts (`monitora user`) |
| `VIGIA_TOTP_LEVEL` | `admin` | local: TOTP required from this level up (`viewer`, `editor`, `admin`, `off`) |
| `VIGIA_SESSION_TTL` | `4h` | how long a sign-in lasts |
| `VIGIA_TRUSTED_PROXIES` | empty | whose `X-Forwarded-For` to believe: the address the edge connects from, as the container sees it. Used by the sign-in and by the API's failure limit (without it every caller behind the proxy shares one address) |
| `VIGIA_DB` | `DIR/state.db` | the state: a SQLite file or a `postgres://` DSN ([decision 0004](docs/decisions/0004-postgresql-state.md)) |
| `VIGIA_CONFIG` | `DIR/vigia.yaml` | the configuration file ([decision 0005](docs/decisions/0005-vigia-yaml.md)) |
| `WATCH_HOSTS`, `VIGIA_CHECKS`, `VIGIA_LOG` | `DIR/…` | file locations (`VIGIA_LOG=-` = stderr only) |
| `VIGIA_SSH_CONFIG`, `VIGIA_KNOWN_HOSTS` | `~/.ssh/…` | ssh files |

## Deploy

### Docker image

Public: pulling needs no account. The image is
[`registry.gutocarvalho.net/images/monitora`](https://gitlab.gutocarvalho.net/images/monitora/container_registry).
Each build is tagged `X.Y.Z-BUILD` (immutable: pin this one), `X.Y.Z` and `latest`; the
versions are in the [CHANGELOG](CHANGELOG.md).

```sh
docker pull registry.gutocarvalho.net/images/monitora:latest
```

```sh
# on the runner (outside the infrastructure it watches)
install -m 0755 monitora-X.Y.Z-BUILD-linux-amd64 ~/bin/monitora     # the CI artifact
mkdir -p ~/monitora && cd ~/monitora
cp watch.env.example watch.env && chmod 600 watch.env         # channels
cp hosts.list.example hosts.list                              # inventory
cp checks.toml.example checks.toml                            # optional
monitora config --dir ~/monitora && monitora report --dir ~/monitora
crontab -e   # */20 * * * * $HOME/bin/monitora run --dir $HOME/monitora >/dev/null 2>&1
```

The log goes to `DIR/watch.log`.

## Moving from the bash version

Same directory, same files. Never run both in notifying mode.

```sh
cd ~/watch                                      # the bash version's directory
cp checks.toml.example checks.toml              # declare what checks.d/4x-*.sh did
monitora config --dir .                            # every file reads cleanly
monitora import --dir .                            # state/ and acks/ → state.db (they stay as they were)
monitora run --dir . --dry-run                     # against a copy, to see the digest
crontab -e                                      # swap watch.sh for: monitora run --dir ...
```

To keep the old texts, set `VIGIA_LANG=pt` and `WATCH_LABEL=<old name>` in `watch.env`.

**Moving the state to PostgreSQL** ([decision 0004](docs/decisions/0004-postgresql-state.md)):
an empty database, then, with the timer off:

```sh
cp state.db /tmp/state-before.db && monitora report --dir . > /tmp/before.txt
# watch.env wins over the environment: set VIGIA_DB=postgres://monitora:...@127.0.0.1:5432/monitora there
monitora import-sqlite --dir . /tmp/state-before.db
monitora report --dir . | diff /tmp/before.txt -     # the same table
```

If the database stops answering, `run` sends "state database unreachable" (every 6 hours while
it lasts, then a recovery) and the heartbeat goes down: watch the watcher with
`VIGIA_KUMA_PUSH_URL`.

## Architecture

**Why it exists.** A small fleet needs to hear about a full disk or a dead service before its
users do, without running a metrics stack to get there. monitora keeps no time series: it measures,
compares with the last state, and speaks only on a change.

**How a run works.**

1. Takes the run lock (`DIR/.lock`), so two runs never overlap.
2. Reads the inventory (`hosts.list` + `profiles.d/`), the declared checks (`checks.toml`) and
   `watch.env`.
3. Opens one SSH connection per host (in parallel, Proxmox guests one at a time per node) and
   runs the built-in checks (reach, disk and inodes, memory, load) and the declared ones (unit,
   port, http, dig, cert).
4. Feeds each measurement to the state machine: OK, PENDING (crossed once, wait for the hold),
   ALERT, renotify, recovery; acks mute or delay a known alert.
5. Sends one digest per run to the channels that are on (Mastodon thread, Mattermost, ntfy with
   one push per event), then, if set, a Kuma push saying the run happened.
6. Writes the new states and forgets keys not measured for `VIGIA_GC_RUNS` runs.

**Components and where data lives.**

| Part | Package | Data |
|---|---|---|
| CLI, lock, log | `main.go` | `DIR/watch.log`, `DIR/.lock` |
| Configuration | `internal/config` | `watch.env`, profiles (read as `KEY=value`, no shell) |
| Inventory | `internal/inventory` | `hosts.list` |
| SSH and Proxmox guard | `internal/remote` | `~/.ssh/config`, `~/.ssh/known_hosts` (read only) |
| Checks | `internal/checks` | `checks.toml` (site-specific, not versioned) |
| State and acks | `internal/state` | PostgreSQL or `DIR/state.db` (SQLite); `DIR/.store-down` while the database is down |
| Collection and report | `internal/sweep` | none |
| Alerts | `internal/alert` | sent through open/gcn/goweb `notify` |
| Texts | `internal/i18n` | en and pt |

Measured text from hosts is data: control characters are stripped where it is created, `@` is
defanged before any channel sees it, and URLs lose userinfo and query before they are shown.

## Testing and security

```sh
gofmt -l . && go vet ./... && go test ./...
```

The state machine is checked against the bash `report()` itself: `internal/sweep/testdata/oracle.sh`
drives `lib/common.sh` through the scenarios in `oracle.txt`, and the Go machine must print the
same (`oracle.golden`; CI also runs bash live). Digest and ntfy texts, the report table, the
Proxmox guard command and the SSH client (against an in-process server, ProxyJump included) have
tests too.

CI ([`.gitlab-ci.yml`](.gitlab-ci.yml)): the shared security stage from `open/gcn/ci-templates`
(betterleaks, govulncheck and trivy block; the rest informs), then vet, gofmt, the tests and
govulncheck. Changing the code, by hand or with a coding agent? Read [AGENTS.md](AGENTS.md)
first.

Found a vulnerability? Please write to contato@gutocarvalho.net instead of opening a public issue.

## License

[MIT](LICENSE)
