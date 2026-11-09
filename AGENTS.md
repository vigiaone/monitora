# AGENTS.md — vigia

Notes for coding agents (and people) changing vigia (the `watch` script). The
[README](README.md) says what it checks and how to deploy it; this file says how to change it
without making it noisy or unsafe.

## What it is

A Bash fleet watcher run from cron (every ~20 min) on a runner host. It reads an inventory
(`hosts.list`), runs each check in `checks.d/` against each host (`ssh`, `local`, or
`lxc:<node>:<vmid>` through `pct exec`), keeps a state file per host+check+subject, and sends a
message to Mastodon (DM) and/or Mattermost only when a state changes, plus periodic reminders.

## Commands

```sh
for f in watch.sh lib/common.sh checks.d/*.sh profiles.d/*.conf; do bash -n "$f"; done   # what CI runs
shellcheck watch.sh lib/common.sh checks.d/*.sh        # lint (advisory in CI)
cp hosts.list.example hosts.list                        # inventory with just "local"
bash watch.sh --no-notify                               # read-only table: no state, no messages
bash watch.sh --dry-run                                 # full run, prints the digest instead of sending
~/storage/bin/sec-check .                               # the CI security gates, locally (if you have it)
```

Always run it with `bash` (not `zsh`/`sh`). `local` checks assume Linux (`/proc`, `df -T`, `nproc`).

## Map

| Path | What it holds |
|---|---|
| `watch.sh` | entry point: `ack`/`unack`/`acks` subcommands, run modes, lock (`flock`, when present), quiet window, the host × check loop, the digest |
| `lib/common.sh` | defaults (tunables), `run_on` (ssh/local/lxc), `report` (the state machine), acks, profiles, `send_mastodon`/`send_mattermost`, the `--no-notify` table |
| `checks.d/NN-name.sh` | one check each; `00-reach` runs first and sets `SKIP_HOST` |
| `profiles.d/*.conf` | per-host threshold overrides (inventory column 3) |
| `watch.env.example`, `hosts.list.example` | templates for the two local files (secrets, inventory) |
| `state/`, `acks/`, `watch.env`, `hosts.list` | runtime files, gitignored: never commit them |

## Rules a change must keep

1. **Notify on transitions only.** All dedup, reminders (`RENOTIFY`), recoveries, hysteresis
   (`min_duration`) and acks live in `report()`. A check only measures and calls
   `report <check> <subject> <BAD|OK> <msg> <detail> [min_duration]`, then `register_check`.
2. **`--no-notify` is read-only**: it must not write state, take the lock or send anything (it is
   run from laptops while the cron runs elsewhere). `--dry-run` must not send.
3. **Checks respect `SKIP_HOST`** (the host did not answer `reach`) and log a warning instead of
   alerting when their own command fails.
4. **Secrets only in `watch.env`** (chmod 600, gitignored). No token, webhook, host name or IP in
   the repository; examples use placeholders.
5. **Precedence of settings**: defaults in `lib/common.sh` < `watch.env` < profile. A new tunable
   is added to `TUNABLES` so profiles can override it, and to the README table.
6. Bash only, no extra dependencies on the hosts: checks run plain POSIX tools over `ssh`.
7. Everything in English (code, comments, messages, README).

## Releasing

There are no tags or packages: people deploy by cloning `main`. Still, every user-visible change
gets a version: bump `VERSION` (fix = patch, new check/option = minor, a changed inventory or
`watch.env` format = major) and add the `## X.Y.Z — YYYY-MM-DD` entry to `CHANGELOG.md` (the
`changelog` job fails without it). Docs, CI or tests alone need no bump.

## Security checks

CI runs the shared security stage from `open/gcn/ci-templates` (`security.yml`, on `main` and merge
requests): gitleaks and trivy block; shellcheck, semgrep, yamllint and poutine only report. The
`syntax` (`bash -n` on every script) and `changelog` jobs block. The checks themselves need real
hosts, so test a change with `--no-notify` and `--dry-run` before pushing.
