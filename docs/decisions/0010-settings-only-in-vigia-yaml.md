# 0010. Every setting in vigia.yaml; the environment holds only secrets

- Status: Accepted
- Date: 2026-12-21

## Context

Decision 0005 put most settings in `vigia.yaml` "over `watch.env`": a variable still worked as a
fallback, the channels' URLs stayed in `watch.env` so a refused file could still alert, and the
old files (`hosts.list`, `profiles.d/`, `checks.toml`) were still read without the file. Two
places for one setting meant a value could be read from where nobody looked, and the panel's
container took half its settings from `-e` lines. Production already runs on `vigia.yaml` only.

## Decision

- Every non-secret setting comes only from `vigia.yaml`: the channels' addresses
  (`settings.mastodon.url`/`.target`, `settings.ntfy.url`), the ssh files (`settings.ssh`), the
  central platform, and `serve`'s own section `panel:` (`base_url`, `tokens_file`,
  `trusted_proxies`, `sign_in.providers_file`, `sign_in.sessions_file`).
- The environment and `watch.env` hold only secrets (`MASTODON_TOKEN`, `MATTERMOST_WEBHOOK`,
  `NTFY_TOPIC` and `NTFY_TOKEN`, `VIGIA_KUMA_PUSH_URL`, the token `vigia_central.token_env`
  names, `VIGIA_SECRET`, `VIGIA_AUTH_KEY`, and the names the providers file gives) and where
  things are, which differs between the host and a container: `VIGIA_DB`, `VIGIA_CONFIG`,
  `VIGIA_DIR`, `VIGIA_LOG`, `VIGIA_LISTEN`. `NTFY_TOPIC` counts as a secret: whoever knows a
  topic reads and posts to it.
- A variable that was a setting (`config.Moved`) in the environment or `watch.env` refuses the
  start of every command, naming the variable, where it is and its key, never the value.
- The panel's sign-in is goweb's providers file, named by `panel.sign_in.providers_file` and
  never inlined (its provider ids name people's sessions); `VIGIA_AUTH` and the other
  single-provider variables are gone. `monitora user` uses its local provider.
- `hosts.list`, `profiles.d/`, `checks.toml` and `config import` are removed: 2.9's
  `config import` is the converter for anyone still on them.
- Rule 13 keeps working without the channels in `watch.env`: when nothing passes, the alert
  reads the channels' addresses leniently from the last good copy or the refused file
  (`vfile.Channels`) and keeps only the channels that are complete (`config.LoadForAlert`).

## Consequences

- Upgrading from 2.x is one change of `vigia.yaml`, `watch.env` and the container's `-e` lines;
  a forgotten line stops the start with the key to move it to, and a real run alerts.
- A refused file that cannot be parsed at all, with no good copy, alerts only through the
  channels that need no address (Mattermost's webhook) and the heartbeat.
- Relative paths in the file are under DIR, so the host (`DIR=~/...`) and the container
  (`DIR=/data`) share one `vigia.yaml`.
