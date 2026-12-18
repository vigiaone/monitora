# 0006. A panel, and three writes: ack, unack, run now

- Status: Accepted (amends 0003: with the panel on, serve signs people in and writes)
- Date: 2026-12-18

## Context

The family's apps (rastreia, atualiza, registra) have a panel behind goweb's sign-in and an API
that writes behind scoped tokens. vigia had only a read-only API. People want to see the fleet,
silence a known problem and ask for a run without a shell on the runner host. `serve` runs in a
container without the ssh keys, so it can never measure.

## Decision

- With `VIGIA_BASE_URL` set, `serve` adds the panel (goweb sign-in, the family's variables:
  `VIGIA_AUTH`, `VIGIA_SECRET`, `VIGIA_AUTH_KEY`...; local accounts with `vigia user`). Without
  it, serve is the read-only API of 0003, unchanged.
- The panel reads what the API reads. Viewers read; editors ack a stored key, remove a database
  ack and ask for a run; every POST passes goweb's CSRF check. What vigia.yaml holds (hosts,
  checks, its acks) shows as locked and is refused (0005).
- The API writes the same three things through the same functions: `POST /api/v1/acks`,
  `DELETE /api/v1/acks/{key}` (scope `acks:write`), `POST /api/v1/runs` (scope `runs:write`).
  A token without the scope, or a session, never writes. An ack names a key the state already
  has (404 otherwise), so a free-form triple cannot invent keys; the file's acks answer 409.
  Who acted is kept (the ack's `created`, the run's `requested_by`) and logged.
- "Run now" is a row in the database, not a process: `vigia run --if-requested` on the runner
  host, every minute, runs only when a request waits and is otherwise silent (no log, no
  heartbeat, no alert). One request waits at most. A requested run ignores the quiet window
  (a person asked); the regular timer keeps it.
- serve keeps one read-only pool and opens a second, writable one for changes; it still never
  takes the run lock, measures or sends, and holds no channel token or ssh key. It does hold
  the sign-in's secrets (cookie and TOTP keys).

## Consequences

- The runner host needs a second, minute timer for `--if-requested`.
- serve's container needs the sign-in variables and its accounts file in a writable place.
