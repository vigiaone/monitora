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

## Made for agents

> **The goal of monitora is to be used by an agent, through the API.** The web panel is
> information for people. The API is for automation and, above all, for the agent that does the
> work with you.

1. **The agent reads** what is alerting (`GET /api/v1/problems`).
2. **It plans:** finds the cause and writes the plan to fix it.
3. **You approve** the plan, or change it.
4. **It carries out** the approved plan on your machines, with its own access, and checks the
   result.

A first request: *"What is alerting? Find the cause and write the plan to fix it."*

The setup is ready to use in [open/vigia/agente](https://gitlab.gutocarvalho.net/open/vigia/agente): SSH keys, vault, work rules, a skill
and the [guide](https://gitlab.gutocarvalho.net/open/vigia/agente/-/blob/main/docs/guide.md) ([português](https://gitlab.gutocarvalho.net/open/vigia/agente/-/blob/main/docs/guide.pt.md)).

## Contents

- [Made for agents](#made-for-agents)
- [How it works](#how-it-works)
- [What it checks](#what-it-checks)
- [Anti-noise](#anti-noise)
- [Install](#install)
- [API](#api)
- [Commands](#commands)
- [ACK / silence](#ack--silence)
- [Configuration file (`monitora.yaml`)](#configuration-file-monitorayaml)
- [Inventory and profiles](#inventory-and-profiles)
- [Declared checks](#declared-checks)
- [Remote execution](#remote-execution)
- [Notifications](#notifications)
- [The panel](#the-panel)
- [Central platform (vigia)](#central-platform-vigia)
- [Moving from the bash version](#moving-from-the-bash-version)
- [Architecture](#architecture)
- [Testing and security](#testing-and-security)
- [Development](#development)
- [Versions](#versions)
- [Metrics and logs](#metrics-and-logs)
- [License](#license)

## How it works

> Philosophy: objective and pragmatic. A solo operator doesn't need an observability stack;
> they need a reliable nudge when (and **only** when) something is worth a look.

monitora has two halves that share one database:

- **`monitora run`** is the watcher. A timer starts it on a runner host (outside the
  infrastructure it watches). It reads your hosts and checks from `monitora.yaml`, measures each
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
| `disk`  | usage ≥ `disk_pct` (85%) on a real mount | per mount; ignores tmpfs, overlay and other pseudo filesystems |
| `inode` | inode usage ≥ `disk_inode_pct` (85%) | a "full" disk is sometimes inodes |
| `mem`   | usage ≥ `mem_pct` (90%) **for** `mem_min_duration` (15 min) | (MemTotal − MemAvailable) / MemTotal |
| `load`  | `load15` > `nproc` × `load_factor` | the 15-min average is "sustained" already |
| `files` | open file handles ≥ `files_pct` (80%) of the kernel's limit | `/proc/sys/fs/file-nr`; containers are skipped (they see their host's counter); `files_pct: 0` turns it off |
| `packages` | a security fix waiting for `packages_security_days` (3) days, or package lists older than `packages_lists_days` (7) | Debian and Ubuntu, from the lists the host already has: nothing is fetched or installed. `upgrades` counts everything waiting and never alerts |
| `reboot` | a restart pending for `reboot_days` (7) days | `/run/reboot-required`, or a newer kernel in `/boot` than the running one; containers are skipped |

Declared in `monitora.yaml` (see [Declared checks](#declared-checks)): systemd units,
listening ports, HTTP endpoints, validating resolvers (dig) and certificate expiry.

The panel's overview has the same in a box, "what monitora watches", built from the checks
themselves with the limits in use. Left to Uptime Kuma, with no plan to bring them here: the
outside view (HTTP, TCP and ping from another network), the public status page, push monitors
of jobs (and of monitora's own runs), the availability history and the SLA. Not measured yet:
swap, temperature, disk SMART, conntrack and clock (NTP).

### Adding a check

A site's service, port, URL, DNS answer or certificate is a line in `monitora.yaml`'s
`checks:` ([Declared checks](#declared-checks)), with no build. Something new on every host is
a built-in check: one file in `internal/checks` that registers itself, and its test (decision
0011). [docs/adding-a-check.md](docs/adding-a-check.md) walks through the three ways, with a
complete built-in example (a swap check) and what a new declared type (a process, a container)
touches.

## Anti-noise

A state machine per `host + check + subject` (OK → PENDING → ALERTING):

- **Notifies only on the transition** to ALERTING, not on every run.
- **Holds** (`min_duration`): PENDING until the condition lasted long enough; if it clears
  first, nothing is sent.
- **Reminds** of a still-active alert every `thresholds.renotify` (6 h).
- **Sends a recovery** (✅) when it is back to normal.
- **Forgets** state keys that stopped being measured (a removed mount, a removed host) after
  `settings.gc_runs` runs (72 ≈ one day at 20 min). Keys of a host that is down, or of a check that
  could not run, are kept.

## Install

> **Want the whole stack?** [instala](https://gitlab.gutocarvalho.net/open/vigia/instala) puts the central panel, the sign-in and the modules you
> choose on one machine with a few commands; this section installs monitora on its own.

monitora is made and tested for containers: Docker Compose, described here, or
[Kubernetes](#other-ways-to-run). Running the panel outside one is not recommended. The exception is
`monitora run`, the watcher: it stays on the host by design, because your SSH keys never go into a
container. It runs on any Linux host with Docker. [`docker-compose.yml`](docker-compose.yml) brings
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
  needs HTTPS. Without a panel the API still works (leave `panel.base_url` out of `monitora.yaml`).
- **Docker** with compose on the runner host. `run` uses a static Linux binary, amd64 or arm64 (step 5).

```sh
git clone https://gitlab.gutocarvalho.net/open/vigia/monitora.git && cd monitora
cp .env.example .env                              # compose's: database passwords, image, ports
cp panel.env.example panel.env && chmod 600 panel.env      # serve's secrets (the panel)
cp worker.env.example worker.env && chmod 600 worker.env   # run's secrets: database and channel tokens
mkdir -p config
cp config.example.yaml config/monitora.yaml       # every setting: hosts, checks, channels, the panel
cp auth.example.yaml config/auth.yaml             # the panel's sign-in providers
```

Fill `.env`: each password with `openssl rand -hex 24`; `panel.env`: `MONITORA_SECRET` and
`MONITORA_AUTH_KEY` with `openssl rand -hex 32` (two different values). In `config/monitora.yaml`,
uncomment `panel:` with the panel's address in `base_url`, `tokens_file: db/tokens.json` and
`sign_in: {providers_file: /config/auth.yaml}` (relative paths are under the container's `/data`;
compose mounts `./config` at `/config`, read-only). Compose pulls
`registry.gutocarvalho.net/images/monitora:latest` unless you set `MONITORA_IMAGE`; in production
pin the immutable `X.Y.Z-BUILD` tag there (see [Versions](#versions)).

### 2. The panel's sign-in

The sign-in is goweb's providers file, `auth.yaml` (named by `panel.sign_in.providers_file`;
[`auth.example.yaml`](auth.example.yaml)). It holds no secret: an OIDC client's id and secret stay
in `panel.env` under the names `client_id_env` and `client_secret_env` give. A provider's `id` names
people's sessions: never change it once in use.

**Local accounts** (the `local` provider of the example): accounts live in
`./data/monitora/users.json`, made from the command line after the first start (step 5):

```sh
docker compose exec monitora /monitora user add ana admin         # prints a random password once
docker compose exec -T monitora /monitora user add bia editor --password-stdin < pw.txt
docker compose exec monitora /monitora user list
```

`viewer` reads; `editor` also acks and asks for runs; `admin` also manages accounts. From the
provider's `totp_level` up (admin in the example) the person sets up TOTP at the first sign-in.

**OIDC**, with any provider (Zitadel, Keycloak, Authentik...):
1. In the provider, create a web application (confidential client, authorization code) with the
   redirect URI `https://monitora.example.org/auth/callback`.
2. Make it send the person's groups in a claim (`roles_claim`, e.g. `groups`).
3. Add an `oidc` provider to `auth.yaml` (commented in the example): `issuer`, `roles` mapping
   groups to levels (anyone in no listed group can't sign in), and in `panel.env`
   `MONITORA_LOGIN_CLIENT_ID` and `MONITORA_LOGIN_CLIENT_SECRET`.
4. Check the issuer answers: `curl -s https://id.example.org/.well-known/openid-configuration`
   shows `"issuer"` equal to `issuer`.

**Local accounts and the vigia sign-in together.** The login page offers both. People with a
role in the organization at vigia's sign-in (Zitadel) come in with that role; a role in any other
organization opens nothing:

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
      client_id_env: MONITORA_LOGIN_CLIENT_ID
      client_secret_env: MONITORA_LOGIN_CLIENT_SECRET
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

Their addresses go in `monitora.yaml` (`settings.mastodon`, `settings.ntfy`), their secrets in
`worker.env`, read only by `run` (`serve` never holds them). Turn on as many as you like; a
channel with an empty token, webhook or topic is off.

**Mastodon DM.** A bot account sends a DM to you:
1. Create the account (e.g. `@monitora`) on an instance and mark it as a bot in *Preferences →
   Profile*.
2. Signed in as the bot, *Preferences → Development → New application*, name `monitora`, only
   the scope `write:statuses`. Open it and copy "Your access token".
3. In `monitora.yaml`: `settings.mastodon.url: https://example.social` and
   `settings.mastodon.target: <your handle on that instance>`; in `worker.env`:
   `MONITORA_MASTODON_TOKEN=<the token>`.

**Mattermost.** *Integrations → Incoming Webhooks → Add Incoming Webhook*, pick the channel,
save, copy the URL into `MONITORA_MATTERMOST_WEBHOOK`.

**ntfy.** Pick a random topic (`openssl rand -hex 12`; on a public server the topic is the
secret): `settings.ntfy.url` in `monitora.yaml`, `MONITORA_NTFY_TOPIC` in `worker.env`. If your server needs an account, make an access token
(*Account → Access tokens*, or `ntfy token add <user>` on the server) for `MONITORA_NTFY_TOKEN`. Subscribe
to the topic in the ntfy app.

| Variable | For | Required | Test (expect) |
|---|---|---|---|
| `MONITORA_MASTODON_TOKEN` | the bot's DMs (scope `write:statuses`) | one channel at least | `curl -s -H "Authorization: Bearer $MONITORA_MASTODON_TOKEN" https://example.social/api/v1/accounts/verify_credentials` (the bot's account; 401: wrong token) |
| `MONITORA_MATTERMOST_WEBHOOK` | the digest in a channel | one channel at least | `curl -s -H 'Content-Type: application/json' -d '{"text":"monitora test"}' $MONITORA_MATTERMOST_WEBHOOK` (`ok`, and the message) |
| `MONITORA_NTFY_TOPIC`, `MONITORA_NTFY_TOKEN` | one push per event; the token only if the server asks | one channel at least; token optional | `curl -s -H "Authorization: Bearer $MONITORA_NTFY_TOKEN" -d 'monitora test' https://ntfy.example/$MONITORA_NTFY_TOPIC` (JSON with an `id`, and the push) |
| `MONITORA_KUMA_PUSH_URL` | heartbeat after each run (Uptime Kuma push monitor) | optional | `curl -s "$MONITORA_KUMA_PUSH_URL?status=up&msg=test"` (`{"ok":true}`) |
| `VIGIA_CENTRAL_TOKEN` | reporting to vigia ([Central platform](#central-platform-vigia)) | optional | `watch.log` has no `vigia central:` line after the next run |
| `MONITORA_SECRET`, `MONITORA_AUTH_KEY` (`panel.env`) | the panel's cookies and TOTP secrets | with the panel | `docker compose logs monitora` says "serving the panel" |
| `MONITORA_LOGIN_CLIENT_SECRET` (`panel.env`; the name `auth.yaml` gives) | OIDC sign-in | with an `oidc` provider | signing in at `/login` works |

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

**Let the key run only what monitora sends.** The checks need a shell, and in Proxmox root's; whoever took the key would
have the same. [`deploy/monitora-gate`](deploy/monitora-gate) compares each command, whole, with a list, and refuses the
rest. `monitora commands` writes the list, one line per command: the ssh alias, the SHA-256 and how it begins. What runs
inside a Proxmox guest is part of the node's command, so it is checked too.

```sh
monitora commands | awk -F '\t' '$1 == "web-1" {print $2}' | ssh web-1 'sudo tee /etc/monitora-gate.allow >/dev/null'
scp deploy/monitora-gate web-1:/tmp/ && ssh web-1 'sudo install -o root -m 755 /tmp/monitora-gate /usr/local/sbin/'
# in ~/.ssh/authorized_keys of web-1, before the key:
#   restrict,from="192.0.2.10",command="/usr/local/sbin/monitora-gate log"
```

Use another key for that first step: the new entry is monitora's alone. `log` runs everything and writes to the journal
(`journalctl -t monitora-gate`) what would be refused; after a day with nothing there, change it to `enforce`. 

`restrict` matters as much as the command: a tunnel does not go through the gate, and one to a Unix socket such as Docker's
is root. A jump host needs the local ones back, `restrict,port-forwarding,permitopen="host:port"`, one `permitopen` for each
host behind it. That option does not limit remote tunnels, so close them in its `sshd_config`:

```
Match User monitor Address 192.0.2.10
  AllowTcpForwarding local
  AllowStreamLocalForwarding no
```

**A new version, or a change in `checks:`, `hosts:` or
`timeouts`, may change the commands**: send the lists again before, or `reach` alerts. An account that can edit its
own `authorized_keys` is not held by this; what holds the key is that it cannot run the edit.

Then list the hosts and checks in `monitora.yaml` (the aliases are your `~/.ssh/config` hosts; see
[Configuration file](#configuration-file-monitorayaml)). The same file is mounted read-only into
`serve`, which shows it in the panel.

### 5. Start

```sh
docker compose up -d
docker compose logs monitora    # "monitora X serving the panel and the API on :8080"
curl -s http://127.0.0.1:8080/healthz     # ok
curl -s http://127.0.0.1:8080/readyz     # "not ready" while the database is down
```

Point your reverse proxy at `127.0.0.1:8080` for `panel.base_url`, and set the address it
connects from, as the container sees it, in `panel.trusted_proxies` (`monitora.yaml`, for the API's
failure limit) and in the local provider's `trusted_proxies` (`auth.yaml`); `docker compose
restart monitora` after. Then:
1. Make the first account (step 2) and sign in at `/login`.
2. Open **API** in the menu (`/api-docs`) and make a token (see [API](#api)), or from the
   command line: `docker compose exec monitora /monitora token add my-script --days 90`.

**Schedule `run`.** It runs on the host, from the same directory (`--dir .` reads
`config/monitora.yaml` and `worker.env` there). Take the binary out of the same image `serve` runs, or build it with Go 1.26
(`CGO_ENABLED=0 go build -o monitora .`). The image is for linux/amd64 and linux/arm64: on another
architecture, build it.

```sh
id=$(docker create "${MONITORA_IMAGE:-registry.gutocarvalho.net/images/monitora:latest}")
docker cp "$id":/monitora ./monitora && docker rm "$id"
```

In `worker.env`, point it at compose's PostgreSQL (the password is `.env`'s
`MONITORA_DB_PASSWORD`; the port is `POSTGRES_PORT`, 5432 by default):

```sh
MONITORA_DB=postgres://monitora:<MONITORA_DB_PASSWORD>@127.0.0.1:5432/monitora?sslmode=disable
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
change `monitora.yaml` or `worker.env`: the CHANGELOG says how (3.0 moved every setting into the
file; 4.0 renamed the variables to `MONITORA_*` and the files to `monitora.yaml` and `worker.env`;
a name left behind refuses the start and names the new one).

### Settings

Every setting is in [`monitora.yaml`](config.example.yaml) (commented; see
[Configuration file](#configuration-file-monitorayaml)). The environment, `worker.env` (`run`) and
`panel.env` (`serve`) hold only secrets and where things are
([decision 0010](docs/decisions/0010-settings-only-in-vigia-yaml.md)). A variable that was a
setting (`MONITORA_LANG`, `VIGIA_LANG`, `MASTODON_URL`, `MONITORA_BASE_URL`, `DISK_PCT`...)
refuses the start of `run`, `serve` and every other command, naming the variable and its key
(never the value); so does a name 4.0 renamed ([decision 0012](docs/decisions/0012-monitora-names.md):
`VIGIA_DB`, `VIGIA_SECRET`, `MASTODON_TOKEN`... in `worker.env`, a `watch.env` or a `vigia.yaml`),
naming the new one. `VIGIA_CENTRAL_TOKEN` keeps its name: it is the same in every app. `worker.env` is plain `KEY=value` lines, read without a shell (anything that needs
expansion is refused) and wins over the environment.

| Variable | Default | Description |
|-----|---------|-------------|
| `MONITORA_MASTODON_TOKEN` | — | the Mastodon bot's token (needs `settings.mastodon.url` and `.target`) |
| `MONITORA_MATTERMOST_WEBHOOK` | — | incoming webhook, https (off when empty) |
| `MONITORA_NTFY_TOPIC`, `MONITORA_NTFY_TOKEN` | — | ntfy topic (whoever knows it reads and posts to it) and optional token; needs `settings.ntfy.url` |
| `MONITORA_KUMA_PUSH_URL` | — | heartbeat after each run (the push URL carries its token) |
| `VIGIA_CENTRAL_TOKEN` | — | the installation's token at vigia, under the name `settings.vigia_central.token_env` gives (`VIGIA_CENTRAL_*`) |
| `MONITORA_SECRET`, `MONITORA_AUTH_KEY` | — | 32+ characters each, different: the panel's cookies and TOTP secrets |
| the providers file's `client_id_env`, `client_secret_env` | — | an OIDC provider's client (e.g. `MONITORA_LOGIN_CLIENT_ID`, `MONITORA_LOGIN_CLIENT_SECRET`) |
| `MONITORA_AUTH_DB` | — | the panel's accounts, API tokens and ended sessions in a database instead of files, for [several replicas](#several-replicas); in `panel.env`, never `worker.env` |
| `MONITORA_DB` | `DIR/state.db` | the state: a SQLite file or a `postgres://` DSN ([decision 0004](docs/decisions/0004-postgresql-state.md)) |
| `MONITORA_CONFIG` | `DIR/config/monitora.yaml`, else `DIR/monitora.yaml` | the configuration file ([decision 0005](docs/decisions/0005-vigia-yaml.md)) |
| `MONITORA_DIR` | the current directory | DIR, when `--dir` is not given (the image sets `/data`) |
| `MONITORA_LOG` | `DIR/watch.log` | the log (`-` = stderr only; the image sets it) |
| `MONITORA_LISTEN` | `:8080` | `serve`'s address |

| Key in `monitora.yaml` | Default | Description |
|-----|---------|-------------|
| `settings.lang` | `en` | `en` or `pt`, for alerts, report and log |
| `settings.label` | `monitora` | name in the digest header |
| `settings.parallel` | `8` | hosts measured at once |
| `settings.gc_runs` | `72` | forget keys not seen for N runs (`0` = never) |
| `settings.late_minutes` | `45` | `serve`'s health degrades when the last run is older |
| `settings.quiet.from` / `.to` | — | `HH:MM` window in which `run` does nothing |
| `settings.timeouts.ssh` / `.run` | `10` / `90` | connect timeout / per-command ceiling (s) |
| `settings.timeouts.pve_probe` / `.pve_exec` / `.pve_lock_wait` | `5` / `60` / `20` | Proxmox guard (s) |
| `settings.ssh.config`, `settings.ssh.known_hosts` | `~/.ssh/…` | ssh files (known_hosts: space-separated) |
| `settings.mastodon.url`, `.target`, `.max_chars` | —, —, `500` | the Mastodon DM channel's instance, recipient and post size |
| `settings.ntfy.url` | — | the ntfy server, https |
| `settings.vigia_central.url`, `.token_env` | — | report to vigia ([Central platform](#central-platform-vigia)) |
| `settings.instance` | the host name | how vigia names this installation |
| `thresholds.disk_pct` / `.disk_inode_pct` | `85` | disk / inode threshold |
| `thresholds.mem_pct` / `.mem_min_duration` | `90` / `900` | memory threshold / hold (s) |
| `thresholds.load_factor` | `1.0` | factor over `nproc` |
| `thresholds.reach_min_duration` | `0` | hold before a host down alerts (s) |
| `thresholds.files_pct` | `80` | open files threshold, % of the kernel's limit (`0` = off) |
| `thresholds.packages_security_days` | `3` | days a security fix may wait before it alerts (`0` = off) |
| `thresholds.packages_lists_days` | `7` | age of the package lists, in days, that alerts (`0` = off) |
| `thresholds.reboot_days` | `7` | days a restart may be pending before it alerts (`0` = off) |
| `thresholds.renotify` | `21600` | reminder interval (s) |
| `panel.base_url` | — | the panel's public URL; absent = no panel and no writes |
| `panel.tokens_file` | `DIR/tokens.json` | the API's tokens |
| `panel.trusted_proxies` | — | whose `X-Forwarded-For` to believe: the address the edge connects from, as the container sees it (the API's failure limit; without it every caller behind the proxy shares one address) |
| `panel.sign_in.providers_file` | — | goweb's providers file (required with `base_url`): providers, session length, accounts file, TOTP level |
| `panel.sign_in.sessions_file` | `sessions.json` beside the tokens | sessions ended by sign-out, so a copied cookie stays refused after a restart; must be writable by `serve` |

Relative paths in `monitora.yaml` are under DIR.

The image (`registry.gutocarvalho.net/images/monitora`, public) is distroless, runs as nonroot
(uid 65532) with a read-only filesystem, and runs only `serve`. In compose, `./data/monitora`
holds `tokens.json` and `users.json`, `./data/postgres` the database.

### Other ways to run

**The watcher alone, with SQLite.** No Docker and no panel, only `monitora run` from cron: the state
in `DIR/state.db`.

```sh
# on the runner (outside the infrastructure it watches)
install -m 0755 monitora-X.Y.Z-BUILD-linux-amd64 ~/bin/monitora     # the CI artifact (or -arm64), or go build
mkdir -p ~/monitora/config && cd ~/monitora
cp worker.env.example worker.env && chmod 600 worker.env         # the channels' secrets
cp config.example.yaml config/monitora.yaml                       # every setting, hosts and checks
monitora config --dir ~/monitora && monitora report --dir ~/monitora
crontab -e   # */20 * * * * $HOME/bin/monitora run --dir $HOME/monitora >/dev/null 2>&1
```

**`serve` with `docker run`, on SQLite.** Keep the database in its own directory
(`MONITORA_DB=$HOME/monitora/db/state.db` in `worker.env`, and `MONITORA_DB=/data/db/state.db`
in `db.env`, the container's), so the container gets it read-write (SQLite's WAL needs the -shm
file) and nothing else of DIR; run it as the uid that owns the file:

```sh
docker run -d --name monitora-api --restart unless-stopped --read-only --cap-drop ALL \
  --security-opt no-new-privileges --user "$(id -u):$(id -g)" \
  -v "$HOME/monitora/db:/data/db" -v "$HOME/monitora/config:/config:ro" \
  -e MONITORA_CONFIG=/config/monitora.yaml --env-file "$HOME/monitora/db.env" \
  -p 127.0.0.1:8080:8080 registry.gutocarvalho.net/images/monitora:X.Y.Z-BUILD
docker exec monitora-api /monitora token add my-script
```

with `panel: {tokens_file: db/tokens.json}` in `monitora.yaml`. For the panel add `base_url` and
`sign_in.providers_file: /config/auth.yaml` there (the providers file beside `monitora.yaml`,
its local provider's `users_file` on the writable mount, `/data/db/users.json`), and pass its
secrets from a file only root reads: `--env-file panel.env` (`MONITORA_SECRET`, `MONITORA_AUTH_KEY`, the
OIDC client's). The sessions ended by sign-out go beside the tokens, here `/data/db/sessions.json`. With SQLite
a "Run now" from the panel needs the database file read-write in the container.

**Kubernetes.** [`deploy/k8s.yaml`](deploy/k8s.yaml) has the panel in two replicas, with
their probes (`/livez`, `/readyz`), limits and a `PodDisruptionBudget`. Its first lines list the ConfigMap and the
Secrets it expects; you provide PostgreSQL and the route. The accounts and sessions are in the
database ([Several replicas](#several-replicas)), so no volume is needed. `run` stays
on a host with the SSH keys, pointed at the same database.

#### Several replicas

The panel can run more than once when `MONITORA_DB` is PostgreSQL and nothing it needs is in its
folder. Give the sign-in data a role and a schema of its own and set `MONITORA_AUTH_DB` in the
panel's secrets:

```sql
CREATE ROLE monitora_auth LOGIN PASSWORD '...';
GRANT CONNECT ON DATABASE monitora TO monitora_auth;
\c monitora
CREATE SCHEMA auth AUTHORIZATION monitora_auth;
ALTER ROLE monitora_auth SET search_path = auth;
```

`MONITORA_AUTH_DB=postgres://monitora_auth:...@postgres:5432/monitora?sslmode=disable`. Start one
first, with `/data/db` still mounted and the old one stopped: it takes in the accounts, tokens and
ended sessions it finds there, and from then on uses only the database. The files stay as they
were: going back to them brings back an account disabled or a token revoked since. Run `monitora
user` and `monitora token` in the panel's container, where the variable is; without it they change
the files. `run` stays on one host.

**The panel outside a container: not recommended.** `monitora serve` is made and tested for
containers, with Docker Compose or Kubernetes; as a binary on the machine it is not tested, and the
container's isolation (read-only, no privileges) is lost. To develop,
`CGO_ENABLED=0 go build -o monitora .` (Go 1.26).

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
the panel on (`panel.base_url`).

### Endpoints

| | |
|---|---|
| `GET /api/v1/openapi.json` | The contract (OpenAPI 3.1), public; `/api-docs` shows it for people |
| `GET /api/v1/health` | Health in goweb's standard format: `database` and `last_run` (degraded after `settings.late_minutes`, or when notifications failed; 503 when the database does not open) |
| `GET /api/v1/hosts` | The inventory, in its order, each host with the worst state of its keys |
| `GET /api/v1/problems` | What is not OK now: ALERTING first, then PENDING, with any ack |
| `GET /api/v1/states?host=&check=&state=&limit=&offset=` | Every stored key (host + check + subject), with `total` |
| `GET /api/v1/checks` | The built-in checks and the declared ones (URLs without user, password or query) |
| `GET /api/v1/acks` | The acks active now (`read_only` for those in `monitora.yaml`) |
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
| 409 | `read_only` | The ack is in `monitora.yaml`: change the file |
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
monitora import-sqlite <file> # copy a SQLite state.db into the empty PostgreSQL of $MONITORA_DB
monitora config               # validate monitora.yaml, worker.env and the ssh config (prints no secret)
monitora commands             # what a run sends to each ssh alias, with its SHA-256 (see The hosts)
monitora serve                # the API (and, with panel.base_url, the panel)
monitora token add|list|revoke   # the API's tokens
monitora user add|list|...       # the panel's local accounts
monitora version
```

Every command takes `--dir DIR` (default `$MONITORA_DIR`, else the current directory): the directory
with `monitora.yaml`, `worker.env` and `state.db`.

Every command refuses a directory without `monitora.yaml`. `run` takes a
single-instance lock (`DIR/.lock`, the same file the bash version used) and does nothing inside
the quiet window (`settings.quiet`). `--dry-run` still updates the state, as the bash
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

## Configuration file (`monitora.yaml`)

One file holds every setting, the thresholds, profiles, hosts, checks, permanent acks and
`serve`'s panel ([decision 0005](docs/decisions/0005-vigia-yaml.md); since 3.0 the only place for
a setting, [decision 0010](docs/decisions/0010-settings-only-in-vigia-yaml.md)); a pipeline can
write it. Copy [`config.example.yaml`](config.example.yaml) to `config/monitora.yaml` under DIR (gitignored), then:

```sh
monitora config --dir DIR      # the file, its digest, hosts, checks and which channels are on
```

- Secrets stay in `worker.env` or the environment, with where things are (`MONITORA_DB`,
  `MONITORA_CONFIG`, `MONITORA_DIR`, `MONITORA_LOG`, `MONITORA_LISTEN`); an unknown key in the file is refused.
- Acks in the file are permanent and read-only: a recovery does not clear them and
  `ack`/`unack` refuse them (`monitora acks` marks them `(monitora.yaml)`). Acks from the CLI stay in
  the database, editable.
- A broken file does not stop the watch: `run` goes on with the last file it accepted
  (`DIR/.monitora.yaml.lastgood`) and alerts "monitora.yaml refused", every 6 hours until it is fixed;
  the reason is in the log. With no good copy (or a setting left in `worker.env`) the run does not
  happen, but it alerts, through the channels whose addresses can still be read from the file,
  and the heartbeat goes down.
- `serve` re-reads the file on each request; `GET /api/v1/config` shows its digest.

**From 2.x.** 3.0 no longer reads `hosts.list`, `profiles.d/` or `checks.toml`, nor settings
from the environment. Still on the old files: run monitora 2.9's `monitora config import --dir DIR`
first. Then move what monitora names at its start into `monitora.yaml` (for example
`MASTODON_URL` → `settings.mastodon.url`, `VIGIA_BASE_URL` → `panel.base_url`,
`VIGIA_AUTH_CONFIG` → `panel.sign_in.providers_file`, `VIGIA_TOKENS` → `panel.tokens_file`) and
the `VIGIA_AUTH=...` sign-in variables into a providers file.

## Inventory and profiles

The `hosts:` of `monitora.yaml`: `alias`, optional `label` and `profile`.

- `local`: the runner itself (its label is `hostname -s` unless given).
- `<ssh-alias>`: resolved from `~/.ssh/config` (direct, or through a `ProxyJump`).
- `lxc:<node>:<vmid>`: an LXC container, through `pct exec` on the Proxmox node (no sshd or key
  inside the container).
- `vm:<node>:<vmid>`: a VM, through `qm guest exec` (needs the qemu guest agent).

`profile` names an entry of `profiles:`, which overrides thresholds for that host, and only
them: `disk_pct disk_inode_pct mem_pct mem_min_duration load_factor reach_min_duration renotify`,
plus the ones checks register (`files_pct`, `packages_*_days`, `reboot_days`).

```yaml
profiles:
  lxc-host-load: {load_factor: 40}   # LXC without lxcfs loadavg: sees the node's load
hosts:
  - alias: db-1                      # no profile = the thresholds
  - {alias: "lxc:pve1:166", label: chat, profile: lxc-host-load}
```

## Declared checks

Site-specific checks are configuration, not code: the `checks:` of `monitora.yaml` (every type with
its fields and placeholders in [`config.example.yaml`](config.example.yaml)). Each check has a `name` (the CHECK column), a `type`, the `hosts` it runs on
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
  `settings.timeouts.ssh` is the connect timeout for every host, `.run` the ceiling per command.
- **Host keys are enforced**: `~/.ssh/known_hosts` is read, never written. An unknown or changed
  key fails the connection (monitora does not do `accept-new`; connect once with `ssh` to add a
  host). Entries with key types x/crypto cannot read (for instance `ssh-mldsa44-ed25519`) are
  skipped; a host known *only* by such a key cannot be verified.
- **Proxmox guests** keep the bash guard on the node: one `flock` per command on
  `/run/bolha-watch/pve.lock`, a short probe of the guest's config in `/etc/pve`, and a
  `timeout` on `pct`/`qm`. When the guard reports the node stuck (exit 75) or a command times
  out, the node is marked for the rest of the run: its other guests are not tried, and their
  `reach` says the node's `/etc/pve` is stuck.
- **Parallelism**: `settings.parallel` hosts at a time (8); the guests of one node always run one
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
- **Heartbeat**: with `MONITORA_KUMA_PUSH_URL`, every run (and every skipped run in the quiet window)
  pings an Uptime Kuma push monitor, `down` when a notification failed. Set the monitor's
  interval above the timer's period.

## The panel

With `panel.base_url` set, `serve` also has a panel ([decision 0006](docs/decisions/0006-panel-and-writes.md)),
in pt and en, in the look of the family (open/base/ui): the overview (tiles, the last run, the
problems), hosts, states with filters, acks, checks, where the configuration comes from and,
read only, where runs notify (each `run` records its channels on or off and their server, never a
token, a webhook path or a topic: `serve` has no `worker.env` to read them from). Sign-in is
goweb's ([Install, step 2](#2-the-panels-sign-in)).

Editors ack a problem (mode and how long), remove a database ack and press **Run now**. What
`monitora.yaml` holds is shown locked. **API** in the menu (`/api-docs`) documents every route and,
signed in, makes your own read token.

"Run now" is a request in the database; the runner host answers it with the minute timer
(`monitora run --if-requested`, [Install, step 5](#5-start)). A requested run ignores the quiet
window; the regular timer keeps it. With PostgreSQL both sides share the request; with SQLite,
the container needs the database file read-write.

`serve` never takes the lock, measures or sends, and needs no `worker.env`. Without the panel it
holds no secret and only reads (a SQLite file per request; one read-only pool on PostgreSQL).
Plain HTTP on a private network: other apps reach it by container name; anything that crosses
hosts goes through your edge with TLS.

## Central platform (vigia)

monitora can also report to [vigia](https://gitlab.gutocarvalho.net/open/vigia/centraliza), the
family's dashboard that shows each organization's apps in one place. After every run (in the
quiet window too, with the state as stored) it sends its state: the counts (hosts, checks,
keys, alerting, pending, acked) and each key that is not OK, with its host, check, subject,
state, since, ack mode and the short message; and what it watches, as the overview's box says
it (each built-in check with what it measures and when it alerts at the base profile's limits,
and how many checks of each declared type), so vigia's Monitora page can summarize it. Never
the detail (command output, HTTP bodies, the declared checks' targets),
and nothing of the hosts' credentials. The connection goes out from monitora; vigia never
reaches into the network.

```yaml
settings:
  vigia_central:
    url: https://vigia.example
    token_env: VIGIA_CENTRAL_TOKEN   # the variable with the installation's token, in worker.env
  instance: monitora (main)          # how vigia names this installation (default: the host name)
```

The token comes from vigia (an installation of the `monitora` component). It is read only from the
variable named, which must start with `VIGIA_CENTRAL_`, and it is sent only to that URL. The
queue lives in monitora's database: what vigia did not take (vigia down, a network failure) goes
with the next run. Errors are logged and never fail a run.

## Moving from the bash version

monitora is the Go port of the original Bash script (1.x): the same state machine and the same
messages. The Bash files stay in the repository as the oracle the state-machine tests run
against. monitora reads only `monitora.yaml`: convert the bash version's `hosts.list`, `profiles.d/` and
`watch.env` with monitora 2.9's `config import` (see [Configuration file](#configuration-file-monitorayaml)),
and declare what `checks.d/4x-*.sh` did under `checks:`.

Same directory, once its secrets file is `worker.env` (`mv watch.env worker.env`, the
variables renamed as the CHANGELOG's 4.0 says: monitora refuses a `watch.env`). Never run both in
notifying mode.

```sh
cd ~/watch                                      # the bash version's directory, now with config/monitora.yaml
monitora config --dir .                            # every file reads cleanly
monitora import --dir .                            # state/ and acks/ → state.db (they stay as they were)
monitora run --dir . --dry-run                     # against a copy, to see the digest
crontab -e                                      # swap watch.sh for: monitora run --dir ...
```

To keep the old texts, set `settings.lang: pt` and `settings.label: <old name>` in `monitora.yaml`.

**Moving the state to PostgreSQL** ([decision 0004](docs/decisions/0004-postgresql-state.md)):
an empty database, then, with the timer off:

```sh
cp state.db /tmp/state-before.db && monitora report --dir . > /tmp/before.txt
# worker.env wins over the environment: set MONITORA_DB=postgres://monitora:...@127.0.0.1:5432/monitora there
monitora import-sqlite --dir . /tmp/state-before.db
monitora report --dir . | diff /tmp/before.txt -     # the same table
```

If the database stops answering, `run` sends "state database unreachable" (every 6 hours while
it lasts, then a recovery) and the heartbeat goes down: watch the watcher with
`MONITORA_KUMA_PUSH_URL`.

## Architecture

**Why it exists.** A small fleet needs to hear about a full disk or a dead service before its
users do, without running a metrics stack to get there. monitora keeps no time series: it measures,
compares with the last state, and speaks only on a change.

**How a run works.**

1. Takes the run lock (`DIR/.lock`), so two runs never overlap.
2. Reads `monitora.yaml` (every setting) and `worker.env` (secrets).
3. Opens one SSH connection per host (in parallel, Proxmox guests one at a time per node) and
   runs the built-in checks (reach, disk and inodes, memory, load) and the declared ones (unit,
   port, http, dig, cert).
4. Feeds each measurement to the state machine: OK, PENDING (crossed once, wait for the hold),
   ALERT, renotify, recovery; acks mute or delay a known alert.
5. Sends one digest per run to the channels that are on (Mastodon thread, Mattermost, ntfy with
   one push per event), then, if set, a Kuma push saying the run happened, and its state to vigia.
6. Writes the new states and forgets keys not measured for `settings.gc_runs` runs.

**Components and where data lives.**

| Part | Package | Data |
|---|---|---|
| CLI, lock, log | `main.go` | `DIR/watch.log`, `DIR/.lock` |
| API and panel | `serve.go`, `panel.go`, `actions.go` | `tokens.json`, `users.json`; reads the state |
| Configuration | `internal/config`, `internal/vfile` | `monitora.yaml`; `worker.env` (secrets, read as `KEY=value`, no shell) |
| Inventory | `internal/inventory` | `monitora.yaml`'s hosts |
| SSH and Proxmox guard | `internal/remote` | `~/.ssh/config`, `~/.ssh/known_hosts` (read only) |
| Checks | `internal/checks` | `monitora.yaml`'s checks (site-specific, not versioned) |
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

**What is inside: the SBOM.** Each image carries the list of the packages and Go modules in it (SPDX), one per
platform, attached in the registry. To read it without pulling the image:

```sh
docker buildx imagetools inspect registry.gutocarvalho.net/images/monitora:latest \
  --format '{{json (index .SBOM "linux/amd64").SPDX}}' > monitora.spdx.json
```

`trivy sbom monitora.spdx.json` lists the vulnerabilities known today in the Go modules. For the packages of the base
image too, scan the image itself: `trivy image registry.gutocarvalho.net/images/monitora:latest`.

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
the Linux binaries of `run` (amd64, arm64) as an artifact. What changed in each one: [CHANGELOG](CHANGELOG.md).

**Formerly vigia.** Since 2.6.0 the project is called monitora; "vigia" is now the name of the
family and of its central dashboard. The binary and the image are `monitora`. Until 3.x the
variables and files kept the old name (`VIGIA_*`, `vigia.yaml`, `watch.env`); 4.0 renamed them
(`MONITORA_*`, `monitora.yaml`, `worker.env`; [decision 0012](docs/decisions/0012-monitora-names.md),
the CHANGELOG's 4.0 says how), keeping what accounts, sessions, tokens and the state depend on:
the `vigia_` token prefix, the `__Host-vigia` and `vigia_lang` cookies, the files and the database.

The panel shows the running version at the top and, in the footer, where it runs. Once a day it looks
up the latest one in the public repository and registry and tells the administrators, on the page,
when there is a new version. Nothing about the installation is sent; `panel.updates.check: false` in
`monitora.yaml` turns it off.

Every page links to [Relata](https://relata.gutocarvalho.net), where anybody with an e-mail address can report a
problem or ask for a feature. The links carry the app's name, its version and the page's language, and nothing is
sent until somebody clicks; `panel.feedback.show: false` takes them off.

## Metrics and logs

With `panel.metrics.listen` set in `monitora.yaml` (`127.0.0.1:9090`; in a container `":9090"`), the panel answers `GET /metrics` on that port, in the Prometheus text
format: `http_requests_total` and `http_request_duration_seconds` by route pattern,
`app_health_status` (each check of `/api/v1/health`: 0 ok, 1 degraded, 2 down),
`app_health_last_ok_timestamp_seconds`, `app_info`. It asks for no token: publish the port on
127.0.0.1 only and never forward it from the reverse proxy.

The log is one JSON object per line on stderr, plain text on a terminal.

## License

[MIT](LICENSE)
