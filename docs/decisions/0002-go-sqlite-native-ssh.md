# 0002. Go, SQLite state and native SSH

- Status: Accepted (state may also be PostgreSQL: 0004)
- Date: 2026-12-15

## Context

The Bash watcher had no tests, ran hosts one after another (about 3.5 minutes for 53 targets,
with the cron lock colliding hundreds of times), cut the Mastodon digest at 490 characters, sent
without retry and with TLS checks off, never cleaned old state, and had no heartbeat (it once
stopped for two weeks unnoticed). The other gcn apps are Go on goweb; a phase 2 API needs the
same stack.

## Decision

- Port to Go with behavioural parity first: same inventory, profiles, `watch.env` names, state
  machine and texts (`VIGIA_LANG=pt`). The state machine is tested against the Bash `report()`.
- State and acks in SQLite (goweb `sqlitekit`), keyed by the Bash file name so the old files
  import as they are; garbage collection of keys not measured for N runs.
- SSH with `golang.org/x/crypto/ssh`, not by shelling out to `ssh`. The spike against the real
  fleet (53 targets: direct, ProxyJump, pct, qm; post-quantum key exchange only) worked natively
  in 16 s (one command each). Native gives one pooled connection per host with no ControlMaster sockets, exit codes
  and timeouts without parsing, and known_hosts enforced read-only. Cost: a subset of ssh_config
  (no ProxyCommand, Match, Include; one ProxyJump hop), refused loudly when used; and host-key
  types x/crypto cannot parse (`ssh-mldsa44-ed25519`) are skipped, so those hosts must also
  have a classic key on file.
- Site-specific checks declared in `checks.toml` (generic unit/port/http/dig/cert) instead of
  code, so the public repository holds no host names.

## Consequences

A sweep takes about a minute instead of 3.5 (bounded by the guests of the busiest Proxmox node, which run one at a time under the node lock). Adding a check type is Go code; adding
a check is a config line. If a host ever needs an ssh feature outside the subset, the fallback
is a `Target` that shells out to `ssh` for that host only.
