# 0013. The panel can run several replicas

- Status: Accepted
- Date: 2026-12-23

## Context

`serve` reads the state from the database, and its three writes (decision 0006) are single
statements there: an ack replaces the one of its key, and one requested run waits at most. The
accounts, API tokens and ended sessions were files, which held the panel to one container.

## Decision

- `MONITORA_AUTH_DB` puts them in a database, with a PostgreSQL role of their own:
  [decision 0005 of go-app-template](https://gitlab.gutocarvalho.net/open/base/go-app-template/-/blob/main/docs/decisions/0005-panel-state-in-a-database.md),
  as it is. Without it nothing changes.
- It is one of the panel's secrets: the host that runs `run` never holds it.
- `run` stays on one host, under its own lock (decisions 0002 and 0009).

## Consequences

- The panel can be replaced without a gap.
- `monitora user` and `monitora token` belong in the panel's container: elsewhere, without the
  variable, they change files the panel no longer reads.
- After going back to the files, an account disabled or a token revoked meanwhile works again.
