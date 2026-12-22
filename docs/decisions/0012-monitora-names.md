# 0012. monitora's own names: MONITORA_*, monitora.yaml, worker.env

- Status: Accepted
- Date: 2026-12-22

## Context

The project was renamed from vigia to monitora in 2.6.0, but its variables (`VIGIA_DB`,
`VIGIA_SECRET`...), its settings file (`vigia.yaml`), its runner's secrets file (`watch.env`,
from the bash version) and the host's folder (`~/bolha-watch`) kept the old names, and the channel
secrets had no prefix at all (`MASTODON_TOKEN`). "vigia" is now the family and its central
platform, so `VIGIA_*` reads as the platform's. The go-app-template's decision 0004 gives every
app one set of names derived from its own: `<APP>_` variables, `<app>.yaml` and `auth.yaml` in a
`config/` folder mounted at `/config`, one env file per process (`panel.env`, `worker.env`), the
DSN in `db.env`; an app run by cron keeps that layout under its user's home.

## Decision

- **Variables**: monitora's own start with `MONITORA_` (`MONITORA_DB`, `MONITORA_CONFIG`,
  `MONITORA_DIR`, `MONITORA_LOG`, `MONITORA_LISTEN`, `MONITORA_SECRET`, `MONITORA_AUTH_KEY`,
  `MONITORA_KUMA_PUSH_URL`), and so do the channel secrets (`MONITORA_MASTODON_TOKEN`,
  `MONITORA_MATTERMOST_WEBHOOK`, `MONITORA_NTFY_TOPIC`, `MONITORA_NTFY_TOKEN`): an unprefixed
  name may be another tool's in the same shell. `VIGIA_CENTRAL_TOKEN` keeps its name: it is the
  central platform's, the same in every app (goweb/report requires `VIGIA_CENTRAL_*`). The
  names inside (the settings the file's keys stand for, goweb's `auth.FromEnv` prefix) follow.
- **Files**: the settings file is `monitora.yaml` (the runner looks for
  `DIR/config/monitora.yaml`, then `DIR/monitora.yaml`, unless `MONITORA_CONFIG` names it), its
  last good copy `.monitora.yaml.lastgood` beside it; the runner's secrets are `DIR/worker.env`;
  the panel's are `panel.env` (passed with `--env-file`, never a share of `worker.env`). The host
  layout is `~/monitora/` with `config/monitora.yaml` and `config/auth.yaml`, `worker.env`,
  `panel.env`, `db.env` and `db/`.
- **The old names refuse the start**, never silently ignored: a `VIGIA_*` variable 4.0 renamed,
  anywhere (`VIGIA_DB is no longer read: rename it to MONITORA_DB`); an unprefixed one in the env
  file only (in a shell it may belong to another tool, and is simply not read); a `watch.env`
  in DIR; a settings file named `vigia.yaml` (and a DIR whose only file is `vigia.yaml` or
  `conf/vigia.yaml` says where to move it); a providers file whose `client_id_env` or
  `client_secret_env` names a `VIGIA_*` variable. The 3.x setting names (`VIGIA_LANG`...) stay
  refused with their key, as do their `MONITORA_*` forms. Messages name variables, files and
  keys, never a value.
- **Rule 13 holds through the rename**: the alert that says the configuration was refused takes
  its channels from the old names and files when the new ones are not there yet, so a half-done
  cutover still reaches people.
- **The identity stays** (pinned by `TestProductionIdentity`, written before the rename and
  passing unchanged after it): the API tokens' `vigia_` prefix, the `__Host-vigia*` and
  `vigia_lang` cookies (goweb's `App` stays `vigia`), `users.json`, `tokens.json` and
  `sessions.json`, the TOTP sealing key (sha256 of the auth key: same value, new variable name),
  the provider ids, the database's tables, keys and migration names (`vigia-1`), the `.lock`,
  `watch.log` and marker files, and the PVE guard's `/run/bolha-watch/pve.lock` (shared with the
  bash oracle).
- **The bash oracle is frozen**: `lib/common.sh`, `watch.sh` and `checks.d/` keep their own
  names (`MASTODON_TOKEN`...); only the test's pointer to it is renamed (`MONITORA_BASH_COMMON`).

## Consequences

- 4.0.0 is a breaking release with one cutover: move the files, rename the variables in place
  (`sed`, the same values: a new auth key would make every TOTP unreadable), point the container
  at `/config`. Accounts, sessions, tokens, states and acks go on as they were.
- An ack kept in the file shows `created: monitora.yaml` in the API (was `vigia.yaml`).
- A new variable is `MONITORA_<NAME>`; a new process gets its own `<process>.env`.
