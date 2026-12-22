# 0005. One vigia.yaml for settings, hosts, checks and permanent acks

- Status: Accepted (its "over watch.env" fallback and the old files: superseded by 0010)
- Date: 2026-12-18

## Context

The family's apps (rastreia, atualiza, registra, vigia) keep their configuration in one YAML
file per app, written by a pipeline, with secrets outside it, and the file winning over the
database: what the file says is read-only, what the database holds is editable. vigia had five
places (`watch.env`, `hosts.list`, `profiles.d/`, `checks.toml`, acks in the database). vigia
also has a constraint the others don't: it must keep watching when someone commits a broken
file, and say so.

## Decision

- `vigia.yaml` (or `VIGIA_CONFIG`) holds `settings`, `thresholds`, `profiles`, `hosts`, `checks`
  and permanent `acks`. Each setting stands for one `watch.env` variable and goes through the
  same checks; precedence is defaults < environment < `watch.env` < `vigia.yaml` < profile.
  Secrets, file paths, `VIGIA_DB`, the listen address and the notification channels (URLs,
  targets, tokens) stay in `watch.env`; an unknown key is refused, so a secret cannot slip into
  the file. Errors name the key, never the value. The channels stay with their tokens so that a
  refused file with no good copy can still alert from `watch.env` alone.
- Without `vigia.yaml`, vigia reads the old files as before (they are deprecated, not removed).
  `vigia config import` prints the equivalent file; it never renames a label (that would start
  the host's states over) and refuses one the file cannot hold.
- Acks in the file are read-only: they win over a database ack of the same key, a recovery
  does not clear them, `ack`/`unack` and the API refuse to change them. Database acks stay
  editable (CLI now, API later).
- A refused file runs on the last good copy, `.vigia.yaml.lastgood` next to it — a file, not
  the database, because the database may be what is down. Only `run` writes that copy, and only
  after the whole configuration (file + `watch.env`) passed. While the file is refused vigia
  alerts once, then every 6 hours, then a recovery (marker `.config-refused`, like
  `.store-down`). With no good copy the run does not happen but still alerts and sends the
  heartbeat down.
- `serve` re-reads the file on every request (as it re-read `hosts.list`), never writes the
  copy, and keeps what it had when nothing passes. `GET /api/v1/config` says which source is in
  use, its digest and whether it is the last good copy.

## Consequences

- One file to review in a merge request; the pipeline replaces five copies.
- Two formats live side by side until the old files are removed in a later major version.
