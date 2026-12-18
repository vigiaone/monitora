# 0004. State in PostgreSQL, and alerting when it is down

- Status: Accepted (amends 0002: the state may live in PostgreSQL)
- Date: 2026-12-18

## Context

The family's apps (rastreia, atualiza, registra, vigia) move to one standard: PostgreSQL, one
database per app, so the API, a CLI and an MCP server read and write one place. vigia is the
odd one: it is the thing that says when a database is down, and its state database may be the
thing that breaks. Its timer `run` and its API `serve` are separate processes, one on the host
with the ssh keys, one in a container.

## Decision

- `VIGIA_DB` is a `postgres://` DSN or, as before, a SQLite file. Same SQL for both (`?`
  placeholders rebound for PostgreSQL), same keys (the bash file names), times still Unix
  seconds (`BIGINT`), lists sorted in Go so both databases give the same order.
- Production uses a PostgreSQL on the runner host itself, not a shared database
  server that vigia watches.
- **If the state database does not answer, `run` still alerts.** It sends one alert
  "state database unreachable — N problems measured now could not be judged" through the
  usual channels, repeats it every 6 hours, sends the recovery on the first run that reaches
  the database again, and the heartbeat goes down. The dedup lives in a marker file
  (`DIR/.store-down`), the one place that still works. Without state the run cannot tell
  new problems from old ones, so it does not list them: the count says how much is unjudged.
- `serve` opens the database read-only: a read-only pool on PostgreSQL (every session
  `default_transaction_read_only`, no migrations), shared by the requests; a database no run
  has created yet reads as empty, like a missing SQLite file.
- `vigia import-sqlite <state.db>` copies a SQLite state into an empty PostgreSQL database,
  under the run lock, refusing a target with rows, and checks the counts. A wrong key there
  would re-alert or falsely recover the whole fleet, so the switch is checked with
  `report` and a dry run before the timer runs again.

## Consequences

A second process (the API, and later a CLI, MCP or another app) reads the same state as the
timer without file locks. vigia now depends on a database process on its host; the
store-down alert and the heartbeat make that failure loud. SQLite stays supported for a
laptop or a small site.
