# watch

A **minimalist** proactive fleet watcher. One bash script that, on a cron (every ~20 min),
sweeps an inventory of hosts and **only nudges you when something crosses a threshold** — full
disk, saturated memory, high load. No Grafana, no Prometheus, no Alertmanager: the alert arrives
as a **Mastodon DM** and/or a **Mattermost** message. You see it, you fix it.

> Philosophy: objective and pragmatic. A solo operator doesn't need an observability stack —
> they need a reliable nudge when (and **only** when) something is worth a look.

Works on any infrastructure you can reach over SSH (plus local checks and Proxmox LXC). Nothing to
install on the hosts — just SSH access from wherever the runner lives.

## Contents

- [What it checks (today)](#what-it-checks-today)
- [Anti-noise (what makes it usable)](#anti-noise-what-makes-it-usable)
- [Run modes](#run-modes)
- [ACK / silence](#ack--silence)
- [Profiles (per-host thresholds)](#profiles-per-host-thresholds)
- [Target types (column 1 of the inventory)](#target-types-column-1-of-the-inventory)
- [Architecture](#architecture)
- [Writing a new check (the point of `checks.d/`)](#writing-a-new-check-the-point-of-checksd)
- [Deploy](#deploy)
- [Configuration (`watch.env`)](#configuration-watchenv)
- [Known limitations](#known-limitations)
- [Testing and security](#testing-and-security)
- [License](#license)

## What it checks (today)

| Check | Alerts when | Detail |
|-------|-------------|--------|
| `reach` | host doesn't answer SSH | runs first; if it's down, sets `SKIP_HOST` and the rest skip that host |
| `disk`  | usage ≥ `DISK_PCT` (85%) on any real mount | per mount; ignores tmpfs/overlay/etc |
| `inode` | inode usage ≥ `DISK_INODE_PCT` (85%) | a "full" disk is sometimes inodes |
| `mem`   | usage ≥ `MEM_PCT` (90%) **sustained** for `MEM_MIN_DURATION` (15 min) | hysteresis via state |
| `load`  | `load15` > `nproc` × `LOAD_FACTOR` | uses the **15-min** average from `/proc/loadavg` ("sustained" comes for free) |

Thresholds are per-host via **profiles** (col 3 of the inventory → `profiles.d/<name>.conf`), and
individual alerts can be silenced with an **ack** (see below).

## Anti-noise (what makes it usable)

The central `report()` is a state machine per `host+check+subject`, so it:

- **Notifies only on the transition** OK→ALERT (not every run — otherwise a disk sitting at 87% would be 72 messages/day).
- **Reminds** you of a still-active alert only every `RENOTIFY` (6h).
- **Sends a recovery** (✅) when it's back to normal — so you know you can stop watching.
- **Hysteresis** (`mem`): only alerts if the condition persists for the minimum duration.

## Run modes

```sh
bash watch.sh                 # cron mode: runs the state machine and NOTIFIES the channels
bash watch.sh --dry-run       # runs everything but sends nothing; prints the digest it would send
bash watch.sh --no-notify     # DASHBOARD: sweep and print a table; does NOT notify or touch state
bash watch.sh --claude-fmt    # compact output (STATE|...|  and SUMMARY|...) for parsing

# silence / acknowledge alerts (only mutes the channels; the alert stays in the report):
bash watch.sh ack   <label> <check> <subject> [mute|daily|weekly|<sec>] [<Nd|Nh|Nm>]
bash watch.sh unack <label> <check> <subject>
bash watch.sh acks            # list active acks
```

`--no-notify` is read-only w.r.t. state: you can run it from your laptop (which already reaches the
fleet via `~/.ssh/config`) any time without interfering with the cron's dedup on the runner host.

```
$ bash watch.sh --no-notify
HOST       CHECK  SUBJECT    STATUS  INFO
-------------------------------------------------
web-1      disk   /          OK      30% used
db-1       disk   /          OK      79% used
...
20 lines — 20 OK, 0 ALERT  (2026-08-02 19:19:19)
```

## ACK / silence

When you **already know** about an alert (e.g. a disk near full while you wait for a new server),
silence it without removing anything from the radar. **ACK only mutes the channels** — the alert
stays in `--no-notify`, in yellow, tagged `ACK:...`. An ack is a per-alert renotify override, with
an optional expiry:

```sh
watch.sh ack proxmox-1 disk /var/lib/vz mute        # full silence
watch.sh ack proxmox-1 disk /var/lib/vz daily       # remind once/day instead of every 6h
watch.sh ack proxmox-1 disk /var/lib/vz daily 30d   # ...and the ack expires in 30 days
watch.sh unack proxmox-1 disk /var/lib/vz
watch.sh acks
```

Modes: `mute` (never notifies) · `daily`/`weekly`/`hourly` · `<seconds>`. The ack **clears itself**
when the alert recovers (the next break is news again) or when it expires.

## Profiles (per-host thresholds)

**Col 3** of the inventory names a profile (a file in `profiles.d/<name>.conf` that overrides the
tunables). Precedence: defaults (`lib/common.sh`) < `watch.env` (global) < profile (per-host).

```sh
# hosts.list
db-1        proxmox-1                     # no col 3 = default
edge-1      edge           small-box      # 2 vCPU, bursty load → LOAD_FACTOR=2.0
```
```sh
# profiles.d/small-box.conf
LOAD_FACTOR=2.0
```

## Target types (column 1 of the inventory)

- `local` — the runner host itself, no ssh
- `<ssh-alias>` — resolved from the runner's `~/.ssh/config`; can be a direct connection (public
  endpoint) **or via `ProxyJump`** to an internal IP (a central runner reaches internal guests by
  hopping through their public Proxmox host). An internal-IP collision (e.g. two boxes on the same
  `.124`) is solved with a `HostKeyAlias` per block.
- `lxc:<node>:<vmid>` — an LXC container inspected via **`pct exec`** on the Proxmox node (the host
  is already root and sees the container). **No sshd/key inside the container**; `lxcfs`
  virtualizes `/proc`, so disk/mem/load are per-container. `run_on` wraps the command in base64.

## Architecture

```
watch.sh            orchestrator: inventory → per host (profile) → each check → dedup/state → send
lib/common.sh       run_on (ssh|local), state machine report()+ack, profiles, channels, table
watch.env           secrets + global overrides (chmod 600, NOT versioned)  ← from watch.env.example
hosts.list          inventory: alias label [profile] (NOT versioned)       ← from hosts.list.example
checks.d/*.sh       drop-in plugins (00-reach runs first)
profiles.d/*.conf   per-host thresholds (versioned)
acks/               one file per silenced alert (NOT versioned)
state/              one file per host+check+subject (dedup state)
```

**Central runner**: run it somewhere **outside** the infra it watches (so it doesn't go down with
it) — e.g. a small external VM or the box that already hosts your status page. One cron, one
credential, one inventory. It reaches the fleet over SSH.

## Writing a new check (the point of `checks.d/`)

A plugin is dumb: it just discovers the current value and calls `report` saying `BAD` or `OK`. All
the dedup/hysteresis/notification belongs to the orchestrator. Contract:

```sh
# checks.d/40-foo.sh
check_run_foo() {
  # CUR_HOST = ssh alias (or 'local');  CUR_LABEL = host label
  local value
  value=$(run_on "$CUR_HOST" 'remote-command') || { log "warn: foo failed on $CUR_LABEL"; return; }

  # report <check> <subject> <BAD|OK> <msg> <detail> [min_duration_sec]
  if [ bad-condition ]; then
    report "foo" "some-subject" "BAD" "problem description" "optional detail" 0
  else
    report "foo" "some-subject" "OK"  "current state" "" 0
  fi
}
register_check check_run_foo    # <- register the plugin
```

Ideas for future `checks.d/`: `dns` (resolution/zone serial), `ntp` (offset), `ssh` (port alive),
`http` (vhost status), `cert` (days to expiry).

## Deploy

```sh
# on the runner host (or wherever it will run)
git clone https://gitlab.gutocarvalho.net/open/gcn/vigia.git ~/watch
cd ~/watch
cp watch.env.example watch.env && chmod 600 watch.env   # fill in Mastodon token + webhook
cp hosts.list.example hosts.list                        # fill in the inventory
bash watch.sh --dry-run                                 # sanity check
crontab -e   # */20 * * * * /usr/bin/bash /home/USER/watch/watch.sh >/dev/null 2>&1
```

## Configuration (`watch.env`)

| Var | Default | Description |
|-----|---------|-------------|
| `MASTODON_URL` | — | instance base URL (leave empty to skip Mastodon) |
| `MASTODON_TARGET` | — | local handle that receives the DM |
| `MASTODON_TOKEN` | — | access token of the sender bot |
| `MATTERMOST_WEBHOOK` | — | incoming-webhook URL (leave empty to skip Mattermost) |
| `DISK_PCT` / `DISK_INODE_PCT` | `85` | disk / inode threshold |
| `MEM_PCT` / `MEM_MIN_DURATION` | `90` / `900` | mem threshold / minimum duration (sec) |
| `LOAD_FACTOR` | `1.0` | factor over `nproc` |
| `RENOTIFY` | `21600` | re-reminder interval (sec) |

At least one channel (Mastodon or Mattermost) should be configured; the other is skipped if empty.
Adding a channel is a small function in `lib/common.sh` (see `send_mattermost`/`send_mastodon`).

## Known limitations

- **The alert depends on Mastodon/Mattermost being up** and on the network. If the host running
  your Mastodon fills its disk, the very alert that would warn you might not go out — that's why
  there are **two channels** (ideally on separate infra). A dead-man's-switch (heartbeat) is a TODO.
- **Run under `bash`** (bashisms break in zsh). `local` checks assume Linux (`/proc`, `df -T`, `nproc`).

## Testing and security

GitLab CI ([`.gitlab-ci.yml`](.gitlab-ci.yml)) runs on every push and merge request; the shared
security stage (from `open/gcn/ci-templates`) runs on `main` and on merge requests.

- Blocking: `syntax` (`bash -n` on every script), `changelog` (every version has its
  `CHANGELOG.md` entry), `gitleaks` (secrets committed to the repository) and `trivy` (critical
  vulnerabilities with a fix, secrets and misconfigurations).
- Informative (reported, not blocking): `shellcheck`, `semgrep`, `yamllint` and `poutine`
  (security of the CI pipeline itself).

The checks need real hosts, so CI does not run them; try a change with `--no-notify` and
`--dry-run` first. Changing the code, by hand or with a coding agent? Read
[AGENTS.md](AGENTS.md) first.

Found a vulnerability? Please write to contato@gutocarvalho.net instead of opening a public issue.

## License

[MIT](LICENSE)
