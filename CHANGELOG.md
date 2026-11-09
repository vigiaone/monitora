# Changelog

All notable changes to vigia (the `watch` fleet watcher). Versions follow
[SemVer](https://semver.org/).

## Unreleased

- Code clean-up so shellcheck passes; no change in behavior.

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
