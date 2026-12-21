# monitora

A **minimalist** proactive fleet watcher: one static binary that, on a timer (every ~20 min),
sweeps your hosts over SSH and **only nudges you when something crosses a threshold** (a full
disk, saturated memory, high load, a dead service, an expiring certificate), as a **Mastodon DM**,
a **Mattermost** message and/or an **ntfy** push. No Grafana, no Prometheus, no Alertmanager. The
gutocarvalho.net fleet's panel is [monitora.gutocarvalho.net](https://monitora.gutocarvalho.net)
(sign-in only). monitora is part of the **vigia** stack, next to
[atualiza](https://gitlab.gutocarvalho.net/open/vigia/atualiza),
[rastreia](https://gitlab.gutocarvalho.net/open/vigia/rastreia) and
[registra](https://gitlab.gutocarvalho.net/open/vigia/registra), and reports to
[vigia](https://gitlab.gutocarvalho.net/open/vigia/centraliza), the stack's central dashboard.

## Contents

- [How it works](#how-it-works)
- [What it checks](#what-it-checks)
- [Anti-noise](#anti-noise)
- [Install](#install)
- [API](#api)
- [Commands](#commands)
- [ACK / silence](#ack--silence)
- [Configuration file (`vigia.yaml`)](#configuration-file-vigiayaml)
- [Inventory and profiles](#inventory-and-profiles)
- [Declared checks (`checks.toml`)](#declared-checks-checkstoml)
- [Remote execution](#remote-execution)
- [Notifications](#notifications)
- [The panel](#the-panel)
- [Central platform (vigia)](#central-platform-vigia)
- [Moving from the bash version](#moving-from-the-bash-version)
- [Architecture](#architecture)
- [Testing and security](#testing-and-security)
- [Development](#development)
- [Versions](#versions)
- [License](#license)

## How it works

> Philosophy: objective and pragmatic. A solo operator doesn't need an observability stack;
> they need a reliable nudge when (and **only** when) something is worth a look.

monitora has two halves that share one database:

- **`monitora run`** is the watcher. A timer starts it on a runner host (outside the
  infrastructure it watches). It reads your hosts and checks from `vigia.yaml`, measures each
  host over SSH (plus local checks and Proxmox guests through `pct exec` / `qm guest exec`),
  compares with the last state and sends a message only when a state changes. Nothing is
  installed on the hosts.
- **`monitora serve`** is the API and, optionally, a web panel. It reads what `run` stored and
  never measures or sends: the hosts, what is wrong now, the acks, the last run. In the panel,
  editors ack a problem or press **Run now**.

`serve` ships as a container image; `run` stays on the host because it needs your SSH keys, which
never go into a container.

## What it checks

Built in, on every host:

| Check | Alerts when | Detail |
|-------|-------------|--------|
| `reach` | host doesn't answer | runs first; when it fails, the other checks skip the host |
| `disk`  | usage ≥ `DISK_PCT` (85%) on a real mount | per mount; ignores tmpfs, overlay and other pseudo filesystems |
| `inode` | inode usage ≥ `DISK_INODE_PCT` (85%) | a "full" disk is sometimes inodes |
| `mem`   | usage ≥ `MEM_PCT` (90%) **for** `MEM_MIN_DURATION` (15 min) | (MemTotal − MemAvailable) / MemTotal |
| `load`  | `load15` > `nproc` × `LOAD_FACTOR` | the 15-min average is "sustained" already |

Declared in `vigia.yaml` (see [Declared checks](#declared-checks-checkstoml)): systemd units,
listening ports, HTTP endpoints, validating resolvers (dig) and certificate expiry.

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

## Install

monitora runs on any Linux host with Docker. [`docker-compose.yml`](docker-compose.yml) brings
`monitora serve` (the API and the panel) and PostgreSQL; `monitora run` goes in the same host's
crontab and writes to that PostgreSQL. Set aside half an hour.

### 1. What you need

- **Hosts reachable over SSH** from the runner host, with an account that can read `/proc`, run
  `df`, `systemctl` and `ss` (no root needed; Proxmox guests need root on the node for `pct` and
  `qm`). Nothing is installed on them.
- **An SSH key without a passphrase** for that account (cron has no agent), and each host's key
  in the runner's `~/.ssh/known_hosts` (monitora never writes it).
- **At least one channel** to hear from it: a Mastodon bot account, a Mattermost incoming
  webhook or an ntfy topic (step 3).
- **One address behind HTTPS** for the panel (e.g. `monitora.example.org`); the sign-in cookie
  needs HTTPS. Without a panel the API still works (leave `VIGIA_BASE_URL` empty).
- **Docker** with compose on the runner host. `run` uses a linux/amd64 static binary (step 5).

```sh
git clone https://gitlab.gutocarvalho.net/open/vigia/monitora.git && cd monitora
cp .env.example .env                              # passwords and the panel: read by docker compose
cp vigia.yaml.example vigia.yaml                  # your hosts, checks and thresholds
cp watch.env.example watch.env && chmod 600 watch.env   # run's secrets: database and channels
```

Fill `.env`: each password with `openssl rand -hex 24`, `VIGIA_SECRET` and `VIGIA_AUTH_KEY` with
`openssl rand -hex 32` (two different values), and `VIGIA_BASE_URL` with the panel's address. Compose pulls
`registry.gutocarvalho.net/images/monitora:latest` unless you set `MONITORA_IMAGE`; in production
pin the immutable `X.Y.Z-BUILD` tag there (see [Versions](#versions)).

### 2. The panel's sign-in

Pick one in `.env` with `VIGIA_AUTH`.

**Local accounts** (`VIGIA_AUTH=local`, the default in `.env.example`): accounts live in
`./data/monitora/users.json`, made from the command line after the first start (step 5):

```sh
docker compose exec monitora /monitora user add ana admin         # prints a random password once
docker compose exec -T monitora /monitora user add bia editor --password-stdin < pw.txt
docker compose exec monitora /monitora user list
```

`viewer` reads; `editor` also acks and asks for runs; `admin` also manages accounts. From
`VIGIA_TOTP_LEVEL` up (admin by default) the person sets up TOTP at the first sign-in.

**OIDC** (`VIGIA_AUTH=oidc`), with any provider (Zitadel, Keycloak, Authentik...):
1. In the provider, create a web application (confidential client, authorization code) with the
   redirect URI `https://monitora.example.org/auth/callback`.
2. Make it send the person's groups in the `groups` claim (or set `VIGIA_OIDC_ROLES_CLAIM`).
3. In `.env`: `VIGIA_OIDC_ISSUER`, `VIGIA_CLIENT_ID`, `VIGIA_CLIENT_SECRET`, and `VIGIA_ROLES`,
   which maps groups to levels: `monitora-admins=admin,monitora-editors=editor,monitora-viewers`
   (a group with no level is a viewer; anyone in no listed group can't sign in).
4. Check the issuer answers: `curl -s https://id.example.org/.well-known/openid-configuration`
   shows `"issuer"` equal to `VIGIA_OIDC_ISSUER`.

**Local accounts and the vigia sign-in together** (`VIGIA_AUTH_CONFIG`, a YAML file; then
leave `VIGIA_AUTH` empty). The login page offers both. People with a role in the organization
at vigia's sign-in (Zitadel) come in with that role; a role in any other organization opens
nothing:

```yaml
auth:
  providers:
    - id: local
      type: local
      label: Local account
      users_file: /data/db/users.json
      totp_level: editor
    - id: vigia
      type: oidc
      label: Vigia
      issuer: https://central.example.org
      client_id_env: VIGIA_CENTRAL_CLIENT_ID
      client_secret_env: VIGIA_CENTRAL_CLIENT_SECRET
      scopes: [openid, profile, email]
      roles_claim: "urn:zitadel:iam:org:project:<project id>:roles"
      roles_org: "<the organization's id at Zitadel>"
      roles: {owner: admin, admin: admin, editor: editor, viewer: viewer}
```

At Zitadel, the panel is a web application in vigia's project, with the redirect URI
`https://monitora.example.org/auth/callback`, the post-logout URI `https://monitora.example.org/`
and the roles asserted in the ID token. Someone who signed in to vigia moments before goes
straight in; how long that holds is the login policy's check lifetimes at Zitadel.

### 3. Notification channels

They go in `watch.env`, read only by `run` (`serve` never holds them). Turn on as many as you
like; a channel with an empty token, webhook or topic is off.

**Mastodon DM.** A bot account sends a DM to you:
1. Create the account (e.g. `@monitora`) on an instance and mark it as a bot in *Preferences →
   Profile*.
2. Signed in as the bot, *Preferences → Development → New application*, name `monitora`, only
   the scope `write:statuses`. Open it and copy "Your access token".
3. In `watch.env`: `MASTODON_URL=https://example.social`, `MASTODON_TOKEN=<the token>`,
   `MASTODON_TARGET=<your handle on that instance>`.

**Mattermost.** *Integrations → Incoming Webhooks → Add Incoming Webhook*, pick the channel,
save, copy the URL into `MATTERMOST_WEBHOOK`.

**ntfy.** Pick a random topic (`openssl rand -hex 12`; on a public server the topic is the
secret) and set `NTFY_URL` and `NTFY_TOPIC`. If your server needs an account, make an access token
(*Account → Access tokens*, or `ntfy token add <user>` on the server) for `NTFY_TOKEN`. Subscribe
to the topic in the ntfy app.

| Variable | For | Required | Test (expect) |
|---|---|---|---|
| `MASTODON_TOKEN` | the bot's DMs (scope `write:statuses`) | one channel at least | `curl -s -H "Authorization: Bearer $MASTODON_TOKEN" $MASTODON_URL/api/v1/accounts/verify_credentials` (the bot's account; 401: wrong token) |
| `MATTERMOST_WEBHOOK` | the digest in a channel | one channel at least | `curl -s -H 'Content-Type: application/json' -d '{"text":"monitora test"}' $MATTERMOST_WEBHOOK` (`ok`, and the message) |
| `NTFY_TOPIC`, `NTFY_TOKEN` | one push per event; the token only if the server asks | one channel at least; token optional | `curl -s -H "Authorization: Bearer $NTFY_TOKEN" -d 'monitora test' $NTFY_URL/$NTFY_TOPIC` (JSON with an `id`, and the push) |
| `VIGIA_KUMA_PUSH_URL` | heartbeat after each run (Uptime Kuma push monitor) | optional | `curl -s "$VIGIA_KUMA_PUSH_URL?status=up&msg=test"` (`{"ok":true}`) |
| `VIGIA_CENTRAL_TOKEN` | reporting to vigia ([Central platform](#central-platform-vigia)) | optional | `watch.log` has no `vigia central:` line after the next run |
| `VIGIA_SECRET`, `VIGIA_AUTH_KEY` (`.env`) | the panel's cookies and TOTP secrets | with the panel | `docker compose logs monitora` says "serving the panel" |
| `VIGIA_CLIENT_SECRET` (`.env`) | OIDC sign-in | with `VIGIA_AUTH=oidc` | signing in at `/login` works |

### 4. The hosts

Give `run` its own key, put it on each host and accept each host key once, by hand:

```sh
ssh-keygen -t ed25519 -N '' -f ~/.ssh/monitora -C monitora
ssh-copy-id -i ~/.ssh/monitora.pub monitor@web-1.example.org
cat >> ~/.ssh/config <<'EOF'
Host web-1
  HostName web-1.example.org
  User monitor
  IdentityFile ~/.ssh/monitora
EOF
ssh web-1 true            # answers "yes" once: the key goes to ~/.ssh/known_hosts
```

Then list the hosts and checks in `vigia.yaml` (the aliases are your `~/.ssh/config` hosts; see
[Configuration file](#configuration-file-vigiayaml)). The same file is mounted read-only into
`serve`, which shows it in the panel.

### 5. Start

```sh
docker compose up -d
docker compose logs monitora    # "monitora X serving the panel and the API on :8080"
curl -s http://127.0.0.1:8080/healthz     # ok
```

Point your reverse proxy at `127.0.0.1:8080` for `VIGIA_BASE_URL`, and set
`VIGIA_TRUSTED_PROXIES` in `.env` to the address it connects from, as the container sees it
(`docker compose up -d` again after). Then:
1. Make the first account (step 2) and sign in at `/login`.
2. Open **API** in the menu (`/api-docs`) and make a token (see [API](#api)), or from the
   command line: `docker compose exec monitora /monitora token add my-script --days 90`.

**Schedule `run`.** It runs on the host, from the same directory (`--dir .` reads `watch.env`
and `vigia.yaml` there). Take the binary out of the same image `serve` runs, or build it with Go 1.26
(`CGO_ENABLED=0 go build -o monitora .`). The image is linux/amd64 only: on another
architecture, build it.

```sh
id=$(docker create "${MONITORA_IMAGE:-registry.gutocarvalho.net/images/monitora:latest}")
docker cp "$id":/monitora ./monitora && docker rm "$id"
```

In `watch.env`, point it at compose's PostgreSQL (the password is `.env`'s
`MONITORA_DB_PASSWORD`; the port is `POSTGRES_PORT`, 5432 by default):

```sh
VIGIA_DB=postgres://monitora:<MONITORA_DB_PASSWORD>@127.0.0.1:5432/monitora?sslmode=disable
```

Check, then add the timers (`crontab -e`):

```sh
./monitora config --dir .       # every file reads cleanly, which channels are on
./monitora report --dir .       # measures every host and prints the table: no state, no messages
```

```sh
*/20 * * * * cd /opt/monitora && ./monitora run --dir . >/dev/null 2>&1
* * * * *    cd /opt/monitora && ./monitora run --if-requested --dir . >/dev/null 2>&1   # the panel's "Run now"
```

(Use the directory you cloned into.) The first run creates the tables; the log goes to
`watch.log`, and the panel's overview shows the last run. Don't test with `run --dry-run` on the
real database: it sends nothing but stores the states, so those alerts would never be sent.

### Upgrading

Change `MONITORA_IMAGE` in `.env` to the new release
(`registry.gutocarvalho.net/images/monitora:X.Y.Z-BUILD`; see [CHANGELOG](CHANGELOG.md)), run
`docker compose up -d`, and copy the binary out of the new image again (step 5) for `run`. `run`
migrates the PostgreSQL tables at its next start; `serve` only reads them. A major version may
change `vigia.yaml` or `watch.env`: the CHANGELOG says how.

### Settings

`run` reads [`watch.env.example`](watch.env.example) (secrets, paths, channels) and
[`vigia.yaml.example`](vigia.yaml.example) (everything else, which wins); both are commented.
Compose reads [`.env.example`](.env.example) and gives `serve` its variables. Precedence:
defaults < environment < `watch.env` < `vigia.yaml` < profile. `watch.env` is plain `KEY=value`
lines, read without a shell (anything that needs expansion is refused). The settings below marked
in `vigia.yaml.example` may also go in `vigia.yaml`; secrets and paths only in `watch.env` or the
environment.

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
| `VIGIA_AUTH` | `mastodon` | the panel's sign-in: `local`, `oidc` or `mastodon` (goweb's variables: `VIGIA_INSTANCE`, `VIGIA_OIDC_ISSUER`, `VIGIA_CLIENT_ID`, `VIGIA_CLIENT_SECRET`, `VIGIA_ROLES`); compose defaults to `local` |
| `VIGIA_SECRET`, `VIGIA_AUTH_KEY` | — | 32+ characters each: cookies, and (local) TOTP secrets. Secrets |
| `VIGIA_USERS_FILE` | `DIR/users.json` | local accounts (`monitora user`) |
| `VIGIA_SESSIONS_FILE` | `sessions.json` beside `VIGIA_TOKENS` | the panel's sessions ended by sign-out, so a copied cookie stays refused after a restart; must be writable by `serve` |
| `VIGIA_TOTP_LEVEL` | `admin` | local: TOTP required from this level up (`viewer`, `editor`, `admin`, `off`) |
| `VIGIA_SESSION_TTL` | `4h` | how long a sign-in lasts |
| `VIGIA_TRUSTED_PROXIES` | empty | whose `X-Forwarded-For` to believe: the address the edge connects from, as the container sees it. Used by the sign-in and by the API's failure limit (without it every caller behind the proxy shares one address) |
| `VIGIA_DB` | `DIR/state.db` | the state: a SQLite file or a `postgres://` DSN ([decision 0004](docs/decisions/0004-postgresql-state.md)) |
| `VIGIA_CONFIG` | `DIR/vigia.yaml` | the configuration file ([decision 0005](docs/decisions/0005-vigia-yaml.md)) |
| `WATCH_HOSTS`, `VIGIA_CHECKS`, `VIGIA_LOG` | `DIR/…` | file locations (`VIGIA_LOG=-` = stderr only) |
| `VIGIA_SSH_CONFIG`, `VIGIA_KNOWN_HOSTS` | `~/.ssh/…` | ssh files |

The image (`registry.gutocarvalho.net/images/monitora`, public) is distroless, runs as nonroot
(uid 65532) with a read-only filesystem, and runs only `serve`. In compose, `./data/monitora`
holds `tokens.json` and `users.json`, `./data/postgres` the database.

### Other ways to run

**The binary and cron, with SQLite.** No Docker and no panel: the state in `DIR/state.db`.

```sh
# on the runner (outside the infrastructure it watches)
install -m 0755 monitora-X.Y.Z-BUILD-linux-amd64 ~/bin/monitora     # the CI artifact, or go build
mkdir -p ~/monitora && cd ~/monitora
cp watch.env.example watch.env && chmod 600 watch.env         # channels
cp vigia.yaml.example vigia.yaml                              # hosts and checks
monitora config --dir ~/monitora && monitora report --dir ~/monitora
crontab -e   # */20 * * * * $HOME/bin/monitora run --dir $HOME/monitora >/dev/null 2>&1
```

**`serve` with `docker run`, on SQLite.** Keep the database in its own directory
(`VIGIA_DB=$HOME/monitora/db/state.db` in `watch.env`), so the container gets it read-write
(SQLite's WAL needs the -shm file) and nothing else of DIR; run it as the uid that owns the file:

```sh
docker run -d --name monitora-api --restart unless-stopped --read-only --cap-drop ALL \
  --security-opt no-new-privileges --user "$(id -u):$(id -g)" \
  -v "$HOME/monitora/db:/data/db" -v "$HOME/monitora/vigia.yaml:/data/vigia.yaml:ro" \
  -e VIGIA_DB=/data/db/state.db -e VIGIA_TOKENS=/data/db/tokens.json \
  -p 127.0.0.1:8080:8080 registry.gutocarvalho.net/images/monitora:X.Y.Z-BUILD
docker exec monitora-api /monitora token add my-script
```

(With the older files, mount `hosts.list` and `checks.toml` read-only instead of `vigia.yaml`.)
For the panel add its variables (secrets from a file only root reads) and keep the accounts on
the writable mount: `--env-file panel.env -e VIGIA_USERS_FILE=/data/db/users.json` (the sessions
ended by sign-out go beside `VIGIA_TOKENS`, here `/data/db/sessions.json`). With SQLite
a "Run now" from the panel needs the database file read-write in the container.

**Kubernetes.** Run the image as a Deployment with one replica: `vigia.yaml` in a ConfigMap
mounted at `/data/vigia.yaml`, the panel's secrets and `VIGIA_DB` (a PostgreSQL you provide) in a
Secret through `envFrom`, a small volume at `/data/db` for `tokens.json` and `users.json`, and your
ingress terminating TLS. `run` stays on a host with the SSH keys, pointed at the same database.

**From source.** `CGO_ENABLED=0 go build -o monitora .` (Go 1.26), then the steps above with
`./monitora`.

## API

Everything the panel reads is in the JSON API, under `/api/v1` on `serve`'s address, on goweb's
API standard (open/gcn/goweb, `docs/api-standard.md`), like rastreia, atualiza and registra.
**The contract is [`openapi.yaml`](openapi.yaml)** (OpenAPI 3.1), served at
`/api/v1/openapi.json`; a test fails when a route and the document differ
([decision 0003](docs/decisions/0003-read-only-api.md)). Without the panel the API only reads.

### Getting a token

Open **API** in the panel's menu (`/api-docs`). The page documents every route from the contract,
always, signed in or not. Signed in, the same page makes your own token (`vigia_...`, for 1, 7 or
30 days, read only), shows it once, and lists and revokes your tokens
([decision 0007](docs/decisions/0007-tokens-on-the-api-page.md)). Send it as
`Authorization: Bearer vigia_...`. Cookies never reach the API.

There are two kinds of token:
- **Personal**: made on `/api-docs`, read only.
- **Service**: made on the server, one per consumer, named after it. Only these can write:

```sh
docker compose exec monitora /monitora token add dashboard --days 365        # read
docker compose exec monitora /monitora token add bot --scope read --scope acks:write --scope runs:write
docker compose exec monitora /monitora token list
docker compose exec monitora /monitora token revoke <id>
```

| Scope | Lets the token |
|---|---|
| `read` (the default with no `--scope`) | read hosts, states, problems, checks, acks, config and health |
| `acks:write` | ack a problem and remove a database ack |
| `runs:write` | ask for a run now |

A token made with only write scopes can't read: add `--scope read` too. The writes exist only with
the panel on (`VIGIA_BASE_URL`).

### Endpoints

| | |
|---|---|
| `GET /api/v1/openapi.json` | The contract (OpenAPI 3.1), public; `/api-docs` shows it for people |
| `GET /api/v1/health` | Health in goweb's standard format: `database` and `last_run` (degraded after `VIGIA_LATE_MINUTES`, or when notifications failed; 503 when the database does not open) |
| `GET /api/v1/hosts` | The inventory, in its order, each host with the worst state of its keys |
| `GET /api/v1/problems` | What is not OK now: ALERTING first, then PENDING, with any ack |
| `GET /api/v1/states?host=&check=&state=&limit=&offset=` | Every stored key (host + check + subject), with `total` |
| `GET /api/v1/checks` | The built-in checks and the declared ones (URLs without user, password or query) |
| `GET /api/v1/acks` | The acks active now (`read_only` for those in `vigia.yaml`) |
| `GET /api/v1/config` | Where the configuration comes from, and where runs notify (never a token) |
| `POST /api/v1/acks` | `acks:write`. Ack a stored key: `{"key", "mode", "for"}`; `mode` is `mute` (default), `daily`, `weekly`, `hourly` or seconds, `for` e.g. `7d` (empty: until removed) |
| `DELETE /api/v1/acks/{key}` | `acks:write`. Remove a database ack |
| `POST /api/v1/runs` | `runs:write`. Ask for a run now; the runner's `run --if-requested` picks it up within a minute. One waits at most: asking again returns it with `created: false` |

### Errors

Errors come as `{"error": "code", "message": "..."}` (goweb's standard body; programs read
`error`, the message is for people). Every successful answer carries `version`. An unknown path
under `/api/` answers a JSON 404 (405 for a wrong method), after the token check.

| Status | Code | |
|---|---|---|
| 400 | `bad_parameter` | A query parameter out of range (`state`: OK, PENDING or ALERTING; `limit` 1-200) |
| 400 | `invalid` | The body isn't a JSON object with `key`, `mode` and `for`, or the mode or length is wrong |
| 401 | `unauthorized` | No token, or it expired or was revoked |
| 403 | `forbidden` | The token lacks the scope (`read`, `acks:write`, `runs:write`) |
| 404 | `not_found` | No such route, or no such key in the state |
| 405 | `method_not_allowed` | The route exists with another method (`Allow` says which) |
| 409 | `read_only` | The ack is in `vigia.yaml`: change the file |
| 429 | `too_many_attempts` | Too many bad tokens from one address |
| 429 | `too_soon` | A requested run finished less than 5 minutes ago |
| 500 | `internal` | Logged by monitora; the answer carries no detail |
| 503 | `unavailable` | The token store didn't answer; try again |

### Examples

```sh
TOKEN=vigia_...             # from /api-docs, kept in your vault
API=https://monitora.example.org/api/v1

curl -s -H "Authorization: Bearer $TOKEN" $API/health
curl -s -H "Authorization: Bearer $TOKEN" $API/problems
curl -s -H "Authorization: Bearer $TOKEN" "$API/states?state=ALERTING&limit=20"
curl -s -H "Authorization: Bearer $TOKEN" "$API/states?host=web-1"

# with a service token that has acks:write and runs:write
KEY=$(curl -s -H "Authorization: Bearer $TOKEN" $API/problems | jq -r '.problems[0].key')
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d "{\"key\": \"$KEY\", \"mode\": \"daily\", \"for\": \"7d\"}" $API/acks
curl -s -X DELETE -H "Authorization: Bearer $TOKEN" "$API/acks/$KEY"
curl -s -X POST -H "Authorization: Bearer $TOKEN" $API/runs
```

## Commands

```sh
monitora run                  # one sweep: state machine + notifications (the timer runs this)
monitora run --dry-run        # the same, but prints the digest instead of sending it
monitora run --if-requested   # a run only if the panel or the API asked for one (a minute timer)
monitora report               # read-only table of the whole fleet: no state, no lock, no messages
monitora ack <label> <check> <subject> [mute|daily|weekly|hourly|<sec>] [<Nd|Nh|Nm|Ns>]
monitora unack <label> <check> <subject>
monitora acks                 # list the acks
monitora import               # import the bash version's state/ and acks/
monitora import-sqlite <file> # copy a SQLite state.db into the empty PostgreSQL of $VIGIA_DB
monitora config               # validate every input file (prints no secret)
monitora config import        # print the vigia.yaml equivalent of the older files
monitora serve                # the API (and, with VIGIA_BASE_URL, the panel)
monitora token add|list|revoke   # the API's tokens
monitora user add|list|...       # the panel's local accounts
monitora version
```

Every command takes `--dir DIR` (default `$VIGIA_DIR`, else the current directory): the directory
with `watch.env`, `vigia.yaml` (or the older `hosts.list`, `profiles.d/`, `checks.toml`) and
`state.db`.

`ack`, `unack`, `acks` and `import` refuse a directory without an inventory. `run` takes a
single-instance lock (`DIR/.lock`, the same file the bash version used) and does nothing inside
the quiet window (`QUIET_START`–`QUIET_END`). `--dry-run` still updates the state, as the bash
`--dry-run` did: run it against a copy when comparing. `report` is read-only: run it from
anywhere, any time.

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
**clears itself** when the alert recovers (the next break is news again) or when it expires. The
panel and the API ack the same way.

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

The `hosts:` of `vigia.yaml`, or the older `hosts.list`: one host per line, `alias [label]
[profile]`; `#` comments.

- `local`: the runner itself (its label is `hostname -s` unless given).
- `<ssh-alias>`: resolved from `~/.ssh/config` (direct, or through a `ProxyJump`).
- `lxc:<node>:<vmid>`: an LXC container, through `pct exec` on the Proxmox node (no sshd or key
  inside the container).
- `vm:<node>:<vmid>`: a VM, through `qm guest exec` (needs the qemu guest agent).

Column 3 names a profile, `profiles.d/<name>.conf` (or `profiles:` in `vigia.yaml`), which
overrides thresholds for that host. A profile may only set the thresholds:
`DISK_PCT DISK_INODE_PCT MEM_PCT MEM_MIN_DURATION LOAD_FACTOR REACH_MIN_DURATION RENOTIFY`.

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

Site-specific checks are configuration, not code: the `checks:` of `vigia.yaml`, or the older
[`checks.toml.example`](checks.toml.example) copied to `checks.toml` (gitignored: it names your
hosts and URLs). Each check has a `name` (the CHECK column), a `type`, the `hosts` it runs on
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

## The panel

With `VIGIA_BASE_URL` set, `serve` also has a panel ([decision 0006](docs/decisions/0006-panel-and-writes.md)),
in pt and en, in the look of the family (open/base/ui): the overview (tiles, the last run, the
problems), hosts, states with filters, acks, checks, where the configuration comes from and,
read only, where runs notify (each `run` records its channels on or off and their server, never a
token, a webhook path or a topic: `serve` has no `watch.env` to read them from). Sign-in is
goweb's ([Install, step 2](#2-the-panels-sign-in)).

Editors ack a problem (mode and how long), remove a database ack and press **Run now**. What
`vigia.yaml` holds is shown locked. **API** in the menu (`/api-docs`) documents every route and,
signed in, makes your own read token.

"Run now" is a request in the database; the runner host answers it with the minute timer
(`monitora run --if-requested`, [Install, step 5](#5-start)). A requested run ignores the quiet
window; the regular timer keeps it. With PostgreSQL both sides share the request; with SQLite,
the container needs the database file read-write.

`serve` never takes the lock, measures or sends, and needs no `watch.env`. Without the panel it
holds no secret and only reads (a SQLite file per request; one read-only pool on PostgreSQL).
Plain HTTP on a private network: other apps reach it by container name; anything that crosses
hosts goes through your edge with TLS.

## Central platform (vigia)

monitora can also report to [vigia](https://gitlab.gutocarvalho.net/open/vigia/centraliza), the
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

## Moving from the bash version

monitora 2.x is the Go port of the original Bash script (1.x). It reads the same `hosts.list`,
`profiles.d/` and `watch.env`, keeps the same state machine, and sends the same messages. The
Bash files stay in the repository for one release, as the rollback path and as the oracle the
state-machine tests run against.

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
2. Reads `vigia.yaml` (or `hosts.list` + `profiles.d/` + `checks.toml`) and `watch.env`.
3. Opens one SSH connection per host (in parallel, Proxmox guests one at a time per node) and
   runs the built-in checks (reach, disk and inodes, memory, load) and the declared ones (unit,
   port, http, dig, cert).
4. Feeds each measurement to the state machine: OK, PENDING (crossed once, wait for the hold),
   ALERT, renotify, recovery; acks mute or delay a known alert.
5. Sends one digest per run to the channels that are on (Mastodon thread, Mattermost, ntfy with
   one push per event), then, if set, a Kuma push saying the run happened, and its state to vigia.
6. Writes the new states and forgets keys not measured for `VIGIA_GC_RUNS` runs.

**Components and where data lives.**

| Part | Package | Data |
|---|---|---|
| CLI, lock, log | `main.go` | `DIR/watch.log`, `DIR/.lock` |
| API and panel | `serve.go`, `panel.go`, `actions.go` | `tokens.json`, `users.json`; reads the state |
| Configuration | `internal/config`, `internal/vfile` | `watch.env`, `vigia.yaml`, profiles (read as `KEY=value`, no shell) |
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

The state machine is checked against the bash `report()` itself: `internal/sweep/testdata/oracle.sh`
drives `lib/common.sh` through the scenarios in `oracle.txt`, and the Go machine must print the
same (`oracle.golden`; CI also runs bash live). Digest and ntfy texts, the report table, the
Proxmox guard command, the SSH client (against an in-process server, ProxyJump included), the API
against its contract and the panel's sign-in and CSP have tests too.

CI ([`.gitlab-ci.yml`](.gitlab-ci.yml)): the shared security stage from `open/base/ci-templates`
(betterleaks, govulncheck and trivy block; the rest informs), then vet, gofmt, the tests and
govulncheck.

Found a vulnerability? Please write to contato@gutocarvalho.net instead of opening a public issue.

## Development

```sh
gofmt -l . && go vet ./... && go test -p 1 ./...
GOWEB_TEST_BACKEND=postgres GOWEB_TEST_POSTGRES='postgres://...' go test -p 1 ./...   # on PostgreSQL too
```

[`AGENTS.md`](AGENTS.md) is the guide for changing monitora, by hand or with a coding agent: the
commands, a map of the code and the rules a change must keep, with the tests that guard each one.

Before opening a merge request, run `scripts/pre-pr.sh`: it runs every check of the pipeline
locally, with only Docker and git. [CONTRIBUTING.md](CONTRIBUTING.md) has the rest.

## Versions

`X.Y.Z-BUILD`: `X.Y.Z` in `VERSION`, `BUILD` the pipeline number. The image is
`registry.gutocarvalho.net/images/monitora:X.Y.Z-BUILD`
([public](https://gitlab.gutocarvalho.net/images/monitora/container_registry): pulling needs no
account), also tagged `X.Y.Z` and `latest`; pin the `X.Y.Z-BUILD` tag in production. CI also keeps
a linux/amd64 binary of `run` as an artifact. What changed in each one: [CHANGELOG](CHANGELOG.md).

**Formerly vigia.** Since 2.6.0 the project is called monitora; "vigia" is now the name of the
family and of its central dashboard. The binary and the image are `monitora`; the settings keep
their names (`VIGIA_*` variables, `vigia.yaml`), so an existing install only changes the binary's
path and the image.

## License

[MIT](LICENSE)
